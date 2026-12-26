package control

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

const (
	adminhostConfiguredAdminHost = "custom-admin.localhost"
	adminhostWorkloadHost        = "app.example.com"
	adminhostDeliveryDomain      = "app.example.com"
)

func adminhostConfig(adminHost string) string {
	return `project:
  name: demo
  env: prod
gateway:
  rate_limit:
    enabled: false
  admin_host: ` + adminHost + `
  tls:
    mode: acme
    email: ops@example.com
    domains:
      - app.example.com
      - api.example.com
workloads:
  worker:
    runtime: go-pod
    artifact: dist/worker.js
    visibility: protected
    triggers:
      - type: http
        route: /worker
        methods: [GET]
`
}

func TestPushConfigAcceptsAdminHostOutsideDeliveryDomains(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.setupAdmin()

	// Act
	resp, err := env.push(env.admin, adminhostConfig(adminhostConfiguredAdminHost), nil, 0, false)

	// Assert
	if err != nil {
		t.Fatalf("PushConfig with gateway.admin_host outside ACME delivery domains rejected: %v", err)
	}
	if !resp.GetChanged() {
		t.Fatalf("PushConfig with gateway.admin_host = %+v, want changed", resp)
	}
}

func TestPushConfigRejectsAdminHostWithinDeliveryDomains(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.setupAdmin()

	// Act
	_, err := env.push(env.admin, adminhostConfig(adminhostDeliveryDomain), nil, 0, false)

	// Assert
	if err == nil {
		t.Fatal("PushConfig accepted gateway.admin_host overlapping an ACME delivery domain")
	}
}

func TestGatewayRoutesManagementAndDataPlanesByAdminHost(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.setupAdmin()

	// Act
	resp, err := env.push(env.admin, adminhostConfig(adminhostConfiguredAdminHost), nil, 0, false)
	if err != nil {
		t.Fatalf("PushConfig with explicit gateway.admin_host rejected: %v", err)
	}
	if !resp.GetChanged() {
		t.Fatalf("PushConfig with explicit gateway.admin_host = %+v, want changed", resp)
	}
	handler := env.srv.Handler()

	serve := func(host, method, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://"+host+path, nil)
		req.Host = host
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	t.Run("management plane on configured admin host", func(t *testing.T) {
		rec := serve(adminhostConfiguredAdminHost, http.MethodGet, "/motherbase.v1.AuthService/GetAuthStatus")
		if rec.Code == http.StatusNotFound {
			t.Fatalf("management API on configured admin host = 404; body = %s", rec.Body.String())
		}
	})

	t.Run("management plane withheld off admin host", func(t *testing.T) {
		for _, host := range []string{adminhostWorkloadHost, adminHostTestHost, "evil.example"} {
			rec := serve(host, http.MethodGet, "/motherbase.v1.AuthService/GetAuthStatus")
			if rec.Code != http.StatusNotFound {
				t.Fatalf("management API on host %q = %d, want 404; body = %s", host, rec.Code, rec.Body.String())
			}
		}
	})

	t.Run("workload routes withheld on admin host", func(t *testing.T) {
		rec := serve(adminhostConfiguredAdminHost, http.MethodGet, "/worker")
		if rec.Code != http.StatusNotFound {
			t.Fatalf("workload route on admin host = %d, want 404; body = %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("workload routes served off admin host", func(t *testing.T) {
		for _, host := range []string{adminhostWorkloadHost, adminHostTestHost} {
			rec := serve(host, http.MethodGet, "/worker")
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("protected workload route on host %q = %d, want 401 (route served); body = %s", host, rec.Code, rec.Body.String())
			}
		}
	})
}
