package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/tai-kun/motherbase/internal/configspec"
	"github.com/tai-kun/motherbase/internal/principal"
)

const (
	jwksCacheMax     = 8
	jwksHTTPTimeout  = 5 * time.Second
	jwtVerifyTimeout = 5 * time.Second
)

type jwksCacheEntry struct {
	keySet *oidc.RemoteKeySet
	cancel context.CancelFunc
}

func (s *Service) authenticatePerimeter(ctx context.Context, r *http.Request, spec *configspec.Spec) principal.Principal {
	if strings.TrimSpace(r.Header.Get("Cf-Access-Jwt-Assertion")) != "" {
		return s.verifyCloudflareAccess(ctx, r, spec)
	}
	if len(spec.Auth.Perimeter.Tailscale.TrustedCIDRs) > 0 {
		if p, ok := verifyTailscale(r, &spec.Auth.Perimeter); ok {
			return p
		}
	}
	return principal.Anonymous()
}

func (s *Service) remoteKeySet(ctx context.Context, jwksURL string) *oidc.RemoteKeySet {
	s.jwksMu.Lock()
	defer s.jwksMu.Unlock()
	if entry, ok := s.jwksCache[jwksURL]; ok {
		s.touchJWKSLocked(jwksURL)
		return entry.keySet
	}
	keyContext := context.Background()
	if client, ok := ctx.Value(oauth2.HTTPClient).(*http.Client); ok && client != nil {
		keyContext = context.WithValue(keyContext, oauth2.HTTPClient, client)
	} else {
		keyContext = context.WithValue(keyContext, oauth2.HTTPClient, &http.Client{Timeout: jwksHTTPTimeout})
	}
	for len(s.jwksOrder) >= jwksCacheMax {
		oldest := s.jwksOrder[0]
		s.jwksOrder = s.jwksOrder[1:]
		if entry, ok := s.jwksCache[oldest]; ok {
			if entry.cancel != nil {
				entry.cancel()
			}
			delete(s.jwksCache, oldest)
		}
	}
	keyContext, cancel := context.WithCancel(keyContext)
	keySet := oidc.NewRemoteKeySet(keyContext, jwksURL)
	s.jwksCache[jwksURL] = &jwksCacheEntry{keySet: keySet, cancel: cancel}
	s.jwksOrder = append(s.jwksOrder, jwksURL)
	return keySet
}

func (s *Service) touchJWKSLocked(jwksURL string) {
	for i, candidate := range s.jwksOrder {
		if candidate != jwksURL {
			continue
		}
		s.jwksOrder = append(s.jwksOrder[:i], s.jwksOrder[i+1:]...)
		s.jwksOrder = append(s.jwksOrder, jwksURL)
		return
	}
	s.jwksOrder = append(s.jwksOrder, jwksURL)
}

type perimeterIdentity struct {
	Subject string
	Email   string
	Login   string
}

func perimeterUserID(provider, subject, email, login string) string {
	seed := provider + "\x00" + strings.ToLower(strings.TrimSpace(subject)) +
		"\x00" + strings.ToLower(strings.TrimSpace(email)) +
		"\x00" + strings.ToLower(strings.TrimSpace(login))
	sum := sha256.Sum256([]byte(seed))
	return "perimeter-" + hex.EncodeToString(sum[:16])
}

func matchPerimeterRoleMappings(mappings []configspec.RoleMapping, identity perimeterIdentity) (principal.Role, bool) {
	if identity.Subject != "" {
		for _, mapping := range mappings {
			subject := strings.TrimSpace(mapping.Subject)
			if subject != "" && subject == identity.Subject {
				return parseMappedRole(mapping.Role)
			}
		}
	}
	if identity.Email != "" {
		for _, mapping := range mappings {
			email := strings.TrimSpace(mapping.Email)
			if email != "" && strings.EqualFold(email, identity.Email) {
				return parseMappedRole(mapping.Role)
			}
		}
	}
	if identity.Login != "" {
		var matchedRole principal.Role
		for _, mapping := range mappings {
			login := strings.TrimSpace(mapping.Login)
			if login == "" || !strings.EqualFold(login, identity.Login) {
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

func resolvePerimeterRole(cfg *configspec.PerimeterAuth, identity perimeterIdentity) principal.Role {
	if role, ok := matchPerimeterRoleMappings(cfg.RoleMappings, identity); ok {
		return role
	}
	if role, ok := parseMappedRole(cfg.DefaultRole); ok {
		return role
	}
	return ""
}

func (s *Service) verifyCloudflareAccess(ctx context.Context, r *http.Request, spec *configspec.Spec) principal.Principal {
	cf := spec.Auth.Perimeter.CloudflareAccess
	rawToken := strings.TrimSpace(r.Header.Get("Cf-Access-Jwt-Assertion"))
	teamDomain := strings.TrimSpace(cf.TeamDomain)
	audience := strings.TrimSpace(cf.Audience)
	if rawToken == "" || teamDomain == "" || audience == "" {
		return principal.Anonymous()
	}
	parsed, err := url.Parse(teamDomain)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil {
		return principal.Anonymous()
	}
	base := strings.TrimRight(teamDomain, "/")
	issuer := base
	jwksURL := base + "/cdn-cgi/access/certs"
	keySet := s.remoteKeySet(ctx, jwksURL)
	verifier := oidc.NewVerifier(issuer, keySet, &oidc.Config{
		ClientID: audience,
		Now:      s.opts.Now,
	})
	verifyCtx, cancel := context.WithTimeout(ctx, jwtVerifyTimeout)
	idToken, err := verifier.Verify(verifyCtx, rawToken)
	cancel()
	if err != nil {
		s.opts.Logger.Debug("cloudflare access token rejected", "error", err)
		return principal.Anonymous()
	}
	var claims struct {
		Email             string        `json:"email"`
		EmailVerified     *flexibleBool `json:"email_verified"`
		Subject           string        `json:"sub"`
		PreferredUsername string        `json:"preferred_username"`
	}
	if err := idToken.Claims(&claims); err != nil {
		s.opts.Logger.Debug("cloudflare access claims rejected", "error", err)
		return principal.Anonymous()
	}
	if claims.EmailVerified != nil && !bool(*claims.EmailVerified) {
		s.opts.Logger.Debug("cloudflare access email explicitly unverified")
		return principal.Anonymous()
	}
	subject := strings.TrimSpace(claims.Subject)
	email := strings.TrimSpace(claims.Email)
	username := email
	if username == "" {
		username = subject
	}
	if username == "" {
		username = strings.TrimSpace(claims.PreferredUsername)
	}
	if username == "" {
		return principal.Anonymous()
	}
	role := resolvePerimeterRole(&spec.Auth.Perimeter, perimeterIdentity{
		Subject: subject,
		Email:   email,
		Login:   username,
	})
	if role == "" {
		return principal.Anonymous()
	}
	return principal.Principal{
		Kind:     principal.KindPerimeter,
		UserID:   perimeterUserID("cloudflare_access", subject, email, username),
		Username: username,
		Email:    email,
		Role:     role,
	}
}

func verifyTailscale(r *http.Request, cfg *configspec.PerimeterAuth) (principal.Principal, bool) {
	peer := parseRemoteIP(r.RemoteAddr)
	if peer == nil {
		return principal.Principal{}, false
	}
	if !ipInExactIPs(peer, parseExactIPs(cfg.Tailscale.HeaderTrustedProxies)) {
		return principal.Principal{}, false
	}
	effective := peer
	trustedProxies := parseNetworks(cfg.TrustedProxies)
	if ipInNetworks(peer, trustedProxies) {
		values := r.Header.Values("X-Forwarded-For")
		if len(values) > 0 {
			resolved, ok := resolveTrustedForwardedFor(values, trustedProxies)
			if !ok {
				return principal.Principal{}, false
			}
			effective = resolved
		}
	}
	trusted := parseNetworks(cfg.Tailscale.TrustedCIDRs)
	if !ipInNetworks(effective, trusted) {
		return principal.Principal{}, false
	}
	login := strings.TrimSpace(r.Header.Get("Tailscale-User-Login"))
	if login == "" {
		return principal.Principal{}, false
	}
	role := resolvePerimeterRole(cfg, perimeterIdentity{Email: login, Login: login})
	if role == "" {
		return principal.Principal{}, false
	}
	return principal.Principal{
		Kind:     principal.KindPerimeter,
		UserID:   perimeterUserID("tailscale", "", login, login),
		Username: login,
		Email:    login,
		Role:     role,
	}, true
}

func resolveTrustedForwardedFor(values []string, trustedProxies []*net.IPNet) (net.IP, bool) {
	forwarded := strings.Join(values, ",")
	if strings.TrimSpace(forwarded) == "" {
		return nil, false
	}
	parts := strings.Split(forwarded, ",")
	if len(parts) > 64 {
		return nil, false
	}
	ips := make([]net.IP, 0, len(parts))
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			return nil, false
		}
		ip := parseIP(trimmed)
		if ip == nil {
			return nil, false
		}
		ips = append(ips, ip)
	}
	for i := len(ips) - 1; i >= 0; i-- {
		if ipInNetworks(ips[i], trustedProxies) {
			continue
		}
		return ips[i], true
	}
	return nil, false
}

func parseExactIPs(entries []string) []net.IP {
	ips := make([]net.IP, 0, len(entries))
	for _, entry := range entries {
		trimmed := strings.TrimSpace(entry)
		if trimmed == "" || strings.Contains(trimmed, "/") {
			continue
		}
		if ip := parseIP(trimmed); ip != nil {
			ips = append(ips, ip)
		}
	}
	return ips
}

func ipInExactIPs(ip net.IP, ips []net.IP) bool {
	if ip == nil {
		return false
	}
	for _, candidate := range ips {
		if candidate != nil && candidate.Equal(ip) {
			return true
		}
	}
	return false
}

func parseIP(value string) net.IP {
	trimmed := strings.TrimSpace(value)
	trimmed = strings.TrimPrefix(trimmed, "[")
	trimmed = strings.TrimSuffix(trimmed, "]")
	if idx := strings.IndexByte(trimmed, '%'); idx >= 0 {
		trimmed = trimmed[:idx]
	}
	return net.ParseIP(trimmed)
}

func parseRemoteIP(remoteAddr string) net.IP {
	trimmed := strings.TrimSpace(remoteAddr)
	if host, _, err := net.SplitHostPort(trimmed); err == nil {
		return parseIP(host)
	}
	return parseIP(trimmed)
}

func parseNetworks(entries []string) []*net.IPNet {
	networks := make([]*net.IPNet, 0, len(entries))
	for _, entry := range entries {
		trimmed := strings.TrimSpace(entry)
		if trimmed == "" {
			continue
		}
		if strings.Contains(trimmed, "/") {
			if _, network, err := net.ParseCIDR(trimmed); err == nil {
				networks = append(networks, network)
			}
			continue
		}
		ip := parseIP(trimmed)
		if ip == nil {
			continue
		}
		if v4 := ip.To4(); v4 != nil {
			networks = append(networks, &net.IPNet{IP: v4, Mask: net.CIDRMask(32, 32)})
		} else {
			networks = append(networks, &net.IPNet{IP: ip, Mask: net.CIDRMask(128, 128)})
		}
	}
	return networks
}

func ipInNetworks(ip net.IP, networks []*net.IPNet) bool {
	if ip == nil {
		return false
	}
	for _, network := range networks {
		if network.Contains(ip) {
			return true
		}
	}
	return false
}
