package gateway

import (
	"context"
	"crypto/tls"
	"fmt"
	"log/slog"
	"math"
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

func TestNewDefaultsAndFallback(t *testing.T) {
	t.Parallel()

	// Act / Assert
	g := newTestGateway(t, Options{})
	rec := request(t, g.Handler(), http.MethodGet, "http://app.example.com/missing", nil, nil)

	// Assert
	requireJSONError(t, rec, http.StatusNotFound, "not found")
	requireHeader(t, rec.Header(), "X-Content-Type-Options", "nosniff")
	requireHeader(t, rec.Header(), "X-Frame-Options", "DENY")
	requireHeader(t, rec.Header(), "Referrer-Policy", "strict-origin-when-cross-origin")
	requireHeader(t, rec.Header(), "Content-Security-Policy", defaultManagementCSP)
	if got := rec.Header().Get("Strict-Transport-Security"); got != "" {
		t.Fatalf("HSTS on plain HTTP = %q, want empty", got)
	}

	// Assert defaults are fresh
	first := DefaultSecuritySettings()
	first.CORS.AllowedOrigins[0] = "https://mutated.example"
	second := DefaultSecuritySettings()
	if second.CORS.AllowedOrigins[0] != "*" {
		t.Fatalf("DefaultSecuritySettings mutated: %q", second.CORS.AllowedOrigins[0])
	}
	if !second.RateLimit.Enabled || second.RateLimit.RequestsPerSecond != 20 || second.RateLimit.Burst != 40 {
		t.Fatalf("default rate limit = %+v", second.RateLimit)
	}
}

func TestSecurityHeadersConfigAndHSTS(t *testing.T) {
	t.Parallel()

	// Arrange
	g := newTestGateway(t, Options{
		Next: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}),
	})

	// Act/Assert HSTS conditions
	rec := request(t, g, http.MethodGet, "https://app.example.com/healthz", nil, nil)
	requireHeader(t, rec.Header(), "Strict-Transport-Security", hstsHeaderValue)

	req := httpRequest(http.MethodGet, "http://app.example.com/healthz", nil)
	req.TLS = &tls.ConnectionState{}
	rec = serveRequest(g, req)
	requireHeader(t, rec.Header(), "Strict-Transport-Security", hstsHeaderValue)

	rec = request(t, g, http.MethodGet, "http://app.example.com/healthz", nil, map[string]string{"X-Forwarded-Proto": "https"})
	if got := rec.Header().Get("Strict-Transport-Security"); got != "" {
		t.Fatalf("HSTS trusted spoofed X-Forwarded-Proto https = %q, want empty", got)
	}

	rec = request(t, g, http.MethodGet, "http://app.example.com/healthz", nil, map[string]string{"X-Forwarded-Proto": "http"})
	if got := rec.Header().Get("Strict-Transport-Security"); got != "" {
		t.Fatalf("HSTS with X-Forwarded-Proto http = %q, want empty", got)
	}

	// Arrange custom settings
	settings := DefaultSecuritySettings()
	settings.Headers = configspec.SecurityHeadersConfig{
		FrameOptions:          "SAMEORIGIN",
		ReferrerPolicy:        "no-referrer",
		HSTS:                  true,
		ContentSecurityPolicy: "default-src 'self'",
		PermissionsPolicy:     "camera=()",
	}

	// Act
	updateSecurity(t, g, settings)
	req = httpRequest(http.MethodGet, "http://app.example.com/healthz", nil)
	req.TLS = &tls.ConnectionState{}
	rec = serveRequest(g, req)

	// Assert
	requireHeader(t, rec.Header(), "X-Frame-Options", "SAMEORIGIN")
	requireHeader(t, rec.Header(), "Referrer-Policy", "no-referrer")
	requireHeader(t, rec.Header(), "Content-Security-Policy", "default-src 'self'")
	requireHeader(t, rec.Header(), "Permissions-Policy", "camera=()")
	requireHeader(t, rec.Header(), "Strict-Transport-Security", hstsHeaderValue)

	// Arrange disable HSTS and omit optional headers
	settings.Headers = configspec.SecurityHeadersConfig{FrameOptions: "DENY", HSTS: false}
	updateSecurity(t, g, settings)

	// Act
	req = httpRequest(http.MethodGet, "http://app.example.com/healthz", nil)
	req.TLS = &tls.ConnectionState{}
	rec = serveRequest(g, req)

	// Assert
	if got := rec.Header().Get("Strict-Transport-Security"); got != "" {
		t.Fatalf("HSTS disabled header = %q, want empty", got)
	}
	requireHeader(t, rec.Header(), "Content-Security-Policy", defaultManagementCSP)
	requireHeader(t, rec.Header(), "X-Content-Type-Options", "nosniff")
}

func TestUpdateSecurityValidationAndAtomicity(t *testing.T) {
	t.Parallel()

	// Arrange
	g := newTestGateway(t, Options{})
	original := DefaultSecuritySettings()
	original.Headers.FrameOptions = "SAMEORIGIN"
	updateSecurity(t, g, original)

	tests := []struct {
		name   string
		mutate func(*SecuritySettings)
	}{
		{name: "zero rps", mutate: func(s *SecuritySettings) { s.RateLimit.RequestsPerSecond = 0 }},
		{name: "negative rps", mutate: func(s *SecuritySettings) { s.RateLimit.RequestsPerSecond = -1 }},
		{name: "infinite rps", mutate: func(s *SecuritySettings) { s.RateLimit.RequestsPerSecond = math.Inf(1) }},
		{name: "nan rps", mutate: func(s *SecuritySettings) { s.RateLimit.RequestsPerSecond = math.NaN() }},
		{name: "zero burst", mutate: func(s *SecuritySettings) { s.RateLimit.Burst = 0 }},
		{name: "negative burst", mutate: func(s *SecuritySettings) { s.RateLimit.Burst = -1 }},
		{name: "negative max age", mutate: func(s *SecuritySettings) { s.CORS.MaxAgeSeconds = -1 }},
		{name: "wildcard credentials", mutate: func(s *SecuritySettings) {
			s.CORS.AllowCredentials = true
			s.CORS.AllowedOrigins = []string{"https://allowed.example", " * "}
		}},
		{name: "crlf in header value", mutate: func(s *SecuritySettings) { s.Headers.FrameOptions = "DENY\r\nX-Evil: 1" }},
		{name: "crlf in cors method", mutate: func(s *SecuritySettings) { s.CORS.AllowedMethods = []string{"GET\nX"} }},
		{name: "nul in csp", mutate: func(s *SecuritySettings) { s.Headers.ContentSecurityPolicy = "default-src\x00" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			settings := DefaultSecuritySettings()
			tt.mutate(&settings)

			// Act
			err := g.UpdateSecurity(settings)

			// Assert
			if err == nil {
				t.Fatal("UpdateSecurity() error = nil, want error")
			}
			rec := request(t, g, http.MethodGet, "http://app.example.com/missing", nil, nil)
			requireHeader(t, rec.Header(), "X-Frame-Options", "SAMEORIGIN")
		})
	}

	// Arrange valid credentials allowlist
	valid := DefaultSecuritySettings()
	valid.CORS.AllowedOrigins = []string{"https://allowed.example"}
	valid.CORS.AllowCredentials = true

	// Act
	if err := g.UpdateSecurity(valid); err != nil {
		t.Fatalf("UpdateSecurity(valid) error = %v", err)
	}

	// Assert
	valid.CORS.AllowedOrigins[0] = "https://mutated.example"
	rec := request(t, g, http.MethodGet, "http://app.example.com/missing", nil, map[string]string{"Origin": "https://allowed.example"})
	requireHeader(t, rec.Header(), "Access-Control-Allow-Origin", "https://allowed.example")
}

func TestUpdateSecurityConcurrent(t *testing.T) {
	// Arrange
	g := newTestGateway(t, Options{
		Next: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}),
	})
	settingsA := DefaultSecuritySettings()
	settingsA.Headers.FrameOptions = "DENY"
	settingsA.RateLimit.Enabled = false
	settingsB := DefaultSecuritySettings()
	settingsB.Headers.FrameOptions = "SAMEORIGIN"
	settingsB.RateLimit.Enabled = false
	updateSecurity(t, g, settingsA)

	// Act
	var wg sync.WaitGroup
	errCh := make(chan error, 8)
	for i := 0; i < 2; i++ {
		settings := settingsA
		if i == 1 {
			settings = settingsB
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				if err := g.UpdateSecurity(settings); err != nil {
					errCh <- err
					return
				}
			}
		}()
	}
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				req := httpRequest(http.MethodGet, "http://app.example.com/healthz", nil)
				rec := serveRequest(g, req)
				if rec.Code != http.StatusNoContent {
					errCh <- errAuthFailed
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errCh)

	// Assert
	for err := range errCh {
		t.Fatalf("concurrent operation error = %v", err)
	}
}

func TestCORS(t *testing.T) {
	t.Parallel()

	t.Run("wildcard non-preflight and preflight", func(t *testing.T) {
		// Arrange
		var nextCalls atomic.Int32
		g := newTestGateway(t, Options{
			Next: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				nextCalls.Add(1)
				w.WriteHeader(http.StatusOK)
			}),
		})

		// Act non-preflight
		rec := request(t, g, http.MethodGet, "http://app.example.com/healthz", nil, map[string]string{"Origin": "https://app.example.com"})

		// Assert non-preflight
		if nextCalls.Load() != 1 {
			t.Fatalf("Next calls = %d, want 1", nextCalls.Load())
		}
		requireHeader(t, rec.Header(), "Access-Control-Allow-Origin", "*")
		requireHeader(t, rec.Header(), "Access-Control-Expose-Headers", corsExposeHeadersValue)
		if got := rec.Header().Get("Access-Control-Allow-Credentials"); got != "" {
			t.Fatalf("Access-Control-Allow-Credentials = %q, want empty", got)
		}
		requireVaryContains(t, rec.Header(), "Origin")

		// Act preflight
		rec = request(t, g, http.MethodOptions, "http://app.example.com/items", nil, map[string]string{
			"Origin":                        "https://app.example.com",
			"Access-Control-Request-Method": "POST",
		})

		// Assert preflight
		if rec.Code != http.StatusNoContent {
			t.Fatalf("preflight status = %d, want 204", rec.Code)
		}
		if rec.Body.Len() != 0 {
			t.Fatalf("preflight body = %q, want empty", rec.Body.String())
		}
		if nextCalls.Load() != 1 {
			t.Fatalf("Next called during preflight; calls = %d", nextCalls.Load())
		}
		requireHeader(t, rec.Header(), "Access-Control-Allow-Origin", "*")
		requireHeader(t, rec.Header(), "Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
		requireHeader(t, rec.Header(), "Access-Control-Allow-Headers", "Content-Type, Authorization, Connect-Protocol-Version, Connect-Timeout-Ms, Connect-Content-Encoding")
		requireHeader(t, rec.Header(), "Access-Control-Max-Age", "600")
		requireVaryContains(t, rec.Header(), "Origin")
		requireVaryContains(t, rec.Header(), "Access-Control-Request-Method")
		requireVaryContains(t, rec.Header(), "Access-Control-Request-Headers")
	})

	t.Run("allowlist and disallowed origin", func(t *testing.T) {
		// Arrange
		var nextCalls atomic.Int32
		g := newTestGateway(t, Options{
			Next: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				nextCalls.Add(1)
				w.WriteHeader(http.StatusOK)
			}),
		})
		settings := DefaultSecuritySettings()
		settings.CORS = configspec.CORSConfig{
			AllowedOrigins: []string{"https://allowed.example"},
			AllowedMethods: []string{"GET", "POST"},
			AllowedHeaders: []string{"Content-Type"},
			MaxAgeSeconds:  120,
		}
		updateSecurity(t, g, settings)

		// Act allowed
		rec := request(t, g, http.MethodGet, "http://app.example.com/healthz", nil, map[string]string{"Origin": "https://allowed.example"})
		requireHeader(t, rec.Header(), "Access-Control-Allow-Origin", "https://allowed.example")
		requireVaryContains(t, rec.Header(), "Origin")

		// Act disallowed non-preflight still continues pipeline
		rec = request(t, g, http.MethodGet, "http://app.example.com/healthz", nil, map[string]string{"Origin": "https://evil.example"})
		if rec.Code != http.StatusOK {
			t.Fatalf("disallowed origin status = %d, want 200", rec.Code)
		}
		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
			t.Fatalf("disallowed Access-Control-Allow-Origin = %q, want empty", got)
		}
		requireVaryContains(t, rec.Header(), "Origin")
		if nextCalls.Load() != 2 {
			t.Fatalf("Next calls = %d, want 2", nextCalls.Load())
		}

		// Act disallowed preflight
		rec = request(t, g, http.MethodOptions, "http://app.example.com/items", nil, map[string]string{
			"Origin":                        "https://evil.example",
			"Access-Control-Request-Method": "POST",
		})
		if rec.Code != http.StatusNoContent {
			t.Fatalf("disallowed preflight status = %d, want 204", rec.Code)
		}
		for _, key := range []string{
			"Access-Control-Allow-Origin",
			"Access-Control-Allow-Methods",
			"Access-Control-Allow-Headers",
			"Access-Control-Max-Age",
			"Access-Control-Allow-Credentials",
		} {
			if got := rec.Header().Get(key); got != "" {
				t.Fatalf("disallowed preflight %s = %q, want empty", key, got)
			}
		}
		requireVaryContains(t, rec.Header(), "Origin")
		if nextCalls.Load() != 2 {
			t.Fatalf("Next called for disallowed preflight; calls = %d", nextCalls.Load())
		}
	})

	t.Run("credentials echo origin and preflight", func(t *testing.T) {
		// Arrange
		g := newTestGateway(t, Options{
			Next: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			}),
		})
		settings := DefaultSecuritySettings()
		settings.CORS = configspec.CORSConfig{
			AllowedOrigins:   []string{"https://allowed.example"},
			AllowedMethods:   []string{"POST"},
			AllowedHeaders:   []string{"X-Token"},
			AllowCredentials: true,
			MaxAgeSeconds:    30,
		}
		updateSecurity(t, g, settings)

		// Act non-preflight
		rec := request(t, g, http.MethodGet, "http://app.example.com/healthz", nil, map[string]string{"Origin": "https://allowed.example"})

		// Assert
		requireHeader(t, rec.Header(), "Access-Control-Allow-Origin", "https://allowed.example")
		requireHeader(t, rec.Header(), "Access-Control-Allow-Credentials", "true")

		// Act preflight
		rec = request(t, g, http.MethodOptions, "http://app.example.com/items", nil, map[string]string{
			"Origin":                        "https://allowed.example",
			"Access-Control-Request-Method": "POST",
		})
		if rec.Code != http.StatusNoContent {
			t.Fatalf("preflight status = %d, want 204", rec.Code)
		}
		requireHeader(t, rec.Header(), "Access-Control-Allow-Origin", "https://allowed.example")
		requireHeader(t, rec.Header(), "Access-Control-Allow-Credentials", "true")
		requireHeader(t, rec.Header(), "Access-Control-Allow-Methods", "POST")
		requireHeader(t, rec.Header(), "Access-Control-Allow-Headers", "X-Token")
		requireHeader(t, rec.Header(), "Access-Control-Max-Age", "30")
	})

	t.Run("non-preflight OPTIONS and no Origin", func(t *testing.T) {
		// Arrange
		var nextCalls atomic.Int32
		g := newTestGateway(t, Options{
			Next: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				nextCalls.Add(1)
				w.WriteHeader(http.StatusOK)
			}),
		})

		// Act OPTIONS with Origin but no request-method header
		rec := request(t, g, http.MethodOptions, "http://app.example.com/healthz", nil, map[string]string{"Origin": "https://app.example.com"})

		// Assert
		if rec.Code != http.StatusOK || nextCalls.Load() != 1 {
			t.Fatalf("non-preflight OPTIONS status=%d next=%d", rec.Code, nextCalls.Load())
		}
		requireHeader(t, rec.Header(), "Access-Control-Allow-Origin", "*")

		// Act OPTIONS without Origin and request-method header (not CORS)
		rec = request(t, g, http.MethodOptions, "http://app.example.com/healthz", nil, map[string]string{"Access-Control-Request-Method": "POST"})

		// Assert
		if rec.Code != http.StatusOK || nextCalls.Load() != 2 {
			t.Fatalf("non-CORS OPTIONS status=%d next=%d", rec.Code, nextCalls.Load())
		}
		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
			t.Fatalf("Access-Control-Allow-Origin without Origin = %q, want empty", got)
		}
	})
}

func TestRateLimit(t *testing.T) {
	t.Parallel()

	t.Run("burst refill and 429", func(t *testing.T) {
		// Arrange
		clock := newTestClock(time.Unix(1000, 0))
		var nextCalls atomic.Int32
		g := newTestGateway(t, Options{
			Now: clock.Now,
			Next: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				nextCalls.Add(1)
				w.WriteHeader(http.StatusOK)
			}),
		})
		settings := DefaultSecuritySettings()
		settings.RateLimit = configspec.RateLimitConfig{Enabled: true, RequestsPerSecond: 2, Burst: 2}
		updateSecurity(t, g, settings)

		// Act consume burst
		for i := 0; i < 2; i++ {
			rec := request(t, g, http.MethodGet, "http://app.example.com/items", nil, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("request %d status = %d, want 200", i, rec.Code)
			}
		}
		rec := request(t, g, http.MethodGet, "http://app.example.com/items", nil, nil)

		// Assert throttled
		requireJSONError(t, rec, http.StatusTooManyRequests, "too many requests")
		requireHeader(t, rec.Header(), "Retry-After", "1")
		requireHeader(t, rec.Header(), "X-Content-Type-Options", "nosniff")
		if nextCalls.Load() != 2 {
			t.Fatalf("Next calls = %d, want 2", nextCalls.Load())
		}

		// Act refill one token after 500ms at 2 rps
		clock.Advance(500 * time.Millisecond)
		rec = request(t, g, http.MethodGet, "http://app.example.com/items", nil, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("refilled request status = %d, want 200", rec.Code)
		}
		rec = request(t, g, http.MethodGet, "http://app.example.com/items", nil, nil)
		requireJSONError(t, rec, http.StatusTooManyRequests, "too many requests")

		// Act long idle caps at burst
		clock.Advance(10 * time.Second)
		for i := 0; i < 2; i++ {
			rec = request(t, g, http.MethodGet, "http://app.example.com/items", nil, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("post-idle request %d status = %d, want 200", i, rec.Code)
			}
		}
		rec = request(t, g, http.MethodGet, "http://app.example.com/items", nil, nil)
		requireJSONError(t, rec, http.StatusTooManyRequests, "too many requests")
	})

	t.Run("verified principals and ip keys with retry ceiling", func(t *testing.T) {
		// Arrange
		clock := newTestClock(time.Unix(1000, 0))
		auth := authenticatorFunc(func(_ context.Context, r *http.Request) (principal.Principal, error) {
			switch r.Header.Get("Authorization") {
			case "Bearer token-a":
				return principal.Principal{Kind: principal.KindAPIToken, UserID: "u1", TokenID: "tok-a"}, nil
			case "Bearer token-b":
				return principal.Principal{Kind: principal.KindAPIToken, UserID: "u1", TokenID: "tok-b"}, nil
			case "Bearer session-a":
				return principal.Principal{Kind: principal.KindSession, UserID: "u1"}, nil
			case "Bearer perimeter-a":
				return principal.Principal{Kind: principal.KindPerimeter, UserID: "perim-1"}, nil
			default:
				return principal.Anonymous(), nil
			}
		})
		g := newTestGateway(t, Options{
			Now:  clock.Now,
			Auth: auth,
			Next: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			}),
		})
		settings := DefaultSecuritySettings()
		settings.RateLimit = configspec.RateLimitConfig{Enabled: true, RequestsPerSecond: 0.4, Burst: 1}
		updateSecurity(t, g, settings)

		doRequest := func(remoteAddr, authHeader string) *httptest.ResponseRecorder {
			req := httpRequest(http.MethodGet, "http://app.example.com/items", nil)
			req.RemoteAddr = remoteAddr
			if authHeader != "" {
				req.Header.Set("Authorization", authHeader)
			}
			return serveRequest(g, req)
		}

		// Act token A first and second
		rec := doRequest("198.51.100.1:1234", "Bearer token-a")
		if rec.Code != http.StatusOK {
			t.Fatalf("token-a first status = %d, want 200", rec.Code)
		}
		rec = doRequest("198.51.100.1:1234", "Bearer token-a")
		requireJSONError(t, rec, http.StatusTooManyRequests, "too many requests")
		requireHeader(t, rec.Header(), "Retry-After", "3")

		// Act token B has its own bucket despite same user (separate pre-auth IP budget)
		rec = doRequest("198.51.100.2:1234", "Bearer token-b")
		if rec.Code != http.StatusOK {
			t.Fatalf("token-b first status = %d, want 200", rec.Code)
		}
		// Act sessions for the same user share a principal bucket even from another IP
		rec = doRequest("198.51.100.3:1234", "Bearer session-a")
		if rec.Code != http.StatusOK {
			t.Fatalf("session-a first status = %d, want 200", rec.Code)
		}
		rec = doRequest("198.51.100.4:1234", "Bearer session-a")
		requireJSONError(t, rec, http.StatusTooManyRequests, "too many requests")

		// Act perimeter principals share the same user bucket across IPs
		rec = doRequest("198.51.100.6:1234", "Bearer perimeter-a")
		if rec.Code != http.StatusOK {
			t.Fatalf("perimeter first status = %d, want 200", rec.Code)
		}
		rec = doRequest("198.51.100.7:1234", "Bearer perimeter-a")
		requireJSONError(t, rec, http.StatusTooManyRequests, "too many requests")

		// Act anonymous IP bucket is separate; unverified bearer rotations share the IP bucket
		rec = doRequest("198.51.100.5:1234", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("anonymous first status = %d, want 200", rec.Code)
		}
		rec = doRequest("198.51.100.5:1234", "Bearer fake-1")
		requireJSONError(t, rec, http.StatusTooManyRequests, "too many requests")
		rec = doRequest("198.51.100.5:1234", "Bearer fake-2")
		requireJSONError(t, rec, http.StatusTooManyRequests, "too many requests")
		rec = doRequest("198.51.100.5:1234", "Basic dXNlcjpwYXNz")
		requireJSONError(t, rec, http.StatusTooManyRequests, "too many requests")

		// Assert keys from verified principals, never raw bearer values
		req := httpRequest(http.MethodGet, "http://app.example.com/items", nil)
		req.Header.Set("Authorization", "Bearer token-a")
		p, _ := auth.AuthenticateRequest(context.Background(), req)
		key := g.rateLimitKey(req, &p)
		if strings.Contains(key, "token-a") {
			t.Fatalf("rate limit key leaked bearer token: %q", key)
		}
	})

	t.Run("disabled", func(t *testing.T) {
		// Arrange
		g := newTestGateway(t, Options{
			Now: newTestClock(time.Unix(1000, 0)).Now,
			Next: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			}),
		})
		settings := DefaultSecuritySettings()
		settings.RateLimit = configspec.RateLimitConfig{Enabled: false, RequestsPerSecond: 1, Burst: 1}
		updateSecurity(t, g, settings)

		// Act / Assert
		for i := 0; i < 5; i++ {
			rec := request(t, g, http.MethodGet, "http://app.example.com/items", nil, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("disabled request %d status = %d, want 200", i, rec.Code)
			}
		}
	})
}

func TestRateLimiterCleanupAndEviction(t *testing.T) {
	t.Parallel()

	// Arrange
	limiter := newRateLimiter()
	now := time.Unix(2000, 0)

	// Act create stale and fresh buckets
	if ok, _ := limiter.allow("stale", now, 1, 1); !ok {
		t.Fatal("first stale request denied")
	}
	later := now.Add(rateLimiterIdleTTL + time.Minute)
	if ok, _ := limiter.allow("fresh", later, 1, 1); !ok {
		t.Fatal("fresh request denied")
	}

	// Assert stale evicted
	limiter.mu.Lock()
	_, staleExists := limiter.buckets["stale"]
	_, freshExists := limiter.buckets["fresh"]
	limiter.mu.Unlock()
	if staleExists || !freshExists {
		t.Fatalf("staleExists=%v freshExists=%v, want false/true", staleExists, freshExists)
	}

	// Arrange fill limiter to cap at one timestamp
	fillTime := later.Add(time.Minute)
	for i := 0; i < rateLimiterMaxBuckets; i++ {
		limiter.allow(fmt.Sprintf("bucket-%d", i), fillTime, 1, 1)
	}
	limiter.mu.Lock()
	size := len(limiter.buckets)
	limiter.mu.Unlock()
	if size != rateLimiterMaxBuckets {
		t.Fatalf("bucket count = %d, want %d", size, rateLimiterMaxBuckets)
	}

	// Act insert one more unique key
	limiter.allow("overflow-key", fillTime.Add(time.Second), 1, 1)

	// Assert size remains bounded and newest key exists
	limiter.mu.Lock()
	size = len(limiter.buckets)
	_, overflowExists := limiter.buckets["overflow-key"]
	limiter.mu.Unlock()
	if size > rateLimiterMaxBuckets {
		t.Fatalf("bucket count after overflow = %d, want <= %d", size, rateLimiterMaxBuckets)
	}
	if !overflowExists {
		t.Fatal("overflow key missing")
	}
}

func TestLoggerNilAndPanicRecovery(t *testing.T) {
	t.Parallel()

	// Arrange
	var logs strings.Builder
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	g := newTestGateway(t, Options{
		Logger: logger,
		Next: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			panic("boom-secret")
		}),
	})

	// Act
	rec := request(t, g, http.MethodGet, "http://app.example.com/healthz", nil, nil)

	// Assert
	requireJSONError(t, rec, http.StatusInternalServerError, "internal server error")
	if strings.Contains(rec.Body.String(), "boom-secret") {
		t.Fatalf("panic body leaked: %s", rec.Body.String())
	}
	requireHeader(t, rec.Header(), "X-Content-Type-Options", "nosniff")
	if !strings.Contains(logs.String(), "panic") {
		t.Fatalf("panic not logged: %s", logs.String())
	}

	// Arrange nil logger constructed directly (bypasses test helper logger injection)
	gNil, err := New(Options{
		Next: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			panic("nil-logger-secret")
		}),
	})
	if err != nil {
		t.Fatalf("New(nil logger) error = %v", err)
	}

	// Act
	rec = request(t, gNil, http.MethodGet, "http://app.example.com/healthz", nil, nil)

	// Assert
	requireJSONError(t, rec, http.StatusInternalServerError, "internal server error")
	if strings.Contains(rec.Body.String(), "nil-logger-secret") {
		t.Fatalf("nil-logger panic body leaked: %s", rec.Body.String())
	}

	// Arrange write then panic
	g2 := newTestGateway(t, Options{
		Next: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte("partial"))
			panic("after-write")
		}),
	})

	// Act
	rec = request(t, g2, http.MethodGet, "http://app.example.com/healthz", nil, nil)

	// Assert does not rewrite after commit
	if rec.Code != http.StatusAccepted || rec.Body.String() != "partial" {
		t.Fatalf("after-write panic response = %d %q", rec.Code, rec.Body.String())
	}

	t.Run("flush-then-panic", func(t *testing.T) {
		// Arrange
		g := newTestGateway(t, Options{
			Next: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				flusher, ok := w.(http.Flusher)
				if !ok {
					t.Error("writer does not implement http.Flusher")
					return
				}
				flusher.Flush()
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("partial"))
				panic("after-flush")
			}),
		})

		// Act
		rec := request(t, g, http.MethodGet, "http://app.example.com/healthz", nil, nil)

		// Assert
		if rec.Code != http.StatusOK || rec.Body.String() != "partial" {
			t.Fatalf("flush-then-panic response = %d %q, want 200 partial", rec.Code, rec.Body.String())
		}
	})
}
