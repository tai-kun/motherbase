package auth_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"

	motherbasev1 "github.com/tai-kun/motherbase/gen/go/motherbase/v1"
	"github.com/tai-kun/motherbase/gen/go/motherbase/v1/motherbasev1connect"
	"github.com/tai-kun/motherbase/internal/auth"
	"github.com/tai-kun/motherbase/internal/configspec"
	"github.com/tai-kun/motherbase/internal/principal"
	"github.com/tai-kun/motherbase/internal/store"
)

var testNow = time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)

func baseSpec() *configspec.Spec {
	return &configspec.Spec{
		Auth: configspec.AuthSpec{
			Mode: "builtin",
			Builtin: configspec.BuiltinAuth{
				PasswordEnabled: true,
			},
		},
	}
}

type mapSecretResolver map[string]string

func (m mapSecretResolver) Resolve(_ context.Context, name string) (string, error) {
	value, ok := m[name]
	if !ok {
		return "", errors.New("secret not found")
	}
	return value, nil
}

type authEnv struct {
	t             *testing.T
	st            *store.Store
	svc           *auth.Service
	spec          atomic.Pointer[configspec.Spec]
	now           atomic.Pointer[time.Time]
	secureCookies bool
	jar           http.CookieJar
	httpClient    *http.Client
	client        motherbasev1connect.AuthServiceClient
	server        *httptest.Server
}

func newAuthEnv(t *testing.T, mutate func(*auth.Options, *configspec.Spec)) *authEnv {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "motherbase.db"))
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	env := &authEnv{t: t, st: st}
	spec := baseSpec()
	env.spec.Store(spec)
	now := testNow
	env.now.Store(&now)
	opts := auth.Options{
		Store:          st,
		Spec:           func() *configspec.Spec { return env.spec.Load() },
		BootstrapToken: "bootstrap-secret",
		Now:            func() time.Time { return *env.now.Load() },
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	if mutate != nil {
		mutate(&opts, spec)
	}
	env.secureCookies = opts.SecureCookies
	svc, err := auth.NewService(opts)
	if err != nil {
		t.Fatalf("auth.NewService() error = %v", err)
	}
	env.svc = svc
	path, handler := motherbasev1connect.NewAuthServiceHandler(svc)
	mux := http.NewServeMux()
	mux.Handle(path, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, authErr := svc.AuthenticateRequest(r.Context(), r)
		if authErr == nil {
			r = r.WithContext(principal.WithContext(r.Context(), p))
		}
		handler.ServeHTTP(w, r)
	}))
	env.server = httptest.NewServer(mux)
	t.Cleanup(env.server.Close)
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	env.jar = jar
	hc := *env.server.Client()
	hc.Jar = jar
	hc.Transport = originTransport{base: hc.Transport, origin: authTestAdminOrigin, host: authTestAdminHost}
	env.httpClient = &hc
	env.client = motherbasev1connect.NewAuthServiceClient(&hc, env.server.URL)
	return env
}

// authTestAdminHost is the default admin host (contract: admin_host/PublicURL
// unset resolves to localhost) used by cookie-authenticated test clients.
const (
	authTestAdminHost   = "localhost"
	authTestAdminOrigin = "http://" + authTestAdminHost
)

type originTransport struct {
	base   http.RoundTripper
	origin string
	host   string
}

func (t originTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	if t.host != "" {
		clone.Host = t.host
	}
	if clone.Header.Get("Origin") == "" {
		clone.Header.Set("Origin", t.origin)
	}
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(clone)
}

func (e *authEnv) setSpec(spec *configspec.Spec) {
	e.spec.Store(spec)
}

func (e *authEnv) advance(d time.Duration) {
	current := *e.now.Load()
	next := current.Add(d)
	e.now.Store(&next)
}

func (e *authEnv) setupAdmin() (user *motherbasev1.User, setCookie string) {
	e.t.Helper()
	resp, err := e.client.SetupAdmin(context.Background(), connect.NewRequest(&motherbasev1.SetupAdminRequest{
		BootstrapToken: "bootstrap-secret",
		Username:       "admin",
		Password:       "correct-horse-battery",
	}))
	if err != nil {
		e.t.Fatalf("SetupAdmin() error = %v", err)
	}
	return resp.Msg.User, resp.Header().Get("Set-Cookie")
}

func newRawClient(env *authEnv) motherbasev1connect.AuthServiceClient {
	hc := *env.server.Client()
	hc.Jar = nil
	hc.Transport = originTransport{base: hc.Transport, origin: authTestAdminOrigin, host: authTestAdminHost}
	return motherbasev1connect.NewAuthServiceClient(&hc, env.server.URL)
}

func sessionRequest[T any](msg *T, cookie string) *connect.Request[T] {
	req := connect.NewRequest(msg)
	if cookie != "" {
		req.Header().Set("Cookie", cookie)
	}
	return req
}
