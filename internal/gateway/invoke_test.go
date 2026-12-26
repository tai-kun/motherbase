package gateway

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tai-kun/motherbase/internal/principal"
)

type invokeAuthzCall struct {
	caller string
	target string
	method string
	path   string
	called bool
}

func TestInternalInvokeAllowed(t *testing.T) {
	t.Parallel()

	// Arrange
	fixedNow := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	var upstreamMu sync.Mutex
	var upstream capturedRequest
	upstreamServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		upstreamMu.Lock()
		upstream = capturedRequest{
			method:      r.Method,
			host:        r.Host,
			path:        r.URL.Path,
			escapedPath: r.URL.EscapedPath(),
			rawQuery:    r.URL.RawQuery,
			body:        string(body),
			header:      r.Header.Clone(),
		}
		upstreamMu.Unlock()
		w.Header().Set("X-Upstream", "yes")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(upstreamServer.Close)

	verifier := capabilityVerifierFunc(func(token string, _ time.Time) (principal.Principal, error) {
		if token != "valid-token" {
			return principal.Principal{}, errors.New("bad token")
		}
		return principal.Principal{
			Kind:      principal.KindCapability,
			Workload:  "api",
			ExpiresAt: fixedNow.Add(time.Hour),
		}, nil
	})

	var lastAuthzPath string
	authz := &testAuthorizer{canInvoke: func(_, _, _, path string) bool {
		lastAuthzPath = path
		return true
	}}
	provider := &routeProvider{resolve: func(workload string) (Route, bool) {
		if workload != "worker" {
			return Route{}, false
		}
		return Route{
			Workload:   "worker",
			Visibility: "internal",
			TargetURL:  upstreamServer.URL + "/base",
			TargetHeaders: map[string]string{
				"X-Target":            "target",
				"X-MotherBase-Caller": "spoof",
				"X-MotherBase-Extra":  "extra",
			},
			Timeout: 2 * time.Second,
		}, true
	}}
	var nextCalls atomic.Int32
	g := newTestGateway(t, Options{
		Routes:       provider,
		Authz:        authz,
		Capabilities: verifier,
		Now:          func() time.Time { return fixedNow },
		Next: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			nextCalls.Add(1)
			w.WriteHeader(http.StatusOK)
		}),
	})

	// Act
	req := httpRequest(http.MethodPost, "http://gateway.internal/internal/invoke/worker/encode/%61?q=1&x=%2F", strings.NewReader("data"))
	req.Header.Set("Authorization", "Bearer valid-token")
	req.Header.Set("Cookie", "session=secret")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Custom", "kept")
	req.Header.Set("X-MotherBase-Workload", "spoof")
	req.Header.Set("X-MotherBase-Evil", "spoof")
	req.Header.Set("Connection", "X-Hop")
	req.Header.Set("X-Hop", "drop")
	rec := serveRequest(g, req)

	// Assert response
	if rec.Code != http.StatusOK || rec.Body.String() != "ok" {
		t.Fatalf("invoke response = %d %q", rec.Code, rec.Body.String())
	}
	requireHeader(t, rec.Header(), "X-Upstream", "yes")
	if nextCalls.Load() != 0 {
		t.Fatalf("Next calls = %d, want 0", nextCalls.Load())
	}
	if lastAuthzPath != "/encode/a" {
		t.Fatalf("CanInvoke ACL path = %q, want /encode/a", lastAuthzPath)
	}

	// Assert upstream request
	upstreamMu.Lock()
	gotUpstream := upstream
	upstreamMu.Unlock()
	if gotUpstream.method != http.MethodPost || gotUpstream.path != "/base/encode/a" || gotUpstream.escapedPath != "/base/encode/a" {
		t.Fatalf("upstream request line = %s %s %s", gotUpstream.method, gotUpstream.path, gotUpstream.escapedPath)
	}
	if gotUpstream.rawQuery != "q=1&x=%2F" || gotUpstream.body != "data" {
		t.Fatalf("upstream query=%q body=%q", gotUpstream.rawQuery, gotUpstream.body)
	}
	if value := gotUpstream.header.Get("Authorization"); value != "" {
		t.Fatalf("upstream Authorization = %q, want stripped", value)
	}
	if value := gotUpstream.header.Get("Cookie"); value != "" {
		t.Fatalf("upstream Cookie = %q, want stripped", value)
	}
	if value := gotUpstream.header.Get("X-MotherBase-Caller"); value != "api" {
		t.Fatalf("upstream X-MotherBase-Caller = %q, want api", value)
	}
	if value := gotUpstream.header.Get("X-MotherBase-Workload"); value != "" {
		t.Fatalf("upstream X-MotherBase-Workload = %q, want stripped", value)
	}
	if value := gotUpstream.header.Get("X-MotherBase-Evil"); value != "" {
		t.Fatalf("upstream X-MotherBase-Evil = %q, want stripped", value)
	}
	if value := gotUpstream.header.Get("X-Target"); value != "target" {
		t.Fatalf("upstream X-Target = %q, want target", value)
	}
	if value := gotUpstream.header.Get("X-MotherBase-Extra"); value != "extra" {
		t.Fatalf("upstream X-MotherBase-Extra = %q, want extra from target headers", value)
	}
	if value := gotUpstream.header.Get("X-Custom"); value != "kept" {
		t.Fatalf("upstream X-Custom = %q, want kept", value)
	}
	if value := gotUpstream.header.Get("X-Hop"); value != "" {
		t.Fatalf("upstream X-Hop = %q, want stripped", value)
	}

	// Act default root path without trailing slash
	rec = request(t, g, http.MethodGet, "http://gateway.internal/internal/invoke/worker", nil, map[string]string{"Authorization": "Bearer valid-token"})

	// Assert
	if rec.Code != http.StatusOK {
		t.Fatalf("root invoke status = %d, want 200", rec.Code)
	}
	upstreamMu.Lock()
	rootPath := upstream.path
	upstreamMu.Unlock()
	if rootPath != "/base/" {
		t.Fatalf("root invoke upstream path = %q, want /base/", rootPath)
	}
	if lastAuthzPath != "/" {
		t.Fatalf("root invoke ACL path = %q, want /", lastAuthzPath)
	}

	// Act trailing slash
	rec = request(t, g, http.MethodGet, "http://gateway.internal/internal/invoke/worker/", nil, map[string]string{"Authorization": "Bearer valid-token"})

	// Assert
	upstreamMu.Lock()
	trailingPath := upstream.path
	upstreamMu.Unlock()
	if rec.Code != http.StatusOK || trailingPath != "/base/" || lastAuthzPath != "/" {
		t.Fatalf("trailing slash invoke status=%d path=%q acl=%q", rec.Code, trailingPath, lastAuthzPath)
	}
}

func TestInternalInvokeErrors(t *testing.T) {
	t.Parallel()

	fixedNow := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	newGateway := func(t *testing.T, authz principal.Authorizer, verifier CapabilityVerifier, resolve func(string) (Route, bool)) (*Gateway, *atomic.Int32) {
		t.Helper()
		var nextCalls atomic.Int32
		provider := &routeProvider{resolve: resolve}
		g := newTestGateway(t, Options{
			Routes:       provider,
			Authz:        authz,
			Capabilities: verifier,
			Now:          func() time.Time { return fixedNow },
			Next: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				nextCalls.Add(1)
				w.WriteHeader(http.StatusOK)
			}),
		})
		return g, &nextCalls
	}

	defaultVerifier := capabilityVerifierFunc(func(token string, _ time.Time) (principal.Principal, error) {
		switch token {
		case "valid-token":
			return principal.Principal{Kind: principal.KindCapability, Workload: "api", ExpiresAt: fixedNow.Add(time.Hour)}, nil
		case "expired-token":
			return principal.Principal{}, errors.New("expired")
		case "session-kind":
			return principal.Principal{Kind: principal.KindSession, UserID: "u1"}, nil
		case "empty-workload":
			return principal.Principal{Kind: principal.KindCapability}, nil
		case "expired-principal":
			return principal.Principal{Kind: principal.KindCapability, Workload: "api", ExpiresAt: fixedNow}, nil
		default:
			return principal.Principal{}, errors.New("tampered")
		}
	})
	defaultResolve := func(workload string) (Route, bool) {
		if workload == "worker" {
			return Route{Workload: "worker", TargetURL: "http://127.0.0.1:1", Visibility: "internal"}, true
		}
		return Route{}, false
	}

	t.Run("authorization failures", func(t *testing.T) {
		// Arrange
		var verifierCalls atomic.Int32
		verifier := capabilityVerifierFunc(func(token string, now time.Time) (principal.Principal, error) {
			verifierCalls.Add(1)
			return defaultVerifier.VerifyCapability(token, now)
		})
		var authzCall invokeAuthzCall
		authz := &testAuthorizer{canInvoke: func(caller, target, method, path string) bool {
			authzCall = invokeAuthzCall{caller: caller, target: target, method: method, path: path, called: true}
			return false
		}}
		g, nextCalls := newGateway(t, authz, verifier, defaultResolve)

		tests := []struct {
			name            string
			method          string
			target          string
			authorization   string
			wantStatus      int
			wantMessage     string
			wantVerifier    bool
			wantAuthzCalled bool
			wantACLPath     string
			wantACLMethod   string
		}{
			{name: "missing token", method: http.MethodPost, target: "/internal/invoke/worker/x", wantStatus: http.StatusUnauthorized, wantMessage: "capability token required"},
			{name: "basic auth", method: http.MethodPost, target: "/internal/invoke/worker/x", authorization: "Basic abc", wantStatus: http.StatusUnauthorized, wantMessage: "capability token required"},
			{name: "tampered token", method: http.MethodPost, target: "/internal/invoke/worker/x", authorization: "Bearer tampered", wantStatus: http.StatusUnauthorized, wantMessage: "invalid capability token", wantVerifier: true},
			{name: "expired token", method: http.MethodPost, target: "/internal/invoke/worker/x", authorization: "Bearer expired-token", wantStatus: http.StatusUnauthorized, wantMessage: "invalid capability token", wantVerifier: true},
			{name: "session principal", method: http.MethodPost, target: "/internal/invoke/worker/x", authorization: "Bearer session-kind", wantStatus: http.StatusUnauthorized, wantMessage: "invalid capability token", wantVerifier: true},
			{name: "empty workload", method: http.MethodPost, target: "/internal/invoke/worker/x", authorization: "Bearer empty-workload", wantStatus: http.StatusUnauthorized, wantMessage: "invalid capability token", wantVerifier: true},
			{name: "expired principal", method: http.MethodPost, target: "/internal/invoke/worker/x", authorization: "Bearer expired-principal", wantStatus: http.StatusUnauthorized, wantMessage: "invalid capability token", wantVerifier: true},
			{name: "acl denies method", method: http.MethodPost, target: "/internal/invoke/worker/write", authorization: "Bearer valid-token", wantStatus: http.StatusForbidden, wantMessage: "forbidden", wantVerifier: true, wantAuthzCalled: true, wantACLPath: "/write", wantACLMethod: http.MethodPost},
			{name: "acl denies path", method: http.MethodGet, target: "/internal/invoke/worker/admin", authorization: "Bearer valid-token", wantStatus: http.StatusForbidden, wantMessage: "forbidden", wantVerifier: true, wantAuthzCalled: true, wantACLPath: "/admin", wantACLMethod: http.MethodGet},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				// Arrange reset capture
				authzCall = invokeAuthzCall{}
				verifierBefore := verifierCalls.Load()
				nextBefore := nextCalls.Load()
				headers := map[string]string{}
				if tt.authorization != "" {
					headers["Authorization"] = tt.authorization
				}

				// Act
				rec := request(t, g, tt.method, "http://gateway.internal"+tt.target, nil, headers)

				// Assert
				requireJSONError(t, rec, tt.wantStatus, tt.wantMessage)
				if tt.wantStatus == http.StatusUnauthorized {
					requireHeader(t, rec.Header(), "WWW-Authenticate", "Bearer")
				}
				requireHeader(t, rec.Header(), "X-Content-Type-Options", "nosniff")
				if verifierCalls.Load()-verifierBefore != 0 && !tt.wantVerifier {
					t.Fatalf("VerifyCapability called unexpectedly")
				}
				if tt.wantVerifier && verifierCalls.Load()-verifierBefore != 1 {
					t.Fatalf("VerifyCapability calls = %d, want 1", verifierCalls.Load()-verifierBefore)
				}
				if authzCall.called != tt.wantAuthzCalled {
					t.Fatalf("CanInvoke called = %v, want %v", authzCall.called, tt.wantAuthzCalled)
				}
				if tt.wantAuthzCalled && (authzCall.caller != "api" || authzCall.target != "worker" || authzCall.path != tt.wantACLPath || authzCall.method != tt.wantACLMethod) {
					t.Fatalf("CanInvoke args = %+v", authzCall)
				}
				if nextCalls.Load() != nextBefore {
					t.Fatal("Next called for internal invoke error")
				}
			})
		}
	})

	t.Run("missing authz and capabilities", func(t *testing.T) {
		// Arrange
		g, _ := newGateway(t, nil, defaultVerifier, defaultResolve)

		// Act denied by nil authz
		rec := request(t, g, http.MethodPost, "http://gateway.internal/internal/invoke/worker/x", nil, map[string]string{"Authorization": "Bearer valid-token"})

		// Assert
		requireJSONError(t, rec, http.StatusForbidden, "forbidden")

		// Arrange nil verifier
		g2, _ := newGateway(t, &testAuthorizer{canInvoke: func(_, _, _, _ string) bool { return true }}, nil, defaultResolve)

		// Act
		rec = request(t, g2, http.MethodPost, "http://gateway.internal/internal/invoke/worker/x", nil, map[string]string{"Authorization": "Bearer valid-token"})

		// Assert
		requireJSONError(t, rec, http.StatusUnauthorized, "invalid capability token")
	})

	t.Run("not found and malformed", func(t *testing.T) {
		// Arrange
		var verifyCalls atomic.Int32
		var resolveCalls atomic.Int32
		verifier := capabilityVerifierFunc(func(token string, now time.Time) (principal.Principal, error) {
			verifyCalls.Add(1)
			return defaultVerifier.VerifyCapability(token, now)
		})
		resolve := func(workload string) (Route, bool) {
			resolveCalls.Add(1)
			return defaultResolve(workload)
		}
		g, nextCalls := newGateway(t, &testAuthorizer{canInvoke: func(_, _, _, _ string) bool { return true }}, verifier, resolve)

		// Act unknown workload
		rec := request(t, g, http.MethodPost, "http://gateway.internal/internal/invoke/missing/x", nil, map[string]string{"Authorization": "Bearer valid-token"})

		// Assert
		requireJSONError(t, rec, http.StatusNotFound, "not found")
		if resolveCalls.Load() != 1 || verifyCalls.Load() != 1 {
			t.Fatalf("unknown workload resolve=%d verify=%d, want 1/1", resolveCalls.Load(), verifyCalls.Load())
		}

		// Act malformed paths
		for _, target := range []string{
			"/internal/invoke/",
			"/internal/invoke/a%2Fb/x",
			"/internal/invoke/worker/%2e%2e%2fadmin",
			"/internal/invoke/worker/%2f",
			"/internal/invoke/worker//x",
			"/internal/invoke/worker/a%5Cb",
			"/internal/invoke/worker/a%00b",
			"/internal/invoke/worker/..",
			"/internal/invoke/work%2Fer/x",
			"/internal/invoke/work%5Cer/x",
			"/internal/invoke/work%00er/x",
		} {
			wantStatus := http.StatusBadRequest
			wantMessage := "bad request"
			if target == "/internal/invoke/" {
				wantStatus = http.StatusNotFound
				wantMessage = "not found"
			}
			rec = request(t, g, http.MethodPost, "http://gateway.internal"+target, nil, map[string]string{"Authorization": "Bearer valid-token"})
			requireJSONError(t, rec, wantStatus, wantMessage)
		}

		// Assert malformed paths never reach verifier or ACL
		if verifyCalls.Load() != 1 {
			t.Fatalf("verify calls after malformed paths = %d, want 1", verifyCalls.Load())
		}
		if nextCalls.Load() != 0 {
			t.Fatalf("Next calls = %d, want 0", nextCalls.Load())
		}
	})

	t.Run("invalid route target", func(t *testing.T) {
		// Arrange
		resolve := func(string) (Route, bool) {
			return Route{Workload: "worker", Visibility: "internal", TargetURL: "ftp://bad"}, true
		}
		g, _ := newGateway(t, &testAuthorizer{canInvoke: func(_, _, _, _ string) bool { return true }}, defaultVerifier, resolve)

		// Act
		rec := request(t, g, http.MethodPost, "http://gateway.internal/internal/invoke/worker/x", nil, map[string]string{"Authorization": "Bearer valid-token"})

		// Assert
		requireJSONError(t, rec, http.StatusBadGateway, "bad gateway")
	})
}
