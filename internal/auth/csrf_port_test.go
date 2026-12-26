package auth_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tai-kun/motherbase/internal/auth"
	"github.com/tai-kun/motherbase/internal/principal"
)

// TestCSRFCookieOriginPortStrictness pins the CSRF contract that cookie
// authentication compares the Origin header against the admin host including
// its port: a cross-port origin must not authenticate session cookies.
func TestCSRFCookieOriginPortStrictness(t *testing.T) {
	t.Parallel()
	env := newScopeEnv(t)
	env.setupAdminCookie()
	session := env.loginSessionCookie()
	pair := auth.CookieName + "=" + session.Value

	authenticate := func(host, origin string) principal.Principal {
		req := httptest.NewRequest(http.MethodPost, "http://"+host+"/motherbase.v1.AuthService/Logout", http.NoBody)
		req.Host = host
		req.Header.Set("Cookie", pair)
		req.Header.Set("Origin", origin)
		p, err := env.svc.AuthenticateRequest(context.Background(), req)
		if err != nil {
			t.Fatalf("AuthenticateRequest(host=%q origin=%q) error = %v", host, origin, err)
		}
		return p
	}

	t.Run("cross-port origin on admin host is rejected", func(t *testing.T) {
		if p := authenticate("localhost", "http://localhost:9999"); p.IsAuthenticated() {
			t.Fatalf("cookie session authenticated with cross-port Origin; CSRF must compare origin ports, principal = %+v", p)
		}
	})

	t.Run("cross-port origin on port-bearing admin host is rejected", func(t *testing.T) {
		if p := authenticate("localhost:8080", "http://localhost:9999"); p.IsAuthenticated() {
			t.Fatalf("cookie session authenticated with cross-port Origin on port-bearing host; principal = %+v", p)
		}
	})

	t.Run("origin matching the admin host and request port authenticates", func(t *testing.T) {
		p := authenticate("localhost:8080", "http://localhost:8080")
		if !p.IsAuthenticated() || p.Kind != principal.KindSession {
			t.Fatalf("cookie session with matching-port Origin = %+v, want session", p)
		}
	})

	t.Run("portless origin on portless admin host authenticates", func(t *testing.T) {
		p := authenticate("localhost", "http://localhost")
		if !p.IsAuthenticated() || p.Kind != principal.KindSession {
			t.Fatalf("cookie session with matching-portless Origin = %+v, want session", p)
		}
	})
}
