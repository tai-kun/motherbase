package auth_test

import (
	"context"
	"crypto/tls"
	"net/http"
	"strconv"
	"strings"
	"sync"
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

func parseSetCookie(t *testing.T, header string) *http.Cookie {
	t.Helper()
	response := &http.Response{Header: http.Header{"Set-Cookie": []string{header}}}
	cookies := response.Cookies()
	if len(cookies) == 0 {
		t.Fatalf("no cookie in Set-Cookie header %q", header)
	}
	return cookies[0]
}

func cookiePair(t *testing.T, header string) string {
	t.Helper()
	cookie := parseSetCookie(t, header)
	return cookie.Name + "=" + cookie.Value
}

func TestGetAuthStatusInitialAndSetupAdmin(t *testing.T) {
	// Arrange
	env := newAuthEnv(t, nil)
	ctx := context.Background()

	// Act: initial status
	status, err := env.client.GetAuthStatus(ctx, connect.NewRequest(&motherbasev1.GetAuthStatusRequest{}))

	// Assert
	if err != nil {
		t.Fatalf("GetAuthStatus() error = %v", err)
	}
	if status.Msg.Mode != "builtin" || !status.Msg.SetupRequired || status.Msg.Authenticated || status.Msg.User != nil {
		t.Errorf("initial status = %+v", status.Msg)
	}
	if !status.Msg.PasswordEnabled || status.Msg.PasskeyEnabled || status.Msg.OidcEnabled || status.Msg.PerimeterProvider != "none" {
		t.Errorf("initial provider flags = %+v", status.Msg)
	}

	// Act: invalid bootstrap token and input validation
	_, err = env.client.SetupAdmin(ctx, connect.NewRequest(&motherbasev1.SetupAdminRequest{
		BootstrapToken: "wrong",
		Username:       "admin",
		Password:       "correct-horse-battery",
	}))
	if connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("SetupAdmin(wrong token) code = %v, want PermissionDenied", connect.CodeOf(err))
	}
	_, err = env.client.SetupAdmin(ctx, connect.NewRequest(&motherbasev1.SetupAdminRequest{
		BootstrapToken: "bootstrap-secret",
		Username:       "-bad",
		Password:       "correct-horse-battery",
	}))
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("SetupAdmin(bad username) code = %v, want InvalidArgument", connect.CodeOf(err))
	}
	_, err = env.client.SetupAdmin(ctx, connect.NewRequest(&motherbasev1.SetupAdminRequest{
		BootstrapToken: "bootstrap-secret",
		Username:       "admin",
		Password:       "short",
	}))
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("SetupAdmin(short password) code = %v, want InvalidArgument", connect.CodeOf(err))
	}

	// Act: successful setup
	user, setCookie := env.setupAdmin()

	// Assert
	if user.Id == "" || user.Username != "admin" || user.Role != motherbasev1.Role_ROLE_ADMIN || user.CreatedAt == "" {
		t.Errorf("setup user = %+v", user)
	}
	if _, err := time.Parse(time.RFC3339, user.CreatedAt); err != nil {
		t.Errorf("created_at = %q: %v", user.CreatedAt, err)
	}
	cookie := parseSetCookie(t, setCookie)
	if cookie.Name != auth.CookieName || cookie.Value == "" || !cookie.HttpOnly || cookie.Path != "/" || cookie.SameSite != http.SameSiteLaxMode || cookie.Secure {
		t.Errorf("session cookie = %+v", cookie)
	}
	if cookie.MaxAge <= 0 || cookie.Expires.IsZero() {
		t.Errorf("cookie MaxAge/Expires not set: %+v", cookie)
	}
	count, err := env.st.CountUsers(ctx)
	if err != nil || count != 1 {
		t.Fatalf("CountUsers() = %d, %v, want 1", count, err)
	}
	stored, err := env.st.UserByUsername(ctx, "admin")
	if err != nil {
		t.Fatalf("UserByUsername() error = %v", err)
	}
	if stored.PasswordHash == "" || stored.PasswordHash == "correct-horse-battery" || strings.Contains(stored.PasswordHash, "correct-horse-battery") {
		t.Error("stored password hash is missing or contains plaintext")
	}
	ok, err := auth.VerifyPassword("correct-horse-battery", stored.PasswordHash)
	if err != nil || !ok {
		t.Errorf("stored password hash verification = %v, %v", ok, err)
	}

	// Act: second setup fails
	_, err = env.client.SetupAdmin(ctx, connect.NewRequest(&motherbasev1.SetupAdminRequest{
		BootstrapToken: "bootstrap-secret",
		Username:       "other",
		Password:       "another-password",
	}))
	if connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("second SetupAdmin code = %v, want FailedPrecondition", connect.CodeOf(err))
	}

	// Act: status and WhoAmI with cookie
	rawClient := newRawClient(env)
	who, err := rawClient.WhoAmI(ctx, sessionRequest(&motherbasev1.WhoAmIRequest{}, cookiePair(t, setCookie)))
	if err != nil {
		t.Fatalf("WhoAmI() error = %v", err)
	}
	if !who.Msg.Authenticated || who.Msg.AuthKind != string(principal.KindSession) || who.Msg.User == nil ||
		who.Msg.User.Id != user.Id || who.Msg.User.Username != "admin" || who.Msg.User.Role != motherbasev1.Role_ROLE_ADMIN || who.Msg.User.CreatedAt == "" {
		t.Errorf("WhoAmI() = %+v", who.Msg)
	}
	status, err = rawClient.GetAuthStatus(ctx, sessionRequest(&motherbasev1.GetAuthStatusRequest{}, cookiePair(t, setCookie)))
	if err != nil {
		t.Fatalf("GetAuthStatus() authenticated error = %v", err)
	}
	if !status.Msg.Authenticated || status.Msg.SetupRequired || status.Msg.User == nil || status.Msg.User.Username != "admin" {
		t.Errorf("authenticated status = %+v", status.Msg)
	}
}

func TestSetupAdminEmptyBootstrapToken(t *testing.T) {
	env := newAuthEnv(t, func(opts *auth.Options, _ *configspec.Spec) {
		opts.BootstrapToken = ""
	})
	_, err := env.client.SetupAdmin(context.Background(), connect.NewRequest(&motherbasev1.SetupAdminRequest{
		BootstrapToken: "",
		Username:       "admin",
		Password:       "correct-horse-battery",
	}))
	if connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("SetupAdmin() code = %v, want FailedPrecondition", connect.CodeOf(err))
	}
}

func TestPasswordLoginLogoutAndSessions(t *testing.T) {
	// Arrange
	env := newAuthEnv(t, nil)
	ctx := context.Background()
	_, setupCookie := env.setupAdmin()
	rawClient := newRawClient(env)
	_ = setupCookie

	// Act: unknown user and wrong password are generic unauthenticated errors
	_, unknownErr := rawClient.PasswordLogin(ctx, connect.NewRequest(&motherbasev1.PasswordLoginRequest{
		Username: "nobody",
		Password: "wrong-password",
	}))
	_, wrongErr := rawClient.PasswordLogin(ctx, connect.NewRequest(&motherbasev1.PasswordLoginRequest{
		Username: "admin",
		Password: "wrong-password",
	}))
	if connect.CodeOf(unknownErr) != connect.CodeUnauthenticated || connect.CodeOf(wrongErr) != connect.CodeUnauthenticated {
		t.Fatalf("login errors = %v, %v, want Unauthenticated", unknownErr, wrongErr)
	}
	if unknownErr.Error() != wrongErr.Error() {
		t.Errorf("login errors differ: %q vs %q", unknownErr.Error(), wrongErr.Error())
	}

	// Act: valid login with mixed-case username
	loginResp, err := rawClient.PasswordLogin(ctx, connect.NewRequest(&motherbasev1.PasswordLoginRequest{
		Username: "ADMIN",
		Password: "correct-horse-battery",
	}))
	// Assert
	if err != nil {
		t.Fatalf("PasswordLogin() error = %v", err)
	}
	if loginResp.Msg.User == nil || loginResp.Msg.User.Username != "admin" || loginResp.Msg.User.Role != motherbasev1.Role_ROLE_ADMIN {
		t.Errorf("login user = %+v", loginResp.Msg.User)
	}
	loginCookie := loginResp.Header().Get("Set-Cookie")
	if loginCookie == "" {
		t.Fatal("PasswordLogin() did not set session cookie")
	}
	pair := cookiePair(t, loginCookie)
	who, err := rawClient.WhoAmI(ctx, sessionRequest(&motherbasev1.WhoAmIRequest{}, pair))
	if err != nil || !who.Msg.Authenticated || who.Msg.User.Username != "admin" {
		t.Fatalf("WhoAmI() = %+v, %v", who, err)
	}

	// Act: session expiry
	env.advance(8 * 24 * time.Hour)
	who, err = rawClient.WhoAmI(ctx, sessionRequest(&motherbasev1.WhoAmIRequest{}, pair))
	if err != nil {
		t.Fatalf("WhoAmI(expired) error = %v", err)
	}
	if who.Msg.Authenticated || who.Msg.User != nil || who.Msg.AuthKind != "" {
		t.Errorf("WhoAmI(expired) = %+v, want anonymous", who.Msg)
	}
	who, err = rawClient.WhoAmI(ctx, sessionRequest(&motherbasev1.WhoAmIRequest{}, auth.CookieName+"=unknown-token-xyz"))
	if err != nil || who.Msg.Authenticated || who.Msg.User != nil || who.Msg.AuthKind != "" {
		t.Errorf("WhoAmI(unknown cookie) = %+v, %v, want anonymous", who.Msg, err)
	}

	// Arrange: fresh login and logout
	loginResp, err = rawClient.PasswordLogin(ctx, connect.NewRequest(&motherbasev1.PasswordLoginRequest{
		Username: "admin",
		Password: "correct-horse-battery",
	}))
	if err != nil {
		t.Fatalf("PasswordLogin() second error = %v", err)
	}
	freshPair := cookiePair(t, loginResp.Header().Get("Set-Cookie"))

	// Act: logout clears cookie and deletes session
	logoutReq := sessionRequest(&motherbasev1.LogoutRequest{}, freshPair)
	logoutResp, err := rawClient.Logout(ctx, logoutReq)
	// Assert
	if err != nil {
		t.Fatalf("Logout() error = %v", err)
	}
	clearHeader := logoutResp.Header().Get("Set-Cookie")
	cleared := parseSetCookie(t, clearHeader)
	if cleared.Name != auth.CookieName || cleared.MaxAge >= 0 || cleared.Value != "" {
		t.Errorf("cleared cookie = %+v", cleared)
	}
	who, err = rawClient.WhoAmI(ctx, sessionRequest(&motherbasev1.WhoAmIRequest{}, freshPair))
	if err != nil || who.Msg.Authenticated {
		t.Errorf("WhoAmI after logout = %+v, %v, want anonymous", who, err)
	}
	if _, err := rawClient.Logout(ctx, connect.NewRequest(&motherbasev1.LogoutRequest{})); err != nil {
		t.Errorf("Logout(anonymous) error = %v, want nil", err)
	}
}

func TestPasswordLoginDisabled(t *testing.T) {
	env := newAuthEnv(t, nil)
	env.setupAdmin()
	spec := baseSpec()
	spec.Auth.Builtin.PasswordEnabled = false
	env.setSpec(spec)
	_, err := env.client.PasswordLogin(context.Background(), connect.NewRequest(&motherbasev1.PasswordLoginRequest{
		Username: "admin",
		Password: "correct-horse-battery",
	}))
	if connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("PasswordLogin(disabled) code = %v, want FailedPrecondition", connect.CodeOf(err))
	}
}

func TestAPITokensAndBearerAuth(t *testing.T) {
	// Arrange
	env := newAuthEnv(t, nil)
	ctx := context.Background()
	_, adminCookie := env.setupAdmin()
	adminPair := cookiePair(t, adminCookie)
	rawClient := newRawClient(env)

	// Act: unauthenticated and invalid token requests
	_, err := rawClient.CreateAPIToken(ctx, connect.NewRequest(&motherbasev1.CreateAPITokenRequest{Name: "ci"}))
	if connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Errorf("CreateAPIToken(anonymous) code = %v, want Unauthenticated", connect.CodeOf(err))
	}
	_, err = rawClient.ListAPITokens(ctx, connect.NewRequest(&motherbasev1.ListAPITokensRequest{}))
	if connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Errorf("ListAPITokens(anonymous) code = %v, want Unauthenticated", connect.CodeOf(err))
	}

	// Act: validation as admin
	_, err = rawClient.CreateAPIToken(ctx, sessionRequest(&motherbasev1.CreateAPITokenRequest{Name: "  "}, adminPair))
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("CreateAPIToken(empty name) code = %v, want InvalidArgument", connect.CodeOf(err))
	}
	_, err = rawClient.CreateAPIToken(ctx, sessionRequest(&motherbasev1.CreateAPITokenRequest{Name: "bad", Role: motherbasev1.Role(99)}, adminPair))
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("CreateAPIToken(invalid role) code = %v, want InvalidArgument", connect.CodeOf(err))
	}

	// Act: create default viewer token, explicit viewer, and explicit admin token
	defaultTokenResp, err := rawClient.CreateAPIToken(ctx, sessionRequest(&motherbasev1.CreateAPITokenRequest{Name: "deploy"}, adminPair))
	if err != nil {
		t.Fatalf("CreateAPIToken() error = %v", err)
	}
	viewerTokenResp, err := rawClient.CreateAPIToken(ctx, sessionRequest(&motherbasev1.CreateAPITokenRequest{
		Name: "viewer-ci",
		Role: motherbasev1.Role_ROLE_VIEWER,
	}, adminPair))
	if err != nil {
		t.Fatalf("CreateAPIToken(viewer) error = %v", err)
	}
	adminTokenResp, err := rawClient.CreateAPIToken(ctx, sessionRequest(&motherbasev1.CreateAPITokenRequest{
		Name: "admin-ci",
		Role: motherbasev1.Role_ROLE_ADMIN,
	}, adminPair))
	if err != nil {
		t.Fatalf("CreateAPIToken(admin) error = %v", err)
	}

	// Assert token format and metadata
	defaultToken := defaultTokenResp.Msg.Token
	if defaultToken == nil || defaultTokenResp.Msg.Secret == "" {
		t.Fatal("default token metadata or secret missing")
	}
	if defaultToken.Name != "deploy" || defaultToken.Role != motherbasev1.Role_ROLE_VIEWER || defaultToken.Prefix == "" || defaultToken.CreatedAt == "" {
		t.Errorf("default token = %+v", defaultToken)
	}
	adminToken := adminTokenResp.Msg.Token
	adminSecret := adminTokenResp.Msg.Secret
	if adminToken == nil || adminSecret == "" {
		t.Fatal("admin token metadata or secret missing")
	}
	if adminToken.Name != "admin-ci" || adminToken.Role != motherbasev1.Role_ROLE_ADMIN || adminToken.Prefix == "" || adminToken.CreatedAt == "" {
		t.Errorf("admin token = %+v", adminToken)
	}
	if !strings.HasPrefix(adminSecret, "mb_") || !strings.HasPrefix(adminSecret, adminToken.Prefix+"_") {
		t.Errorf("secret %q does not match prefix %q", adminSecret, adminToken.Prefix)
	}
	parts := strings.SplitN(adminSecret, "_", 3)
	if len(parts) != 3 || parts[0] != "mb" || parts[1] != adminToken.Id || len(parts[2]) != 43 {
		t.Errorf("secret format = %q, id = %q", adminSecret, adminToken.Id)
	}
	viewerToken := viewerTokenResp.Msg.Token
	if viewerToken.Role != motherbasev1.Role_ROLE_VIEWER {
		t.Errorf("viewer token role = %v", viewerToken.Role)
	}

	// Act: list tokens
	listResp, err := rawClient.ListAPITokens(ctx, sessionRequest(&motherbasev1.ListAPITokensRequest{}, adminPair))
	if err != nil {
		t.Fatalf("ListAPITokens() error = %v", err)
	}
	if len(listResp.Msg.Tokens) != 3 {
		t.Fatalf("tokens len = %d, want 3", len(listResp.Msg.Tokens))
	}
	for _, token := range listResp.Msg.Tokens {
		if token.RevokedAt != "" {
			t.Errorf("new token marked revoked: %+v", token)
		}
	}

	// Act: authenticate with admin token
	whoAdmin, err := rawClient.WhoAmI(ctx, connect.NewRequest(&motherbasev1.WhoAmIRequest{}))
	if err != nil || whoAdmin.Msg.Authenticated {
		t.Errorf("WhoAmI(no auth) = %+v, %v", whoAdmin, err)
	}
	bearerReq := connect.NewRequest(&motherbasev1.WhoAmIRequest{})
	bearerReq.Header().Set("Authorization", "Bearer "+adminSecret)
	whoAdmin, err = rawClient.WhoAmI(ctx, bearerReq)
	if err != nil {
		t.Fatalf("WhoAmI(bearer admin) error = %v", err)
	}
	if !whoAdmin.Msg.Authenticated || whoAdmin.Msg.AuthKind != string(principal.KindAPIToken) || whoAdmin.Msg.User == nil ||
		whoAdmin.Msg.User.Username != "admin-ci" || whoAdmin.Msg.User.Role != motherbasev1.Role_ROLE_ADMIN {
		t.Errorf("WhoAmI(bearer admin) = %+v", whoAdmin.Msg)
	}
	rawBearerRequest, _ := http.NewRequest(http.MethodGet, "http://internal.example.com/", http.NoBody)
	rawBearerRequest.Header.Set("Authorization", "Bearer "+adminSecret)
	bearerPrincipal, err := env.svc.AuthenticateRequest(ctx, rawBearerRequest)
	if err != nil || bearerPrincipal.Kind != principal.KindAPIToken || bearerPrincipal.TokenID != adminToken.Id || bearerPrincipal.Role != principal.RoleAdmin {
		t.Errorf("AuthenticateRequest(bearer) = %+v, %v", bearerPrincipal, err)
	}

	// Act: viewer API token cannot create/list/revoke tokens
	viewerBearer := connect.NewRequest(&motherbasev1.CreateAPITokenRequest{Name: "nope"})
	viewerBearer.Header().Set("Authorization", "Bearer "+viewerTokenResp.Msg.Secret)
	_, err = rawClient.CreateAPIToken(ctx, viewerBearer)
	if connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("CreateAPIToken(viewer token) code = %v, want PermissionDenied", connect.CodeOf(err))
	}
	listViewer := connect.NewRequest(&motherbasev1.ListAPITokensRequest{})
	listViewer.Header().Set("Authorization", "Bearer "+viewerTokenResp.Msg.Secret)
	_, err = rawClient.ListAPITokens(ctx, listViewer)
	if connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("ListAPITokens(viewer token) code = %v, want PermissionDenied", connect.CodeOf(err))
	}
	revokeViewer := connect.NewRequest(&motherbasev1.RevokeAPITokenRequest{Id: adminToken.Id})
	revokeViewer.Header().Set("Authorization", "Bearer "+viewerTokenResp.Msg.Secret)
	_, err = rawClient.RevokeAPIToken(ctx, revokeViewer)
	if connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("RevokeAPIToken(viewer token) code = %v, want PermissionDenied", connect.CodeOf(err))
	}

	// Act: revoke admin token
	_, err = rawClient.RevokeAPIToken(ctx, sessionRequest(&motherbasev1.RevokeAPITokenRequest{Id: ""}, adminPair))
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("RevokeAPIToken(empty id) code = %v, want InvalidArgument", connect.CodeOf(err))
	}
	_, err = rawClient.RevokeAPIToken(ctx, sessionRequest(&motherbasev1.RevokeAPITokenRequest{Id: "missing"}, adminPair))
	if connect.CodeOf(err) != connect.CodeNotFound {
		t.Errorf("RevokeAPIToken(missing) code = %v, want NotFound", connect.CodeOf(err))
	}
	_, err = rawClient.RevokeAPIToken(ctx, sessionRequest(&motherbasev1.RevokeAPITokenRequest{Id: adminToken.Id}, adminPair))
	if err != nil {
		t.Fatalf("RevokeAPIToken() error = %v", err)
	}
	_, err = rawClient.RevokeAPIToken(ctx, sessionRequest(&motherbasev1.RevokeAPITokenRequest{Id: adminToken.Id}, adminPair))
	if err != nil {
		t.Fatalf("RevokeAPIToken() second error = %v", err)
	}
	listResp, err = rawClient.ListAPITokens(ctx, sessionRequest(&motherbasev1.ListAPITokensRequest{}, adminPair))
	if err != nil {
		t.Fatalf("ListAPITokens() after revoke error = %v", err)
	}
	foundRevoked := false
	for _, token := range listResp.Msg.Tokens {
		if token.Id == adminToken.Id {
			if token.RevokedAt == "" {
				t.Error("revoked token has empty revoked_at")
			}
			if token.LastUsedAt == "" {
				t.Error("used token has empty last_used_at")
			}
			foundRevoked = true
		}
	}
	if !foundRevoked {
		t.Error("revoked token missing from list")
	}
	revokedReq := connect.NewRequest(&motherbasev1.WhoAmIRequest{})
	revokedReq.Header().Set("Authorization", "Bearer "+adminSecret)
	whoRevoked, err := rawClient.WhoAmI(ctx, revokedReq)
	if err != nil || whoRevoked.Msg.Authenticated {
		t.Errorf("WhoAmI(revoked token) = %+v, %v, want anonymous", whoRevoked, err)
	}
}

func TestAuthenticateRequestPrecedence(t *testing.T) {
	// Arrange
	env := newAuthEnv(t, nil)
	ctx := context.Background()
	_, adminCookie := env.setupAdmin()
	adminPair := cookiePair(t, adminCookie)
	rawClient := newRawClient(env)
	tokenResp, err := rawClient.CreateAPIToken(ctx, sessionRequest(&motherbasev1.CreateAPITokenRequest{
		Name: "viewer-token",
		Role: motherbasev1.Role_ROLE_VIEWER,
	}, adminPair))
	if err != nil {
		t.Fatalf("CreateAPIToken() error = %v", err)
	}

	// Act: valid bearer token takes precedence over admin cookie
	req := sessionRequest(&motherbasev1.WhoAmIRequest{}, adminPair)
	req.Header().Set("Authorization", "Bearer "+tokenResp.Msg.Secret)
	who, err := rawClient.WhoAmI(ctx, req)
	// Assert
	if err != nil {
		t.Fatalf("WhoAmI(bearer+cookie) error = %v", err)
	}
	if who.Msg.AuthKind != string(principal.KindAPIToken) || who.Msg.User == nil || who.Msg.User.Username != "viewer-token" || who.Msg.User.Role != motherbasev1.Role_ROLE_VIEWER {
		t.Errorf("WhoAmI(bearer+cookie) = %+v", who.Msg)
	}

	// Act: invalid bearer does not fall back to valid cookie
	req = sessionRequest(&motherbasev1.WhoAmIRequest{}, adminPair)
	req.Header().Set("Authorization", "Bearer mb_invalid_token")
	who, err = rawClient.WhoAmI(ctx, req)
	// Assert
	if err != nil {
		t.Fatalf("WhoAmI(invalid bearer+cookie) error = %v", err)
	}
	if who.Msg.Authenticated {
		t.Errorf("WhoAmI(invalid bearer+cookie) = %+v, want anonymous", who.Msg)
	}

	// Act: malformed Authorization scheme does not fall back
	req = sessionRequest(&motherbasev1.WhoAmIRequest{}, adminPair)
	req.Header().Set("Authorization", "Basic abc")
	who, err = rawClient.WhoAmI(ctx, req)
	if err != nil || who.Msg.Authenticated {
		t.Errorf("WhoAmI(basic auth+cookie) = %+v, %v, want anonymous", who, err)
	}

	// Act: AuthenticateRequest directly
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://example.com/", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Cookie", adminPair)
	p, err := env.svc.AuthenticateRequest(ctx, r)
	if err != nil || p.Kind != principal.KindSession || p.Username != "admin" {
		t.Errorf("AuthenticateRequest(cookie) = %+v, %v", p, err)
	}
	r.Header.Set("Authorization", "Bearer definitely-not-a-token")
	p, err = env.svc.AuthenticateRequest(ctx, r)
	if err != nil || p.IsAuthenticated() {
		t.Errorf("AuthenticateRequest(invalid bearer) = %+v, %v, want anonymous", p, err)
	}
	p, err = env.svc.AuthenticateRequest(ctx, nil)
	if err != nil || p.IsAuthenticated() {
		t.Errorf("AuthenticateRequest(nil) = %+v, %v, want anonymous", p, err)
	}
}

func TestGetAuthStatusModesAndProviderFlags(t *testing.T) {
	env := newAuthEnv(t, nil)
	ctx := context.Background()
	spec := &configspec.Spec{
		Auth: configspec.AuthSpec{
			Mode: "perimeter",
			Builtin: configspec.BuiltinAuth{
				PasswordEnabled: true,
				Passkey:         configspec.Passkey{Enabled: true},
				OIDC:            configspec.OIDC{Enabled: true},
			},
			Perimeter: configspec.PerimeterAuth{
				CloudflareAccess: configspec.CloudflareAccess{TeamDomain: "team.cloudflareaccess.com", Audience: "aud"},
			},
		},
	}
	env.setSpec(spec)
	resp, err := env.client.GetAuthStatus(ctx, connect.NewRequest(&motherbasev1.GetAuthStatusRequest{}))
	if err != nil {
		t.Fatalf("GetAuthStatus() error = %v", err)
	}
	if resp.Msg.Mode != "perimeter" || resp.Msg.SetupRequired || resp.Msg.PerimeterProvider != "cloudflare_access" {
		t.Errorf("perimeter status = %+v", resp.Msg)
	}
	if resp.Msg.PasswordEnabled || resp.Msg.PasskeyEnabled || resp.Msg.OidcEnabled {
		t.Errorf("builtin provider flags must be disabled in perimeter mode: %+v", resp.Msg)
	}
	spec.Auth.Perimeter = configspec.PerimeterAuth{Tailscale: configspec.Tailscale{TrustedCIDRs: []string{"100.64.0.0/10"}}}
	env.setSpec(spec)
	resp, err = env.client.GetAuthStatus(ctx, connect.NewRequest(&motherbasev1.GetAuthStatusRequest{}))
	if err != nil || resp.Msg.PerimeterProvider != "tailscale" {
		t.Errorf("tailscale status = %+v, %v", resp, err)
	}
}

func TestNewServiceValidation(t *testing.T) {
	if _, err := auth.NewService(auth.Options{}); err == nil {
		t.Fatal("NewService(no store) error = nil, want error")
	}
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	svc, err := auth.NewService(auth.Options{Store: st})
	if err != nil || svc == nil {
		t.Fatalf("NewService() = %v, %v", svc, err)
	}
}

func TestPasswordLengthLimits(t *testing.T) {
	// Arrange
	exact := strings.Repeat("a", 256)
	over := strings.Repeat("a", 257)
	hash, err := auth.HashPassword(exact)

	// Assert
	if err != nil {
		t.Fatalf("HashPassword(256 bytes) error = %v", err)
	}
	ok, err := auth.VerifyPassword(exact, hash)
	if err != nil || !ok {
		t.Fatalf("VerifyPassword(256 bytes) = %v, %v", ok, err)
	}
	if _, err := auth.HashPassword(over); err == nil {
		t.Fatal("HashPassword(257 bytes) error = nil, want error")
	}
	if ok, err := auth.VerifyPassword(over, hash); err == nil || ok {
		t.Fatalf("VerifyPassword(257 bytes) = %v, %v, want error", ok, err)
	}

	// Act/Assert: SetupAdmin and PasswordLogin reject oversized passwords
	env := newAuthEnv(t, nil)
	_, err = env.client.SetupAdmin(context.Background(), connect.NewRequest(&motherbasev1.SetupAdminRequest{
		BootstrapToken: "bootstrap-secret",
		Username:       "admin",
		Password:       over,
	}))
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("SetupAdmin(oversized password) code = %v, want InvalidArgument", connect.CodeOf(err))
	}
	env.setupAdmin()
	rawClient := newRawClient(env)
	_, err = rawClient.PasswordLogin(context.Background(), connect.NewRequest(&motherbasev1.PasswordLoginRequest{
		Username: "admin",
		Password: over,
	}))
	if connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Fatalf("PasswordLogin(oversized password) code = %v, want Unauthenticated", connect.CodeOf(err))
	}
}

func TestPasswordLoginThrottleAndConcurrency(t *testing.T) {
	// Arrange
	env := newAuthEnv(t, nil)
	env.setupAdmin()
	rawClient := newRawClient(env)
	ctx := context.Background()

	// Act: five failures throttle the username
	for i := 0; i < 5; i++ {
		_, err := rawClient.PasswordLogin(ctx, connect.NewRequest(&motherbasev1.PasswordLoginRequest{
			Username: "admin",
			Password: "wrong-password",
		}))
		if connect.CodeOf(err) != connect.CodeUnauthenticated {
			t.Fatalf("failure %d code = %v, want Unauthenticated", i+1, connect.CodeOf(err))
		}
	}
	_, err := rawClient.PasswordLogin(ctx, connect.NewRequest(&motherbasev1.PasswordLoginRequest{
		Username: "admin",
		Password: "correct-horse-battery",
	}))
	if connect.CodeOf(err) != connect.CodeResourceExhausted {
		t.Fatalf("throttled login code = %v, want ResourceExhausted", connect.CodeOf(err))
	}

	// Act: window expiry clears the throttle
	env.advance(5*time.Minute + time.Second)
	if _, err := rawClient.PasswordLogin(ctx, connect.NewRequest(&motherbasev1.PasswordLoginRequest{
		Username: "admin",
		Password: "correct-horse-battery",
	})); err != nil {
		t.Fatalf("login after throttle window error = %v", err)
	}

	// Act: success resets the failure counter
	for i := 0; i < 4; i++ {
		_, _ = rawClient.PasswordLogin(ctx, connect.NewRequest(&motherbasev1.PasswordLoginRequest{
			Username: "admin",
			Password: "wrong-password",
		}))
	}
	if _, err := rawClient.PasswordLogin(ctx, connect.NewRequest(&motherbasev1.PasswordLoginRequest{
		Username: "admin",
		Password: "correct-horse-battery",
	})); err != nil {
		t.Fatalf("login after reset error = %v", err)
	}
	for i := 0; i < 4; i++ {
		_, _ = rawClient.PasswordLogin(ctx, connect.NewRequest(&motherbasev1.PasswordLoginRequest{
			Username: "admin",
			Password: "wrong-password",
		}))
	}
	if _, err := rawClient.PasswordLogin(ctx, connect.NewRequest(&motherbasev1.PasswordLoginRequest{
		Username: "admin",
		Password: "correct-horse-battery",
	})); err != nil {
		t.Fatalf("login after counter reset error = %v", err)
	}

	// Act: throttle keys by client IP and username
	loginDirect := func(ip, user, password string) error {
		req := connect.NewRequest(&motherbasev1.PasswordLoginRequest{Username: user, Password: password})
		req.Header().Set("X-Forwarded-For", ip)
		_, loginErr := env.svc.PasswordLogin(ctx, req)
		return loginErr
	}
	for i := 0; i < 5; i++ {
		if err := loginDirect("203.0.113.10", "admin", "wrong-password"); connect.CodeOf(err) != connect.CodeUnauthenticated {
			t.Fatalf("direct failure %d code = %v, want Unauthenticated", i+1, connect.CodeOf(err))
		}
	}
	if err := loginDirect("203.0.113.10", "admin", "correct-horse-battery"); connect.CodeOf(err) != connect.CodeResourceExhausted {
		t.Errorf("throttled direct login code = %v, want ResourceExhausted", connect.CodeOf(err))
	}
	if err := loginDirect("203.0.113.11", "admin", "correct-horse-battery"); err != nil {
		t.Errorf("different IP direct login error = %v, want nil", err)
	}
	if err := loginDirect("203.0.113.10", "admin", "correct-horse-battery"); connect.CodeOf(err) != connect.CodeResourceExhausted {
		t.Errorf("throttled direct login after other IP code = %v, want ResourceExhausted", connect.CodeOf(err))
	}
	if err := loginDirect("203.0.113.10", "other", "wrong-password"); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Errorf("different user direct login code = %v, want Unauthenticated", connect.CodeOf(err))
	}

	// Act: parallel logins are bounded by the Argon2 semaphore
	const workers = 32
	start := make(chan struct{})
	codes := make([]connect.Code, workers)
	var wg sync.WaitGroup
	throttled := false
	var mu sync.Mutex
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			<-start
			_, loginErr := rawClient.PasswordLogin(ctx, connect.NewRequest(&motherbasev1.PasswordLoginRequest{
				Username: "unknown-" + strconv.Itoa(index),
				Password: "wrong-password",
			}))
			code := connect.CodeOf(loginErr)
			codes[index] = code
			if code == connect.CodeResourceExhausted {
				mu.Lock()
				throttled = true
				mu.Unlock()
			}
		}(i)
	}
	close(start)
	wg.Wait()
	if !throttled {
		t.Error("parallel logins never hit the concurrency semaphore")
	}
	for i, code := range codes {
		if code != connect.CodeUnauthenticated && code != connect.CodeResourceExhausted {
			t.Errorf("login %d code = %v", i, code)
		}
	}
}

func TestSecureCookiesAndCSRFProtection(t *testing.T) {
	// Arrange: secure cookie naming; legacy cookie name is not accepted in secure mode
	secureEnv := newAuthEnv(t, func(opts *auth.Options, _ *configspec.Spec) {
		opts.SecureCookies = true
	})
	secureEnv.setupAdmin()
	rawClient := newRawClient(secureEnv)
	loginResp, err := rawClient.PasswordLogin(context.Background(), connect.NewRequest(&motherbasev1.PasswordLoginRequest{
		Username: "admin",
		Password: "correct-horse-battery",
	}))
	if err != nil {
		t.Fatalf("PasswordLogin() error = %v", err)
	}
	cookies := cookiesFromHeader(loginResp.Header())
	session := findCookie(cookies, auth.SecureCookieName)
	if session == nil || !session.Secure || session.Path != "/" || session.Domain != "" || !session.HttpOnly || session.SameSite != http.SameSiteLaxMode {
		t.Fatalf("secure session cookie = %+v (all=%+v)", session, cookies)
	}
	if findCookie(cookies, auth.CookieName) != nil {
		t.Fatal("secure mode issued legacy cookie name")
	}
	securePair := session.Name + "=" + session.Value
	who, err := rawClient.WhoAmI(context.Background(), sessionRequest(&motherbasev1.WhoAmIRequest{}, securePair))
	if err != nil || !who.Msg.Authenticated || who.Msg.User.Username != "admin" {
		t.Fatalf("WhoAmI(secure cookie) = %+v, %v", who, err)
	}
	legacyPair := auth.CookieName + "=" + session.Value
	who, err = rawClient.WhoAmI(context.Background(), sessionRequest(&motherbasev1.WhoAmIRequest{}, legacyPair))
	if err != nil || who.Msg.Authenticated {
		t.Fatalf("WhoAmI(legacy cookie in secure mode) = %+v, %v, want anonymous", who, err)
	}
	logoutResp, err := rawClient.Logout(context.Background(), sessionRequest(&motherbasev1.LogoutRequest{}, securePair))
	if err != nil {
		t.Fatalf("Logout() error = %v", err)
	}
	clearCookies := cookiesFromHeader(logoutResp.Header())
	clearedSecure := findCookie(clearCookies, auth.SecureCookieName)
	clearedLegacy := findCookie(clearCookies, auth.CookieName)
	if clearedSecure == nil || clearedSecure.MaxAge >= 0 || clearedLegacy != nil {
		t.Fatalf("secure logout clear cookies = %+v", clearCookies)
	}

	// Arrange: CSRF checks on cookie-authenticated requests against the admin host
	// (contract: CSRF Origin validation compares against the admin host, which
	// resolves to localhost when no admin_host/PublicURL is configured)
	builtinEnv := newAuthEnv(t, nil)
	_, setupCookie := builtinEnv.setupAdmin()
	adminPair := cookiePair(t, setupCookie)
	tokenResp, err := adminHostClient(builtinEnv).CreateAPIToken(context.Background(), sessionRequest(&motherbasev1.CreateAPITokenRequest{
		Name: "csrf-token",
		Role: motherbasev1.Role_ROLE_VIEWER,
	}, adminPair))
	if err != nil {
		t.Fatalf("CreateAPIToken() error = %v", err)
	}

	newRequest := func(method, target, origin string) *http.Request {
		r, reqErr := http.NewRequestWithContext(context.Background(), method, target, http.NoBody)
		if reqErr != nil {
			t.Fatal(reqErr)
		}
		r.Header.Set("Cookie", adminPair)
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		return r
	}
	// Act/Assert: cross-origin, missing-Origin, and scheme-mismatched writes are rejected
	if p, err := builtinEnv.svc.AuthenticateRequest(context.Background(), newRequest(http.MethodPost, "http://localhost/api", "https://evil.example.com")); err != nil || p.IsAuthenticated() {
		t.Errorf("cross-origin POST = %+v, %v, want anonymous", p, err)
	}
	if p, err := builtinEnv.svc.AuthenticateRequest(context.Background(), newRequest(http.MethodPost, "http://localhost/api", "")); err != nil || p.IsAuthenticated() {
		t.Errorf("missing-origin POST = %+v, %v, want anonymous", p, err)
	}
	if p, err := builtinEnv.svc.AuthenticateRequest(context.Background(), newRequest(http.MethodPost, "http://localhost/api", "https://localhost")); err != nil || p.IsAuthenticated() {
		t.Errorf("scheme-mismatched POST = %+v, %v, want anonymous", p, err)
	}
	if p, err := builtinEnv.svc.AuthenticateRequest(context.Background(), newRequest(http.MethodDelete, "http://localhost/api", "null")); err != nil || p.IsAuthenticated() {
		t.Errorf("null-origin DELETE = %+v, %v, want anonymous", p, err)
	}
	// Act/Assert: same-origin write and cross-origin safe method are allowed
	if p, err := builtinEnv.svc.AuthenticateRequest(context.Background(), newRequest(http.MethodPost, "http://localhost/api", "http://localhost")); err != nil || p.Kind != principal.KindSession {
		t.Errorf("same-origin POST = %+v, %v, want session", p, err)
	}
	if p, err := builtinEnv.svc.AuthenticateRequest(context.Background(), newRequest(http.MethodGet, "http://localhost/api", "https://evil.example.com")); err != nil || p.Kind != principal.KindSession {
		t.Errorf("cross-origin GET = %+v, %v, want session", p, err)
	}
	// Act/Assert: bearer tokens are exempt from cookie CSRF checks
	bearerReq := newRequest(http.MethodPost, "http://localhost/api", "https://evil.example.com")
	bearerReq.Header.Set("Authorization", "Bearer "+tokenResp.Msg.Secret)
	if p, err := builtinEnv.svc.AuthenticateRequest(context.Background(), bearerReq); err != nil || p.Kind != principal.KindAPIToken || p.TokenID == "" {
		t.Errorf("bearer POST with foreign Origin = %+v, %v, want api token", p, err)
	}

	// Act/Assert: Logout rejects cross-origin cookie requests without deleting the session
	logoutReq := sessionRequest(&motherbasev1.LogoutRequest{}, adminPair)
	logoutReq.Header().Set("Origin", "https://evil.example.com")
	if _, err := adminHostClient(builtinEnv).Logout(context.Background(), logoutReq); err != nil {
		t.Fatalf("cross-origin Logout() error = %v", err)
	}
	who, err = adminHostClient(builtinEnv).WhoAmI(context.Background(), sessionRequest(&motherbasev1.WhoAmIRequest{}, adminPair))
	if err != nil || !who.Msg.Authenticated || who.Msg.User.Username != "admin" {
		t.Fatalf("session after cross-origin logout = %+v, %v, want authenticated", who, err)
	}
	if _, err := adminHostClient(builtinEnv).Logout(context.Background(), sessionRequest(&motherbasev1.LogoutRequest{}, adminPair)); err != nil {
		t.Fatalf("same-origin Logout() error = %v", err)
	}
	who, err = adminHostClient(builtinEnv).WhoAmI(context.Background(), sessionRequest(&motherbasev1.WhoAmIRequest{}, adminPair))
	if err != nil || who.Msg.Authenticated {
		t.Fatalf("session after same-origin logout = %+v, %v, want anonymous", who, err)
	}
}

type csrfAdminHostTransport struct {
	base http.RoundTripper
}

func (t csrfAdminHostTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Host = "localhost"
	if clone.Header.Get("Origin") == "" {
		clone.Header.Set("Origin", "http://localhost")
	}
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(clone)
}

func adminHostClient(env *authEnv) motherbasev1connect.AuthServiceClient {
	hc := *env.server.Client()
	hc.Jar = nil
	hc.Transport = csrfAdminHostTransport{base: hc.Transport}
	return motherbasev1connect.NewAuthServiceClient(&hc, env.server.URL)
}

func TestCSRFOriginSchemeWithPublicURL(t *testing.T) {
	newEnv := func(t *testing.T, publicURL string) (*authEnv, string) {
		t.Helper()
		env := newAuthEnv(t, func(opts *auth.Options, _ *configspec.Spec) {
			opts.PublicURL = publicURL
		})
		_, setupCookie := env.setupAdmin()
		return env, cookiePair(t, setupCookie)
	}
	postWithOrigin := func(env *authEnv, cookiePair, target, origin string) principal.Principal {
		r, err := http.NewRequestWithContext(context.Background(), http.MethodPost, target, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Cookie", cookiePair)
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		p, authErr := env.svc.AuthenticateRequest(context.Background(), r)
		if authErr != nil {
			t.Fatalf("AuthenticateRequest() error = %v", authErr)
		}
		return p
	}

	t.Run("http listener behind https PublicURL", func(t *testing.T) {
		env, pair := newEnv(t, "https://app.example.com")
		if p := postWithOrigin(env, pair, "http://app.example.com/api", "https://app.example.com"); p.Kind != principal.KindSession {
			t.Fatalf("https Origin behind TLS termination = %+v, want session", p)
		}
		if p := postWithOrigin(env, pair, "http://app.example.com/api", "http://app.example.com"); p.IsAuthenticated() {
			t.Fatalf("http Origin behind https PublicURL = %+v, want anonymous", p)
		}
		if p := postWithOrigin(env, pair, "http://app.example.com/api", ""); p.IsAuthenticated() {
			t.Fatalf("missing Origin with https PublicURL = %+v, want anonymous", p)
		}
	})

	t.Run("native TLS request without PublicURL", func(t *testing.T) {
		env, pair := newEnv(t, "")
		// Admin host resolves to localhost; a native-TLS request carrying the
		// admin-host Origin authenticates
		r, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://localhost/api", http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		r.Host = "localhost"
		r.TLS = &tls.ConnectionState{}
		r.Header.Set("Cookie", pair)
		r.Header.Set("Origin", "https://localhost")
		if p, authErr := env.svc.AuthenticateRequest(context.Background(), r); authErr != nil || p.Kind != principal.KindSession {
			t.Fatalf("native TLS admin-host same-origin = %+v, %v, want session", p, authErr)
		}
		r.Header.Set("Origin", "http://localhost")
		if p, authErr := env.svc.AuthenticateRequest(context.Background(), r); authErr != nil || p.IsAuthenticated() {
			t.Fatalf("native TLS scheme mismatch = %+v, %v, want anonymous", p, authErr)
		}
		// A workload host carrying its own workload-host Origin is rejected:
		// CSRF compares against the admin host, not the request Host
		r, err = http.NewRequestWithContext(context.Background(), http.MethodPost, "https://app.example.com/api", http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		r.Host = "app.example.com"
		r.TLS = &tls.ConnectionState{}
		r.Header.Set("Cookie", pair)
		r.Header.Set("Origin", "https://app.example.com")
		if p, authErr := env.svc.AuthenticateRequest(context.Background(), r); authErr != nil || p.IsAuthenticated() {
			t.Fatalf("native TLS workload-host same-origin = %+v, %v, want anonymous", p, authErr)
		}
	})

	t.Run("http PublicURL accepts http Origin", func(t *testing.T) {
		env, pair := newEnv(t, "http://app.example.com")
		if p := postWithOrigin(env, pair, "http://app.example.com/api", "http://app.example.com"); p.Kind != principal.KindSession {
			t.Fatalf("http PublicURL same-origin = %+v, want session", p)
		}
		if p := postWithOrigin(env, pair, "http://app.example.com/api", "https://app.example.com"); p.IsAuthenticated() {
			t.Fatalf("http PublicURL https Origin = %+v, want anonymous", p)
		}
	})
}

func TestPerimeterModeFailsClosedForBuiltinFlows(t *testing.T) {
	ctx := context.Background()
	perimeterSpec := func() *configspec.Spec {
		spec := baseSpec()
		spec.Auth.Mode = "perimeter"
		spec.Auth.Builtin.PasswordEnabled = true
		spec.Auth.Builtin.Passkey = configspec.Passkey{
			Enabled: true,
			RPID:    "example.com",
			RPName:  "MotherBase",
			Origins: []string{"https://example.com"},
		}
		spec.Auth.Builtin.OIDC = configspec.OIDC{
			Enabled:              true,
			IssuerURL:            "https://issuer.example.com",
			ClientID:             "cid",
			ClientSecretRef:      "OIDC_SECRET",
			RedirectURL:          "https://app.example.com/auth/oidc/callback",
			RequireEmailVerified: true,
		}
		spec.Auth.Perimeter.CloudflareAccess = configspec.CloudflareAccess{
			TeamDomain: "https://team.cloudflareaccess.com",
			Audience:   "aud",
		}
		return spec
	}

	// Arrange: fresh perimeter env with no users blocks SetupAdmin
	fresh := newAuthEnv(t, nil)
	fresh.setSpec(perimeterSpec())
	if _, err := fresh.client.SetupAdmin(ctx, connect.NewRequest(&motherbasev1.SetupAdminRequest{
		BootstrapToken: "bootstrap-secret",
		Username:       "admin",
		Password:       "correct-horse-battery",
	})); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("SetupAdmin(perimeter) code = %v, want FailedPrecondition", connect.CodeOf(err))
	}

	// Arrange: builtin env with an existing admin/session/token switched to perimeter
	env := newAuthEnv(t, nil)
	env.setupAdmin()
	rawClient := newRawClient(env)
	loginResp, err := rawClient.PasswordLogin(ctx, connect.NewRequest(&motherbasev1.PasswordLoginRequest{
		Username: "admin",
		Password: "correct-horse-battery",
	}))
	if err != nil {
		t.Fatalf("PasswordLogin() error = %v", err)
	}
	adminCookie := loginResp.Header().Get("Set-Cookie")
	adminPair := cookiePair(t, adminCookie)
	tokenResp, err := rawClient.CreateAPIToken(ctx, sessionRequest(&motherbasev1.CreateAPITokenRequest{
		Name: "api", Role: motherbasev1.Role_ROLE_ADMIN,
	}, adminPair))
	if err != nil {
		t.Fatalf("CreateAPIToken() error = %v", err)
	}
	env.setSpec(perimeterSpec())

	// Act/Assert: all builtin entry points fail with FailedPrecondition
	if _, err := rawClient.PasswordLogin(ctx, connect.NewRequest(&motherbasev1.PasswordLoginRequest{
		Username: "admin", Password: "correct-horse-battery",
	})); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("PasswordLogin(perimeter) code = %v, want FailedPrecondition", connect.CodeOf(err))
	}
	if _, err := rawClient.OIDCLoginURL(ctx, connect.NewRequest(&motherbasev1.OIDCLoginURLRequest{})); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("OIDCLoginURL(perimeter) code = %v, want FailedPrecondition", connect.CodeOf(err))
	}
	if _, err := rawClient.PasskeyLoginBegin(ctx, connect.NewRequest(&motherbasev1.PasskeyLoginBeginRequest{})); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("PasskeyLoginBegin(perimeter) code = %v, want FailedPrecondition", connect.CodeOf(err))
	}
	if _, err := rawClient.PasskeyLoginFinish(ctx, connect.NewRequest(&motherbasev1.PasskeyLoginFinishRequest{
		ChallengeId: "x", CredentialJson: "{}",
	})); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("PasskeyLoginFinish(perimeter) code = %v, want FailedPrecondition", connect.CodeOf(err))
	}
	if _, err := rawClient.PasskeyRegisterBegin(ctx, sessionRequest(&motherbasev1.PasskeyRegisterBeginRequest{}, adminPair)); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("PasskeyRegisterBegin(perimeter) code = %v, want FailedPrecondition", connect.CodeOf(err))
	}
	if _, err := rawClient.PasskeyRegisterFinish(ctx, sessionRequest(&motherbasev1.PasskeyRegisterFinishRequest{
		ChallengeId: "x", CredentialJson: "{}",
	}, adminPair)); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("PasskeyRegisterFinish(perimeter) code = %v, want FailedPrecondition", connect.CodeOf(err))
	}

	// Act/Assert: cookie sessions are ignored in perimeter mode, bearer tokens still work
	r, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://internal.example.com/", http.NoBody)
	r.Header.Set("Cookie", adminPair)
	if p, err := env.svc.AuthenticateRequest(ctx, r); err != nil || p.IsAuthenticated() {
		t.Errorf("cookie session in perimeter mode = %+v, %v, want anonymous", p, err)
	}
	r, _ = http.NewRequestWithContext(ctx, http.MethodGet, "http://internal.example.com/", http.NoBody)
	r.Header.Set("Cookie", adminPair)
	r.Header.Set("Authorization", "Bearer "+tokenResp.Msg.Secret)
	if p, err := env.svc.AuthenticateRequest(ctx, r); err != nil || p.Kind != principal.KindAPIToken || p.TokenID == "" {
		t.Errorf("bearer in perimeter mode = %+v, %v, want api token", p, err)
	}
}
