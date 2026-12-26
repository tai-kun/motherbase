// Package auth implements setup, password sessions, passkeys, OIDC, API
// tokens, and perimeter authentication for MotherBase.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"

	motherbasev1 "github.com/tai-kun/motherbase/gen/go/motherbase/v1"
	"github.com/tai-kun/motherbase/gen/go/motherbase/v1/motherbasev1connect"
	"github.com/tai-kun/motherbase/internal/configspec"
	"github.com/tai-kun/motherbase/internal/principal"
	"github.com/tai-kun/motherbase/internal/store"
)

// CookieName is the browser session cookie name.
const CookieName = "mb_session"

// SecureCookieName is the __Host- browser session cookie name used when
// SecureCookies is enabled.
const SecureCookieName = "__Host-mb_session"

// OIDCFlowCookieName binds an OIDC flow to the initiating browser.
const OIDCFlowCookieName = "mb_oidc_flow"

// SecureOIDCFlowCookieName is the __Host- OIDC flow cookie name used when
// SecureCookies is enabled.
const SecureOIDCFlowCookieName = "__Host-mb_oidc_flow"

const (
	sessionTokenBytes    = 32
	defaultSessionTTL    = 7 * 24 * time.Hour
	loginMaxConcurrent   = 4
	loginFailureLimit    = 5
	loginFailureWindow   = 5 * time.Minute
	loginFailureCacheMax = 1024
)

var usernamePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,62}$`)

// SecretResolver resolves a secret value by name.
type SecretResolver interface {
	Resolve(ctx context.Context, name string) (string, error)
}

// Options configures the authentication Service.
type Options struct {
	Store          *store.Store
	Spec           func() *configspec.Spec
	SecretResolver SecretResolver
	BootstrapToken string
	FlowKey        []byte
	PublicURL      string
	AdminHost      string
	// AdminHostFunc resolves the admin host for CSRF Origin checks; spec admin_host and AdminHost take precedence.
	AdminHostFunc func() string
	SecureCookies bool
	SessionTTL    time.Duration
	Now           func() time.Time
	Logger        *slog.Logger
}

type loginFailure struct {
	count int
	first time.Time
	last  time.Time
}

// Service implements authentication and the ConnectRPC AuthService.
type Service struct {
	opts Options

	flowKey []byte

	setupMu sync.Mutex

	loginSem      chan struct{}
	loginMu       sync.Mutex
	loginFailures map[string]loginFailure

	passkeyMu       sync.Mutex
	passkeySessions map[string]passkeySession
	passkeySeq      uint64

	oidcMu     sync.Mutex
	oidcStates map[string]oidcFlowState
	oidcSeq    uint64

	oidcProviderMu    sync.Mutex
	oidcProviders     map[string]*oidcProviderEntry
	oidcProviderOrder []string

	jwksMu    sync.Mutex
	jwksCache map[string]*jwksCacheEntry
	jwksOrder []string
}

var _ motherbasev1connect.AuthServiceHandler = (*Service)(nil)

// NewService constructs an authentication Service. Store is required.
//
//nolint:gocritic // public constructor accepts Options by value
func NewService(opts Options) (*Service, error) {
	if opts.Store == nil {
		return nil, errors.New("auth: store is required")
	}
	if opts.Spec == nil {
		opts.Spec = func() *configspec.Spec { return &configspec.Spec{} }
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.SessionTTL <= 0 {
		opts.SessionTTL = defaultSessionTTL
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	flowKey := make([]byte, len(opts.FlowKey))
	copy(flowKey, opts.FlowKey)
	if len(flowKey) == 0 {
		if opts.BootstrapToken != "" {
			sum := sha256.Sum256([]byte("motherbase-oidc-flow:" + opts.BootstrapToken))
			flowKey = sum[:]
		} else {
			buf, err := randomBytes(32)
			if err != nil {
				return nil, errors.New("auth: generate oidc flow key")
			}
			flowKey = buf
		}
	}
	return &Service{
		opts:            opts,
		flowKey:         flowKey,
		loginSem:        make(chan struct{}, loginMaxConcurrent),
		loginFailures:   make(map[string]loginFailure),
		passkeySessions: make(map[string]passkeySession),
		oidcStates:      make(map[string]oidcFlowState),
		oidcProviders:   make(map[string]*oidcProviderEntry),
		jwksCache:       make(map[string]*jwksCacheEntry),
	}, nil
}

func (s *Service) now() time.Time {
	return s.opts.Now().UTC()
}

func (s *Service) sessionTTL() time.Duration {
	if s.opts.SessionTTL <= 0 {
		return defaultSessionTTL
	}
	return s.opts.SessionTTL
}

func (s *Service) currentSpec() *configspec.Spec {
	spec := s.opts.Spec()
	if spec == nil {
		return &configspec.Spec{}
	}
	return spec
}

func authMode(spec *configspec.Spec) string {
	if spec.Auth.Mode == "perimeter" {
		return "perimeter"
	}
	return "builtin"
}

func perimeterProvider(spec *configspec.Spec, mode string) string {
	if mode != "perimeter" {
		return "none"
	}
	cf := spec.Auth.Perimeter.CloudflareAccess
	if cf.TeamDomain != "" && cf.Audience != "" {
		return "cloudflare_access"
	}
	if len(spec.Auth.Perimeter.Tailscale.TrustedCIDRs) > 0 {
		return "tailscale"
	}
	return "none"
}

func normalizeUsername(username string) string {
	return strings.ToLower(username)
}

func validUsername(username string) bool {
	return usernamePattern.MatchString(username)
}

func randomBytes(n int) ([]byte, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return nil, err
	}
	return buf, nil
}

func randomToken() (string, error) {
	buf, err := randomBytes(sessionTokenBytes)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func randomHex(n int) (string, error) {
	buf, err := randomBytes(n)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func constantTimeEqual(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	ah := sha256.Sum256([]byte(a))
	bh := sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(ah[:], bh[:]) == 1
}

func (s *Service) sessionCookieName() string {
	if s.opts.SecureCookies {
		return SecureCookieName
	}
	return CookieName
}

func (s *Service) sessionCookie(token string, expiresAt time.Time) *http.Cookie {
	maxAge := int(s.sessionTTL() / time.Second)
	if maxAge < 1 {
		maxAge = 1
	}
	//nolint:gosec // Secure is configurable for local HTTP development
	return &http.Cookie{
		Name:     s.sessionCookieName(),
		Value:    token,
		Path:     "/",
		Expires:  expiresAt.UTC(),
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   s.opts.SecureCookies,
		SameSite: http.SameSiteLaxMode,
	}
}

func (s *Service) clearSessionCookieNamed(name string) *http.Cookie {
	//nolint:gosec // Secure is configurable for local HTTP development
	return &http.Cookie{
		Name:     name,
		Value:    "",
		Path:     "/",
		Expires:  time.Unix(0, 0).UTC(),
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   s.opts.SecureCookies,
		SameSite: http.SameSiteLaxMode,
	}
}

func (s *Service) clearSessionCookies() []*http.Cookie {
	return []*http.Cookie{s.clearSessionCookieNamed(s.sessionCookieName())}
}

func (s *Service) sessionCookieNamesForRead() []string {
	if s.opts.SecureCookies {
		return []string{SecureCookieName}
	}
	return []string{CookieName}
}

func (s *Service) sessionTokenFromHeader(header http.Header) string {
	request := &http.Request{Header: header}
	for _, name := range s.sessionCookieNamesForRead() {
		cookie, err := request.Cookie(name)
		if err == nil && cookie.Value != "" {
			return cookie.Value
		}
	}
	return ""
}

func (s *Service) sessionTokenFromRequest(r *http.Request) string {
	if r == nil {
		return ""
	}
	for _, name := range s.sessionCookieNamesForRead() {
		cookie, err := r.Cookie(name)
		if err == nil && cookie.Value != "" {
			return cookie.Value
		}
	}
	return ""
}

func (s *Service) createSession(ctx context.Context, userID string) (*http.Cookie, error) {
	token, err := randomToken()
	if err != nil {
		return nil, err
	}
	expiresAt := s.now().Add(s.sessionTTL())
	if err := s.opts.Store.CreateSession(ctx, hashToken(token), userID, expiresAt); err != nil {
		return nil, err
	}
	return s.sessionCookie(token, expiresAt), nil
}

func isUnsafeMethod(method string) bool {
	switch strings.ToUpper(strings.TrimSpace(method)) {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	default:
		return true
	}
}

func configuredURLScheme(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	scheme := strings.ToLower(strings.TrimSpace(parsed.Scheme))
	if scheme == "http" || scheme == "https" {
		return scheme
	}
	return ""
}

func (s *Service) expectedCookieScheme(r *http.Request) string {
	if r != nil && r.TLS != nil {
		return "https"
	}
	switch configuredURLScheme(s.opts.PublicURL) {
	case "https":
		return "https"
	case "http":
		return "http"
	}
	if r != nil && r.URL != nil {
		scheme := strings.ToLower(strings.TrimSpace(r.URL.Scheme))
		if scheme == "http" || scheme == "https" {
			return scheme
		}
	}
	return "http"
}

func normalizeLowerHost(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}

func urlHostLower(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Host == "" {
		return ""
	}
	return normalizeLowerHost(parsed.Host)
}

func bareHostname(host string) string {
	u := &url.URL{Host: strings.TrimSpace(host)}
	return strings.ToLower(u.Hostname())
}

func isLoopbackHost(host string) bool {
	name := bareHostname(host)
	if name == "localhost" || strings.HasSuffix(name, ".localhost") {
		return true
	}
	if ip := net.ParseIP(name); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

// sameHostValue compares host:port values by bare hostname. Port stripping is
// only valid for admin-host matching (the admin plane has no fixed port);
// CSRF Origin checks require a strict full match instead.
func sameHostValue(a, b string) bool {
	a = normalizeLowerHost(a)
	b = normalizeLowerHost(b)
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	if isLoopbackHost(a) && isLoopbackHost(b) {
		return true
	}
	return bareHostname(a) == bareHostname(b)
}

func (s *Service) adminHostOverride() string {
	if h := normalizeLowerHost(s.currentSpec().Gateway.AdminHost); h != "" {
		return h
	}
	if h := normalizeLowerHost(s.opts.AdminHost); h != "" {
		return h
	}
	if s.opts.AdminHostFunc != nil {
		if h := normalizeLowerHost(s.opts.AdminHostFunc()); h != "" {
			return h
		}
	}
	if h := urlHostLower(os.Getenv("MOTHERBASE_PUBLIC_URL")); h != "" {
		return h
	}
	return urlHostLower(s.opts.PublicURL)
}

func (s *Service) sameOriginRequest(r *http.Request, origin string) bool {
	if r == nil || origin == "" {
		return false
	}
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Host == "" || parsed.User != nil {
		return false
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return false
	}
	if parsed.Scheme != s.expectedCookieScheme(r) {
		return false
	}
	if r.Host == "" {
		return false
	}
	// Strict origin equality: Origin must fully match the request's own
	// scheme + Host, including the port. A different port (e.g. Origin
	// localhost:9999 vs Host localhost:8080) is a cross-origin request.
	if normalizeLowerHost(parsed.Host) != normalizeLowerHost(r.Host) {
		return false
	}
	host := s.adminHostOverride()
	if host == "" {
		// Without a configured admin host the default localhost is only
		// meaningful for plain-HTTP requests; a native-TLS request has no
		// determinable admin host, so strict same-origin above is the boundary.
		if r.TLS != nil {
			return true
		}
		host = "localhost"
	}
	return sameHostValue(r.Host, host)
}

func (s *Service) cookieCSRFValid(r *http.Request) bool {
	if !isUnsafeMethod(r.Method) {
		return true
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return false
	}
	return s.sameOriginRequest(r, origin)
}

func sessionPrincipal(user *store.User, expiresAt time.Time) principal.Principal {
	return principal.Principal{
		Kind:      principal.KindSession,
		UserID:    user.ID,
		Username:  user.Username,
		Email:     user.Email,
		Role:      user.Role,
		ExpiresAt: expiresAt,
	}
}

func protoRole(role principal.Role) motherbasev1.Role {
	switch role {
	case principal.RoleAdmin:
		return motherbasev1.Role_ROLE_ADMIN
	case principal.RoleOperator:
		return motherbasev1.Role_ROLE_OPERATOR
	case principal.RoleViewer:
		return motherbasev1.Role_ROLE_VIEWER
	default:
		return motherbasev1.Role_ROLE_UNSPECIFIED
	}
}

func principalRole(role motherbasev1.Role) (principal.Role, bool) {
	switch role {
	case motherbasev1.Role_ROLE_ADMIN:
		return principal.RoleAdmin, true
	case motherbasev1.Role_ROLE_OPERATOR:
		return principal.RoleOperator, true
	case motherbasev1.Role_ROLE_VIEWER:
		return principal.RoleViewer, true
	default:
		return "", false
	}
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func protoUser(user *store.User) *motherbasev1.User {
	return &motherbasev1.User{
		Id:        user.ID,
		Username:  user.Username,
		Role:      protoRole(user.Role),
		CreatedAt: formatTime(user.CreatedAt),
		Email:     user.Email,
	}
}

func (s *Service) userProtoForPrincipal(ctx context.Context, p *principal.Principal) *motherbasev1.User {
	if p.Kind == principal.KindSession && p.UserID != "" {
		if user, err := s.opts.Store.UserByID(ctx, p.UserID); err == nil {
			return protoUser(&user)
		}
	}
	return &motherbasev1.User{
		Id:       p.UserID,
		Username: p.Username,
		Email:    p.Email,
		Role:     protoRole(p.Role),
	}
}

func (s *Service) resolveRequestPrincipal(ctx context.Context, header http.Header) principal.Principal {
	if p, ok := principal.FromContext(ctx); ok && p.IsAuthenticated() {
		return p
	}
	req := &http.Request{Header: header.Clone()}
	p, err := s.AuthenticateRequest(ctx, req)
	if err == nil && p.IsAuthenticated() {
		return p
	}
	if p, ok := principal.FromContext(ctx); ok {
		return p
	}
	return principal.Anonymous()
}

func (s *Service) GetAuthStatus(ctx context.Context, req *connect.Request[motherbasev1.GetAuthStatusRequest]) (*connect.Response[motherbasev1.GetAuthStatusResponse], error) {
	spec := s.currentSpec()
	mode := authMode(spec)
	count, err := s.opts.Store.CountUsers(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to read auth status"))
	}
	p := principal.Anonymous()
	if req != nil {
		p = s.resolveRequestPrincipal(ctx, req.Header())
	}
	response := &motherbasev1.GetAuthStatusResponse{
		Mode:              mode,
		SetupRequired:     mode == "builtin" && count == 0,
		PasswordEnabled:   mode == "builtin" && spec.Auth.Builtin.PasswordEnabled,
		PasskeyEnabled:    mode == "builtin" && spec.Auth.Builtin.Passkey.Enabled,
		OidcEnabled:       mode == "builtin" && spec.Auth.Builtin.OIDC.Enabled,
		PerimeterProvider: perimeterProvider(spec, mode),
	}
	if p.IsAuthenticated() {
		response.Authenticated = true
		response.User = s.userProtoForPrincipal(ctx, &p)
	}
	return connect.NewResponse(response), nil
}

func (s *Service) SetupAdmin(ctx context.Context, req *connect.Request[motherbasev1.SetupAdminRequest]) (*connect.Response[motherbasev1.SetupAdminResponse], error) {
	if req == nil || req.Msg == nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("request is required"))
	}
	msg := req.Msg
	if authMode(s.currentSpec()) != "builtin" {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("setup is disabled in perimeter mode"))
	}
	s.setupMu.Lock()
	defer s.setupMu.Unlock()

	count, err := s.opts.Store.CountUsers(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to read auth status"))
	}
	if count > 0 {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("setup already completed"))
	}
	if s.opts.BootstrapToken == "" {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("bootstrap token is not configured"))
	}
	if msg.BootstrapToken == "" || !constantTimeEqual(msg.BootstrapToken, s.opts.BootstrapToken) {
		return nil, connect.NewError(connect.CodePermissionDenied, errors.New("invalid bootstrap token"))
	}
	username := normalizeUsername(msg.Username)
	if !validUsername(username) {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid username"))
	}
	if len(msg.Password) < minPassword {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("password must be at least 8 characters"))
	}
	if len(msg.Password) > maxPasswordBytes {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("password must be at most 256 bytes"))
	}
	hash, err := HashPassword(msg.Password)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to hash password"))
	}
	user, err := s.opts.Store.CreateUser(ctx, username, "", hash, principal.RoleAdmin)
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("setup already completed"))
		}
		if errors.Is(err, store.ErrInvalid) {
			return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid username"))
		}
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to create admin user"))
	}
	cookie, err := s.createSession(ctx, user.ID)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to create session"))
	}
	response := connect.NewResponse(&motherbasev1.SetupAdminResponse{User: protoUser(&user)})
	response.Header().Add("Set-Cookie", cookie.String())
	return response, nil
}

var errInvalidCredentials = errors.New("invalid username or password")

func (s *Service) loginThrottleKey(clientIP, username string) string {
	return hashToken(strings.TrimSpace(clientIP) + "\x00" + normalizeUsername(strings.TrimSpace(username)))
}

func clientIPForConnectRequest(peerAddr string, header http.Header) string {
	if ip := parseRemoteIP(peerAddr); ip != nil {
		return ip.String()
	}
	if trimmed := strings.TrimSpace(peerAddr); trimmed != "" {
		return trimmed
	}
	for _, key := range []string{"X-Forwarded-For", "X-Real-IP"} {
		value := strings.TrimSpace(header.Get(key))
		if value == "" {
			continue
		}
		if idx := strings.IndexByte(value, ','); idx >= 0 {
			value = strings.TrimSpace(value[:idx])
		}
		if ip := parseIP(value); ip != nil {
			return ip.String()
		}
		if value != "" {
			return value
		}
	}
	return "unknown"
}

func (s *Service) purgeLoginFailuresLocked(now time.Time) {
	for key, failure := range s.loginFailures {
		if now.Sub(failure.first) >= loginFailureWindow {
			delete(s.loginFailures, key)
		}
	}
}

func (s *Service) loginThrottled(clientIP, username string) bool {
	now := s.now()
	key := s.loginThrottleKey(clientIP, username)
	s.loginMu.Lock()
	defer s.loginMu.Unlock()
	s.purgeLoginFailuresLocked(now)
	failure, ok := s.loginFailures[key]
	if !ok {
		return false
	}
	return failure.count >= loginFailureLimit
}

func (s *Service) recordLoginFailure(clientIP, username string) {
	now := s.now()
	key := s.loginThrottleKey(clientIP, username)
	s.loginMu.Lock()
	defer s.loginMu.Unlock()
	s.purgeLoginFailuresLocked(now)
	if failure, ok := s.loginFailures[key]; ok {
		failure.count++
		failure.last = now
		s.loginFailures[key] = failure
		return
	}
	if len(s.loginFailures) >= loginFailureCacheMax {
		var (
			oldestKey  string
			oldestLast time.Time
		)
		for candidate, failure := range s.loginFailures {
			if oldestKey == "" || failure.last.Before(oldestLast) {
				oldestKey = candidate
				oldestLast = failure.last
			}
		}
		if oldestKey != "" {
			delete(s.loginFailures, oldestKey)
		}
	}
	s.loginFailures[key] = loginFailure{count: 1, first: now, last: now}
}

func (s *Service) resetLoginFailures(clientIP, username string) {
	key := s.loginThrottleKey(clientIP, username)
	s.loginMu.Lock()
	delete(s.loginFailures, key)
	s.loginMu.Unlock()
}

func (s *Service) acquireLoginSlot() error {
	select {
	case s.loginSem <- struct{}{}:
		return nil
	default:
		return connect.NewError(connect.CodeResourceExhausted, errors.New("too many concurrent login attempts"))
	}
}

func (s *Service) releaseLoginSlot() {
	<-s.loginSem
}

func (s *Service) PasswordLogin(ctx context.Context, req *connect.Request[motherbasev1.PasswordLoginRequest]) (*connect.Response[motherbasev1.PasswordLoginResponse], error) {
	if req == nil || req.Msg == nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("request is required"))
	}
	spec := s.currentSpec()
	if authMode(spec) != "builtin" {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("password login is disabled in perimeter mode"))
	}
	if !spec.Auth.Builtin.PasswordEnabled {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("password login is disabled"))
	}
	msg := req.Msg
	if len(msg.Password) > maxPasswordBytes {
		return nil, connect.NewError(connect.CodeUnauthenticated, errInvalidCredentials)
	}
	username := normalizeUsername(msg.Username)
	clientIP := clientIPForConnectRequest(req.Peer().Addr, req.Header())
	if s.loginThrottled(clientIP, username) {
		return nil, connect.NewError(connect.CodeResourceExhausted, errors.New("too many failed login attempts"))
	}
	if err := s.acquireLoginSlot(); err != nil {
		return nil, err
	}
	defer s.releaseLoginSlot()
	var (
		user      store.User
		lookupErr error
	)
	if validUsername(username) {
		user, lookupErr = s.opts.Store.UserByUsername(ctx, username)
	}
	if lookupErr != nil && !errors.Is(lookupErr, store.ErrNotFound) {
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to verify credentials"))
	}
	authenticated := false
	switch {
	case !validUsername(username) || errors.Is(lookupErr, store.ErrNotFound):
		verifyDummyPassword(msg.Password)
	case user.PasswordHash == "":
		verifyDummyPassword(msg.Password)
	default:
		ok, err := VerifyPassword(msg.Password, user.PasswordHash)
		if err != nil {
			s.opts.Logger.Debug("password hash verification error", "error", err)
			verifyDummyPassword(msg.Password)
		} else if ok {
			authenticated = true
		}
	}
	if !authenticated {
		s.recordLoginFailure(clientIP, username)
		return nil, connect.NewError(connect.CodeUnauthenticated, errInvalidCredentials)
	}
	s.resetLoginFailures(clientIP, username)
	cookie, err := s.createSession(ctx, user.ID)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to create session"))
	}
	response := connect.NewResponse(&motherbasev1.PasswordLoginResponse{User: protoUser(&user)})
	response.Header().Add("Set-Cookie", cookie.String())
	return response, nil
}

func (s *Service) Logout(ctx context.Context, req *connect.Request[motherbasev1.LogoutRequest]) (*connect.Response[motherbasev1.LogoutResponse], error) {
	var token string
	if req != nil {
		token = s.sessionTokenFromHeader(req.Header())
	}
	if token != "" {
		p, ok := principal.FromContext(ctx)
		if !ok || !p.IsAuthenticated() {
			return connect.NewResponse(&motherbasev1.LogoutResponse{}), nil
		}
		if err := s.opts.Store.DeleteSession(ctx, hashToken(token)); err != nil {
			return nil, connect.NewError(connect.CodeInternal, errors.New("failed to log out"))
		}
	}
	response := connect.NewResponse(&motherbasev1.LogoutResponse{})
	for _, cookie := range s.clearSessionCookies() {
		response.Header().Add("Set-Cookie", cookie.String())
	}
	return response, nil
}

func (s *Service) WhoAmI(ctx context.Context, req *connect.Request[motherbasev1.WhoAmIRequest]) (*connect.Response[motherbasev1.WhoAmIResponse], error) {
	p := principal.Anonymous()
	if req != nil {
		p = s.resolveRequestPrincipal(ctx, req.Header())
	}
	response := &motherbasev1.WhoAmIResponse{Authenticated: p.IsAuthenticated()}
	if p.IsAuthenticated() {
		response.AuthKind = string(p.Kind)
		response.User = s.userProtoForPrincipal(ctx, &p)
	}
	return connect.NewResponse(response), nil
}

func (s *Service) AuthenticateRequest(ctx context.Context, r *http.Request) (principal.Principal, error) {
	if r == nil {
		return principal.Anonymous(), nil
	}
	if authorization := strings.TrimSpace(r.Header.Get("Authorization")); authorization != "" {
		scheme, token, ok := strings.Cut(authorization, " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") {
			return principal.Anonymous(), nil
		}
		return s.authenticateBearer(ctx, strings.TrimSpace(token))
	}
	spec := s.currentSpec()
	if authMode(spec) == "perimeter" {
		return s.authenticatePerimeter(ctx, r, spec), nil
	}
	if token := s.sessionTokenFromRequest(r); token != "" {
		user, expiresAt, err := s.opts.Store.UserBySessionTokenHash(ctx, hashToken(token), s.now())
		if err == nil {
			if !s.cookieCSRFValid(r) {
				return principal.Anonymous(), nil
			}
			return sessionPrincipal(&user, expiresAt), nil
		}
		if !errors.Is(err, store.ErrNotFound) {
			return principal.Anonymous(), err
		}
	}
	return principal.Anonymous(), nil
}

func (s *Service) authenticateBearer(ctx context.Context, token string) (principal.Principal, error) {
	if token == "" || !strings.HasPrefix(token, "mb_") {
		return principal.Anonymous(), nil
	}
	stored, err := s.opts.Store.TokenByHash(ctx, hashToken(token))
	if errors.Is(err, store.ErrNotFound) {
		return principal.Anonymous(), nil
	}
	if err != nil {
		return principal.Anonymous(), err
	}
	if stored.RevokedAt != nil {
		return principal.Anonymous(), nil
	}
	_ = s.opts.Store.UpdateTokenLastUsed(ctx, stored.ID, s.now())
	return principal.Principal{
		Kind:     principal.KindAPIToken,
		TokenID:  stored.ID,
		Username: stored.Name,
		Role:     stored.Role,
	}, nil
}

func (s *Service) CreateAPIToken(ctx context.Context, req *connect.Request[motherbasev1.CreateAPITokenRequest]) (*connect.Response[motherbasev1.CreateAPITokenResponse], error) {
	if _, err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	if req == nil || req.Msg == nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("request is required"))
	}
	name := strings.TrimSpace(req.Msg.Name)
	if name == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("name is required"))
	}
	role := principal.RoleViewer
	if req.Msg.Role != motherbasev1.Role_ROLE_UNSPECIFIED {
		mapped, ok := principalRole(req.Msg.Role)
		if !ok {
			return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid role"))
		}
		role = mapped
	}
	id, err := randomHex(8)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to create token"))
	}
	secretPart, err := randomToken()
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to create token"))
	}
	prefix := "mb_" + id
	secret := prefix + "_" + secretPart
	stored, err := s.opts.Store.CreateAPIToken(ctx, id, name, prefix, hashToken(secret), role, s.now())
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to store token"))
	}
	return connect.NewResponse(&motherbasev1.CreateAPITokenResponse{
		Token:  protoAPIToken(&stored),
		Secret: secret,
	}), nil
}

func requireAdmin(ctx context.Context) (principal.Principal, error) {
	p, ok := principal.FromContext(ctx)
	if !ok || !p.IsAuthenticated() {
		return principal.Principal{}, connect.NewError(connect.CodeUnauthenticated, errors.New("authentication required"))
	}
	if !p.IsAdmin() {
		return principal.Principal{}, connect.NewError(connect.CodePermissionDenied, errors.New("admin role required"))
	}
	return p, nil
}

func (s *Service) ListAPITokens(ctx context.Context, _ *connect.Request[motherbasev1.ListAPITokensRequest]) (*connect.Response[motherbasev1.ListAPITokensResponse], error) {
	if _, err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	tokens, err := s.opts.Store.ListAPITokens(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to list tokens"))
	}
	response := make([]*motherbasev1.APIToken, 0, len(tokens))
	for i := range tokens {
		response = append(response, protoAPIToken(&tokens[i]))
	}
	return connect.NewResponse(&motherbasev1.ListAPITokensResponse{Tokens: response}), nil
}

func (s *Service) RevokeAPIToken(ctx context.Context, req *connect.Request[motherbasev1.RevokeAPITokenRequest]) (*connect.Response[motherbasev1.RevokeAPITokenResponse], error) {
	if _, err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	if req == nil || req.Msg == nil || strings.TrimSpace(req.Msg.Id) == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("id is required"))
	}
	if err := s.opts.Store.RevokeAPIToken(ctx, strings.TrimSpace(req.Msg.Id), s.now()); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, connect.NewError(connect.CodeNotFound, errors.New("token not found"))
		}
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to revoke token"))
	}
	return connect.NewResponse(&motherbasev1.RevokeAPITokenResponse{}), nil
}

func protoAPIToken(token *store.APIToken) *motherbasev1.APIToken {
	out := &motherbasev1.APIToken{
		Id:        token.ID,
		Name:      token.Name,
		Role:      protoRole(token.Role),
		Prefix:    token.Prefix,
		CreatedAt: formatTime(token.CreatedAt),
	}
	if token.LastUsedAt != nil {
		out.LastUsedAt = formatTime(*token.LastUsedAt)
	}
	if token.RevokedAt != nil {
		out.RevokedAt = formatTime(*token.RevokedAt)
	}
	return out
}
