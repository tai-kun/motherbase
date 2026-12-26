// Package gateway implements the MotherBase HTTP edge gateway: centralized
// CORS, security headers, rate limiting, authentication context propagation,
// visibility-gated reverse proxying, internal capability-authorized invoke
// proxying, and TLS serving via custom certificates or ACME.
package gateway

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"runtime/debug"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/tai-kun/motherbase/internal/principal"
)

const (
	internalInvokePrefix = "/internal/invoke/"
	internalCallerHeader = "X-MotherBase-Caller"

	defaultResponseWriteTimeout = 60 * time.Second
)

type requestClass int

const (
	classPublic requestClass = iota
	classAuth
	classS3
	classInternalInvoke
	classInternalRuntime
	classHealth
)

// Route describes a matched workload endpoint and the upstream it proxies to.
type Route struct {
	Workload      string
	Visibility    string
	TargetURL     string
	TargetHeaders map[string]string
	Timeout       time.Duration
}

// RouteProvider resolves external requests by host/method/path and internal
// invocations by workload name.
type RouteProvider interface {
	MatchRoute(host, method, path string) (Route, bool)
	ResolveWorkload(workload string) (Route, bool)
}

// Authenticator resolves request credentials into a principal for the request
// context. Errors are treated as anonymous access rather than aborting public
// traffic.
type Authenticator interface {
	AuthenticateRequest(ctx context.Context, r *http.Request) (principal.Principal, error)
}

// CapabilityVerifier validates short-lived internal capability tokens and
// returns the calling workload principal.
type CapabilityVerifier interface {
	VerifyCapability(token string, now time.Time) (principal.Principal, error)
}

// Options configures a Gateway. All fields are optional; missing components
// degrade safely.
type Options struct {
	Next           http.Handler
	Routes         RouteProvider
	Auth           Authenticator
	Authz          principal.Authorizer
	Capabilities   CapabilityVerifier
	Logger         *slog.Logger
	Now            func() time.Time
	TrustedProxies func() []string
	// AdminHost pins the management plane to this host. Empty defaults to localhost.
	AdminHost string
	// AdminHostFunc resolves the admin host dynamically; it takes precedence over AdminHost.
	AdminHostFunc func() string
}

// Gateway is the HTTP edge handler. It is safe for concurrent use and supports
// live security policy updates.
type Gateway struct {
	next           http.Handler
	routes         RouteProvider
	auth           Authenticator
	authz          principal.Authorizer
	capabilities   CapabilityVerifier
	logger         *slog.Logger
	now            func() time.Time
	trustedProxies func() []string
	adminHost      string
	adminHostFunc  func() string

	security        atomic.Pointer[securityState]
	limiter         *rateLimiter
	preAuthLimiter  *rateLimiter
	authLimiter     *rateLimiter
	s3Limiter       *rateLimiter
	internalLimiter *rateLimiter
	runtimeLimiter  *rateLimiter
}

// New constructs a Gateway from opts. Next and Routes may be nil, in which
// case unmatched or reserved requests resolve to JSON 404 responses.
func New(opts Options) (*Gateway, error) { //nolint:gocritic // public API accepts Options by value
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	g := &Gateway{
		next:            opts.Next,
		routes:          opts.Routes,
		auth:            opts.Auth,
		authz:           opts.Authz,
		capabilities:    opts.Capabilities,
		logger:          logger,
		now:             now,
		trustedProxies:  opts.TrustedProxies,
		adminHost:       opts.AdminHost,
		adminHostFunc:   opts.AdminHostFunc,
		limiter:         newRateLimiter(),
		preAuthLimiter:  newRateLimiter(),
		authLimiter:     newRateLimiter(),
		s3Limiter:       newRateLimiter(),
		internalLimiter: newRateLimiter(),
		runtimeLimiter:  newRateLimiter(),
	}
	defaultSettings := DefaultSecuritySettings()
	state, err := compileSecurity(&defaultSettings)
	if err != nil {
		return nil, err
	}
	g.security.Store(state)
	return g, nil
}

// Handler returns g as an http.Handler.
func (g *Gateway) Handler() http.Handler {
	return g
}

// UpdateSecurity validates and atomically applies a new security policy.
// Invalid policies leave the previous policy in place.
func (g *Gateway) UpdateSecurity(settings SecuritySettings) error { //nolint:gocritic // public API accepts SecuritySettings by value
	state, err := compileSecurity(&settings)
	if err != nil {
		return err
	}
	g.security.Store(state)
	return nil
}

// ServeHTTP runs the gateway request pipeline.
func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	tracked := &responseTracker{ResponseWriter: w}
	clearWriteDeadline(tracked)
	state := g.security.Load()
	applySecurityHeaders(tracked.Header(), &state.headers, r)

	defer func() {
		recovered := recover()
		if recovered == nil {
			return
		}
		if recoveredErr, ok := recovered.(error); ok && errors.Is(recoveredErr, http.ErrAbortHandler) {
			panic(recovered)
		}
		g.logger.Error("gateway request panic",
			"method", r.Method,
			"path", r.URL.Path,
			"panic", recovered,
			"stack", string(debug.Stack()),
		)
		if !tracked.wroteHeader {
			writeJSONError(tracked, http.StatusInternalServerError, "internal server error")
		}
	}()

	g.serve(w, tracked, r, state)
}

func (g *Gateway) serve(raw http.ResponseWriter, tracked *responseTracker, r *http.Request, state *securityState) {
	class := classifyRequestPath(r.URL.Path)
	if !isLongLivedRequest(r) {
		armWriteDeadline(tracked)
	}
	if class == classHealth {
		r = r.WithContext(principal.WithContext(r.Context(), principal.Anonymous()))
		if isCORSPreflight(r) {
			g.handleCORS(tracked, r, state.cors)
			return
		}
		g.handleCORS(tracked, r, state.cors)
		g.delegate(tracked, r)
		return
	}

	if adminHost := g.configuredAdminHost(); adminHost != "" {
		if hostValuesEqual(r.Host, adminHost) {
			if isAdminForbiddenPath(r.URL.Path) {
				writeJSONError(tracked, http.StatusNotFound, "not found")
				return
			}
		} else if isManagementHostPath(r.URL.Path) {
			writeJSONError(tracked, http.StatusNotFound, "not found")
			return
		}
	}

	preflight := isCORSPreflight(r)
	now := g.now()
	var p principal.Principal
	if class != classInternalInvoke {
		if !g.allowPreAuthRequest(tracked, r, state, class, now) {
			return
		}
	}
	if g.rejectUnsupportedRequestBody(tracked, r) {
		return
	}
	if class != classInternalInvoke {
		r = g.attachPrincipal(r)
		p, _ = principal.FromContext(r.Context())
	}

	if !preflight {
		g.handleCORS(tracked, r, state.cors)
	}

	if preflight {
		if state.rate.Enabled {
			limiter := g.limiterFor(class)
			rate, burst := g.rateLimitValuesFor(class, state)
			allowed, retryAfter := limiter.allow("ip:"+g.clientIP(r), now, rate, burst)
			if !allowed {
				tracked.Header().Set("Retry-After", formatRetryAfter(retryAfter))
				writeJSONError(tracked, http.StatusTooManyRequests, "too many requests")
				return
			}
		}
		if !g.enforceBodyLimit(raw, tracked, r) {
			return
		}
		g.handleCORS(tracked, r, state.cors)
		return
	}

	if class == classInternalInvoke {
		if !g.enforceBodyLimit(raw, tracked, r) {
			return
		}
		g.handleInternalInvoke(tracked, r, state, now)
		return
	}

	if state.rate.Enabled {
		limiter := g.limiterFor(class)
		rate, burst := g.rateLimitValuesFor(class, state)
		key := g.rateLimitKeyFor(class, r, &p)
		allowed, retryAfter := limiter.allow(key, now, rate, burst)
		if !allowed {
			tracked.Header().Set("Retry-After", formatRetryAfter(retryAfter))
			writeJSONError(tracked, http.StatusTooManyRequests, "too many requests")
			return
		}
	}

	if !g.enforceBodyLimit(raw, tracked, r) {
		return
	}

	if isReservedPath(r.URL.Path) {
		g.delegate(tracked, r)
		return
	}

	if g.routes != nil {
		route, ok := g.routes.MatchRoute(r.Host, r.Method, r.URL.Path)
		if ok {
			g.handleExternalRoute(tracked, r, route)
			return
		}
	}
	g.delegate(tracked, r)
}

func (g *Gateway) configuredAdminHost() string {
	if g.adminHostFunc != nil {
		return normalizeDefaultAdminHost(g.adminHostFunc())
	}
	return normalizeDefaultAdminHost(g.adminHost)
}

func normalizeDefaultAdminHost(raw string) string {
	h := strings.ToLower(strings.TrimSpace(raw))
	if h == "" {
		return "localhost"
	}
	return h
}

func hostBareName(host string) string {
	u := &url.URL{Host: strings.TrimSpace(host)}
	return strings.ToLower(u.Hostname())
}

func hostValuesEqual(a, b string) bool {
	a = strings.ToLower(strings.TrimSpace(a))
	b = strings.ToLower(strings.TrimSpace(b))
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	return hostBareName(a) == hostBareName(b)
}

func isManagementHostPath(path string) bool {
	switch path {
	case "/", "/index.html", "/favicon.ico":
		return true
	}
	for _, prefix := range []string{"/assets/", "/motherbase.v1.", "/auth/"} {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

func isAdminForbiddenPath(path string) bool {
	if strings.HasPrefix(path, "/s3/") || strings.HasPrefix(path, internalInvokePrefix) {
		return true
	}
	return !isReservedPath(path)
}

func (g *Gateway) allowPreAuthRequest(w http.ResponseWriter, r *http.Request, state *securityState, class requestClass, now time.Time) bool {
	if !state.rate.Enabled {
		return true
	}
	rate, burst := g.rateLimitValuesFor(class, state)
	key := "preauth:" + strconv.Itoa(int(class)) + ":ip:" + g.clientIP(r)
	allowed, retryAfter := g.preAuthLimiter.allow(key, now, rate, burst)
	if !allowed {
		w.Header().Set("Retry-After", formatRetryAfter(retryAfter))
		writeJSONError(w, http.StatusTooManyRequests, "too many requests")
		return false
	}
	return true
}

func isLongLivedRequest(r *http.Request) bool {
	path := r.URL.Path
	if strings.HasPrefix(path, internalInvokePrefix) || path == "/motherbase.v1.LogService/WatchLogs" {
		return true
	}
	contentType := strings.ToLower(r.Header.Get("Content-Type"))
	return strings.HasPrefix(contentType, "application/connect+") || strings.HasPrefix(contentType, "application/grpc")
}

func armWriteDeadline(w http.ResponseWriter) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(defaultResponseWriteTimeout))
}

func clearWriteDeadline(w http.ResponseWriter) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
}

func classifyRequestPath(path string) requestClass {
	switch {
	case path == "/healthz" || path == "/readyz":
		return classHealth
	case strings.HasPrefix(path, internalInvokePrefix):
		return classInternalInvoke
	case strings.HasPrefix(path, "/internal/"):
		return classInternalRuntime
	case strings.HasPrefix(path, "/motherbase.v1.AuthService/") || strings.HasPrefix(path, "/auth/"):
		return classAuth
	case strings.HasPrefix(path, "/s3/"):
		return classS3
	default:
		return classPublic
	}
}

func (g *Gateway) limiterFor(class requestClass) *rateLimiter {
	switch class {
	case classAuth:
		return g.authLimiter
	case classS3:
		return g.s3Limiter
	case classInternalInvoke:
		return g.internalLimiter
	case classInternalRuntime:
		return g.runtimeLimiter
	default:
		return g.limiter
	}
}

func (g *Gateway) rateLimitValuesFor(class requestClass, state *securityState) (rate float64, burst int) {
	if class == classInternalRuntime {
		return internalRuntimeRate, internalRuntimeBurst
	}
	return state.rate.RequestsPerSecond, state.rate.Burst
}

func (g *Gateway) rateLimitKeyFor(class requestClass, r *http.Request, p *principal.Principal) string {
	switch class {
	case classS3, classInternalRuntime:
		return "ip:" + g.clientIP(r)
	default:
		return g.rateLimitKey(r, p)
	}
}

func (g *Gateway) enforceBodyLimit(raw, w http.ResponseWriter, r *http.Request) bool {
	limit := defaultMaxBodyBytesForPath(r.URL.Path)
	if limit <= 0 {
		return true
	}
	if r.ContentLength > limit {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "request body too large")
		return false
	}
	if r.Body == nil {
		return true
	}
	r.Body = http.MaxBytesReader(raw, r.Body, limit)
	return true
}

func (g *Gateway) rejectUnsupportedRequestBody(w http.ResponseWriter, r *http.Request) bool {
	if strings.HasPrefix(r.URL.Path, "/s3/") {
		if (r.Method == http.MethodPut || r.Method == http.MethodPost) && hasRequestEncoding(r.Header, "Content-Encoding", "gzip", "x-gzip") {
			writeJSONError(w, http.StatusBadRequest, "unsupported content encoding")
			return true
		}
		return false
	}
	if !g.isManagementRequestPath(r.URL.Path) {
		return false
	}
	if hasNonIdentityRequestEncoding(r.Header, "Content-Encoding", "Connect-Content-Encoding") {
		writeJSONError(w, http.StatusBadRequest, "unsupported content encoding")
		return true
	}
	return false
}

func (g *Gateway) isManagementRequestPath(path string) bool {
	if strings.HasPrefix(path, "/s3/") || strings.HasPrefix(path, internalInvokePrefix) {
		return false
	}
	return isReservedPath(path)
}

func hasNonIdentityRequestEncoding(header http.Header, keys ...string) bool {
	for _, key := range keys {
		for _, value := range header.Values(key) {
			for _, part := range strings.Split(value, ",") {
				encoding := strings.TrimSpace(part)
				if encoding != "" && !strings.EqualFold(encoding, "identity") {
					return true
				}
			}
		}
	}
	return false
}

func hasRequestEncoding(header http.Header, key string, encodings ...string) bool {
	for _, value := range header.Values(key) {
		for _, part := range strings.Split(value, ",") {
			encoding := strings.TrimSpace(part)
			for _, candidate := range encodings {
				if strings.EqualFold(encoding, candidate) {
					return true
				}
			}
		}
	}
	return false
}

func (g *Gateway) attachPrincipal(r *http.Request) *http.Request {
	p := principal.Anonymous()
	if g.auth != nil {
		authenticated, err := g.auth.AuthenticateRequest(r.Context(), r)
		if err != nil {
			g.logger.Debug("request authentication failed", "error", err)
		} else if authenticated.IsAuthenticated() {
			p = authenticated
		}
	}
	return r.WithContext(principal.WithContext(r.Context(), p))
}

func (g *Gateway) delegate(w http.ResponseWriter, r *http.Request) {
	if g.next == nil {
		writeJSONError(w, http.StatusNotFound, "not found")
		return
	}
	g.next.ServeHTTP(w, r)
}

func (g *Gateway) handleExternalRoute(w http.ResponseWriter, r *http.Request, route Route) {
	switch route.Visibility {
	case "public":
	case "protected":
		p, ok := principal.FromContext(r.Context())
		if !ok || !p.IsHuman() {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeJSONError(w, http.StatusUnauthorized, "authentication required")
			return
		}
	case "internal":
		writeJSONError(w, http.StatusNotFound, "not found")
		return
	default:
		writeJSONError(w, http.StatusNotFound, "not found")
		return
	}
	g.proxy(w, r, route, proxyOptions{})
}

func isReservedPath(path string) bool {
	switch path {
	case "/", "/index.html", "/favicon.ico":
		return true
	}
	for _, prefix := range []string{
		"/assets/",
		"/motherbase.v1.",
		"/auth/",
		"/s3/",
		"/internal/",
	} {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return matchesEndpoint(path, "/healthz") || matchesEndpoint(path, "/readyz")
}

func matchesEndpoint(path, endpoint string) bool {
	return path == endpoint || strings.HasPrefix(path, endpoint+"/")
}

func formatRetryAfter(d time.Duration) string {
	seconds := int64(d / time.Second)
	if d%time.Second != 0 {
		seconds++
	}
	if seconds < 1 {
		seconds = 1
	}
	return strconv.FormatInt(seconds, 10)
}

func writeJSONError(w http.ResponseWriter, status int, message string) {
	payload, err := json.Marshal(struct {
		Error string `json:"error"`
	}{Error: message})
	if err != nil {
		payload = []byte(`{"error":"internal server error"}`)
		status = http.StatusInternalServerError
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(payload)
}

type responseTracker struct {
	http.ResponseWriter
	wroteHeader bool
}

func (w *responseTracker) WriteHeader(status int) {
	if status >= 100 && status < 200 {
		w.ResponseWriter.WriteHeader(status)
		return
	}
	if !w.wroteHeader {
		w.wroteHeader = true
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *responseTracker) Write(p []byte) (int, error) {
	w.wroteHeader = true
	return w.ResponseWriter.Write(p)
}

func (w *responseTracker) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *responseTracker) Flush() {
	w.wroteHeader = true
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *responseTracker) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	w.wroteHeader = true
	return http.NewResponseController(w.ResponseWriter).Hijack()
}

func (w *responseTracker) ReadFrom(r io.Reader) (int64, error) {
	w.wroteHeader = true
	if readerFrom, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return readerFrom.ReadFrom(r)
	}
	return io.Copy(struct{ io.Writer }{w.ResponseWriter}, r)
}

func (w *responseTracker) Push(target string, opts *http.PushOptions) error {
	if pusher, ok := w.ResponseWriter.(http.Pusher); ok {
		return pusher.Push(target, opts)
	}
	return http.ErrNotSupported
}
