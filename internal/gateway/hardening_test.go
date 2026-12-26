package gateway

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tai-kun/motherbase/internal/configspec"
	"github.com/tai-kun/motherbase/internal/principal"
)

func gzipBytes(t *testing.T, content []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	writer := gzip.NewWriter(&buf)
	if _, err := writer.Write(content); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func rateLimitSettings(rps float64, burst int) SecuritySettings {
	settings := DefaultSecuritySettings()
	settings.RateLimit = configspec.RateLimitConfig{Enabled: true, RequestsPerSecond: rps, Burst: burst}
	return settings
}

func TestBodyLimitDefaultAndPrefixCaps(t *testing.T) {
	t.Parallel()

	// Arrange
	var authCalls atomic.Int32
	var nextCalls atomic.Int32
	var nextBody atomic.Value
	g := newTestGateway(t, Options{
		Auth: authenticatorFunc(func(context.Context, *http.Request) (principal.Principal, error) {
			authCalls.Add(1)
			return principal.Anonymous(), nil
		}),
		Next: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			nextCalls.Add(1)
			body, _ := io.ReadAll(r.Body)
			nextBody.Store(string(body))
			w.WriteHeader(http.StatusOK)
		}),
	})

	limits := []struct {
		path  string
		limit int64
	}{
		{path: "/motherbase.v1.AuthService/GetAuthStatus", limit: 1048576},
		{path: "/motherbase.v1.ArtifactService/UploadArtifact", limit: 268435456},
		{path: "/motherbase.v1.S3Service/PutObject", limit: 33554432},
		{path: "/s3/bucket/key", limit: 536870912},
		{path: "/other/path", limit: 8388608},
		{path: "/motherbase.v1.SQLiteService/Query", limit: 8388608},
	}
	for _, tt := range limits {
		// Connect API caps are enforced on the admin host; data-plane caps on a workload host.
		host := adminIsoAdminHost
		if strings.HasPrefix(tt.path, "/s3/") || strings.HasPrefix(tt.path, "/other/") {
			host = adminIsoWorkloadHost
		}
		req := httpRequest(http.MethodPost, "http://"+host+tt.path, nil)
		req.ContentLength = tt.limit + 1
		rec := serveRequest(g, req)
		requireJSONError(t, rec, http.StatusRequestEntityTooLarge, "request body too large")
	}
	if nextCalls.Load() != 0 {
		t.Fatalf("oversized requests reached next: next=%d", nextCalls.Load())
	}
	if authCalls.Load() != int32(len(limits)) {
		t.Fatalf("auth calls = %d, want %d before body limit", authCalls.Load(), len(limits))
	}

	// Act exactly at the Auth cap
	atLimit := strings.Repeat("a", 1<<20)
	rec := request(t, g, http.MethodPost, "http://"+adminIsoAdminHost+"/motherbase.v1.AuthService/GetAuthStatus", strings.NewReader(atLimit), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("at-limit auth request status = %d", rec.Code)
	}
	if got, _ := nextBody.Load().(string); got != atLimit {
		t.Fatalf("at-limit body len = %d, want %d", len(got), len(atLimit))
	}

	// Arrange chunked body over the default cap through a real server
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadAll(r.Body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(upstream.Close)
	provider := &routeProvider{match: func(_, _, path string) (Route, bool) {
		if path == "/public" {
			return Route{Workload: "api", Visibility: "public", TargetURL: upstream.URL}, true
		}
		return Route{}, false
	}}
	gChunked := newTestGateway(t, Options{Routes: provider})
	server := httptest.NewServer(gChunked)
	t.Cleanup(server.Close)
	chunkedReq, err := http.NewRequest(http.MethodPost, server.URL+"/public", struct{ io.Reader }{strings.NewReader(strings.Repeat("a", (8<<20)+1))})
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	chunkedReq.Header.Set("Content-Type", "text/plain")
	resp, err := server.Client().Do(chunkedReq)
	if err != nil {
		t.Fatalf("chunked request: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read chunked response: %v", err)
	}
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("chunked status = %d body=%q, want 413", resp.StatusCode, string(body))
	}
	if !strings.Contains(string(body), `"request body too large"`) {
		t.Fatalf("chunked error body = %q", string(body))
	}
}

func TestCompressedRequestPolicy(t *testing.T) {
	t.Parallel()

	// Arrange: 2MiB of zeros compresses to a tiny wire body.
	bomb := gzipBytes(t, make([]byte, 2<<20))
	var authCalls atomic.Int32
	var nextCalls atomic.Int32
	g := newTestGateway(t, Options{
		Auth: authenticatorFunc(func(context.Context, *http.Request) (principal.Principal, error) {
			authCalls.Add(1)
			return principal.Anonymous(), nil
		}),
		Next: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			nextCalls.Add(1)
			w.WriteHeader(http.StatusOK)
		}),
	})

	// Act: management/Connect paths reject non-identity request compression before auth/decode.
	managementCases := []struct {
		path    string
		headers map[string]string
	}{
		{path: "/motherbase.v1.AuthService/Login", headers: map[string]string{"Content-Encoding": "gzip"}},
		{path: "/motherbase.v1.AuthService/Login", headers: map[string]string{"Connect-Content-Encoding": "gzip"}},
		{path: "/motherbase.v1.SecretService/SetSecret", headers: map[string]string{"Content-Encoding": "gzip"}},
		{path: "/motherbase.v1.ArtifactService/UploadArtifact", headers: map[string]string{"Content-Encoding": "gzip"}},
		{path: "/auth/oidc/callback", headers: map[string]string{"Content-Encoding": "gzip"}},
		{path: "/internal/runtime/logs", headers: map[string]string{"Content-Encoding": "gzip"}},
	}
	for _, tc := range managementCases {
		// Management/Connect compression rejection is exercised on the admin host.
		host := adminIsoAdminHost
		if strings.HasPrefix(tc.path, "/internal/") {
			host = adminIsoWorkloadHost
		}
		req := httpRequest(http.MethodPost, "http://"+host+tc.path, bytes.NewReader(bomb))
		req.Header.Set("Content-Type", "application/json")
		for key, value := range tc.headers {
			req.Header.Set(key, value)
		}
		rec := serveRequest(g, req)
		requireJSONError(t, rec, http.StatusBadRequest, "unsupported content encoding")
	}
	if authCalls.Load() != 0 || nextCalls.Load() != 0 {
		t.Fatalf("compressed management request reached auth/next: auth=%d next=%d", authCalls.Load(), nextCalls.Load())
	}

	// Act: identity encoding and normal uncompressed management requests still work.
	req := httpRequest(http.MethodPost, "http://"+adminIsoAdminHost+"/motherbase.v1.AuthService/Login", strings.NewReader("hello"))
	req.Header.Set("Content-Encoding", "identity")
	rec := serveRequest(g, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("identity request status = %d, want 200", rec.Code)
	}
	if authCalls.Load() != 1 || nextCalls.Load() != 1 {
		t.Fatalf("identity request auth/next = %d/%d, want 1/1", authCalls.Load(), nextCalls.Load())
	}

	// Act: workload proxy passes compressed request bodies and headers to upstream untouched.
	var upstreamEncoding string
	var upstreamBody []byte
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamEncoding = r.Header.Get("Content-Encoding")
		upstreamBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(upstream.Close)
	provider := &routeProvider{match: func(_, _, path string) (Route, bool) {
		if path == "/upload" {
			return Route{Workload: "api", Visibility: "public", TargetURL: upstream.URL}, true
		}
		return Route{}, false
	}}
	gProxy := newTestGateway(t, Options{Routes: provider})
	req = httpRequest(http.MethodPost, "http://app.example.com/upload", bytes.NewReader(bomb))
	req.Header.Set("Content-Encoding", "gzip")
	rec = serveRequest(gProxy, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("compressed workload proxy status = %d body=%s, want 200", rec.Code, rec.Body.String())
	}
	if upstreamEncoding != "gzip" || !bytes.Equal(upstreamBody, bomb) {
		t.Fatalf("workload upstream got encoding=%q bodyLen=%d, want gzip len=%d", upstreamEncoding, len(upstreamBody), len(bomb))
	}

	// Act: S3 HTTP still rejects gzip content encoding on PUT.
	s3Next := atomic.Int32{}
	g3 := newTestGateway(t, Options{
		Next: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			s3Next.Add(1)
			w.WriteHeader(http.StatusOK)
		}),
	})
	payload := gzipBytes(t, []byte("compressed hello"))
	req = httpRequest(http.MethodPut, "http://app.example.com/s3/bucket/key", bytes.NewReader(payload))
	req.Header.Set("Content-Encoding", "gzip")
	rec = serveRequest(g3, req)
	requireJSONError(t, rec, http.StatusBadRequest, "unsupported content encoding")
	if s3Next.Load() != 0 {
		t.Fatalf("S3 gzip request reached next: %d", s3Next.Load())
	}
}

func TestRateLimitBucketsAndExemptions(t *testing.T) {
	t.Parallel()

	// Arrange
	clock := newTestClock(time.Unix(5000, 0))
	g := newTestGateway(t, Options{
		Now: clock.Now,
		Next: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}),
	})
	updateSecurity(t, g, rateLimitSettings(1, 1))

	// Act exhaust public bucket
	if rec := request(t, g, http.MethodGet, "http://app.example.com/items", nil, nil); rec.Code != http.StatusOK {
		t.Fatalf("public first status = %d", rec.Code)
	}
	rec := request(t, g, http.MethodGet, "http://app.example.com/items", nil, nil)
	requireJSONError(t, rec, http.StatusTooManyRequests, "too many requests")

	// Assert health endpoints stay available
	for _, path := range []string{"/healthz", "/readyz"} {
		for i := 0; i < 3; i++ {
			rec = request(t, g, http.MethodGet, "http://app.example.com"+path, nil, map[string]string{"Origin": "https://app.example.com"})
			if rec.Code != http.StatusOK {
				t.Fatalf("%s status = %d, want 200 under public exhaustion", path, rec.Code)
			}
			requireHeader(t, rec.Header(), "Access-Control-Expose-Headers", corsExposeHeadersValue)
		}
	}

	// Assert auth limiter has independent buckets (auth endpoints live on the admin host)
	if rec = request(t, g, http.MethodPost, "http://"+adminIsoAdminHost+"/motherbase.v1.AuthService/GetAuthStatus", nil, nil); rec.Code != http.StatusOK {
		t.Fatalf("auth first status = %d", rec.Code)
	}
	rec = request(t, g, http.MethodPost, "http://"+adminIsoAdminHost+"/motherbase.v1.AuthService/GetAuthStatus", nil, nil)
	requireJSONError(t, rec, http.StatusTooManyRequests, "too many requests")
	rec = request(t, g, http.MethodGet, "http://"+adminIsoAdminHost+"/auth/login", nil, nil)
	requireJSONError(t, rec, http.StatusTooManyRequests, "too many requests")

	// Assert runtime internal endpoints use separate high bucket
	for i := 0; i < 50; i++ {
		rec = request(t, g, http.MethodGet, "http://app.example.com/internal/runtime/isolate/api", nil, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("runtime request %d status = %d, want 200", i, rec.Code)
		}
	}

	// Assert s3 has independent IP-keyed bucket
	if rec = request(t, g, http.MethodGet, "http://app.example.com/s3/bucket/key", nil, nil); rec.Code != http.StatusOK {
		t.Fatalf("s3 first status = %d", rec.Code)
	}
	rec = request(t, g, http.MethodGet, "http://app.example.com/s3/bucket/key", nil, nil)
	requireJSONError(t, rec, http.StatusTooManyRequests, "too many requests")

	// Assert public bucket remains exhausted
	rec = request(t, g, http.MethodGet, "http://app.example.com/items", nil, nil)
	requireJSONError(t, rec, http.StatusTooManyRequests, "too many requests")
}

func TestRateLimitPreflightUsesIPDespiteVerifiedPrincipals(t *testing.T) {
	t.Parallel()

	// Arrange
	auth := authenticatorFunc(func(_ context.Context, r *http.Request) (principal.Principal, error) {
		switch r.Header.Get("Authorization") {
		case "Bearer user-one":
			return principal.Principal{Kind: principal.KindSession, UserID: "u1"}, nil
		case "Bearer user-two":
			return principal.Principal{Kind: principal.KindSession, UserID: "u2"}, nil
		default:
			return principal.Anonymous(), nil
		}
	})
	g := newTestGateway(t, Options{
		Auth: auth,
		Next: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}),
	})
	updateSecurity(t, g, rateLimitSettings(1, 1))

	// Act first preflight consumes IP bucket
	rec := request(t, g, http.MethodOptions, "http://app.example.com/items", nil, map[string]string{
		"Origin":                        "https://app.example.com",
		"Access-Control-Request-Method": "POST",
		"Authorization":                 "Bearer user-one",
	})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("preflight 1 status = %d, want 204", rec.Code)
	}

	// Act second preflight with a different verified principal still shares the IP bucket
	rec = request(t, g, http.MethodOptions, "http://app.example.com/items", nil, map[string]string{
		"Origin":                        "https://app.example.com",
		"Access-Control-Request-Method": "POST",
		"Authorization":                 "Bearer user-two",
	})
	requireJSONError(t, rec, http.StatusTooManyRequests, "too many requests")
	requireHeader(t, rec.Header(), "Retry-After", "1")
}

func TestRateLimitUpdateSecurityKeepsBuckets(t *testing.T) {
	t.Parallel()

	// Arrange
	clock := newTestClock(time.Unix(6000, 0))
	g := newTestGateway(t, Options{
		Now: clock.Now,
		Next: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}),
	})
	updateSecurity(t, g, rateLimitSettings(1, 1))
	if rec := request(t, g, http.MethodGet, "http://app.example.com/items", nil, nil); rec.Code != http.StatusOK {
		t.Fatalf("first status = %d", rec.Code)
	}
	rec := request(t, g, http.MethodGet, "http://app.example.com/items", nil, nil)
	requireJSONError(t, rec, http.StatusTooManyRequests, "too many requests")

	// Act update settings without resetting limiter map
	settings := DefaultSecuritySettings()
	settings.RateLimit = configspec.RateLimitConfig{Enabled: true, RequestsPerSecond: 1, Burst: 1}
	settings.Headers.FrameOptions = "SAMEORIGIN"
	updateSecurity(t, g, settings)

	// Assert existing bucket remains exhausted
	rec = request(t, g, http.MethodGet, "http://app.example.com/items", nil, nil)
	requireJSONError(t, rec, http.StatusTooManyRequests, "too many requests")
	requireHeader(t, rec.Header(), "X-Frame-Options", "SAMEORIGIN")
}

func TestInternalInvokeRateLimitKeyedByWorkload(t *testing.T) {
	t.Parallel()

	// Arrange
	fixedNow := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok:" + r.URL.Path))
	}))
	t.Cleanup(upstream.Close)
	verifier := capabilityVerifierFunc(func(token string, _ time.Time) (principal.Principal, error) {
		switch token {
		case "a1", "a2":
			return principal.Principal{Kind: principal.KindCapability, Workload: "caller-a", ExpiresAt: fixedNow.Add(time.Hour)}, nil
		case "b1":
			return principal.Principal{Kind: principal.KindCapability, Workload: "caller-b", ExpiresAt: fixedNow.Add(time.Hour)}, nil
		default:
			return principal.Principal{}, errors.New("invalid")
		}
	})
	provider := &routeProvider{resolve: func(workload string) (Route, bool) {
		if workload != "target" {
			return Route{}, false
		}
		return Route{Workload: "target", Visibility: "internal", TargetURL: upstream.URL}, true
	}}
	g := newTestGateway(t, Options{
		Routes:       provider,
		Authz:        &testAuthorizer{canInvoke: func(_, _, _, _ string) bool { return true }},
		Capabilities: verifier,
		Now:          func() time.Time { return fixedNow },
		Next: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}),
	})
	updateSecurity(t, g, rateLimitSettings(1, 1))

	invoke := func(token string) *httptest.ResponseRecorder {
		headers := map[string]string{}
		if token != "" {
			headers["Authorization"] = "Bearer " + token
		}
		return request(t, g, http.MethodPost, "http://gateway.internal/internal/invoke/target/x", nil, headers)
	}

	// Act / Assert verified workload keyed by workload, independent of token string
	if rec := invoke("a1"); rec.Code != http.StatusOK || rec.Body.String() != "ok:/x" {
		t.Fatalf("caller-a first = %d %q", rec.Code, rec.Body.String())
	}
	if rec := invoke("a2"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("caller-a second token status = %d, want 429", rec.Code)
	}
	if rec := invoke("b1"); rec.Code != http.StatusOK {
		t.Fatalf("caller-b status = %d, want 200", rec.Code)
	}

	// Assert invalid/fake bearers do not create or rotate buckets
	g.internalLimiter.mu.Lock()
	before := len(g.internalLimiter.buckets)
	g.internalLimiter.mu.Unlock()
	for i := 0; i < 5; i++ {
		rec := invoke("fake-token-" + string(rune('a'+i)))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("fake token %d status = %d, want 401", i, rec.Code)
		}
	}
	g.internalLimiter.mu.Lock()
	after := len(g.internalLimiter.buckets)
	g.internalLimiter.mu.Unlock()
	if before != after {
		t.Fatalf("invalid capability changed limiter buckets: %d -> %d", before, after)
	}
}

func TestClientIPTrustedProxies(t *testing.T) {
	t.Parallel()

	clock := newTestClock(time.Unix(8000, 0))
	trusted := func() []string { return []string{"10.0.0.0/8"} }
	g := newTestGateway(t, Options{
		Now:            clock.Now,
		TrustedProxies: trusted,
		Next: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}),
	})
	updateSecurity(t, g, rateLimitSettings(1, 1))

	send := func(remoteAddr, xff string) *httptest.ResponseRecorder {
		req := httpRequest(http.MethodGet, "http://app.example.com/items", nil)
		req.RemoteAddr = remoteAddr
		req.Header.Set("X-Forwarded-For", xff)
		return serveRequest(g, req)
	}

	// Act trusted peer with spoofed left entries; right-to-left first untrusted wins
	rec := send("10.1.2.3:4567", "203.0.113.1, 198.51.100.7, 10.0.0.9")
	if rec.Code != http.StatusOK {
		t.Fatalf("trusted proxy first status = %d, want 200", rec.Code)
	}

	// Assert same resolved client stays in the same bucket despite left-entry spoofing
	rec = send("10.1.2.3:4567", "203.0.113.99, 198.51.100.7, 10.0.0.9")
	requireJSONError(t, rec, http.StatusTooManyRequests, "too many requests")

	// Act different resolved client gets a different bucket
	rec = send("10.1.2.3:4567", "198.51.100.8, 10.0.0.9")
	if rec.Code != http.StatusOK {
		t.Fatalf("different resolved client status = %d, want 200", rec.Code)
	}

	// Arrange untrusted peer gateway
	untrustedClock := newTestClock(time.Unix(9000, 0))
	gu := newTestGateway(t, Options{
		Now:            untrustedClock.Now,
		TrustedProxies: trusted,
		Next: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}),
	})
	updateSecurity(t, gu, rateLimitSettings(1, 1))
	sendUntrusted := func(xff string) *httptest.ResponseRecorder {
		req := httpRequest(http.MethodGet, "http://app.example.com/items", nil)
		req.RemoteAddr = "203.0.113.5:1234"
		req.Header.Set("X-Forwarded-For", xff)
		return serveRequest(gu, req)
	}

	// Act untrusted peer ignores XFF
	if rec = sendUntrusted("198.51.100.7"); rec.Code != http.StatusOK {
		t.Fatalf("untrusted peer first status = %d, want 200", rec.Code)
	}

	// Assert varied XFF from the same untrusted peer still shares its IP bucket
	rec = sendUntrusted("198.51.100.8")
	requireJSONError(t, rec, http.StatusTooManyRequests, "too many requests")
}

func TestPreAuthLimitRunsBeforeAuthAndHealthBypasses(t *testing.T) {
	t.Parallel()

	// Arrange
	clock := newTestClock(time.Unix(7000, 0))
	var authCalls atomic.Int32
	var nextCalls atomic.Int32
	g := newTestGateway(t, Options{
		Now: clock.Now,
		Auth: authenticatorFunc(func(context.Context, *http.Request) (principal.Principal, error) {
			authCalls.Add(1)
			return principal.Anonymous(), nil
		}),
		Next: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			nextCalls.Add(1)
			w.WriteHeader(http.StatusOK)
		}),
	})
	updateSecurity(t, g, rateLimitSettings(1, 1))

	// Act: health endpoints bypass auth, rate limiting, and body checks.
	for i := 0; i < 3; i++ {
		req := httpRequest(http.MethodGet, "https://app.example.com/healthz", nil)
		req.Header.Set("Authorization", "Bearer fake-token")
		rec := serveRequest(g, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("healthz %d status = %d, want 200", i, rec.Code)
		}
	}
	if authCalls.Load() != 0 {
		t.Fatalf("health auth calls = %d, want 0", authCalls.Load())
	}
	if nextCalls.Load() != 3 {
		t.Fatalf("health next calls = %d, want 3", nextCalls.Load())
	}

	// Act: first non-health request consumes pre-auth IP bucket and runs auth.
	req := httpRequest(http.MethodGet, "https://app.example.com/items", nil)
	req.Header.Set("Authorization", "Bearer fake-one")
	rec := serveRequest(g, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("first item status = %d, want 200", rec.Code)
	}
	if authCalls.Load() != 1 || nextCalls.Load() != 4 {
		t.Fatalf("after first item auth=%d next=%d, want 1/4", authCalls.Load(), nextCalls.Load())
	}

	// Act: second request with a rotated fake bearer is rejected by pre-auth limiter before auth.
	req = httpRequest(http.MethodGet, "https://app.example.com/items", nil)
	req.Header.Set("Authorization", "Bearer fake-two")
	rec = serveRequest(g, req)
	requireJSONError(t, rec, http.StatusTooManyRequests, "too many requests")
	if authCalls.Load() != 1 || nextCalls.Load() != 4 {
		t.Fatalf("rotated fake bearer reached auth/next: auth=%d next=%d", authCalls.Load(), nextCalls.Load())
	}

	// Act: CORS preflight is also limited by pre-auth IP limiter before auth.
	clock.Advance(time.Second)
	preflightHeaders := map[string]string{
		"Origin":                        "https://app.example.com",
		"Access-Control-Request-Method": "GET",
		"Authorization":                 "Bearer fake-three",
	}
	rec = request(t, g, http.MethodOptions, "https://app.example.com/items", nil, preflightHeaders)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("first preflight status = %d, want 204", rec.Code)
	}
	if authCalls.Load() != 2 {
		t.Fatalf("preflight auth calls = %d, want 2", authCalls.Load())
	}
	rec = request(t, g, http.MethodOptions, "https://app.example.com/items", nil, preflightHeaders)
	requireJSONError(t, rec, http.StatusTooManyRequests, "too many requests")
	if authCalls.Load() != 2 {
		t.Fatalf("second preflight reached auth: auth calls = %d, want 2", authCalls.Load())
	}
}

type deadlineRecorder struct {
	httptest.ResponseRecorder
	mu        sync.Mutex
	deadlines []time.Time
}

func (r *deadlineRecorder) SetWriteDeadline(deadline time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.deadlines = append(r.deadlines, deadline)
	return nil
}

func (r *deadlineRecorder) lastDeadline() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.deadlines) == 0 {
		return time.Time{}
	}
	return r.deadlines[len(r.deadlines)-1]
}

func TestResponseWriteDeadlinePolicy(t *testing.T) {
	t.Parallel()

	// Arrange
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(upstream.Close)
	provider := &routeProvider{match: func(_, _, path string) (Route, bool) {
		if path == "/proxy" {
			return Route{Workload: "api", Visibility: "public", TargetURL: upstream.URL}, true
		}
		return Route{}, false
	}}
	g := newTestGateway(t, Options{
		Routes: provider,
		Next: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}),
	})

	// Act/Assert: management response receives a bounded write deadline.
	management := &deadlineRecorder{}
	g.ServeHTTP(management, httpRequest(http.MethodGet, "http://app.example.com/items", nil))
	deadline := management.lastDeadline()
	if deadline.IsZero() {
		t.Fatal("management response write deadline not set")
	}
	if until := time.Until(deadline); until < 30*time.Second || until > 90*time.Second {
		t.Fatalf("management write deadline in %v, want ~60s", until)
	}

	// Act/Assert: proxied workloads clear the deadline to allow SSE/WebSocket streaming.
	proxied := &deadlineRecorder{}
	g.ServeHTTP(proxied, httpRequest(http.MethodGet, "http://app.example.com/proxy", nil))
	if !proxied.lastDeadline().IsZero() {
		t.Fatalf("proxy write deadline = %v, want cleared", proxied.lastDeadline())
	}

	// Act/Assert: long-lived WatchLogs streaming keeps no write deadline.
	watch := &deadlineRecorder{}
	g.ServeHTTP(watch, httpRequest(http.MethodPost, "http://app.example.com/motherbase.v1.LogService/WatchLogs", strings.NewReader("{}")))
	if !watch.lastDeadline().IsZero() {
		t.Fatalf("WatchLogs write deadline = %v, want cleared/none", watch.lastDeadline())
	}
}
