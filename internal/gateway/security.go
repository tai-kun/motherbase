package gateway

import (
	"errors"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tai-kun/motherbase/internal/configspec"
	"github.com/tai-kun/motherbase/internal/principal"
)

const (
	hstsHeaderValue         = "max-age=31536000; includeSubDomains"
	rateLimiterMaxBuckets   = 4096
	rateLimiterIdleTTL      = 10 * time.Minute
	rateLimiterCleanupEvery = time.Minute

	defaultMaxBodyBytes    int64 = 8 << 20
	authServiceMaxBody     int64 = 1 << 20
	artifactServiceMaxBody int64 = 256 << 20
	s3ServiceMaxBody       int64 = 32 << 20
	s3HTTPMaxBody          int64 = 512 << 20

	defaultManagementCSP   = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self' ws: wss:; frame-ancestors 'none'; base-uri 'none'; object-src 'none'"
	corsExposeHeadersValue = "Grpc-Status, Grpc-Message"
	internalRuntimeRate    = 1000
	internalRuntimeBurst   = 2000
)

func defaultMaxBodyBytesForPath(path string) int64 {
	switch {
	case strings.HasPrefix(path, "/motherbase.v1.AuthService/"):
		return authServiceMaxBody
	case strings.HasPrefix(path, "/motherbase.v1.ArtifactService/"):
		return artifactServiceMaxBody
	case strings.HasPrefix(path, "/motherbase.v1.S3Service/"):
		return s3ServiceMaxBody
	case strings.HasPrefix(path, "/s3/"):
		return s3HTTPMaxBody
	default:
		return defaultMaxBodyBytes
	}
}

// SecuritySettings bundles gateway-wide CORS, response header, and rate limit
// policy. Use DefaultSecuritySettings for the canonical defaults.
type SecuritySettings struct {
	CORS      configspec.CORSConfig
	Headers   configspec.SecurityHeadersConfig
	RateLimit configspec.RateLimitConfig
}

// DefaultSecuritySettings returns the canonical default gateway security
// policy. Each call returns fresh slices.
func DefaultSecuritySettings() SecuritySettings {
	return SecuritySettings{
		CORS: configspec.CORSConfig{
			AllowedOrigins: []string{"*"},
			AllowedMethods: []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
			AllowedHeaders: []string{"Content-Type", "Authorization", "Connect-Protocol-Version", "Connect-Timeout-Ms", "Connect-Content-Encoding"},
			MaxAgeSeconds:  600,
		},
		Headers: configspec.SecurityHeadersConfig{
			ContentSecurityPolicy: defaultManagementCSP,
			FrameOptions:          "DENY",
			ReferrerPolicy:        "strict-origin-when-cross-origin",
			HSTS:                  true,
		},
		RateLimit: configspec.RateLimitConfig{
			Enabled:           true,
			RequestsPerSecond: 20,
			Burst:             40,
		},
	}
}

type corsPolicy struct {
	allowedOrigins   map[string]struct{}
	wildcard         bool
	allowCredentials bool
	methods          string
	headers          string
	maxAge           string
}

type securityState struct {
	headers configspec.SecurityHeadersConfig
	cors    corsPolicy
	rate    configspec.RateLimitConfig
}

func compileSecurity(settings *SecuritySettings) (*securityState, error) {
	if err := validateSecuritySettings(settings); err != nil {
		return nil, err
	}
	originMap := make(map[string]struct{}, len(settings.CORS.AllowedOrigins))
	wildcard := false
	for _, origin := range settings.CORS.AllowedOrigins {
		trimmed := strings.TrimSpace(origin)
		if trimmed == "*" {
			wildcard = true
			continue
		}
		if trimmed != "" {
			originMap[normalizeOrigin(trimmed)] = struct{}{}
		}
	}
	methods := strings.Join(settings.CORS.AllowedMethods, ", ")
	headersList := normalizeAllowedHeaders(settings.CORS.AllowedHeaders)
	headers := strings.Join(headersList, ", ")
	maxAge := ""
	if settings.CORS.MaxAgeSeconds > 0 {
		maxAge = strconv.Itoa(settings.CORS.MaxAgeSeconds)
	}
	headerSettings := settings.Headers
	if headerSettings.ContentSecurityPolicy == "" {
		headerSettings.ContentSecurityPolicy = defaultManagementCSP
	}
	return &securityState{
		headers: headerSettings,
		cors: corsPolicy{
			allowedOrigins:   originMap,
			wildcard:         wildcard,
			allowCredentials: settings.CORS.AllowCredentials,
			methods:          methods,
			headers:          headers,
			maxAge:           maxAge,
		},
		rate: settings.RateLimit,
	}, nil
}

func validateSecuritySettings(settings *SecuritySettings) error {
	rate := settings.RateLimit
	if math.IsNaN(rate.RequestsPerSecond) || math.IsInf(rate.RequestsPerSecond, 0) || rate.RequestsPerSecond <= 0 {
		return errors.New("gateway.rate_limit.requests_per_second must be a finite value greater than 0")
	}
	if rate.Burst < 1 {
		return errors.New("gateway.rate_limit.burst must be at least 1")
	}
	if settings.CORS.MaxAgeSeconds < 0 {
		return errors.New("gateway.cors.max_age_seconds must not be negative")
	}
	if settings.CORS.AllowCredentials {
		for _, origin := range settings.CORS.AllowedOrigins {
			if strings.TrimSpace(origin) == "*" {
				return errors.New("gateway.cors.allowed_origins cannot contain wildcard \"*\" when allow_credentials is true")
			}
		}
	}
	if err := validateOrigins("gateway.cors.allowed_origins", settings.CORS.AllowedOrigins); err != nil {
		return err
	}
	if err := validateHeaderValues("gateway.cors.allowed_methods", settings.CORS.AllowedMethods); err != nil {
		return err
	}
	if err := validateHeaderValues("gateway.cors.allowed_headers", settings.CORS.AllowedHeaders); err != nil {
		return err
	}
	headerFields := []struct {
		name  string
		value string
	}{
		{"gateway.security_headers.frame_options", settings.Headers.FrameOptions},
		{"gateway.security_headers.referrer_policy", settings.Headers.ReferrerPolicy},
		{"gateway.security_headers.content_security_policy", settings.Headers.ContentSecurityPolicy},
		{"gateway.security_headers.permissions_policy", settings.Headers.PermissionsPolicy},
	}
	for _, field := range headerFields {
		if hasInvalidHeaderValue(field.value) {
			return errors.New(field.name + " must not contain control characters")
		}
	}
	return nil
}

func validateHeaderValues(field string, values []string) error {
	for _, value := range values {
		if hasInvalidHeaderValue(value) {
			return errors.New(field + " must not contain control characters")
		}
	}
	return nil
}

func hasInvalidHeaderValue(value string) bool {
	return strings.ContainsAny(value, "\r\n\x00")
}

func applySecurityHeaders(header http.Header, cfg *configspec.SecurityHeadersConfig, r *http.Request) {
	header.Set("X-Content-Type-Options", "nosniff")
	if cfg.FrameOptions != "" {
		header.Set("X-Frame-Options", cfg.FrameOptions)
	}
	if cfg.ReferrerPolicy != "" {
		header.Set("Referrer-Policy", cfg.ReferrerPolicy)
	}
	if cfg.PermissionsPolicy != "" {
		header.Set("Permissions-Policy", cfg.PermissionsPolicy)
	}
	if cfg.ContentSecurityPolicy != "" {
		header.Set("Content-Security-Policy", cfg.ContentSecurityPolicy)
	}
	if cfg.HSTS && requestIsHTTPS(r) {
		header.Set("Strict-Transport-Security", hstsHeaderValue)
	}
}

func requestIsHTTPS(r *http.Request) bool {
	return r != nil && r.TLS != nil
}

func normalizeAllowedHeaders(headers []string) []string {
	legacy := []string{"Content-Type", "Authorization", "Connect-Protocol-Version", "X-MotherBase-Token"}
	if len(headers) == len(legacy) {
		matches := true
		for i := range legacy {
			if !strings.EqualFold(strings.TrimSpace(headers[i]), legacy[i]) {
				matches = false
				break
			}
		}
		if matches {
			return []string{"Content-Type", "Authorization", "Connect-Protocol-Version", "Connect-Timeout-Ms", "Connect-Content-Encoding"}
		}
	}
	out := make([]string, 0, len(headers))
	for _, header := range headers {
		if strings.EqualFold(strings.TrimSpace(header), "X-MotherBase-Token") {
			continue
		}
		out = append(out, header)
	}
	return out
}

func normalizeOrigin(origin string) string {
	trimmed := strings.TrimSpace(origin)
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return strings.TrimRight(trimmed, "/")
	}
	scheme := strings.ToLower(parsed.Scheme)
	host := strings.ToLower(parsed.Host)
	if scheme == "http" && strings.HasSuffix(host, ":80") {
		host = strings.TrimSuffix(host, ":80")
	}
	if scheme == "https" && strings.HasSuffix(host, ":443") {
		host = strings.TrimSuffix(host, ":443")
	}
	return scheme + "://" + host
}

func validateOrigins(field string, origins []string) error {
	for _, origin := range origins {
		trimmed := strings.TrimSpace(origin)
		if trimmed == "" || trimmed == "*" {
			continue
		}
		if strings.ContainsAny(trimmed, " \t\r\n\x00") {
			return errors.New(field + " must not contain whitespace or control characters")
		}
		parsed, err := url.Parse(trimmed)
		if err != nil {
			return errors.New(field + " must contain valid http(s) origins")
		}
		scheme := strings.ToLower(parsed.Scheme)
		if (scheme != "http" && scheme != "https") || parsed.Host == "" || parsed.User != nil ||
			parsed.RawQuery != "" || parsed.Fragment != "" || (parsed.Path != "" && parsed.Path != "/") {
			return errors.New(field + " must contain valid http(s) origins")
		}
	}
	return nil
}

func (p corsPolicy) allowedOrigin(origin string) (string, bool) {
	if _, ok := p.allowedOrigins[origin]; ok {
		return origin, true
	}
	if _, ok := p.allowedOrigins[normalizeOrigin(origin)]; ok {
		return normalizeOrigin(origin), true
	}
	if p.wildcard && !p.allowCredentials {
		return "*", true
	}
	return "", false
}

func (g *Gateway) handleCORS(w http.ResponseWriter, r *http.Request, policy corsPolicy) {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return
	}
	header := w.Header()
	addVary(header, "Origin")
	preflight := isCORSPreflight(r)
	if !preflight {
		if allowedOrigin, ok := policy.allowedOrigin(origin); ok {
			header.Set("Access-Control-Allow-Origin", allowedOrigin)
			if policy.allowCredentials {
				header.Set("Access-Control-Allow-Credentials", "true")
			}
			header.Set("Access-Control-Expose-Headers", corsExposeHeadersValue)
		}
		return
	}

	addVary(header, "Access-Control-Request-Method")
	addVary(header, "Access-Control-Request-Headers")
	if allowedOrigin, ok := policy.allowedOrigin(origin); ok {
		header.Set("Access-Control-Allow-Origin", allowedOrigin)
		if policy.allowCredentials {
			header.Set("Access-Control-Allow-Credentials", "true")
		}
		if policy.methods != "" {
			header.Set("Access-Control-Allow-Methods", policy.methods)
		}
		if policy.headers != "" {
			header.Set("Access-Control-Allow-Headers", policy.headers)
		}
		if policy.maxAge != "" {
			header.Set("Access-Control-Max-Age", policy.maxAge)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func isCORSPreflight(r *http.Request) bool {
	return r.Method == http.MethodOptions && r.Header.Get("Origin") != "" && r.Header.Get("Access-Control-Request-Method") != ""
}

func addVary(header http.Header, value string) {
	for _, existing := range header.Values("Vary") {
		for _, token := range strings.Split(existing, ",") {
			if strings.EqualFold(strings.TrimSpace(token), value) {
				return
			}
		}
	}
	header.Add("Vary", value)
}

func principalRateLimitKey(p *principal.Principal) string {
	if p == nil {
		return ""
	}
	switch p.Kind {
	case principal.KindSession, principal.KindPerimeter:
		if p.UserID != "" {
			return "user:" + p.UserID
		}
	case principal.KindAPIToken:
		if p.TokenID != "" {
			return "token:" + p.TokenID
		}
		if p.UserID != "" {
			return "user:" + p.UserID
		}
	case principal.KindCapability:
		if p.Workload != "" {
			return "workload:" + p.Workload
		}
	}
	return ""
}

func (g *Gateway) rateLimitKey(r *http.Request, p *principal.Principal) string {
	if key := principalRateLimitKey(p); key != "" {
		return key
	}
	return "ip:" + g.clientIP(r)
}

func (g *Gateway) clientIP(r *http.Request) string {
	remote := parseHostIP(r.RemoteAddr)
	trusted := g.trustedProxyNets()
	if remote == "" {
		return "unknown"
	}
	if len(trusted) == 0 || !ipInNets(remote, trusted) {
		return remote
	}
	xff := r.Header.Values("X-Forwarded-For")
	var hops []string
	for _, value := range xff {
		for _, part := range strings.Split(value, ",") {
			if ip := parseHostIP(strings.TrimSpace(part)); ip != "" {
				hops = append(hops, ip)
			}
		}
	}
	for i := len(hops) - 1; i >= 0; i-- {
		if !ipInNets(hops[i], trusted) {
			return hops[i]
		}
	}
	if len(hops) > 0 {
		return hops[0]
	}
	return remote
}

func parseHostIP(value string) string {
	value = strings.TrimSpace(value)
	if ip := net.ParseIP(value); ip != nil {
		return ip.String()
	}
	host, _, err := net.SplitHostPort(value)
	if err != nil {
		host = value
	}
	host = strings.TrimSpace(host)
	if ip := net.ParseIP(host); ip != nil {
		return ip.String()
	}
	if host == "" {
		return ""
	}
	return host
}

func (g *Gateway) trustedProxyNets() []*net.IPNet {
	if g.trustedProxies == nil {
		return nil
	}
	entries := g.trustedProxies()
	if len(entries) == 0 {
		return nil
	}
	nets := make([]*net.IPNet, 0, len(entries))
	for _, entry := range entries {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if strings.Contains(entry, "/") {
			if _, network, err := net.ParseCIDR(entry); err == nil {
				nets = append(nets, network)
			}
			continue
		}
		if ip := net.ParseIP(entry); ip != nil {
			bits := 128
			if ip.To4() != nil {
				bits = 32
			}
			nets = append(nets, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
		}
	}
	return nets
}

func ipInNets(host string, nets []*net.IPNet) bool {
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	for _, network := range nets {
		if network.Contains(ip) {
			return true
		}
	}
	return false
}

func bearerToken(header string) (string, bool) {
	parts := strings.Fields(header)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || parts[1] == "" {
		return "", false
	}
	return parts[1], true
}

type tokenBucket struct {
	tokens   float64
	last     time.Time
	lastSeen time.Time
}

type rateLimiter struct {
	mu          sync.Mutex
	buckets     map[string]*tokenBucket
	lastCleanup time.Time
}

func newRateLimiter() *rateLimiter {
	return &rateLimiter{buckets: make(map[string]*tokenBucket)}
}

func (l *rateLimiter) allow(key string, now time.Time, rate float64, burst int) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if rate <= 0 || burst < 1 {
		return false, time.Second
	}
	if l.lastCleanup.IsZero() || now.Sub(l.lastCleanup) >= rateLimiterCleanupEvery {
		l.cleanupLocked(now)
		l.lastCleanup = now
	}

	bucket, ok := l.buckets[key]
	if !ok {
		if len(l.buckets) >= rateLimiterMaxBuckets {
			l.cleanupLocked(now)
			if len(l.buckets) >= rateLimiterMaxBuckets {
				l.evictOldestLocked()
			}
		}
		l.buckets[key] = &tokenBucket{
			tokens:   float64(burst) - 1,
			last:     now,
			lastSeen: now,
		}
		return true, 0
	}

	if elapsed := now.Sub(bucket.last).Seconds(); elapsed > 0 {
		bucket.tokens += elapsed * rate
		if bucket.tokens > float64(burst) {
			bucket.tokens = float64(burst)
		}
	}
	if bucket.tokens > float64(burst) {
		bucket.tokens = float64(burst)
	}
	bucket.last = now
	bucket.lastSeen = now
	if bucket.tokens >= 1 {
		bucket.tokens--
		return true, 0
	}
	deficit := 1 - bucket.tokens
	seconds := math.Ceil(deficit / rate)
	if seconds < 1 {
		seconds = 1
	}
	const maxRetrySeconds = 24 * 60 * 60
	if seconds > maxRetrySeconds {
		seconds = maxRetrySeconds
	}
	return false, time.Duration(seconds) * time.Second
}

func (l *rateLimiter) cleanupLocked(now time.Time) {
	for key, bucket := range l.buckets {
		if now.Sub(bucket.lastSeen) > rateLimiterIdleTTL {
			delete(l.buckets, key)
		}
	}
}

func (l *rateLimiter) evictOldestLocked() {
	var oldestKey string
	var oldestSeen time.Time
	for key, bucket := range l.buckets {
		if oldestKey == "" || bucket.lastSeen.Before(oldestSeen) {
			oldestKey = key
			oldestSeen = bucket.lastSeen
		}
	}
	if oldestKey != "" {
		delete(l.buckets, oldestKey)
	}
}
