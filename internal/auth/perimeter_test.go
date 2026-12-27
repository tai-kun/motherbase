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
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"

	motherbasev1 "github.com/tai-kun/motherbase/gen/go/motherbase/v1"
	"github.com/tai-kun/motherbase/internal/configspec"
	"github.com/tai-kun/motherbase/internal/principal"
)

type fakeAccessServer struct {
	server  *httptest.Server
	key     *rsa.PrivateKey
	kid     string
	jwksHit atomic.Int32
}

func newFakeAccessServer(t *testing.T) *fakeAccessServer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa.GenerateKey() error = %v", err)
	}
	fake := &fakeAccessServer{key: key, kid: "access-key"}
	mux := http.NewServeMux()
	mux.HandleFunc("/cdn-cgi/access/certs", func(w http.ResponseWriter, _ *http.Request) {
		fake.jwksHit.Add(1)
		n := base64.RawURLEncoding.EncodeToString(key.N.Bytes())
		e := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes())
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]string{{
				"kty": "RSA", "kid": fake.kid, "use": "sig", "alg": "RS256", "n": n, "e": e,
			}},
		})
	})
	fake.server = httptest.NewTLSServer(mux)
	t.Cleanup(fake.server.Close)
	return fake
}

func signRS256(t *testing.T, key *rsa.PrivateKey, kid string, claims map[string]any) string {
	t.Helper()
	headerJSON, err := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": kid})
	if err != nil {
		t.Fatal(err)
	}
	payloadJSON, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	signingInput := base64.RawURLEncoding.EncodeToString(headerJSON) + "." + base64.RawURLEncoding.EncodeToString(payloadJSON)
	digest := sha256.Sum256([]byte(signingInput))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(signature)
}

func perimeterSpec() *configspec.Spec {
	return &configspec.Spec{
		Auth: configspec.AuthSpec{
			Mode: "perimeter",
		},
	}
}

func TestCloudflareAccessPerimeter(t *testing.T) {
	// Arrange
	fake := newFakeAccessServer(t)
	env := newAuthEnv(t, nil)
	spec := perimeterSpec()
	spec.Auth.Perimeter.CloudflareAccess = configspec.CloudflareAccess{
		TeamDomain: fake.server.URL,
		Audience:   "mb-audience",
	}
	spec.Auth.Perimeter.RoleMappings = []configspec.RoleMapping{
		{Subject: "subject-123", Role: "operator"},
		{Email: "cf@example.com", Role: "admin"},
	}
	spec.Auth.Perimeter.DefaultRole = "viewer"
	env.setSpec(spec)
	baseClaims := func() map[string]any {
		return map[string]any{
			"iss":            fake.server.URL,
			"aud":            "mb-audience",
			"sub":            "subject-123",
			"email":          "cf@example.com",
			"email_verified": true,
			"exp":            testNow.Add(5 * time.Minute).Unix(),
			"iat":            testNow.Unix(),
		}
	}
	doAuth := func(token string) principal.Principal {
		ctx := context.WithValue(context.Background(), oauth2.HTTPClient, fake.server.Client())
		r := httptest.NewRequest(http.MethodGet, "http://internal.example.com/", http.NoBody).WithContext(ctx)
		if token != "" {
			r.Header.Set("Cf-Access-Jwt-Assertion", token)
		}
		p, err := env.svc.AuthenticateRequest(ctx, r)
		if err != nil {
			t.Fatalf("AuthenticateRequest() error = %v", err)
		}
		return p
	}

	// Act: valid token uses subject mapping before email mapping/default
	valid := signRS256(t, fake.key, fake.kid, baseClaims())
	p := doAuth(valid)

	// Assert
	if p.Kind != principal.KindPerimeter || p.Username != "cf@example.com" || p.Email != "cf@example.com" || p.Role != principal.RoleOperator {
		t.Errorf("valid CF principal = %+v, want subject-mapped operator", p)
	}
	if p.UserID == "" {
		t.Error("CF principal has empty UserID")
	}
	if p.UserID != doAuth(valid).UserID {
		t.Error("CF UserID is not stable for the same identity")
	}
	if fake.jwksHit.Load() == 0 {
		t.Error("expected JWKS endpoint to be fetched")
	}

	// Act: real Cloudflare Access JWT without email_verified claim is accepted
	noVerifiedClaims := baseClaims()
	delete(noVerifiedClaims, "email_verified")
	noVerified := doAuth(signRS256(t, fake.key, fake.kid, noVerifiedClaims))
	if noVerified.Kind != principal.KindPerimeter || noVerified.Username != "cf@example.com" || noVerified.Role != principal.RoleOperator {
		t.Errorf("CF token without email_verified principal = %+v, want accepted", noVerified)
	}

	// Act: subject fallback when email absent
	claims := baseClaims()
	delete(claims, "email")
	claims["preferred_username"] = "preferred"
	claims["sub"] = "subject-email-only"
	p = doAuth(signRS256(t, fake.key, fake.kid, claims))

	// Assert: default role used when no mapping matches, never admin
	if p.Kind != principal.KindPerimeter || p.Username != "subject-email-only" || p.Email != "" || p.Role != principal.RoleViewer {
		t.Errorf("CF subject fallback principal = %+v, want default viewer", p)
	}

	// Act: email mapping when subject does not match
	emailClaims := baseClaims()
	emailClaims["sub"] = "subject-other"
	p = doAuth(signRS256(t, fake.key, fake.kid, emailClaims))
	if p.Kind != principal.KindPerimeter || p.Role != principal.RoleAdmin {
		t.Errorf("CF email-mapped principal = %+v, want admin", p)
	}
	if p.UserID == doAuth(valid).UserID {
		t.Error("distinct CF identities shared UserID")
	}
	if fake.jwksHit.Load() != 1 {
		t.Errorf("JWKS fetch count after valid requests = %d, want 1 (cached)", fake.jwksHit.Load())
	}

	// Act: no mapping and no default role denies
	spec.Auth.Perimeter.RoleMappings = nil
	spec.Auth.Perimeter.DefaultRole = ""
	env.setSpec(spec)
	if got := doAuth(signRS256(t, fake.key, fake.kid, baseClaims())); got.IsAuthenticated() {
		t.Errorf("CF no role mapping/default principal = %+v, want anonymous", got)
	}
	spec.Auth.Perimeter.RoleMappings = []configspec.RoleMapping{{Subject: "subject-123", Role: "operator"}}
	spec.Auth.Perimeter.DefaultRole = "viewer"
	env.setSpec(spec)

	// Act: invalid tokens
	expired := baseClaims()
	expired["exp"] = testNow.Add(-time.Minute).Unix()
	wrongAud := baseClaims()
	wrongAud["aud"] = "other-audience"
	wrongIss := baseClaims()
	wrongIss["iss"] = "https://other.example.com"
	unverified := baseClaims()
	unverified["email_verified"] = false
	unverifiedString := baseClaims()
	unverifiedString["email_verified"] = "false"
	sigIdx := strings.LastIndexByte(valid, '.') + 1
	flipped := byte('A')
	if valid[sigIdx] == flipped {
		flipped = 'B'
	}
	tampered := valid[:sigIdx] + string(flipped) + valid[sigIdx+1:]
	otherKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	wrongSignature := signRS256(t, otherKey, fake.kid, baseClaims())
	missingEmailAndSub := baseClaims()
	delete(missingEmailAndSub, "email")
	delete(missingEmailAndSub, "sub")
	cases := map[string]string{
		"expired":              signRS256(t, fake.key, fake.kid, expired),
		"wrong audience":       signRS256(t, fake.key, fake.kid, wrongAud),
		"wrong issuer":         signRS256(t, fake.key, fake.kid, wrongIss),
		"unverified email":     signRS256(t, fake.key, fake.kid, unverified),
		"unverified email str": signRS256(t, fake.key, fake.kid, unverifiedString),
		"tampered":             tampered,
		"wrong signature":      wrongSignature,
		"missing identity":     signRS256(t, fake.key, fake.kid, missingEmailAndSub),
		"garbage":              "not-a-jwt",
	}
	for name, token := range cases {
		t.Run(name, func(t *testing.T) {
			got := doAuth(token)
			if got.IsAuthenticated() {
				t.Errorf("invalid token principal = %+v, want anonymous", got)
			}
		})
	}

	// Act: http team_domain is rejected
	httpSpec := perimeterSpec()
	httpSpec.Auth.Perimeter.CloudflareAccess = configspec.CloudflareAccess{
		TeamDomain: strings.Replace(fake.server.URL, "https://", "http://", 1),
		Audience:   "mb-audience",
	}
	httpSpec.Auth.Perimeter.DefaultRole = "admin"
	env.setSpec(httpSpec)
	if got := doAuth(signRS256(t, fake.key, fake.kid, baseClaims())); got.IsAuthenticated() {
		t.Errorf("http team_domain principal = %+v, want anonymous", got)
	}
	env.setSpec(spec)

	// Act: missing header
	p = doAuth("")
	if p.IsAuthenticated() {
		t.Errorf("missing header principal = %+v, want anonymous", p)
	}
}

func TestPerimeterCloudflareInvalidDoesNotFallBackToTailscale(t *testing.T) {
	// Arrange
	fake := newFakeAccessServer(t)
	env := newAuthEnv(t, nil)
	spec := perimeterSpec()
	spec.Auth.Perimeter.CloudflareAccess = configspec.CloudflareAccess{TeamDomain: fake.server.URL, Audience: "mb-audience"}
	spec.Auth.Perimeter.Tailscale = configspec.Tailscale{
		TrustedCIDRs:         []string{"100.64.0.0/10"},
		HeaderTrustedProxies: []string{"100.64.1.2"},
	}
	spec.Auth.Perimeter.DefaultRole = "admin"
	env.setSpec(spec)
	r := httptest.NewRequest(http.MethodGet, "http://internal.example.com/", http.NoBody)
	r.RemoteAddr = "100.64.1.2:1234"
	r.Header.Set("Cf-Access-Jwt-Assertion", "invalid-token")
	r.Header.Set("Tailscale-User-Login", "alice@example.com")

	// Act
	p, err := env.svc.AuthenticateRequest(context.Background(), r)

	// Assert
	if err != nil {
		t.Fatalf("AuthenticateRequest() error = %v", err)
	}
	if p.IsAuthenticated() {
		t.Errorf("principal = %+v, want anonymous (no tailscale fallback)", p)
	}
}

func TestTailscalePerimeter(t *testing.T) {
	// Arrange
	env := newAuthEnv(t, nil)
	spec := perimeterSpec()
	spec.Auth.Perimeter.Tailscale = configspec.Tailscale{
		TrustedCIDRs:         []string{"100.64.0.0/10", "203.0.113.9", "198.51.100.0/24", "fd7a:115c:a1e0::/48"},
		HeaderTrustedProxies: []string{"10.0.0.5", "fd7a:115c:a1e0::5"},
	}
	spec.Auth.Perimeter.TrustedProxies = []string{"10.0.0.0/8", "fd7a:115c:a1e0::/48"}
	spec.Auth.Perimeter.RoleMappings = []configspec.RoleMapping{
		{Login: "alice@example.com", Role: "operator"},
	}
	spec.Auth.Perimeter.DefaultRole = "viewer"
	env.setSpec(spec)

	cases := []struct {
		name       string
		remoteAddr string
		login      string
		xff        string
		wantOK     bool
		wantRole   principal.Role
	}{
		{name: "direct trusted cidr peer is denied", remoteAddr: "100.64.1.2:4321", login: "alice@example.com", wantOK: false},
		{name: "direct trusted plain ip is denied", remoteAddr: "203.0.113.9:1234", login: "bob@example.com", wantOK: false},
		{name: "bare ip remote is denied", remoteAddr: "100.64.1.2", login: "carol@example.com", wantOK: false},
		{name: "direct ipv6 cidr peer is denied", remoteAddr: "[fd7a:115c:a1e0::1]:443", login: "v6@example.com", wantOK: false},
		{name: "header trusted ipv6 proxy", remoteAddr: "[fd7a:115c:a1e0::5]:443", login: "v6@example.com", xff: "100.64.2.3", wantOK: true, wantRole: principal.RoleViewer},
		{name: "untrusted cidr", remoteAddr: "192.168.1.2:1234", login: "mallory@example.com", wantOK: false},
		{name: "missing login", remoteAddr: "10.0.0.5:4321", login: "", xff: "198.51.100.7", wantOK: false},
		{name: "trusted proxy forwarded mapped role", remoteAddr: "10.0.0.5:1234", login: "alice@example.com", xff: "198.51.100.7, 10.0.0.1", wantOK: true, wantRole: principal.RoleOperator},
		{name: "trusted proxy default role", remoteAddr: "10.0.0.5:1234", login: "bob@example.com", xff: "198.51.100.7, 10.0.0.1", wantOK: true, wantRole: principal.RoleViewer},
		{name: "trusted proxy bad forwarded", remoteAddr: "10.0.0.5:1234", login: "proxy@example.com", xff: "192.168.1.2", wantOK: false},
		{name: "trusted proxy rightmost untrusted wins", remoteAddr: "10.0.0.5:1234", login: "proxy@example.com", xff: "198.51.100.7, 192.168.1.2", wantOK: false},
		{name: "untrusted proxy ignores forwarded", remoteAddr: "192.168.1.2:1234", login: "proxy@example.com", xff: "198.51.100.7", wantOK: false},
		{name: "direct cidr with spoofed header", remoteAddr: "198.51.100.7:1234", login: "proxy@example.com", wantOK: false},
		{name: "invalid remote", remoteAddr: "not-an-ip", login: "alice@example.com", wantOK: false},
		{name: "trusted proxy malformed xff", remoteAddr: "10.0.0.5:1234", login: "proxy@example.com", xff: "bogus", wantOK: false},
		{name: "trusted proxy empty xff segment", remoteAddr: "10.0.0.5:1234", login: "proxy@example.com", xff: "198.51.100.7,,10.0.0.1", wantOK: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			r := httptest.NewRequest(http.MethodGet, "http://internal.example.com/", http.NoBody)
			r.RemoteAddr = tc.remoteAddr
			if tc.login != "" {
				r.Header.Set("Tailscale-User-Login", tc.login)
			}
			if tc.xff != "" {
				r.Header.Set("X-Forwarded-For", tc.xff)
			}

			// Act
			p, err := env.svc.AuthenticateRequest(context.Background(), r)

			// Assert
			if err != nil {
				t.Fatalf("AuthenticateRequest() error = %v", err)
			}
			if !tc.wantOK {
				if p.IsAuthenticated() {
					t.Errorf("principal = %+v, want anonymous", p)
				}
				return
			}
			if p.Kind != principal.KindPerimeter || p.Username != tc.login || p.Email != tc.login || p.Role != tc.wantRole || p.UserID == "" {
				t.Errorf("principal = %+v, want tailscale %s %q with UserID", p, tc.wantRole, tc.login)
			}
		})
	}

	reqA := httptest.NewRequest(http.MethodGet, "http://internal.example.com/", http.NoBody)
	reqA.RemoteAddr = "10.0.0.5:1234"
	reqA.Header.Set("Tailscale-User-Login", "alice@example.com")
	reqA.Header.Set("X-Forwarded-For", "198.51.100.7")
	alicePrincipal, _ := env.svc.AuthenticateRequest(context.Background(), reqA)
	reqB := httptest.NewRequest(http.MethodGet, "http://internal.example.com/", http.NoBody)
	reqB.RemoteAddr = "10.0.0.5:1234"
	reqB.Header.Set("Tailscale-User-Login", "bob@example.com")
	reqB.Header.Set("X-Forwarded-For", "198.51.100.7")
	bobPrincipal, _ := env.svc.AuthenticateRequest(context.Background(), reqB)
	if alicePrincipal.UserID == "" || bobPrincipal.UserID == "" || alicePrincipal.UserID == bobPrincipal.UserID {
		t.Fatalf("tailscale UserIDs = %q, %q, want distinct non-empty", alicePrincipal.UserID, bobPrincipal.UserID)
	}

	// Act: no mapping and no default role denies
	spec.Auth.Perimeter.RoleMappings = nil
	spec.Auth.Perimeter.DefaultRole = ""
	env.setSpec(spec)
	r := httptest.NewRequest(http.MethodGet, "http://internal.example.com/", http.NoBody)
	r.RemoteAddr = "10.0.0.5:1234"
	r.Header.Set("Tailscale-User-Login", "alice@example.com")
	r.Header.Set("X-Forwarded-For", "198.51.100.7")
	if p, err := env.svc.AuthenticateRequest(context.Background(), r); err != nil || p.IsAuthenticated() {
		t.Errorf("tailscale with no role mapping/default = %+v, %v, want anonymous", p, err)
	}
}

func TestPerimeterOnlyAppliesInPerimeterModeAndRespectsPrecedence(t *testing.T) {
	// Arrange: create token while still in builtin mode
	env := newAuthEnv(t, nil)
	ctx := context.Background()
	_, adminCookie := env.setupAdmin()
	adminPair := cookiePair(t, adminCookie)
	rawClient := newRawClient(env)
	tokenResp, err := rawClient.CreateAPIToken(ctx, sessionRequest(&motherbasev1.CreateAPITokenRequest{
		Name: "api", Role: motherbasev1.Role_ROLE_ADMIN,
	}, adminPair))
	if err != nil {
		t.Fatalf("CreateAPIToken() error = %v", err)
	}
	spec := perimeterSpec()
	spec.Auth.Perimeter.Tailscale = configspec.Tailscale{
		TrustedCIDRs:         []string{"100.64.0.0/10"},
		HeaderTrustedProxies: []string{"100.64.1.2"},
	}
	spec.Auth.Perimeter.DefaultRole = "admin"
	env.setSpec(spec)

	newRequest := func(method string) *http.Request {
		r := httptest.NewRequest(method, "http://internal.example.com/", http.NoBody)
		r.RemoteAddr = "100.64.1.2:1234"
		r.Header.Set("Tailscale-User-Login", "edge@example.com")
		return r
	}

	// Act: valid bearer token takes precedence over perimeter
	r := newRequest(http.MethodGet)
	r.Header.Set("Authorization", "Bearer "+tokenResp.Msg.Secret)
	p, err := env.svc.AuthenticateRequest(ctx, r)
	// Assert
	if err != nil || p.Kind != principal.KindAPIToken || p.Username != "api" {
		t.Errorf("bearer + perimeter = %+v, %v, want API token", p, err)
	}

	// Act: invalid bearer does not fall back to perimeter
	r = newRequest(http.MethodGet)
	r.Header.Set("Authorization", "Bearer mb_invalid")
	p, err = env.svc.AuthenticateRequest(ctx, r)
	if err != nil || p.IsAuthenticated() {
		t.Errorf("invalid bearer + perimeter = %+v, %v, want anonymous", p, err)
	}

	// Act: cookie session is ignored in perimeter mode, perimeter headers apply
	r = newRequest(http.MethodGet)
	r.Header.Set("Cookie", adminPair)
	p, err = env.svc.AuthenticateRequest(ctx, r)
	if err != nil || p.Kind != principal.KindPerimeter || p.Username != "edge@example.com" {
		t.Errorf("cookie + perimeter = %+v, %v, want perimeter principal", p, err)
	}

	// Act: perimeter principals are exempt from cookie CSRF Origin checks
	r = newRequest(http.MethodPost)
	r.Header.Set("Cookie", adminPair)
	r.Header.Set("Origin", "https://evil.example.com")
	p, err = env.svc.AuthenticateRequest(ctx, r)
	if err != nil || p.Kind != principal.KindPerimeter {
		t.Errorf("perimeter POST with foreign Origin = %+v, %v, want perimeter principal", p, err)
	}

	// Act: builtin mode ignores perimeter headers
	builtin := perimeterSpec()
	builtin.Auth.Mode = "builtin"
	builtin.Auth.Builtin.PasswordEnabled = true
	env.setSpec(builtin)
	r = newRequest(http.MethodGet)
	p, err = env.svc.AuthenticateRequest(ctx, r)
	if err != nil || p.IsAuthenticated() {
		t.Errorf("builtin + tailscale headers = %+v, %v, want anonymous", p, err)
	}
}
