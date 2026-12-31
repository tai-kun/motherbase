package auth_test

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"

	motherbasev1 "github.com/tai-kun/motherbase/gen/go/motherbase/v1"
	"github.com/tai-kun/motherbase/internal/auth"
	"github.com/tai-kun/motherbase/internal/configspec"
	"github.com/tai-kun/motherbase/internal/principal"
)

type fakeOIDC struct {
	server *httptest.Server
	key    *rsa.PrivateKey
	kid    string

	mu                sync.Mutex
	expectedChallenge string
	expectedNonce     string
	expectedClientID  string
	expectedSecret    string
	claims            map[string]any
	idTokenOverride   string
	tokenStatus       int
	tokenCalls        int
	discoveryCalls    int
	lastVerifier      string
}

func newFakeOIDC(t *testing.T) *fakeOIDC {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa.GenerateKey() error = %v", err)
	}
	fake := &fakeOIDC{key: key, kid: "oidc-key"}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		fake.mu.Lock()
		fake.discoveryCalls++
		fake.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                                fake.server.URL,
			"authorization_endpoint":                fake.server.URL + "/authorize",
			"token_endpoint":                        fake.server.URL + "/token",
			"jwks_uri":                              fake.server.URL + "/keys",
			"response_types_supported":              []string{"code"},
			"subject_types_supported":               []string{"public"},
			"id_token_signing_alg_values_supported": []string{"RS256"},
			"scopes_supported":                      []string{"openid", "profile", "email"},
		})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, _ *http.Request) {
		n := base64.RawURLEncoding.EncodeToString(key.N.Bytes())
		e := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes())
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]string{{
				"kty": "RSA", "kid": fake.kid, "use": "sig", "alg": "RS256", "n": n, "e": e,
			}},
		})
	})
	mux.HandleFunc("/token", fake.handleToken)
	fake.server = httptest.NewServer(mux)
	t.Cleanup(fake.server.Close)
	return fake
}

func (f *fakeOIDC) handleToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "form", http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.tokenCalls++
	challenge := f.expectedChallenge
	nonce := f.expectedNonce
	clientID := f.expectedClientID
	secret := f.expectedSecret
	claimsCopy := make(map[string]any, len(f.claims))
	for k, v := range f.claims {
		claimsCopy[k] = v
	}
	override := f.idTokenOverride
	status := f.tokenStatus
	f.mu.Unlock()

	reqClientID, reqSecret, hasBasic := r.BasicAuth()
	if !hasBasic {
		reqClientID = r.PostForm.Get("client_id")
		reqSecret = r.PostForm.Get("client_secret")
	}
	if clientID != "" && (reqClientID != clientID || reqSecret != secret) {
		http.Error(w, "invalid client", http.StatusUnauthorized)
		return
	}
	if r.PostForm.Get("grant_type") != "authorization_code" || r.PostForm.Get("code") != "auth-code" {
		http.Error(w, "invalid grant", http.StatusBadRequest)
		return
	}
	verifier := r.PostForm.Get("code_verifier")
	sum := sha256.Sum256([]byte(verifier))
	if challenge != "" && base64.RawURLEncoding.EncodeToString(sum[:]) != challenge {
		http.Error(w, "invalid pkce", http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.lastVerifier = verifier
	f.mu.Unlock()
	if status != 0 && status != http.StatusOK {
		http.Error(w, "token error", status)
		return
	}
	token := override
	if token == "" {
		if _, ok := claimsCopy["iss"]; !ok {
			claimsCopy["iss"] = f.server.URL
		}
		if _, ok := claimsCopy["aud"]; !ok {
			claimsCopy["aud"] = clientID
		}
		if _, ok := claimsCopy["exp"]; !ok {
			claimsCopy["exp"] = time.Now().Add(time.Hour).Unix()
		}
		if _, ok := claimsCopy["iat"]; !ok {
			claimsCopy["iat"] = time.Now().Unix()
		}
		if _, ok := claimsCopy["nonce"]; !ok {
			claimsCopy["nonce"] = nonce
		}
		token = signJWTForServer(f.key, f.kid, claimsCopy)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token": "access-token",
		"token_type":   "Bearer",
		"expires_in":   3600,
		"id_token":     token,
	})
}

func signJWTForServer(key *rsa.PrivateKey, kid string, claims map[string]any) string {
	headerJSON, err := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": kid})
	if err != nil {
		panic(err)
	}
	payloadJSON, err := json.Marshal(claims)
	if err != nil {
		panic(err)
	}
	signingInput := base64.RawURLEncoding.EncodeToString(headerJSON) + "." + base64.RawURLEncoding.EncodeToString(payloadJSON)
	digest := sha256.Sum256([]byte(signingInput))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		panic(err)
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(signature)
}

func (f *fakeOIDC) configure(clientID, secret, challenge, nonce string, claims map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.expectedClientID = clientID
	f.expectedSecret = secret
	f.expectedChallenge = challenge
	f.expectedNonce = nonce
	f.claims = claims
	f.idTokenOverride = ""
	f.tokenStatus = 0
}

func (f *fakeOIDC) setOverride(token string, status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.idTokenOverride = token
	f.tokenStatus = status
}

func (f *fakeOIDC) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tokenCalls
}

func (f *fakeOIDC) discoveries() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.discoveryCalls
}

func oidcSpec(issuer string) *configspec.Spec {
	return &configspec.Spec{
		Auth: configspec.AuthSpec{
			Mode: "builtin",
			Builtin: configspec.BuiltinAuth{
				PasswordEnabled: true,
				OIDC: configspec.OIDC{
					Enabled:              true,
					IssuerURL:            issuer,
					ClientID:             "mb-client",
					ClientSecretRef:      "OIDC_SECRET",
					RedirectURL:          "https://app.example.com/auth/oidc/callback",
					AllowedEmails:        []string{"admin@example.com"},
					RequireEmailVerified: true,
				},
			},
		},
	}
}

type oidcFlow struct {
	authURL    *url.URL
	state      string
	nonce      string
	flowCookie *http.Cookie
}

func cookiesFromHeader(header http.Header) []*http.Cookie {
	response := &http.Response{Header: header}
	return response.Cookies()
}

func findCookie(cookies []*http.Cookie, name string) *http.Cookie {
	for _, cookie := range cookies {
		if cookie.Name == name {
			return cookie
		}
	}
	return nil
}

func startOIDCFlow(t *testing.T, env *authEnv, redirectTo string) oidcFlow {
	t.Helper()
	resp, err := env.client.OIDCLoginURL(context.Background(), connect.NewRequest(&motherbasev1.OIDCLoginURLRequest{RedirectTo: redirectTo}))
	if err != nil {
		t.Fatalf("OIDCLoginURL() error = %v", err)
	}
	parsed, err := url.Parse(resp.Msg.Url)
	if err != nil {
		t.Fatalf("parse OIDC URL %q: %v", resp.Msg.Url, err)
	}
	flowCookieName := auth.OIDCFlowCookieName
	flowCookiePath := "/auth/oidc/callback"
	if env.secureCookies {
		flowCookieName = auth.SecureOIDCFlowCookieName
		flowCookiePath = "/"
	}
	flowCookie := findCookie(cookiesFromHeader(resp.Header()), flowCookieName)
	if flowCookie == nil || flowCookie.Value == "" {
		t.Fatalf("OIDCLoginURL() did not set %s cookie: %v", flowCookieName, resp.Header())
	}
	if !flowCookie.HttpOnly || flowCookie.SameSite != http.SameSiteLaxMode || flowCookie.Path != flowCookiePath ||
		flowCookie.MaxAge != 600 || flowCookie.Secure != env.secureCookies {
		t.Fatalf("flow cookie = %+v", flowCookie)
	}
	return oidcFlow{authURL: parsed, state: parsed.Query().Get("state"), nonce: parsed.Query().Get("nonce"), flowCookie: flowCookie}
}

func oidcCallback(env *authEnv, state string, flowCookie *http.Cookie, code string, extra url.Values) *httptest.ResponseRecorder {
	query := url.Values{
		"state": {state},
		"code":  {code},
	}
	for k, values := range extra {
		query[k] = values
	}
	req := httptest.NewRequest(http.MethodGet, "https://app.example.com/auth/oidc/callback?"+query.Encode(), http.NoBody)
	if flowCookie != nil {
		req.AddCookie(&http.Cookie{Name: flowCookie.Name, Value: flowCookie.Value})
	}
	recorder := httptest.NewRecorder()
	env.svc.HandleOIDCCallback(recorder, req)
	return recorder
}

func callbackFlow(env *authEnv, flow oidcFlow, code string, extra url.Values) *httptest.ResponseRecorder {
	return oidcCallback(env, flow.state, flow.flowCookie, code, extra)
}

func requireFlowCleared(t *testing.T, recorder *httptest.ResponseRecorder) {
	t.Helper()
	if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	cookies := cookiesFromHeader(recorder.Header())
	cookie := findCookie(cookies, auth.OIDCFlowCookieName)
	expectedPath := "/auth/oidc/callback"
	if cookie == nil {
		cookie = findCookie(cookies, auth.SecureOIDCFlowCookieName)
		expectedPath = "/"
	}
	if cookie == nil || cookie.MaxAge >= 0 || cookie.Value != "" || cookie.Path != expectedPath {
		t.Errorf("flow clear cookie = %+v, want MaxAge<0 empty", cookie)
	}
}

func TestOIDCFullFlowAdminAndStableProvisioning(t *testing.T) {
	// Arrange
	fake := newFakeOIDC(t)
	env := newAuthEnv(t, func(opts *auth.Options, _ *configspec.Spec) {
		opts.SecretResolver = mapSecretResolver{"OIDC_SECRET": "s3cret"}
	})
	spec := oidcSpec(fake.server.URL)
	spec.Auth.Builtin.OIDC.RoleMappings = []configspec.RoleMapping{{Email: "admin@example.com", Role: "admin"}}
	env.setSpec(spec)
	flow := startOIDCFlow(t, env, "/dashboard?tab=1")

	// Assert login URL
	query := flow.authURL.Query()
	if flow.authURL.Path != "/authorize" {
		t.Errorf("authorize path = %q", flow.authURL.Path)
	}
	if query.Get("client_id") != "mb-client" || query.Get("response_type") != "code" ||
		query.Get("redirect_uri") != "https://app.example.com/auth/oidc/callback" {
		t.Errorf("authorize query = %v", query)
	}
	scope := query.Get("scope")
	for _, expected := range []string{"openid", "profile", "email"} {
		if !strings.Contains(" "+scope+" ", " "+expected+" ") {
			t.Errorf("scope %q missing %q", scope, expected)
		}
	}
	if flow.state == "" || flow.nonce == "" || query.Get("code_challenge") == "" || query.Get("code_challenge_method") != "S256" {
		t.Errorf("PKCE/state/nonce query = %v", query)
	}
	if strings.Contains(flow.authURL.String(), "dashboard") {
		t.Error("redirect_to must not be passed to the provider URL")
	}
	fake.configure("mb-client", "s3cret", query.Get("code_challenge"), flow.nonce, map[string]any{
		"sub":                "sub-admin",
		"email":              "admin@example.com",
		"email_verified":     true,
		"preferred_username": "Alice",
	})

	// Act: callback
	recorder := callbackFlow(env, flow, "auth-code", nil)

	// Assert callback response and session
	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("callback status = %d, want 303; body=%s", recorder.Code, recorder.Body.String())
	}
	if location := recorder.Header().Get("Location"); location != "/dashboard?tab=1" {
		t.Errorf("Location = %q, want /dashboard?tab=1", location)
	}
	requireFlowCleared(t, recorder)
	cookies := cookiesFromHeader(recorder.Header())
	cookie := findCookie(cookies, auth.CookieName)
	if cookie == nil || cookie.Value == "" || !cookie.HttpOnly || cookie.Path != "/" || cookie.SameSite != http.SameSiteLaxMode {
		t.Errorf("cookie = %+v", cookies)
	}
	user, err := env.st.UserByUsername(context.Background(), "alice")
	if err != nil {
		t.Fatalf("UserByUsername() error = %v", err)
	}
	if user.Email != "admin@example.com" || user.Role != principal.RoleAdmin || user.PasswordHash != "" {
		t.Errorf("provisioned user = %+v", user)
	}
	if user.AuthIssuer != fake.server.URL || user.AuthSubject != "sub-admin" {
		t.Errorf("provisioned identity = %q %q", user.AuthIssuer, user.AuthSubject)
	}
	request, _ := http.NewRequest(http.MethodGet, "http://internal.example.com/", http.NoBody)
	request.AddCookie(&http.Cookie{Name: cookie.Name, Value: cookie.Value})
	p, err := env.svc.AuthenticateRequest(context.Background(), request)
	if err != nil || p.Kind != principal.KindSession || p.Username != "alice" || p.Role != principal.RoleAdmin {
		t.Errorf("OIDC session principal = %+v, %v", p, err)
	}
	if fake.calls() != 1 {
		t.Errorf("token calls = %d, want 1", fake.calls())
	}
	fake.mu.Lock()
	verifier := fake.lastVerifier
	fake.mu.Unlock()
	if verifier == "" {
		t.Error("token request did not include PKCE verifier")
	}

	// Act: replay state
	replay := callbackFlow(env, flow, "auth-code", nil)
	// Assert
	if replay.Code != http.StatusBadRequest {
		t.Errorf("replay status = %d, want 400", replay.Code)
	}
	if replay.Header().Get("Location") != "" || findCookie(cookiesFromHeader(replay.Header()), auth.CookieName) != nil {
		t.Errorf("replay set redirect/session cookie: %v", replay.Header())
	}
	requireFlowCleared(t, replay)

	// Act: second login provisions the same user
	flow2 := startOIDCFlow(t, env, "")
	fake.configure("mb-client", "s3cret", flow2.authURL.Query().Get("code_challenge"), flow2.nonce, map[string]any{
		"sub":                "sub-admin",
		"email":              "admin@example.com",
		"email_verified":     true,
		"preferred_username": "Alice",
	})
	second := callbackFlow(env, flow2, "auth-code", nil)
	// Assert
	if second.Code != http.StatusSeeOther || second.Header().Get("Location") != "/" {
		t.Fatalf("second callback status=%d location=%q body=%s", second.Code, second.Header().Get("Location"), second.Body.String())
	}
	count, err := env.st.CountUsers(context.Background())
	if err != nil || count != 1 {
		t.Errorf("CountUsers() = %d, %v, want 1", count, err)
	}
	if got := fake.discoveries(); got != 1 {
		t.Errorf("discovery calls = %d, want 1 (provider cached)", got)
	}
}

func TestOIDCViewerAndClaims(t *testing.T) {
	// Arrange
	fake := newFakeOIDC(t)
	env := newAuthEnv(t, func(opts *auth.Options, _ *configspec.Spec) {
		opts.SecretResolver = mapSecretResolver{"OIDC_SECRET": "s3cret"}
	})
	spec := oidcSpec(fake.server.URL)
	spec.Auth.Builtin.OIDC.AllowedEmails = nil
	env.setSpec(spec)

	// Act: viewer via verified email
	flow := startOIDCFlow(t, env, "/home")
	fake.configure("mb-client", "s3cret", flow.authURL.Query().Get("code_challenge"), flow.nonce, map[string]any{
		"sub":                "sub-viewer",
		"email":              "viewer@example.com",
		"email_verified":     true,
		"preferred_username": "Viewer One",
	})
	recorder := callbackFlow(env, flow, "auth-code", nil)

	// Assert
	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("callback status = %d body=%s", recorder.Code, recorder.Body.String())
	}
	viewer, err := env.st.UserByUsername(context.Background(), "viewer-one")
	if err != nil {
		t.Fatalf("UserByUsername() error = %v", err)
	}
	if viewer.Role != principal.RoleViewer || viewer.Email != "viewer@example.com" {
		t.Errorf("viewer = %+v", viewer)
	}

	// Act: username fallback from email local part
	flow = startOIDCFlow(t, env, "")
	fake.configure("mb-client", "s3cret", flow.authURL.Query().Get("code_challenge"), flow.nonce, map[string]any{
		"sub":            "sub-fallback",
		"email":          "Fallback.User+tag@example.com",
		"email_verified": true,
	})
	recorder = callbackFlow(env, flow, "auth-code", nil)

	// Assert
	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("fallback callback status = %d body=%s", recorder.Code, recorder.Body.String())
	}
	if _, err := env.st.UserByUsername(context.Background(), "fallback.user-tag"); err != nil {
		t.Errorf("fallback username lookup error = %v", err)
	}

	// Act: username fallback to sub when email absent (require_email_verified=false)
	spec.Auth.Builtin.OIDC.RequireEmailVerified = false
	env.setSpec(spec)
	flow = startOIDCFlow(t, env, "")
	fake.configure("mb-client", "s3cret", flow.authURL.Query().Get("code_challenge"), flow.nonce, map[string]any{
		"sub": "sub-only-123",
	})
	recorder = callbackFlow(env, flow, "auth-code", nil)

	// Assert
	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("sub-only callback status = %d body=%s", recorder.Code, recorder.Body.String())
	}
	if _, err := env.st.UserByUsername(context.Background(), "sub-only-123"); err != nil {
		t.Errorf("sub username lookup error = %v", err)
	}
}

func TestOIDCTakeoverPreventionAndRoleMappings(t *testing.T) {
	fake := newFakeOIDC(t)
	newEnv := func(t *testing.T) *authEnv {
		t.Helper()
		env := newAuthEnv(t, func(opts *auth.Options, _ *configspec.Spec) {
			opts.SecretResolver = mapSecretResolver{"OIDC_SECRET": "s3cret"}
		})
		env.setSpec(oidcSpec(fake.server.URL))
		return env
	}
	login := func(t *testing.T, env *authEnv, claims map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		flow := startOIDCFlow(t, env, "/")
		fake.configure("mb-client", "s3cret", flow.authURL.Query().Get("code_challenge"), flow.nonce, claims)
		return callbackFlow(env, flow, "auth-code", nil)
	}

	t.Run("bootstrap admin with empty email is not taken over", func(t *testing.T) {
		env := newEnv(t)
		admin, _ := env.setupAdmin()
		spec := oidcSpec(fake.server.URL)
		spec.Auth.Builtin.OIDC.AllowedEmails = nil
		env.setSpec(spec)
		recorder := login(t, env, map[string]any{
			"sub":                "sub-attacker",
			"email":              "attacker@example.com",
			"email_verified":     true,
			"preferred_username": "admin",
		})
		if recorder.Code != http.StatusSeeOther {
			t.Fatalf("callback status = %d body=%s", recorder.Code, recorder.Body.String())
		}
		session := findCookie(cookiesFromHeader(recorder.Header()), auth.CookieName)
		if session == nil {
			t.Fatal("missing session cookie")
		}
		r := httptest.NewRequest(http.MethodGet, "http://internal.example.com/", http.NoBody)
		r.AddCookie(&http.Cookie{Name: session.Name, Value: session.Value})
		p, err := env.svc.AuthenticateRequest(context.Background(), r)
		if err != nil || p.Kind != principal.KindSession {
			t.Fatalf("AuthenticateRequest() = %+v, %v", p, err)
		}
		if p.UserID == admin.Id || p.Username == "admin" || p.Role != principal.RoleViewer {
			t.Fatalf("OIDC login took over local admin principal = %+v", p)
		}
		storedAdmin, err := env.st.UserByID(context.Background(), admin.Id)
		if err != nil || storedAdmin.Role != principal.RoleAdmin || storedAdmin.Email != "" ||
			storedAdmin.AuthIssuer != "" || storedAdmin.AuthSubject != "" {
			t.Fatalf("local admin mutated = %+v, %v", storedAdmin, err)
		}
		oidcUser, err := env.st.UserByOIDCSubject(context.Background(), fake.server.URL, "sub-attacker")
		if err != nil || oidcUser.ID == admin.Id {
			t.Fatalf("OIDC user = %+v, %v", oidcUser, err)
		}
	})

	t.Run("same email different subject creates distinct user", func(t *testing.T) {
		env := newEnv(t)
		spec := oidcSpec(fake.server.URL)
		spec.Auth.Builtin.OIDC.AllowedEmails = nil
		env.setSpec(spec)
		first := login(t, env, map[string]any{
			"sub": "sub-a", "email": "shared@example.com", "email_verified": true, "preferred_username": "alice",
		})
		second := login(t, env, map[string]any{
			"sub": "sub-b", "email": "shared@example.com", "email_verified": true, "preferred_username": "alice",
		})
		if first.Code != http.StatusSeeOther || second.Code != http.StatusSeeOther {
			t.Fatalf("callback codes = %d, %d", first.Code, second.Code)
		}
		userA, err := env.st.UserByOIDCSubject(context.Background(), fake.server.URL, "sub-a")
		if err != nil {
			t.Fatalf("UserByOIDCSubject(sub-a) error = %v", err)
		}
		userB, err := env.st.UserByOIDCSubject(context.Background(), fake.server.URL, "sub-b")
		if err != nil {
			t.Fatalf("UserByOIDCSubject(sub-b) error = %v", err)
		}
		if userA.ID == userB.ID || userA.Username == userB.Username {
			t.Fatalf("distinct subjects shared account: %+v vs %+v", userA, userB)
		}
	})

	t.Run("subject mapping updates role on subsequent login", func(t *testing.T) {
		env := newEnv(t)
		spec := oidcSpec(fake.server.URL)
		spec.Auth.Builtin.OIDC.AllowedEmails = nil
		spec.Auth.Builtin.OIDC.RoleMappings = []configspec.RoleMapping{{Subject: "sub-role", Role: "operator"}}
		env.setSpec(spec)
		first := login(t, env, map[string]any{
			"sub": "sub-role", "email": "role@example.com", "email_verified": true, "preferred_username": "role",
		})
		if first.Code != http.StatusSeeOther {
			t.Fatalf("first callback status = %d body=%s", first.Code, first.Body.String())
		}
		user, err := env.st.UserByOIDCSubject(context.Background(), fake.server.URL, "sub-role")
		if err != nil || user.Role != principal.RoleOperator {
			t.Fatalf("mapped operator = %+v, %v", user, err)
		}
		spec.Auth.Builtin.OIDC.RoleMappings = []configspec.RoleMapping{{Subject: "sub-role", Role: "viewer"}}
		env.setSpec(spec)
		second := login(t, env, map[string]any{
			"sub": "sub-role", "email": "role@example.com", "email_verified": true, "preferred_username": "role",
		})
		if second.Code != http.StatusSeeOther {
			t.Fatalf("second callback status = %d body=%s", second.Code, second.Body.String())
		}
		user, err = env.st.UserByOIDCSubject(context.Background(), fake.server.URL, "sub-role")
		if err != nil || user.Role != principal.RoleViewer {
			t.Fatalf("updated viewer = %+v, %v", user, err)
		}
		third := login(t, env, map[string]any{
			"sub": "sub-unmapped", "email": "other@example.com", "email_verified": true, "preferred_username": "other",
		})
		if third.Code != http.StatusUnauthorized {
			t.Fatalf("unmapped with role mappings status = %d, want 401", third.Code)
		}
	})

	t.Run("verified email mapping and email change update", func(t *testing.T) {
		env := newEnv(t)
		spec := oidcSpec(fake.server.URL)
		spec.Auth.Builtin.OIDC.AllowedEmails = nil
		spec.Auth.Builtin.OIDC.RoleMappings = []configspec.RoleMapping{{Email: "ops@example.com", Role: "operator"}}
		env.setSpec(spec)
		first := login(t, env, map[string]any{
			"sub": "sub-email-map", "email": "ops@example.com", "email_verified": true, "preferred_username": "ops",
		})
		if first.Code != http.StatusSeeOther {
			t.Fatalf("first callback status = %d body=%s", first.Code, first.Body.String())
		}
		user, err := env.st.UserByOIDCSubject(context.Background(), fake.server.URL, "sub-email-map")
		if err != nil || user.Role != principal.RoleOperator {
			t.Fatalf("mapped user = %+v, %v", user, err)
		}
		spec.Auth.Builtin.OIDC.RoleMappings = []configspec.RoleMapping{{Email: "new@example.com", Role: "admin"}}
		env.setSpec(spec)
		second := login(t, env, map[string]any{
			"sub": "sub-email-map", "email": "new@example.com", "email_verified": true, "preferred_username": "ops",
		})
		if second.Code != http.StatusSeeOther {
			t.Fatalf("second callback status = %d body=%s", second.Code, second.Body.String())
		}
		user, err = env.st.UserByOIDCSubject(context.Background(), fake.server.URL, "sub-email-map")
		if err != nil || user.Email != "new@example.com" || user.Role != principal.RoleAdmin {
			t.Fatalf("updated user = %+v, %v", user, err)
		}
	})

	t.Run("login mapping matches preferred or existing username without linking", func(t *testing.T) {
		env := newEnv(t)
		spec := oidcSpec(fake.server.URL)
		spec.Auth.Builtin.OIDC.AllowedEmails = nil
		spec.Auth.Builtin.OIDC.RoleMappings = []configspec.RoleMapping{{Login: "alice", Role: "operator"}}
		env.setSpec(spec)
		first := login(t, env, map[string]any{
			"sub": "sub-login", "email": "alice@example.com", "email_verified": true, "preferred_username": "Alice",
		})
		if first.Code != http.StatusSeeOther {
			t.Fatalf("first callback status = %d body=%s", first.Code, first.Body.String())
		}
		user, err := env.st.UserByOIDCSubject(context.Background(), fake.server.URL, "sub-login")
		if err != nil || user.Role != principal.RoleOperator {
			t.Fatalf("login mapped user = %+v, %v", user, err)
		}
		second := login(t, env, map[string]any{
			"sub": "sub-login", "email": "alice@example.com", "email_verified": true, "preferred_username": "renamed",
		})
		if second.Code != http.StatusSeeOther {
			t.Fatalf("second callback status = %d body=%s", second.Code, second.Body.String())
		}
		user, err = env.st.UserByOIDCSubject(context.Background(), fake.server.URL, "sub-login")
		if err != nil || user.Username != "alice" || user.Role != principal.RoleOperator {
			t.Fatalf("existing username mapping user = %+v, %v", user, err)
		}
	})

	t.Run("unverified email is rejected when required and not privileged when optional", func(t *testing.T) {
		env := newEnv(t)
		spec := oidcSpec(fake.server.URL)
		spec.Auth.Builtin.OIDC.AllowedEmails = nil
		env.setSpec(spec)
		required := login(t, env, map[string]any{
			"sub": "sub-unverified", "email": "unverified@example.com", "email_verified": false, "preferred_username": "u",
		})
		if required.Code != http.StatusUnauthorized {
			t.Fatalf("required verified status = %d, want 401", required.Code)
		}
		spec.Auth.Builtin.OIDC.RequireEmailVerified = false
		spec.Auth.Builtin.OIDC.RoleMappings = []configspec.RoleMapping{{Email: "unverified@example.com", Role: "admin"}}
		env.setSpec(spec)
		unmapped := login(t, env, map[string]any{
			"sub": "sub-unverified", "email": "unverified@example.com", "email_verified": false, "preferred_username": "u",
		})
		if unmapped.Code != http.StatusUnauthorized {
			t.Fatalf("unverified email mapping status = %d, want 401", unmapped.Code)
		}
		spec.Auth.Builtin.OIDC.RoleMappings = []configspec.RoleMapping{{Subject: "sub-unverified", Role: "viewer"}}
		env.setSpec(spec)
		allowed := login(t, env, map[string]any{
			"sub": "sub-unverified", "email": "unverified@example.com", "email_verified": false, "preferred_username": "u",
		})
		if allowed.Code != http.StatusSeeOther {
			t.Fatalf("optional verified status = %d body=%s", allowed.Code, allowed.Body.String())
		}
	})

	t.Run("empty email is rejected when email verification is required", func(t *testing.T) {
		// Arrange
		env := newEnv(t)
		spec := oidcSpec(fake.server.URL)
		spec.Auth.Builtin.OIDC.AllowedEmails = nil
		spec.Auth.Builtin.OIDC.RequireEmailVerified = true
		spec.Auth.Builtin.OIDC.RoleMappings = []configspec.RoleMapping{{Subject: "sub-empty-email", Role: "viewer"}}
		env.setSpec(spec)

		// Act
		rec := login(t, env, map[string]any{
			"sub": "sub-empty-email", "email": "", "email_verified": true, "preferred_username": "noemail",
		})

		// Assert
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("empty email with RequireEmailVerified status = %d, want 401; body=%s", rec.Code, rec.Body.String())
		}
	})

	// Act: legacy allowed_emails grants viewer, not admin, without explicit role mapping
	legacyEnv := newAuthEnv(t, func(opts *auth.Options, _ *configspec.Spec) {
		opts.SecretResolver = mapSecretResolver{"OIDC_SECRET": "s3cret"}
	})
	legacyEnv.setSpec(oidcSpec(fake.server.URL))
	legacyFlow := startOIDCFlow(t, legacyEnv, "/")
	fake.configure("mb-client", "s3cret", legacyFlow.authURL.Query().Get("code_challenge"), legacyFlow.nonce, map[string]any{
		"sub":                "sub-legacy-admin",
		"email":              "admin@example.com",
		"email_verified":     true,
		"preferred_username": "legacy",
	})
	legacyRecorder := callbackFlow(legacyEnv, legacyFlow, "auth-code", nil)
	if legacyRecorder.Code != http.StatusSeeOther {
		t.Fatalf("legacy callback status = %d body=%s", legacyRecorder.Code, legacyRecorder.Body.String())
	}
	legacyUser, err := legacyEnv.st.UserByOIDCSubject(context.Background(), fake.server.URL, "sub-legacy-admin")
	if err != nil {
		t.Fatalf("UserByOIDCSubject() error = %v", err)
	}
	if legacyUser.Role != principal.RoleViewer {
		t.Fatalf("legacy allowed_emails role = %q, want viewer", legacyUser.Role)
	}

	t.Run("missing subject rejected", func(t *testing.T) {
		env := newEnv(t)
		spec := oidcSpec(fake.server.URL)
		spec.Auth.Builtin.OIDC.AllowedEmails = nil
		env.setSpec(spec)
		recorder := login(t, env, map[string]any{
			"email": "nosub@example.com", "email_verified": true, "preferred_username": "nosub",
		})
		if recorder.Code != http.StatusUnauthorized {
			t.Fatalf("missing subject status = %d, want 401", recorder.Code)
		}
	})
}

func TestOIDCLoginCSRFAndBoundedCaches(t *testing.T) {
	fake := newFakeOIDC(t)
	env := newAuthEnv(t, func(opts *auth.Options, _ *configspec.Spec) {
		opts.SecretResolver = mapSecretResolver{"OIDC_SECRET": "s3cret"}
	})
	env.setSpec(oidcSpec(fake.server.URL))
	flow := startOIDCFlow(t, env, "/")
	fake.configure("mb-client", "s3cret", flow.authURL.Query().Get("code_challenge"), flow.nonce, map[string]any{
		"sub": "sub-csrf", "email": "admin@example.com", "email_verified": true, "preferred_username": "csrf",
	})

	// Act: callback without flow cookie must fail without consuming state
	missing := oidcCallback(env, flow.state, nil, "auth-code", nil)
	if missing.Code != http.StatusBadRequest {
		t.Fatalf("missing flow cookie status = %d, want 400", missing.Code)
	}
	requireFlowCleared(t, missing)
	if fake.calls() != 0 {
		t.Fatalf("missing flow cookie reached token endpoint: calls=%d", fake.calls())
	}
	// Act: foreign signed flow cookie for another state must fail
	other := startOIDCFlow(t, env, "/")
	foreign := oidcCallback(env, flow.state, other.flowCookie, "auth-code", nil)
	if foreign.Code != http.StatusBadRequest {
		t.Fatalf("foreign flow cookie status = %d, want 400", foreign.Code)
	}
	// Act: tampered flow cookie must fail
	tamperedCookie := *flow.flowCookie
	tamperedCookie.Value = flow.flowCookie.Value + "x"
	tampered := oidcCallback(env, flow.state, &tamperedCookie, "auth-code", nil)
	if tampered.Code != http.StatusBadRequest {
		t.Fatalf("tampered flow cookie status = %d, want 400", tampered.Code)
	}

	// Act: valid cookie still succeeds because rejected callbacks did not consume state
	valid := callbackFlow(env, flow, "auth-code", nil)
	if valid.Code != http.StatusSeeOther {
		t.Fatalf("valid callback after CSRF failures status = %d body=%s", valid.Code, valid.Body.String())
	}
	requireFlowCleared(t, valid)

	// Act: auth state cache is bounded and evicts the oldest flow on overflow
	discoveriesBefore := fake.discoveries()
	cacheEnv := newAuthEnv(t, func(opts *auth.Options, _ *configspec.Spec) {
		opts.SecretResolver = mapSecretResolver{"OIDC_SECRET": "s3cret"}
	})
	cacheEnv.setSpec(oidcSpec(fake.server.URL))
	firstFlow := startOIDCFlow(t, cacheEnv, "/first")
	for i := 0; i < 1023; i++ {
		if _, err := cacheEnv.client.OIDCLoginURL(context.Background(), connect.NewRequest(&motherbasev1.OIDCLoginURLRequest{})); err != nil {
			t.Fatalf("OIDCLoginURL(%d) error = %v", i, err)
		}
	}
	newFlow := startOIDCFlow(t, cacheEnv, "/second")
	fake.configure("mb-client", "s3cret", firstFlow.authURL.Query().Get("code_challenge"), firstFlow.nonce, map[string]any{
		"sub": "sub-evicted", "email": "admin@example.com", "email_verified": true, "preferred_username": "evicted",
	})
	evicted := callbackFlow(cacheEnv, firstFlow, "auth-code", nil)
	if evicted.Code != http.StatusBadRequest {
		t.Fatalf("evicted flow callback status = %d, want 400; body=%s", evicted.Code, evicted.Body.String())
	}
	fake.configure("mb-client", "s3cret", newFlow.authURL.Query().Get("code_challenge"), newFlow.nonce, map[string]any{
		"sub": "sub-newest", "email": "admin@example.com", "email_verified": true, "preferred_username": "newest",
	})
	accepted := callbackFlow(cacheEnv, newFlow, "auth-code", nil)
	if accepted.Code != http.StatusSeeOther {
		t.Fatalf("new flow callback status = %d, want 303; body=%s", accepted.Code, accepted.Body.String())
	}
	cacheEnv.advance(oidcStateTTLForTest + time.Minute)
	if _, err := cacheEnv.client.OIDCLoginURL(context.Background(), connect.NewRequest(&motherbasev1.OIDCLoginURLRequest{})); err != nil {
		t.Fatalf("OIDCLoginURL(after expiry) error = %v", err)
	}
	if got := fake.discoveries(); got != discoveriesBefore+1 {
		t.Fatalf("discovery calls = %d, want %d", got, discoveriesBefore+1)
	}
}

const oidcStateTTLForTest = 10 * time.Minute

func TestOIDCSecureFlowCookie(t *testing.T) {
	fake := newFakeOIDC(t)
	env := newAuthEnv(t, func(opts *auth.Options, _ *configspec.Spec) {
		opts.SecretResolver = mapSecretResolver{"OIDC_SECRET": "s3cret"}
		opts.SecureCookies = true
	})
	spec := oidcSpec(fake.server.URL)
	spec.Auth.Builtin.OIDC.AllowedEmails = nil
	env.setSpec(spec)

	flow := startOIDCFlow(t, env, "/")
	fake.configure("mb-client", "s3cret", flow.authURL.Query().Get("code_challenge"), flow.nonce, map[string]any{
		"sub": "sub-secure", "email": "secure@example.com", "email_verified": true, "preferred_username": "secure",
	})
	recorder := callbackFlow(env, flow, "auth-code", nil)
	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("secure callback status = %d body=%s", recorder.Code, recorder.Body.String())
	}
	requireFlowCleared(t, recorder)
	session := findCookie(cookiesFromHeader(recorder.Header()), auth.SecureCookieName)
	if session == nil || !session.Secure || session.Path != "/" || session.Domain != "" {
		t.Fatalf("secure session cookie = %+v", session)
	}
}

func TestOIDCFailuresAndValidation(t *testing.T) {
	fake := newFakeOIDC(t)
	env := newAuthEnv(t, func(opts *auth.Options, _ *configspec.Spec) {
		opts.SecretResolver = mapSecretResolver{"OIDC_SECRET": "s3cret"}
	})
	env.setSpec(oidcSpec(fake.server.URL))

	runFlow := func(t *testing.T, claims map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		flow := startOIDCFlow(t, env, "/")
		fake.configure("mb-client", "s3cret", flow.authURL.Query().Get("code_challenge"), flow.nonce, claims)
		return callbackFlow(env, flow, "auth-code", nil)
	}
	assertUnauthorized := func(t *testing.T, recorder *httptest.ResponseRecorder) {
		t.Helper()
		if recorder.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401; body=%s", recorder.Code, recorder.Body.String())
		}
		if recorder.Header().Get("Location") != "" || findCookie(cookiesFromHeader(recorder.Header()), auth.CookieName) != nil {
			t.Errorf("failed callback set redirect/session cookie: %v", recorder.Header())
		}
		requireFlowCleared(t, recorder)
	}

	t.Run("disallowed email", func(t *testing.T) {
		assertUnauthorized(t, runFlow(t, map[string]any{
			"sub": "s", "email": "intruder@example.com", "email_verified": true,
		}))
	})
	t.Run("unverified email", func(t *testing.T) {
		assertUnauthorized(t, runFlow(t, map[string]any{
			"sub": "s", "email": "admin@example.com", "email_verified": false,
		}))
	})
	t.Run("missing email when allowlist configured", func(t *testing.T) {
		assertUnauthorized(t, runFlow(t, map[string]any{"sub": "s"}))
	})
	t.Run("missing subject", func(t *testing.T) {
		assertUnauthorized(t, runFlow(t, map[string]any{
			"email": "admin@example.com", "email_verified": true,
		}))
	})
	t.Run("wrong nonce", func(t *testing.T) {
		flow := startOIDCFlow(t, env, "/")
		fake.configure("mb-client", "s3cret", flow.authURL.Query().Get("code_challenge"), flow.nonce, map[string]any{
			"sub": "s", "email": "admin@example.com", "email_verified": true, "nonce": "wrong-nonce",
		})
		assertUnauthorized(t, callbackFlow(env, flow, "auth-code", nil))
	})
	t.Run("bad id_token", func(t *testing.T) {
		flow := startOIDCFlow(t, env, "/")
		fake.configure("mb-client", "s3cret", flow.authURL.Query().Get("code_challenge"), flow.nonce, map[string]any{
			"sub": "s", "email": "admin@example.com", "email_verified": true,
		})
		fake.setOverride("not.a.jwt", 0)
		assertUnauthorized(t, callbackFlow(env, flow, "auth-code", nil))
	})
	t.Run("token endpoint failure", func(t *testing.T) {
		flow := startOIDCFlow(t, env, "/")
		fake.configure("mb-client", "s3cret", flow.authURL.Query().Get("code_challenge"), flow.nonce, map[string]any{
			"sub": "s", "email": "admin@example.com", "email_verified": true,
		})
		fake.setOverride("", http.StatusBadRequest)
		assertUnauthorized(t, callbackFlow(env, flow, "auth-code", nil))
	})
	t.Run("provider error consumes state", func(t *testing.T) {
		flow := startOIDCFlow(t, env, "/")
		recorder := callbackFlow(env, flow, "", url.Values{"error": {"access_denied"}})
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("provider error status = %d, want 400", recorder.Code)
		}
		requireFlowCleared(t, recorder)
		replay := callbackFlow(env, flow, "auth-code", nil)
		if replay.Code != http.StatusBadRequest {
			t.Errorf("replay after provider error status = %d, want 400", replay.Code)
		}
	})
	t.Run("missing code", func(t *testing.T) {
		flow := startOIDCFlow(t, env, "/")
		recorder := callbackFlow(env, flow, "", nil)
		if recorder.Code != http.StatusBadRequest {
			t.Errorf("missing code status = %d, want 400", recorder.Code)
		}
		requireFlowCleared(t, recorder)
	})
	t.Run("invalid state", func(t *testing.T) {
		recorder := oidcCallback(env, "bogus-state", nil, "auth-code", nil)
		if recorder.Code != http.StatusBadRequest {
			t.Errorf("invalid state status = %d, want 400", recorder.Code)
		}
		requireFlowCleared(t, recorder)
	})
	t.Run("expired state", func(t *testing.T) {
		flow := startOIDCFlow(t, env, "/")
		env.advance(11 * time.Minute)
		recorder := callbackFlow(env, flow, "auth-code", nil)
		if recorder.Code != http.StatusBadRequest {
			t.Errorf("expired state status = %d, want 400", recorder.Code)
		}
	})
	t.Run("method not allowed", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "https://app.example.com/auth/oidc/callback", http.NoBody)
		recorder := httptest.NewRecorder()
		env.svc.HandleOIDCCallback(recorder, req)
		if recorder.Code != http.StatusMethodNotAllowed || recorder.Header().Get("Allow") != http.MethodGet {
			t.Errorf("POST status=%d allow=%q", recorder.Code, recorder.Header().Get("Allow"))
		}
		if recorder.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("POST Cache-Control = %q", recorder.Header().Get("Cache-Control"))
		}
	})
}

func TestOIDCLoginURLValidationAndConfig(t *testing.T) {
	fake := newFakeOIDC(t)
	env := newAuthEnv(t, func(opts *auth.Options, _ *configspec.Spec) {
		opts.SecretResolver = mapSecretResolver{"OIDC_SECRET": "s3cret"}
	})
	spec := oidcSpec(fake.server.URL)
	env.setSpec(spec)
	ctx := context.Background()

	for _, redirect := range []string{"https://evil.example.com", "//evil.example.com", `/\evil.example.com`, "relative/path", "/\r\nLocation: x"} {
		_, err := env.client.OIDCLoginURL(ctx, connect.NewRequest(&motherbasev1.OIDCLoginURLRequest{RedirectTo: redirect}))
		if connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("OIDCLoginURL(%q) code = %v, want InvalidArgument", redirect, connect.CodeOf(err))
		}
	}

	disabled := oidcSpec(fake.server.URL)
	disabled.Auth.Builtin.OIDC.Enabled = false
	env.setSpec(disabled)
	if _, err := env.client.OIDCLoginURL(ctx, connect.NewRequest(&motherbasev1.OIDCLoginURLRequest{})); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("disabled OIDC code = %v, want FailedPrecondition", connect.CodeOf(err))
	}

	perimeter := oidcSpec(fake.server.URL)
	perimeter.Auth.Mode = "perimeter"
	perimeter.Auth.Perimeter.CloudflareAccess = configspec.CloudflareAccess{TeamDomain: "https://team.example.com", Audience: "aud"}
	env.setSpec(perimeter)
	if _, err := env.client.OIDCLoginURL(ctx, connect.NewRequest(&motherbasev1.OIDCLoginURLRequest{})); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("perimeter OIDC code = %v, want FailedPrecondition", connect.CodeOf(err))
	}

	env.setSpec(spec)
	envNoResolver := newAuthEnv(t, nil)
	envNoResolver.setSpec(oidcSpec(fake.server.URL))
	if _, err := envNoResolver.client.OIDCLoginURL(ctx, connect.NewRequest(&motherbasev1.OIDCLoginURLRequest{})); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("nil resolver code = %v, want FailedPrecondition", connect.CodeOf(err))
	}

	envMissingSecret := newAuthEnv(t, func(opts *auth.Options, _ *configspec.Spec) {
		opts.SecretResolver = mapSecretResolver{}
	})
	envMissingSecret.setSpec(oidcSpec(fake.server.URL))
	if _, err := envMissingSecret.client.OIDCLoginURL(ctx, connect.NewRequest(&motherbasev1.OIDCLoginURLRequest{})); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("missing secret code = %v, want FailedPrecondition", connect.CodeOf(err))
	}

	closed := httptest.NewServer(http.NotFoundHandler())
	closedURL := closed.URL
	closed.Close()
	env.setSpec(oidcSpec(closedURL))
	if _, err := env.client.OIDCLoginURL(ctx, connect.NewRequest(&motherbasev1.OIDCLoginURLRequest{})); err == nil {
		t.Error("OIDCLoginURL(unreachable issuer) error = nil, want error")
	}
}

func TestOIDCProvisioningUsernameCollision(t *testing.T) {
	// Arrange: pre-create conflicting local users with candidate usernames.
	fake := newFakeOIDC(t)
	env := newAuthEnv(t, func(opts *auth.Options, _ *configspec.Spec) {
		opts.SecretResolver = mapSecretResolver{"OIDC_SECRET": "s3cret"}
	})
	spec := oidcSpec(fake.server.URL)
	spec.Auth.Builtin.OIDC.AllowedEmails = nil
	env.setSpec(spec)
	ctx := context.Background()
	if _, err := env.st.CreateUser(ctx, "admin", "", "", principal.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	flow := startOIDCFlow(t, env, "/")
	fake.configure("mb-client", "s3cret", flow.authURL.Query().Get("code_challenge"), flow.nonce, map[string]any{
		"sub": "sub-collision", "email": "collision@example.com", "email_verified": true, "preferred_username": "admin",
	})
	recorder := callbackFlow(env, flow, "auth-code", nil)
	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("callback status = %d body=%s", recorder.Code, recorder.Body.String())
	}
	user, err := env.st.UserByOIDCSubject(ctx, fake.server.URL, "sub-collision")
	if err != nil {
		t.Fatal(err)
	}
	if user.Username == "admin" || user.Role != principal.RoleViewer {
		t.Fatalf("collision user = %+v", user)
	}
}
