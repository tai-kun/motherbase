package control

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"connectrpc.com/connect"

	motherbasev1 "github.com/tai-kun/motherbase/gen/go/motherbase/v1"
	"github.com/tai-kun/motherbase/internal/configspec"
	"github.com/tai-kun/motherbase/internal/principal"
	"github.com/tai-kun/motherbase/internal/store"
)

const (
	adminhostConfiguredAdminHost = "custom-admin.localhost"
	adminhostWorkloadHost        = "app.example.com"
	adminhostDeliveryDomain      = "app.example.com"
)

const adminhostACMEYAML = `project:
  name: demo
  env: prod
gateway:
  rate_limit:
    enabled: false
  tls:
    mode: acme
    email: ops@example.com
    domains: [app.example.com, api.example.com]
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

func adminhostConfig(adminHost string) string {
	if adminHost == "" {
		return adminhostACMEYAML
	}
	return strings.Replace(adminhostACMEYAML, "  tls:", "  admin_host: "+adminHost+"\n  tls:", 1)
}

func adminhostSeedEnv(t *testing.T, adminHost string) *testEnv {
	t.Helper()
	dir := t.TempDir()
	parsed, err := configspec.Parse([]byte(adminhostConfig(adminHost)))
	if err != nil {
		t.Fatalf("configspec.Parse(admin_host=%q) error = %v", adminHost, err)
	}
	encoded, err := configspec.EncodeYAML(parsed)
	if err != nil {
		t.Fatalf("configspec.EncodeYAML() error = %v", err)
	}
	st, err := store.Open(filepath.Join(dir, "control.db"))
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	if _, err := st.SaveConfig(context.Background(), string(encoded), "seed", wantETag(string(encoded), 1)); err != nil {
		t.Fatalf("SaveConfig(seed) error = %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close(seed store) error = %v", err)
	}
	return newTestEnv(t, func(o *Options) { o.DataDir = dir })
}

func TestPushConfigAcceptsAdminHostOutsideDeliveryDomains(t *testing.T) {
	env := adminhostSeedEnv(t, "")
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
	env := adminhostSeedEnv(t, "")
	env.setupAdmin()

	// Act
	_, err := env.push(env.admin, adminhostConfig(adminhostDeliveryDomain), nil, 0, false)

	// Assert
	if err == nil {
		t.Fatal("PushConfig accepted gateway.admin_host overlapping an ACME delivery domain")
	}
	if !strings.Contains(err.Error(), "admin_host") {
		t.Fatalf("PushConfig rejection is unrelated to admin_host overlap: %v", err)
	}
}

func TestGatewayRoutesManagementAndDataPlanesByAdminHost(t *testing.T) {
	env := adminhostSeedEnv(t, "")
	env.setupAdmin()

	// Act: explicit gateway.admin_host must be accepted and applied live
	resp, err := env.push(env.admin, adminhostConfig(adminhostConfiguredAdminHost), nil, 0, false)
	if err != nil {
		t.Fatalf("PushConfig with explicit gateway.admin_host rejected: %v", err)
	}
	if !resp.GetChanged() {
		t.Fatalf("PushConfig with explicit gateway.admin_host = %+v, want changed", resp)
	}
	handler := env.srv.Handler()

	serve := func(host, method, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://"+host+path, http.NoBody)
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

func TestOperatorCannotChangeGatewayAdminHost(t *testing.T) {
	// Arrange
	if !sensitiveConfigPath("gateway.admin_host") {
		t.Fatal("sensitiveConfigPath(\"gateway.admin_host\") = false, want true")
	}
	env := adminhostSeedEnv(t, "")
	env.setupAdmin()
	if _, err := env.push(env.admin, adminhostConfig(adminhostConfiguredAdminHost), nil, 0, false); err != nil {
		t.Fatalf("seed PushConfig(admin_host) error = %v", err)
	}
	operatorCtx := principal.WithContext(context.Background(), principal.Principal{
		Kind:     principal.KindAPIToken,
		Username: "ops",
		Role:     principal.RoleOperator,
	})

	// Act
	_, err := env.srv.PushConfig(operatorCtx, connect.NewRequest(&motherbasev1.PushConfigRequest{
		Yaml: adminhostConfig("attacker-admin.localhost"),
	}))

	// Assert
	requireConnectCode(t, err, connect.CodePermissionDenied)
	if got := env.srv.currentState().spec.Gateway.AdminHost; got != adminhostConfiguredAdminHost {
		t.Fatalf("gateway.admin_host changed to %q, want %q", got, adminhostConfiguredAdminHost)
	}
}
