package auth_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"

	motherbasev1 "github.com/tai-kun/motherbase/gen/go/motherbase/v1"
	"github.com/tai-kun/motherbase/internal/auth"
	"github.com/tai-kun/motherbase/internal/configspec"
	"github.com/tai-kun/motherbase/internal/principal"
	"github.com/tai-kun/motherbase/internal/store"
)

const (
	scopeAdminHost    = "localhost"
	scopeWorkloadHost = "app.example.com"
	scopeBootstrap    = "scope-bootstrap-secret"
	scopePassword     = "scope-admin-password"
)

var scopeNow = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

type scopeSecrets map[string]string

func (m scopeSecrets) Resolve(_ context.Context, name string) (string, error) {
	if value, ok := m[name]; ok && value != "" {
		return value, nil
	}
	return "", errors.New("scope secret not found: " + name)
}

type scopeEnv struct {
	t    *testing.T
	svc  *auth.Service
	spec atomic.Pointer[configspec.Spec]
}

func newScopeEnv(t *testing.T) *scopeEnv {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "scope.db"))
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	env := &scopeEnv{t: t}
	env.spec.Store(&configspec.Spec{
		Auth: configspec.AuthSpec{
			Mode:    "builtin",
			Builtin: configspec.BuiltinAuth{PasswordEnabled: true},
		},
	})
	svc, err := auth.NewService(auth.Options{
		Store:          st,
		Spec:           func() *configspec.Spec { return env.spec.Load() },
		BootstrapToken: scopeBootstrap,
		SecretResolver: scopeSecrets{"SCOPE_OIDC_SECRET": "scope-oidc-client-secret"},
		Now:            func() time.Time { return scopeNow },
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("auth.NewService() error = %v", err)
	}
	env.svc = svc
	return env
}

func (e *scopeEnv) setupAdminCookie() *http.Cookie {
	e.t.Helper()
	resp, err := e.svc.SetupAdmin(context.Background(), connect.NewRequest(&motherbasev1.SetupAdminRequest{
		BootstrapToken: scopeBootstrap,
		Username:       "admin",
		Password:       scopePassword,
	}))
	if err != nil {
		e.t.Fatalf("SetupAdmin() error = %v", err)
	}
	return scopeRequireHostOnlyCookie(e.t, resp.Header().Get("Set-Cookie"), auth.CookieName)
}

func (e *scopeEnv) loginSessionCookie() *http.Cookie {
	e.t.Helper()
	resp, err := e.svc.PasswordLogin(context.Background(), connect.NewRequest(&motherbasev1.PasswordLoginRequest{
		Username: "admin",
		Password: scopePassword,
	}))
	if err != nil {
		e.t.Fatalf("PasswordLogin() error = %v", err)
	}
	return scopeRequireHostOnlyCookie(e.t, resp.Header().Get("Set-Cookie"), auth.CookieName)
}

func scopeRequireHostOnlyCookie(t *testing.T, raw, name string) *http.Cookie {
	t.Helper()
	if raw == "" {
		t.Fatalf("empty Set-Cookie header, want %q", name)
	}
	cookie, err := http.ParseSetCookie(raw)
	if err != nil {
		t.Fatalf("parse Set-Cookie %q: %v", raw, err)
	}
	if cookie.Name != name {
		t.Fatalf("cookie name = %q, want %q", cookie.Name, name)
	}
	if cookie.Domain != "" {
		t.Fatalf("Set-Cookie %q carries Domain=%q; session cookies must be host-only", raw, cookie.Domain)
	}
	if strings.Contains(strings.ToLower(raw), "domain=") {
		t.Fatalf("Set-Cookie %q contains a Domain attribute; session cookies must be host-only", raw)
	}
	return cookie
}

func TestSessionCookiesAreHostOnly(t *testing.T) {
	t.Parallel()

	t.Run("setup session cookie", func(t *testing.T) {
		t.Parallel()
		env := newScopeEnv(t)
		cookie := env.setupAdminCookie()
		if cookie.Value == "" {
			t.Fatal("session cookie has empty value")
		}
	})

	t.Run("login session cookie", func(t *testing.T) {
		t.Parallel()
		env := newScopeEnv(t)
		env.setupAdminCookie()
		cookie := env.loginSessionCookie()
		if cookie.Value == "" {
			t.Fatal("session cookie has empty value")
		}
	})
}

func TestOIDCFlowCookieIsHostOnly(t *testing.T) {
	t.Parallel()
	env := newScopeEnv(t)

	var issuer string
	discovery := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"issuer": "` + issuer + `",
			"authorization_endpoint": "` + issuer + `/authorize",
			"token_endpoint": "` + issuer + `/token",
			"jwks_uri": "` + issuer + `/jwks",
			"userinfo_endpoint": "` + issuer + `/userinfo",
			"id_token_signing_alg_values_supported": ["RS256"],
			"response_types_supported": ["code"],
			"subject_types_supported": ["public"],
			"claims_supported": ["sub", "email", "email_verified", "preferred_username"]
		}`))
	}))
	t.Cleanup(discovery.Close)
	issuer = discovery.URL

	spec := &configspec.Spec{
		Auth: configspec.AuthSpec{
			Mode: "builtin",
			Builtin: configspec.BuiltinAuth{
				PasswordEnabled: true,
				OIDC: configspec.OIDC{
					Enabled:         true,
					IssuerURL:       issuer,
					ClientID:        "scope-client",
					ClientSecretRef: "SCOPE_OIDC_SECRET",
					RedirectURL:     "https://" + scopeAdminHost + "/auth/oidc/callback",
				},
			},
		},
	}
	env.spec.Store(spec)

	resp, err := env.svc.OIDCLoginURL(context.Background(), connect.NewRequest(&motherbasev1.OIDCLoginURLRequest{
		RedirectTo: "/",
	}))
	if err != nil {
		t.Fatalf("OIDCLoginURL() error = %v", err)
	}
	cookie := scopeRequireHostOnlyCookie(t, resp.Header().Get("Set-Cookie"), auth.OIDCFlowCookieName)
	if cookie.Value == "" {
		t.Fatal("oidc flow cookie has empty value")
	}
}

func TestCookieCSRFRequiresAdminHostOrigin(t *testing.T) {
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

	t.Run("workload-host same-origin fetch must not authenticate session cookies", func(t *testing.T) {
		if p := authenticate(scopeWorkloadHost, "http://"+scopeWorkloadHost); p.IsAuthenticated() {
			t.Fatalf("cookie session authenticated on workload host with workload-host Origin; CSRF validation must compare against the admin host, principal = %+v", p)
		}
	})

	t.Run("admin host with matching origin authenticates", func(t *testing.T) {
		p := authenticate(scopeAdminHost, "http://"+scopeAdminHost)
		if !p.IsAuthenticated() || p.Kind != principal.KindSession {
			t.Fatalf("cookie session on admin host with admin-host Origin = %+v, want session", p)
		}
	})

	t.Run("admin host with workload-host origin is rejected", func(t *testing.T) {
		if p := authenticate(scopeAdminHost, "http://"+scopeWorkloadHost); p.IsAuthenticated() {
			t.Fatalf("cookie session on admin host with workload-host Origin = %+v, want anonymous", p)
		}
	})

	t.Run("admin host with foreign origin is rejected", func(t *testing.T) {
		if p := authenticate(scopeAdminHost, "http://evil.example"); p.IsAuthenticated() {
			t.Fatalf("cookie session on admin host with foreign Origin = %+v, want anonymous", p)
		}
	})
}
