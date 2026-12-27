package gateway

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

const (
	adminIsoAdminHost    = "localhost"
	adminIsoWorkloadHost = "app.example.com"
	adminIsoForeignHost  = "evil.example"
)

var adminIsoManagementPaths = []string{
	"/",
	"/index.html",
	"/favicon.ico",
	"/assets/app.js",
	"/auth/logout",
	"/motherbase.v1.AuthService/PasswordLogin",
	"/motherbase.v1.AuthService/CreateAPIToken",
	"/motherbase.v1.ConfigService/PushConfig",
}

type adminIsoPlane struct {
	mu   sync.Mutex
	hits int
}

func (p *adminIsoPlane) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	p.mu.Lock()
	p.hits++
	p.mu.Unlock()
	w.Header().Set("X-Admin-Plane", "served")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("admin-plane"))
}

func (p *adminIsoPlane) hitCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.hits
}

type adminIsoUpstream struct {
	mu   sync.Mutex
	hits int
}

func (u *adminIsoUpstream) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	u.mu.Lock()
	u.hits++
	u.mu.Unlock()
	w.WriteHeader(http.StatusCreated)
	_, _ = w.Write([]byte("workload"))
}

func (u *adminIsoUpstream) hitCount() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.hits
}

type adminIsoRouteProvider struct {
	upstreamURL string
}

func (p *adminIsoRouteProvider) MatchRoute(_, method, path string) (Route, bool) {
	if method == http.MethodGet && path == "/api/items" {
		return Route{Workload: "api", Visibility: "public", TargetURL: p.upstreamURL}, true
	}
	return Route{}, false
}

func (p *adminIsoRouteProvider) ResolveWorkload(string) (Route, bool) {
	return Route{}, false
}

func adminIsoNewGateway(t *testing.T, plane http.Handler, provider *adminIsoRouteProvider) *Gateway {
	t.Helper()
	g, err := New(Options{Next: plane, Routes: provider})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	settings := DefaultSecuritySettings()
	settings.RateLimit.Enabled = false
	if err := g.UpdateSecurity(settings); err != nil {
		t.Fatalf("UpdateSecurity() error = %v", err)
	}
	return g
}

func adminIsoServe(t *testing.T, g *Gateway, host, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, "http://"+host+path, http.NoBody)
	req.Host = host
	rec := httptest.NewRecorder()
	g.ServeHTTP(rec, req)
	return rec
}

func adminIsoRequireNotFound(t *testing.T, rec *httptest.ResponseRecorder, context string) {
	t.Helper()
	if rec.Code != http.StatusNotFound {
		t.Fatalf("%s: status = %d, want 404; body = %s", context, rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("%s: Content-Type = %q, want application/json", context, ct)
	}
	if decoded := strings.TrimSpace(rec.Body.String()); !strings.HasPrefix(decoded, "{") || !strings.Contains(decoded, "error") {
		t.Fatalf("%s: body = %q, want JSON error", context, rec.Body.String())
	}
}

func adminIsoIsolationFixture(t *testing.T) (*adminIsoPlane, *adminIsoUpstream, *Gateway) {
	t.Helper()
	plane := &adminIsoPlane{}
	upstream := &adminIsoUpstream{}
	upstreamServer := httptest.NewServer(upstream)
	t.Cleanup(upstreamServer.Close)
	g := adminIsoNewGateway(t, plane, &adminIsoRouteProvider{upstreamURL: upstreamServer.URL})
	return plane, upstream, g
}

func TestGatewayServesManagementPlaneOnlyOnAdminHost(t *testing.T) {
	t.Parallel()
	plane, _, g := adminIsoIsolationFixture(t)

	t.Run("admin host serves management plane", func(t *testing.T) {
		for _, path := range adminIsoManagementPaths {
			before := plane.hitCount()
			rec := adminIsoServe(t, g, adminIsoAdminHost, http.MethodGet, path)
			if rec.Code != http.StatusOK || rec.Header().Get("X-Admin-Plane") != "served" {
				t.Fatalf("management path %s on admin host = %d, want 200 from admin plane; body = %s", path, rec.Code, rec.Body.String())
			}
			if plane.hitCount() != before+1 {
				t.Fatalf("management path %s on admin host did not reach the admin plane", path)
			}
		}
	})

	t.Run("workload host never serves management plane", func(t *testing.T) {
		for _, path := range adminIsoManagementPaths {
			before := plane.hitCount()
			rec := adminIsoServe(t, g, adminIsoWorkloadHost, http.MethodGet, path)
			adminIsoRequireNotFound(t, rec, "management path "+path+" on workload host")
			if plane.hitCount() != before {
				t.Fatalf("management path %s on workload host reached the admin plane", path)
			}
		}
	})

	t.Run("foreign host never serves management plane", func(t *testing.T) {
		for _, path := range adminIsoManagementPaths {
			before := plane.hitCount()
			rec := adminIsoServe(t, g, adminIsoForeignHost, http.MethodGet, path)
			adminIsoRequireNotFound(t, rec, "management path "+path+" on foreign host")
			if plane.hitCount() != before {
				t.Fatalf("management path %s on foreign host reached the admin plane", path)
			}
		}
	})
}

func TestGatewayServesDataPlaneOnlyOffAdminHost(t *testing.T) {
	t.Parallel()
	plane, _, g := adminIsoIsolationFixture(t)

	t.Run("workload host serves workload routes", func(t *testing.T) {
		rec := adminIsoServe(t, g, adminIsoWorkloadHost, http.MethodGet, "/api/items")
		if rec.Code != http.StatusCreated || rec.Body.String() != "workload" {
			t.Fatalf("workload route on workload host = %d %q, want 201 %q", rec.Code, rec.Body.String(), "workload")
		}
	})

	t.Run("workload host serves s3 routes", func(t *testing.T) {
		before := plane.hitCount()
		rec := adminIsoServe(t, g, adminIsoWorkloadHost, http.MethodGet, "/s3/bucket/key")
		if rec.Code == http.StatusNotFound {
			t.Fatalf("s3 route on workload host = 404, want served via admin plane delegate; body = %s", rec.Body.String())
		}
		if plane.hitCount() != before+1 {
			t.Fatalf("s3 route on workload host did not reach the admin plane delegate")
		}
	})

	t.Run("workload host serves invoke routes", func(t *testing.T) {
		rec := adminIsoServe(t, g, adminIsoWorkloadHost, http.MethodPost, "/internal/invoke/api/x")
		if rec.Code == http.StatusNotFound {
			t.Fatalf("invoke route on workload host = 404, want served; body = %s", rec.Body.String())
		}
	})

	t.Run("admin host serves neither s3 nor invoke routes", func(t *testing.T) {
		beforePlane := plane.hitCount()
		rec := adminIsoServe(t, g, adminIsoAdminHost, http.MethodGet, "/s3/bucket/key")
		adminIsoRequireNotFound(t, rec, "s3 route on admin host")
		rec = adminIsoServe(t, g, adminIsoAdminHost, http.MethodPost, "/internal/invoke/api/x")
		adminIsoRequireNotFound(t, rec, "invoke route on admin host")
		if plane.hitCount() != beforePlane {
			t.Fatal("s3 or invoke route on admin host reached the admin plane")
		}
	})
}

func TestGatewayNeverServesWorkloadRoutesOnAdminHost(t *testing.T) {
	t.Parallel()
	plane, upstream, g := adminIsoIsolationFixture(t)

	beforeUpstream := upstream.hitCount()
	rec := adminIsoServe(t, g, adminIsoAdminHost, http.MethodGet, "/api/items")
	adminIsoRequireNotFound(t, rec, "workload route on admin host")
	if upstream.hitCount() != beforeUpstream {
		t.Fatal("workload route on admin host reached the workload upstream")
	}
	if plane.hitCount() != 0 {
		t.Fatal("workload route on admin host reached the admin plane")
	}
}

func TestGatewayAdminHostBoundaryVariations(t *testing.T) {
	t.Parallel()
	_, _, g := adminIsoIsolationFixture(t)

	t.Run("uppercase host is admin host", func(t *testing.T) {
		rec := adminIsoServe(t, g, "LOCALHOST", http.MethodGet, "/api/items")
		adminIsoRequireNotFound(t, rec, "workload route on LOCALHOST")
		rec = adminIsoServe(t, g, "LOCALHOST", http.MethodGet, "/")
		if rec.Code != http.StatusOK || rec.Header().Get("X-Admin-Plane") != "served" {
			t.Fatalf("management plane on LOCALHOST = %d, want 200; body = %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("port-bearing host is admin host", func(t *testing.T) {
		rec := adminIsoServe(t, g, "localhost:8080", http.MethodGet, "/api/items")
		adminIsoRequireNotFound(t, rec, "workload route on localhost:8080")
		rec = adminIsoServe(t, g, "localhost:8080", http.MethodGet, "/")
		if rec.Code != http.StatusOK || rec.Header().Get("X-Admin-Plane") != "served" {
			t.Fatalf("management plane on localhost:8080 = %d, want 200; body = %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("trailing dot host fails closed to 404 for the management plane", func(t *testing.T) {
		rec := adminIsoServe(t, g, "localhost.", http.MethodGet, "/")
		adminIsoRequireNotFound(t, rec, "management plane on localhost.")
	})
}
