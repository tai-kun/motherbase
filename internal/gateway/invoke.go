package gateway

import (
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tai-kun/motherbase/internal/configspec"
	"github.com/tai-kun/motherbase/internal/principal"
)

func (g *Gateway) handleInternalInvoke(w http.ResponseWriter, r *http.Request, state *securityState, now time.Time) {
	escapedPath := r.URL.EscapedPath()
	if !strings.HasPrefix(escapedPath, internalInvokePrefix) {
		writeJSONError(w, http.StatusNotFound, "not found")
		return
	}
	remainder := escapedPath[len(internalInvokePrefix):]
	if remainder == "" {
		writeJSONError(w, http.StatusNotFound, "not found")
		return
	}
	targetEscaped, restEscaped, hasRest := strings.Cut(remainder, "/")
	if targetEscaped == "" {
		writeJSONError(w, http.StatusNotFound, "not found")
		return
	}
	target, valid := canonicalInvokeTarget(targetEscaped)
	if !valid {
		writeJSONError(w, http.StatusBadRequest, "bad request")
		return
	}

	restPath := "/"
	if hasRest {
		canonical, ok := configspec.CanonicalInvokePath("/" + restEscaped)
		if !ok {
			writeJSONError(w, http.StatusBadRequest, "bad request")
			return
		}
		restPath = canonical
	}

	token, ok := bearerToken(r.Header.Get("Authorization"))
	if !ok {
		g.writeCapabilityUnauthorized(w, "capability token required")
		return
	}
	if g.capabilities == nil {
		g.writeCapabilityUnauthorized(w, "invalid capability token")
		return
	}
	caller, err := g.capabilities.VerifyCapability(token, now)
	if err != nil {
		g.logger.Debug("capability verification failed", "error", err)
		g.writeCapabilityUnauthorized(w, "invalid capability token")
		return
	}
	if caller.Kind != principal.KindCapability || caller.Workload == "" ||
		(!caller.ExpiresAt.IsZero() && !now.Before(caller.ExpiresAt)) {
		g.writeCapabilityUnauthorized(w, "invalid capability token")
		return
	}
	if state != nil && state.rate.Enabled {
		allowed, retryAfter := g.internalLimiter.allow(
			g.internalInvokeRateLimitKey(&caller, r),
			now,
			state.rate.RequestsPerSecond,
			state.rate.Burst,
		)
		if !allowed {
			w.Header().Set("Retry-After", formatRetryAfter(retryAfter))
			writeJSONError(w, http.StatusTooManyRequests, "too many requests")
			return
		}
	}
	if caller.Workload == target {
		writeJSONError(w, http.StatusForbidden, "forbidden")
		return
	}
	if g.authz == nil || !g.authz.CanInvoke(caller.Workload, target, r.Method, restPath) {
		writeJSONError(w, http.StatusForbidden, "forbidden")
		return
	}
	if g.routes == nil {
		writeJSONError(w, http.StatusNotFound, "not found")
		return
	}
	route, ok := g.routes.ResolveWorkload(target)
	if !ok {
		writeJSONError(w, http.StatusNotFound, "not found")
		return
	}

	proxyReq := r.Clone(r.Context())
	proxyURL := &url.URL{
		Path:     restPath,
		RawQuery: r.URL.RawQuery,
	}
	proxyReq.URL = proxyURL
	proxyReq.RequestURI = ""
	g.proxy(w, proxyReq, route, proxyOptions{
		internal: true,
		caller:   caller.Workload,
	})
}

func canonicalInvokeTarget(escaped string) (string, bool) {
	if escaped == "" || strings.Contains(escaped, "/") {
		return "", false
	}
	canonical, ok := configspec.CanonicalInvokePath("/" + escaped)
	if !ok || canonical == "/" || strings.Contains(canonical[1:], "/") {
		return "", false
	}
	return canonical[1:], true
}

func (g *Gateway) internalInvokeRateLimitKey(caller *principal.Principal, r *http.Request) string {
	if caller != nil && caller.Kind == principal.KindCapability && caller.Workload != "" {
		return "workload:" + caller.Workload
	}
	return "ip:" + g.clientIP(r)
}

func (g *Gateway) writeCapabilityUnauthorized(w http.ResponseWriter, message string) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	writeJSONError(w, http.StatusUnauthorized, message)
}
