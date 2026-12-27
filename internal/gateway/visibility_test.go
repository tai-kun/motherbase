package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/tai-kun/motherbase/internal/principal"
)

func TestVisibilityAndExternalRouting(t *testing.T) {
	t.Parallel()

	// Arrange
	var upstreamCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		w.Header().Set("X-Upstream-Path", r.URL.Path)
		_, _ = w.Write([]byte("upstream"))
	}))
	t.Cleanup(upstream.Close)

	var lastHost, lastMethod, lastPath string
	provider := &routeProvider{match: func(host, method, path string) (Route, bool) {
		lastHost, lastMethod, lastPath = host, method, path
		if host != "app.example.com" {
			return Route{}, false
		}
		switch path {
		case "/public":
			return Route{Workload: "api", Visibility: "public", TargetURL: upstream.URL}, true
		case "/protected":
			return Route{Workload: "api", Visibility: "protected", TargetURL: upstream.URL}, true
		case "/internal":
			return Route{Workload: "api", Visibility: "internal", TargetURL: upstream.URL}, true
		case "/unknown":
			return Route{Workload: "api", Visibility: "weird", TargetURL: upstream.URL}, true
		default:
			return Route{}, false
		}
	}}
	auth := authenticatorFunc(func(_ context.Context, r *http.Request) (principal.Principal, error) {
		switch r.Header.Get("X-Test-User") {
		case "human":
			return principal.Principal{Kind: principal.KindSession, UserID: "u1", Username: "alice", Role: principal.RoleAdmin}, nil
		case "cap":
			return principal.Principal{Kind: principal.KindCapability, Workload: "api"}, nil
		case "error":
			return principal.Principal{}, errAuthFailed
		default:
			return principal.Principal{}, nil
		}
	})
	var nextCalls atomic.Int32
	g := newTestGateway(t, Options{
		Routes: provider,
		Auth:   auth,
		Next: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			nextCalls.Add(1)
			w.WriteHeader(http.StatusOK)
		}),
	})

	// Act public without auth
	rec := request(t, g, http.MethodGet, "http://app.example.com/public", nil, nil)

	// Assert public allowed
	if rec.Code != http.StatusOK || rec.Body.String() != "upstream" {
		t.Fatalf("public response = %d %q", rec.Code, rec.Body.String())
	}
	if upstreamCalls.Load() != 1 {
		t.Fatalf("upstream calls = %d, want 1", upstreamCalls.Load())
	}
	if lastHost != "app.example.com" || lastMethod != http.MethodGet || lastPath != "/public" {
		t.Fatalf("MatchRoute args = %q %q %q", lastHost, lastMethod, lastPath)
	}

	// Act protected without auth / with auth errors / capability / human
	for _, tc := range []struct {
		name   string
		header string
	}{
		{name: "anonymous"},
		{name: "auth error", header: "error"},
		{name: "capability", header: "cap"},
	} {
		if tc.header == "" {
			rec = request(t, g, http.MethodGet, "http://app.example.com/protected", nil, nil)
		} else {
			rec = request(t, g, http.MethodGet, "http://app.example.com/protected", nil, map[string]string{"X-Test-User": tc.header})
		}
		requireJSONError(t, rec, http.StatusUnauthorized, "authentication required")
		requireHeader(t, rec.Header(), "WWW-Authenticate", "Bearer")
		if upstreamCalls.Load() != 1 {
			t.Fatalf("%s: upstream calls = %d, want 1", tc.name, upstreamCalls.Load())
		}
	}
	rec = request(t, g, http.MethodGet, "http://app.example.com/protected", nil, map[string]string{"X-Test-User": "human"})
	if rec.Code != http.StatusOK || rec.Body.String() != "upstream" {
		t.Fatalf("protected human response = %d %q", rec.Code, rec.Body.String())
	}

	// Act internal route externally with human and capability principals
	for _, header := range []string{"human", "cap"} {
		rec = request(t, g, http.MethodGet, "http://app.example.com/internal", nil, map[string]string{"X-Test-User": header})
		requireJSONError(t, rec, http.StatusNotFound, "not found")
	}

	// Act unknown visibility
	rec = request(t, g, http.MethodGet, "http://app.example.com/unknown", nil, nil)
	requireJSONError(t, rec, http.StatusNotFound, "not found")

	// Act host mismatch delegates to Next
	beforeNext := nextCalls.Load()
	rec = request(t, g, http.MethodGet, "http://other.example.com/public", nil, nil)
	if rec.Code != http.StatusOK || rec.Body.String() != "" || nextCalls.Load() != beforeNext+1 {
		t.Fatalf("host mismatch response=%d body=%q next=%d", rec.Code, rec.Body.String(), nextCalls.Load())
	}

	// Act method/path passed to MatchRoute
	rec = request(t, g, http.MethodPatch, "http://app.example.com/not-found", nil, map[string]string{"X-Test-User": "human"})
	if rec.Code != http.StatusOK {
		t.Fatalf("unmatched route status = %d, want 200 from Next", rec.Code)
	}
	if lastHost != "app.example.com" || lastMethod != http.MethodPatch || lastPath != "/not-found" {
		t.Fatalf("MatchRoute args = %q %q %q", lastHost, lastMethod, lastPath)
	}
}

func TestPrincipalContextAttachment(t *testing.T) {
	t.Parallel()

	// Arrange
	auth := authenticatorFunc(func(_ context.Context, r *http.Request) (principal.Principal, error) {
		switch r.Header.Get("X-Test-User") {
		case "human":
			return principal.Principal{Kind: principal.KindSession, UserID: "u1", Username: "alice"}, nil
		case "error":
			return principal.Principal{Kind: principal.KindSession, UserID: "leak"}, errAuthFailed
		default:
			return principal.Principal{}, nil
		}
	})
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := principal.FromContext(r.Context())
		payload := map[string]any{"present": ok, "kind": string(p.Kind), "user": p.UserID, "auth": p.IsAuthenticated()}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(payload)
	})
	g := newTestGateway(t, Options{Auth: auth, Next: next})

	tests := []struct {
		name        string
		header      string
		wantPresent bool
		wantKind    string
		wantUser    string
		wantAuth    bool
	}{
		{name: "human", header: "human", wantPresent: true, wantKind: string(principal.KindSession), wantUser: "u1", wantAuth: true},
		{name: "auth error becomes anonymous", header: "error", wantPresent: true, wantKind: string(principal.KindAnonymous), wantAuth: false},
		{name: "missing principal becomes anonymous", wantPresent: true, wantKind: string(principal.KindAnonymous), wantAuth: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			headers := map[string]string{}
			if tt.header != "" {
				headers["X-Test-User"] = tt.header
			}

			// Act
			rec := request(t, g, http.MethodGet, "http://app.example.com/items", nil, headers)

			// Assert
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rec.Code)
			}
			var decoded struct {
				Present bool   `json:"present"`
				Kind    string `json:"kind"`
				User    string `json:"user"`
				Auth    bool   `json:"auth"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &decoded); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if decoded.Present != tt.wantPresent || decoded.Kind != tt.wantKind || decoded.User != tt.wantUser || decoded.Auth != tt.wantAuth {
				t.Fatalf("principal payload = %+v", decoded)
			}
		})
	}
}

func TestReservedPathDelegation(t *testing.T) {
	t.Parallel()

	// Arrange
	var matchCalls atomic.Int32
	provider := &routeProvider{match: func(_, _, _ string) (Route, bool) {
		matchCalls.Add(1)
		return Route{}, false
	}}
	var nextCalls atomic.Int32
	var nextPath atomic.Value
	g := newTestGateway(t, Options{
		Routes: provider,
		Next: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			nextCalls.Add(1)
			nextPath.Store(r.URL.Path)
			w.WriteHeader(http.StatusOK)
		}),
	})

	managementReserved := []string{
		"/",
		"/index.html",
		"/favicon.ico",
		"/assets/app.js",
		"/motherbase.v1.SQLiteService/Query",
		"/auth/login",
		"/auth/",
	}
	dataReserved := []string{
		"/healthz",
		"/readyz",
		"/healthz/deep",
		"/readyz/deep",
		"/s3/bucket/key",
		"/internal/runtime/logs",
	}
	for _, path := range managementReserved {
		// Act: management plane delegated on the admin host
		rec := request(t, g, http.MethodGet, "http://"+adminIsoAdminHost+path, nil, nil)

		// Assert
		if rec.Code != http.StatusOK {
			t.Fatalf("reserved path %q status = %d, want 200", path, rec.Code)
		}
		if got, _ := nextPath.Load().(string); got != path {
			t.Fatalf("Next path = %q, want %q", got, path)
		}
	}
	for _, path := range dataReserved {
		// Act: data plane delegated on a workload host
		rec := request(t, g, http.MethodGet, "http://"+adminIsoWorkloadHost+path, nil, nil)

		// Assert
		if rec.Code != http.StatusOK {
			t.Fatalf("reserved path %q status = %d, want 200", path, rec.Code)
		}
		if got, _ := nextPath.Load().(string); got != path {
			t.Fatalf("Next path = %q, want %q", got, path)
		}
	}
	if nextCalls.Load() != int32(len(managementReserved)+len(dataReserved)) {
		t.Fatalf("Next calls = %d, want %d", nextCalls.Load(), len(managementReserved)+len(dataReserved))
	}
	if matchCalls.Load() != 0 {
		t.Fatalf("MatchRoute calls for reserved paths = %d, want 0", matchCalls.Load())
	}

	// Assert management reserved paths are withheld on a workload host (contract 2)
	for _, path := range managementReserved {
		before := nextCalls.Load()
		rec := request(t, g, http.MethodGet, "http://"+adminIsoWorkloadHost+path, nil, nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("management path %q on workload host status = %d, want 404", path, rec.Code)
		}
		if nextCalls.Load() != before {
			t.Fatalf("management path %q on workload host reached Next", path)
		}
	}
	if matchCalls.Load() != 0 {
		t.Fatalf("MatchRoute calls for withheld management paths = %d, want 0", matchCalls.Load())
	}

	// Act non-reserved paths
	rec := request(t, g, http.MethodGet, "http://"+adminIsoWorkloadHost+"/healthzz", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("/healthzz status = %d, want 200 from Next fallback", rec.Code)
	}
	if matchCalls.Load() != 1 {
		t.Fatalf("MatchRoute calls after /healthzz = %d, want 1", matchCalls.Load())
	}

	// Arrange no Next
	gNoNext := newTestGateway(t, Options{})

	// Act / Assert reserved and unmatched with nil Next
	for _, path := range []string{"/healthz", "/unmatched"} {
		rec = request(t, gNoNext, http.MethodGet, "http://app.example.com"+path, nil, nil)
		requireJSONError(t, rec, http.StatusNotFound, "not found")
	}
}
