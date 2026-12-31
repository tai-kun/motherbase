package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"connectrpc.com/connect"

	motherbasev1 "github.com/tai-kun/motherbase/gen/go/motherbase/v1"
	"github.com/tai-kun/motherbase/internal/configspec"
	"github.com/tai-kun/motherbase/internal/principal"
	"github.com/tai-kun/motherbase/internal/store"
)

const (
	oidcStateTTL         = 10 * time.Minute
	oidcProviderCacheMax = 8
	oidcDiscoveryTimeout = 5 * time.Second
	oidcExchangeTimeout  = 10 * time.Second
	maxPendingAuthFlows  = 1024
	oidcFlowCookieMaxAge = int(oidcStateTTL / time.Second)
)

type oidcFlowState struct {
	Provider        *oidc.Provider
	ClientID        string
	ClientSecretRef string
	RedirectURL     string
	RedirectTo      string
	Nonce           string
	Verifier        string
	ExpiresAt       time.Time
	storedSeq       uint64
}

type oidcProviderEntry struct {
	provider *oidc.Provider
}

type oidcProviderFlight struct {
	done     chan struct{}
	provider *oidc.Provider
	err      error
}

type flexibleBool bool

func (b *flexibleBool) UnmarshalJSON(data []byte) error {
	value := strings.TrimSpace(string(data))
	switch value {
	case "true", `"true"`, "1", `"1"`:
		*b = true
		return nil
	case "false", `"false"`, "0", `"0"`, "null":
		*b = false
		return nil
	default:
		return errors.New("invalid boolean claim")
	}
}

func sanitizeRedirectTarget(target string) (string, error) {
	if target == "" {
		return "/", nil
	}
	if !strings.HasPrefix(target, "/") || strings.HasPrefix(target, "//") {
		return "", errors.New("redirect_to must be a relative path")
	}
	if strings.ContainsAny(target, "\\\r\n\x00") {
		return "", errors.New("redirect_to contains invalid characters")
	}
	parsed, err := url.Parse(target)
	if err != nil || parsed.IsAbs() || parsed.Host != "" || parsed.Scheme != "" {
		return "", errors.New("redirect_to must be a relative path")
	}
	if !strings.HasPrefix(parsed.Path, "/") || strings.HasPrefix(parsed.Path, "//") {
		return "", errors.New("redirect_to must be a relative path")
	}
	return target, nil
}

func safeStoredRedirect(target string) string {
	sanitized, err := sanitizeRedirectTarget(target)
	if err != nil {
		return "/"
	}
	return sanitized
}

func (s *Service) resolveOIDCSecret(ctx context.Context, name string) (string, error) {
	if s.opts.SecretResolver == nil {
		return "", errors.New("oidc secret resolver is not configured")
	}
	if strings.TrimSpace(name) == "" {
		return "", errors.New("oidc client secret reference is empty")
	}
	value, err := s.opts.SecretResolver.Resolve(ctx, name)
	if err != nil {
		return "", err
	}
	if value == "" {
		return "", errors.New("oidc client secret is empty")
	}
	return value, nil
}

func (s *Service) purgeOIDCStatesLocked(now time.Time) {
	for state := range s.oidcStates {
		if !s.oidcStates[state].ExpiresAt.After(now) {
			delete(s.oidcStates, state)
		}
	}
}

func (s *Service) storeOIDCState(state string, flow *oidcFlowState) {
	now := s.now()
	s.oidcMu.Lock()
	defer s.oidcMu.Unlock()
	s.purgeOIDCStatesLocked(now)
	if len(s.oidcStates) >= maxPendingAuthFlows {
		var (
			oldestState  string
			oldestExpiry time.Time
			oldestSeq    uint64
		)
		for candidate := range s.oidcStates {
			existing := s.oidcStates[candidate]
			if oldestState == "" || existing.ExpiresAt.Before(oldestExpiry) ||
				(existing.ExpiresAt.Equal(oldestExpiry) && existing.storedSeq < oldestSeq) {
				oldestState = candidate
				oldestExpiry = existing.ExpiresAt
				oldestSeq = existing.storedSeq
			}
		}
		if oldestState != "" {
			delete(s.oidcStates, oldestState)
		}
	}
	s.oidcSeq++
	flow.storedSeq = s.oidcSeq
	s.oidcStates[state] = *flow
}

func (s *Service) consumeOIDCState(state string) (oidcFlowState, bool) {
	if state == "" {
		return oidcFlowState{}, false
	}
	now := s.now()
	s.oidcMu.Lock()
	defer s.oidcMu.Unlock()
	s.purgeOIDCStatesLocked(now)
	flow, ok := s.oidcStates[state]
	if !ok {
		return oidcFlowState{}, false
	}
	delete(s.oidcStates, state)
	if !flow.ExpiresAt.After(now) {
		return oidcFlowState{}, false
	}
	return flow, true
}

func (s *Service) oidcProvider(ctx context.Context, issuer string) (*oidc.Provider, error) {
	s.oidcProviderMu.Lock()
	if entry, ok := s.oidcProviders[issuer]; ok {
		s.touchOIDCProviderLocked(issuer)
		s.oidcProviderMu.Unlock()
		return entry.provider, nil
	}
	if s.oidcProviderInflight == nil {
		s.oidcProviderInflight = make(map[string]*oidcProviderFlight)
	}
	if flight, ok := s.oidcProviderInflight[issuer]; ok {
		s.oidcProviderMu.Unlock()
		select {
		case <-flight.done:
			return flight.provider, flight.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	flight := &oidcProviderFlight{done: make(chan struct{})}
	s.oidcProviderInflight[issuer] = flight
	s.oidcProviderMu.Unlock()

	discoveryCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), oidcDiscoveryTimeout)
	provider, err := oidc.NewProvider(discoveryCtx, issuer)
	cancel()

	flight.provider = provider
	flight.err = err

	s.oidcProviderMu.Lock()
	delete(s.oidcProviderInflight, issuer)
	if err == nil {
		if entry, ok := s.oidcProviders[issuer]; ok {
			s.touchOIDCProviderLocked(issuer)
			flight.provider = entry.provider
		} else {
			for len(s.oidcProviderOrder) >= oidcProviderCacheMax {
				oldest := s.oidcProviderOrder[0]
				s.oidcProviderOrder = s.oidcProviderOrder[1:]
				delete(s.oidcProviders, oldest)
			}
			s.oidcProviders[issuer] = &oidcProviderEntry{provider: provider}
			s.oidcProviderOrder = append(s.oidcProviderOrder, issuer)
		}
	}
	close(flight.done)
	s.oidcProviderMu.Unlock()

	return flight.provider, flight.err
}

func (s *Service) touchOIDCProviderLocked(issuer string) {
	for i, candidate := range s.oidcProviderOrder {
		if candidate != issuer {
			continue
		}
		s.oidcProviderOrder = append(s.oidcProviderOrder[:i], s.oidcProviderOrder[i+1:]...)
		s.oidcProviderOrder = append(s.oidcProviderOrder, issuer)
		return
	}
	s.oidcProviderOrder = append(s.oidcProviderOrder, issuer)
}

func (s *Service) oidcFlowCookieName() string {
	if s.opts.SecureCookies {
		return SecureOIDCFlowCookieName
	}
	return OIDCFlowCookieName
}

func (s *Service) oidcFlowCookiePath() string {
	if s.opts.SecureCookies {
		return "/"
	}
	return "/auth/oidc/callback"
}

func (s *Service) oidcFlowCookie(value string, expiresAt time.Time, maxAge int) *http.Cookie {
	//nolint:gosec // Secure is configurable for local HTTP development
	return &http.Cookie{
		Name:     s.oidcFlowCookieName(),
		Value:    value,
		Path:     s.oidcFlowCookiePath(),
		Expires:  expiresAt.UTC(),
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   s.opts.SecureCookies,
		SameSite: http.SameSiteLaxMode,
	}
}

func (s *Service) clearOIDCFlowCookie() *http.Cookie {
	return s.oidcFlowCookie("", time.Unix(0, 0).UTC(), -1)
}

func (s *Service) signOIDCFlow(state string, expiresAt time.Time) string {
	payload := state + "|" + strconv.FormatInt(expiresAt.Unix(), 10)
	payloadEncoded := base64.RawURLEncoding.EncodeToString([]byte(payload))
	mac := hmac.New(sha256.New, s.flowKey)
	_, _ = mac.Write([]byte(payloadEncoded))
	signature := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return payloadEncoded + "." + signature
}

func (s *Service) verifyOIDCFlowCookie(value string, now time.Time) (string, bool) {
	if value == "" {
		return "", false
	}
	payloadEncoded, signatureEncoded, ok := strings.Cut(value, ".")
	if !ok || payloadEncoded == "" || signatureEncoded == "" || strings.Contains(signatureEncoded, ".") {
		return "", false
	}
	providedSignature, err := base64.RawURLEncoding.Strict().DecodeString(signatureEncoded)
	if err != nil || len(providedSignature) != sha256.Size {
		return "", false
	}
	mac := hmac.New(sha256.New, s.flowKey)
	_, _ = mac.Write([]byte(payloadEncoded))
	if !hmac.Equal(providedSignature, mac.Sum(nil)) {
		return "", false
	}
	payload, err := base64.RawURLEncoding.Strict().DecodeString(payloadEncoded)
	if err != nil {
		return "", false
	}
	state, expiresRaw, ok := strings.Cut(string(payload), "|")
	if !ok || state == "" || expiresRaw == "" || strings.Contains(expiresRaw, "|") {
		return "", false
	}
	expiresUnix, err := strconv.ParseInt(expiresRaw, 10, 64)
	if err != nil || now.Unix() >= expiresUnix {
		return "", false
	}
	return state, true
}

func (s *Service) OIDCLoginURL(ctx context.Context, req *connect.Request[motherbasev1.OIDCLoginURLRequest]) (*connect.Response[motherbasev1.OIDCLoginURLResponse], error) {
	spec := s.currentSpec()
	if authMode(spec) != "builtin" {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("oidc is disabled in perimeter mode"))
	}
	cfg := spec.Auth.Builtin.OIDC
	if !cfg.Enabled {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("oidc is disabled"))
	}
	redirectTo := ""
	if req != nil && req.Msg != nil {
		redirectTo = req.Msg.RedirectTo
	}
	safeRedirect, err := sanitizeRedirectTarget(redirectTo)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}
	if strings.TrimSpace(cfg.IssuerURL) == "" || strings.TrimSpace(cfg.ClientID) == "" ||
		strings.TrimSpace(cfg.RedirectURL) == "" || strings.TrimSpace(cfg.ClientSecretRef) == "" {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("oidc is not configured"))
	}
	clientSecret, err := s.resolveOIDCSecret(ctx, cfg.ClientSecretRef)
	if err != nil {
		s.opts.Logger.Debug("oidc client secret unavailable", "error", err)
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("oidc client secret is unavailable"))
	}
	provider, err := s.oidcProvider(ctx, cfg.IssuerURL)
	if err != nil {
		s.opts.Logger.Debug("oidc discovery failed", "error", err)
		return nil, connect.NewError(connect.CodeUnavailable, errors.New("oidc discovery failed"))
	}
	conf := &oauth2.Config{
		ClientID:     cfg.ClientID,
		ClientSecret: clientSecret,
		Endpoint:     provider.Endpoint(),
		RedirectURL:  cfg.RedirectURL,
		Scopes:       []string{oidc.ScopeOpenID, "profile", "email"},
	}
	state, err := randomToken()
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to create oidc state"))
	}
	nonce, err := randomToken()
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to create oidc nonce"))
	}
	verifier, err := randomToken()
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to create oidc verifier"))
	}
	authURL := conf.AuthCodeURL(state, oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier))
	expiresAt := s.now().Add(oidcStateTTL)
	flow := oidcFlowState{
		Provider:        provider,
		ClientID:        cfg.ClientID,
		ClientSecretRef: cfg.ClientSecretRef,
		RedirectURL:     cfg.RedirectURL,
		RedirectTo:      safeRedirect,
		Nonce:           nonce,
		Verifier:        verifier,
		ExpiresAt:       expiresAt,
	}
	s.storeOIDCState(state, &flow)
	response := connect.NewResponse(&motherbasev1.OIDCLoginURLResponse{Url: authURL})
	flowCookie := s.oidcFlowCookie(s.signOIDCFlow(state, expiresAt), expiresAt, oidcFlowCookieMaxAge)
	response.Header().Add("Set-Cookie", flowCookie.String())
	return response, nil
}

type oidcClaims struct {
	Email             string       `json:"email"`
	EmailVerified     flexibleBool `json:"email_verified"`
	PreferredUsername string       `json:"preferred_username"`
	Subject           string       `json:"sub"`
}

type oidcRoleIdentity struct {
	Subject          string
	Email            string
	EmailVerified    bool
	PreferredLogin   string
	ExistingUsername string
}

func parseMappedRole(value string) (principal.Role, bool) {
	switch principal.Role(strings.TrimSpace(value)) {
	case principal.RoleAdmin:
		return principal.RoleAdmin, true
	case principal.RoleOperator:
		return principal.RoleOperator, true
	case principal.RoleViewer:
		return principal.RoleViewer, true
	default:
		return "", false
	}
}

func matchOIDCRoleMappings(mappings []configspec.RoleMapping, identity oidcRoleIdentity) (principal.Role, bool) {
	if identity.Subject != "" {
		for _, mapping := range mappings {
			subject := strings.TrimSpace(mapping.Subject)
			if subject != "" && subject == identity.Subject {
				return parseMappedRole(mapping.Role)
			}
		}
	}
	if identity.Email != "" && identity.EmailVerified {
		for _, mapping := range mappings {
			email := strings.TrimSpace(mapping.Email)
			if email != "" && strings.EqualFold(email, identity.Email) {
				return parseMappedRole(mapping.Role)
			}
		}
	}
	loginCandidates := make([]string, 0, 2)
	if login := strings.TrimSpace(identity.PreferredLogin); login != "" {
		loginCandidates = append(loginCandidates, login)
	}
	if login := strings.TrimSpace(identity.ExistingUsername); login != "" {
		loginCandidates = append(loginCandidates, login)
	}
	if len(loginCandidates) > 0 {
		var matchedRole principal.Role
		for _, mapping := range mappings {
			login := strings.TrimSpace(mapping.Login)
			if login == "" {
				continue
			}
			matched := false
			for _, candidate := range loginCandidates {
				if strings.EqualFold(login, candidate) {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
			role, ok := parseMappedRole(mapping.Role)
			if !ok {
				return "", false
			}
			if matchedRole == "" {
				matchedRole = role
			} else if matchedRole != role {
				return "", false
			}
		}
		if matchedRole != "" {
			return matchedRole, true
		}
	}
	return "", false
}

func resolveOIDCRole(cfg *configspec.OIDC, identity oidcRoleIdentity) (principal.Role, bool) {
	if len(cfg.AllowedEmails) > 0 {
		if identity.Email == "" || !identity.EmailVerified {
			return "", false
		}
		allowed := false
		for _, candidate := range cfg.AllowedEmails {
			if strings.EqualFold(strings.TrimSpace(candidate), identity.Email) {
				allowed = true
				break
			}
		}
		if !allowed {
			return "", false
		}
	}
	if len(cfg.RoleMappings) > 0 {
		role, ok := matchOIDCRoleMappings(cfg.RoleMappings, identity)
		if !ok {
			return "", false
		}
		return role, true
	}
	return principal.RoleViewer, true
}

func (s *Service) HandleOIDCCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	reject := func(status int, message string) {
		http.SetCookie(w, s.clearOIDCFlowCookie())
		http.Error(w, message, status)
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		reject(http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	query := r.URL.Query()
	state := query.Get("state")
	flowCookie, err := r.Cookie(s.oidcFlowCookieName())
	cookieState, ok := "", false
	if err == nil && flowCookie != nil {
		cookieState, ok = s.verifyOIDCFlowCookie(flowCookie.Value, s.now())
	}
	if !ok || !constantTimeEqual(cookieState, state) {
		reject(http.StatusBadRequest, "invalid oidc state")
		return
	}
	flow, ok := s.consumeOIDCState(state)
	if !ok {
		reject(http.StatusBadRequest, "invalid oidc state")
		return
	}
	if providerErr := query.Get("error"); providerErr != "" {
		s.opts.Logger.Debug("oidc provider returned error", "error", providerErr)
		reject(http.StatusBadRequest, "oidc authorization failed")
		return
	}
	code := query.Get("code")
	if code == "" {
		reject(http.StatusBadRequest, "missing oidc code")
		return
	}
	clientSecret, err := s.resolveOIDCSecret(r.Context(), flow.ClientSecretRef)
	if err != nil {
		s.opts.Logger.Debug("oidc client secret unavailable", "error", err)
		reject(http.StatusUnauthorized, "oidc authentication failed")
		return
	}
	conf := &oauth2.Config{
		ClientID:     flow.ClientID,
		ClientSecret: clientSecret,
		Endpoint:     flow.Provider.Endpoint(),
		RedirectURL:  flow.RedirectURL,
		Scopes:       []string{oidc.ScopeOpenID, "profile", "email"},
	}
	exchangeCtx, cancel := context.WithTimeout(r.Context(), oidcExchangeTimeout)
	token, err := conf.Exchange(exchangeCtx, code, oauth2.VerifierOption(flow.Verifier))
	cancel()
	if err != nil {
		s.opts.Logger.Debug("oidc token exchange failed", "error", err)
		reject(http.StatusUnauthorized, "oidc authentication failed")
		return
	}
	rawIDToken, ok := token.Extra("id_token").(string)
	if !ok || rawIDToken == "" {
		reject(http.StatusUnauthorized, "oidc authentication failed")
		return
	}
	verifyCtx, cancel := context.WithTimeout(r.Context(), oidcExchangeTimeout)
	idToken, err := flow.Provider.Verifier(&oidc.Config{ClientID: flow.ClientID, Now: s.opts.Now}).Verify(verifyCtx, rawIDToken)
	cancel()
	if err != nil {
		s.opts.Logger.Debug("oidc id token verification failed", "error", err)
		reject(http.StatusUnauthorized, "oidc authentication failed")
		return
	}
	if subtle.ConstantTimeCompare([]byte(idToken.Nonce), []byte(flow.Nonce)) != 1 {
		s.opts.Logger.Debug("oidc nonce mismatch")
		reject(http.StatusUnauthorized, "oidc authentication failed")
		return
	}
	var claims oidcClaims
	if err := idToken.Claims(&claims); err != nil {
		reject(http.StatusUnauthorized, "oidc authentication failed")
		return
	}
	spec := s.currentSpec()
	if authMode(spec) != "builtin" || !spec.Auth.Builtin.OIDC.Enabled {
		reject(http.StatusBadRequest, "oidc is disabled")
		return
	}
	issuer := strings.TrimSpace(idToken.Issuer)
	subject := strings.TrimSpace(idToken.Subject)
	if issuer == "" || subject == "" {
		s.opts.Logger.Debug("oidc id token missing issuer or subject")
		reject(http.StatusUnauthorized, "oidc authentication failed")
		return
	}
	if claimSubject := strings.TrimSpace(claims.Subject); claimSubject != "" && claimSubject != subject {
		s.opts.Logger.Debug("oidc subject claim mismatch")
		reject(http.StatusUnauthorized, "oidc authentication failed")
		return
	}
	email := strings.TrimSpace(claims.Email)
	emailVerified := bool(claims.EmailVerified)
	preferredUsername := strings.TrimSpace(claims.PreferredUsername)
	cfg := spec.Auth.Builtin.OIDC
	if cfg.RequireEmailVerified && (email == "" || !emailVerified) {
		s.opts.Logger.Debug("oidc email is not verified")
		reject(http.StatusUnauthorized, "oidc authentication failed")
		return
	}
	existing, existingErr := s.opts.Store.UserByOIDCSubject(r.Context(), issuer, subject)
	existingUsername := ""
	if existingErr == nil {
		existingUsername = existing.Username
	} else if !errors.Is(existingErr, store.ErrNotFound) {
		s.opts.Logger.Debug("oidc user lookup failed", "error", existingErr)
		reject(http.StatusUnauthorized, "oidc authentication failed")
		return
	}
	role, ok := resolveOIDCRole(&cfg, oidcRoleIdentity{
		Subject:          subject,
		Email:            email,
		EmailVerified:    emailVerified,
		PreferredLogin:   preferredUsername,
		ExistingUsername: existingUsername,
	})
	if !ok {
		s.opts.Logger.Debug("oidc login denied by role policy", "issuer", issuer, "subject", subject)
		reject(http.StatusUnauthorized, "oidc authentication failed")
		return
	}
	user, err := s.provisionOIDCUser(r.Context(), issuer, subject, preferredUsername, email, emailVerified, role)
	if err != nil {
		s.opts.Logger.Debug("oidc user provisioning failed", "error", err)
		reject(http.StatusUnauthorized, "oidc authentication failed")
		return
	}
	cookie, err := s.createSession(r.Context(), user.ID)
	if err != nil {
		reject(http.StatusUnauthorized, "oidc authentication failed")
		return
	}
	http.SetCookie(w, cookie)
	http.SetCookie(w, s.clearOIDCFlowCookie())
	w.Header().Set("Location", safeStoredRedirect(flow.RedirectTo))
	w.WriteHeader(http.StatusSeeOther)
}

func oidcUsernameCandidates(preferredUsername, email, issuer, subject string) []string {
	source := preferredUsername
	if source == "" {
		source = email
	}
	if source == "" {
		source = subject
	}
	base := sanitizeOIDCUsername(source)
	sum := sha256.Sum256([]byte(issuer + "\x00" + subject))
	hashSuffix := hex.EncodeToString(sum[:])
	truncated := base
	if len(truncated) > 54 {
		truncated = truncated[:54]
	}
	candidates := make([]string, 0, 8)
	seen := make(map[string]struct{}, 8)
	add := func(candidate string) {
		if !validUsername(candidate) {
			return
		}
		if _, ok := seen[candidate]; ok {
			return
		}
		seen[candidate] = struct{}{}
		candidates = append(candidates, candidate)
	}
	add(base)
	add(truncated + "-" + hashSuffix[:8])
	add("oidc-" + hashSuffix[:16])
	for i := 1; len(candidates) < 32; i++ {
		add("oidc-" + hashSuffix[:16] + "-" + strconv.Itoa(i))
	}
	return candidates
}

func (s *Service) updateProvisionedOIDCUser(ctx context.Context, user *store.User, email string, emailVerified bool, role principal.Role) (store.User, error) {
	if email != "" && emailVerified && !strings.EqualFold(user.Email, email) {
		if err := s.opts.Store.UpdateUserEmail(ctx, user.ID, email); err != nil {
			return store.User{}, err
		}
		user.Email = email
	}
	if role != user.Role {
		if err := s.opts.Store.UpdateUserRole(ctx, user.ID, role); err != nil {
			return store.User{}, err
		}
		user.Role = role
	}
	return *user, nil
}

func (s *Service) provisionOIDCUser(ctx context.Context, issuer, subject, preferredUsername, email string, emailVerified bool, role principal.Role) (store.User, error) {
	existing, err := s.opts.Store.UserByOIDCSubject(ctx, issuer, subject)
	if err == nil {
		return s.updateProvisionedOIDCUser(ctx, &existing, email, emailVerified, role)
	}
	if !errors.Is(err, store.ErrNotFound) {
		return store.User{}, err
	}
	for _, candidate := range oidcUsernameCandidates(preferredUsername, email, issuer, subject) {
		user, createErr := s.opts.Store.CreateOIDCUser(ctx, candidate, email, "", role, issuer, subject)
		if createErr == nil {
			return user, nil
		}
		if !errors.Is(createErr, store.ErrConflict) {
			return store.User{}, createErr
		}
		if concurrent, lookupErr := s.opts.Store.UserByOIDCSubject(ctx, issuer, subject); lookupErr == nil {
			return s.updateProvisionedOIDCUser(ctx, &concurrent, email, emailVerified, role)
		}
	}
	return store.User{}, errors.New("could not provision oidc user")
}

func sanitizeOIDCUsername(raw string) string {
	value := strings.ToLower(strings.TrimSpace(raw))
	if at := strings.IndexByte(value, '@'); at > 0 {
		value = value[:at]
	}
	var builder strings.Builder
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			builder.WriteRune(r)
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			builder.WriteRune('-')
		default:
			builder.WriteRune('-')
		}
	}
	result := builder.String()
	result = strings.TrimLeft(result, "._-")
	if result == "" {
		return "user"
	}
	if len(result) > 63 {
		result = result[:63]
	}
	first := rune(result[0])
	if (first < 'a' || first > 'z') && (first < '0' || first > '9') {
		result = "u-" + result
		if len(result) > 63 {
			result = result[:63]
		}
	}
	return result
}
