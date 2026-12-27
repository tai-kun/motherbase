package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tai-kun/motherbase/internal/principal"
)

type routeProvider struct {
	match   func(host, method, path string) (Route, bool)
	resolve func(workload string) (Route, bool)
}

func (p *routeProvider) MatchRoute(host, method, path string) (Route, bool) {
	if p == nil || p.match == nil {
		return Route{}, false
	}
	return p.match(host, method, path)
}

func (p *routeProvider) ResolveWorkload(workload string) (Route, bool) {
	if p == nil || p.resolve == nil {
		return Route{}, false
	}
	return p.resolve(workload)
}

type authenticatorFunc func(ctx context.Context, r *http.Request) (principal.Principal, error)

func (f authenticatorFunc) AuthenticateRequest(ctx context.Context, r *http.Request) (principal.Principal, error) {
	return f(ctx, r)
}

type capabilityVerifierFunc func(token string, now time.Time) (principal.Principal, error)

func (f capabilityVerifierFunc) VerifyCapability(token string, now time.Time) (principal.Principal, error) {
	return f(token, now)
}

type testAuthorizer struct {
	can       func(p principal.Principal, resource, action string) bool
	canInvoke func(caller, target, method, path string) bool
}

func (a *testAuthorizer) Can(p principal.Principal, resource, action string) bool { //nolint:gocritic // interface signature uses value Principal
	if a == nil || a.can == nil {
		return false
	}
	return a.can(p, resource, action)
}

func (a *testAuthorizer) CanInvoke(caller, target, method, path string) bool {
	if a == nil || a.canInvoke == nil {
		return false
	}
	return a.canInvoke(caller, target, method, path)
}

type testClock struct {
	base  int64
	delta atomic.Int64
}

func newTestClock(base time.Time) *testClock {
	return &testClock{base: base.UnixNano()}
}

func (c *testClock) Now() time.Time {
	return time.Unix(0, c.base+c.delta.Load())
}

func (c *testClock) Advance(d time.Duration) {
	c.delta.Add(int64(d))
}

func discardLogger() *slog.Logger {
	return slog.New(slog.DiscardHandler)
}

func newTestGateway(t *testing.T, opts Options) *Gateway { //nolint:gocritic // test helper mirrors public Options API
	t.Helper()
	if opts.Logger == nil {
		opts.Logger = discardLogger()
	}
	g, err := New(opts)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return g
}

func request(t *testing.T, handler http.Handler, method, target string, body io.Reader, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httpRequest(method, target, body)
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	return serveRequest(handler, req)
}

func httpRequest(method, target string, body io.Reader) *http.Request {
	return httptest.NewRequest(method, target, body)
}

func serveRequest(handler http.Handler, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func decodeError(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	var decoded struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("decode error body %q: %v", rec.Body.String(), err)
	}
	return decoded.Error
}

func requireJSONError(t *testing.T, rec *httptest.ResponseRecorder, status int, message string) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status = %d, want %d; body = %s", rec.Code, status, rec.Body.String())
	}
	if got := decodeError(t, rec); got != message {
		t.Fatalf("error = %q, want %q", got, message)
	}
}

func updateSecurity(t *testing.T, g *Gateway, settings SecuritySettings) { //nolint:gocritic // test helper mirrors public SecuritySettings API
	t.Helper()
	if err := g.UpdateSecurity(settings); err != nil {
		t.Fatalf("UpdateSecurity() error = %v", err)
	}
}

func requireHeader(t *testing.T, header http.Header, key, value string) {
	t.Helper()
	if got := header.Get(key); got != value {
		t.Fatalf("%s = %q, want %q", key, got, value)
	}
}

func requireVaryContains(t *testing.T, header http.Header, want string) {
	t.Helper()
	for _, value := range header.Values("Vary") {
		for _, part := range strings.Split(value, ",") {
			if strings.EqualFold(strings.TrimSpace(part), want) {
				return
			}
		}
	}
	t.Fatalf("Vary = %v, want %q", header.Values("Vary"), want)
}

var errAuthFailed = errors.New("auth failed")
