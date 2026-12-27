package isolate

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/tai-kun/motherbase/internal/runtime/protocol"
)

const tokenRefreshWindow = 60 * time.Second

type bindingSession struct {
	server     *Server
	workload   string
	digest     string
	gatewayURL string
	bindings   map[string]struct{}

	mu         sync.Mutex
	token      string
	expiresAt  time.Time
	hasExpiry  bool
	refreshing chan struct{}
}

func newBindingSession(server *Server, cfg *protocol.IsolateRuntimeConfig) *bindingSession {
	b := &bindingSession{
		server:     server,
		workload:   cfg.Workload,
		digest:     cfg.ArtifactDigest,
		gatewayURL: strings.TrimRight(cfg.GatewayURL, "/"),
		bindings:   make(map[string]struct{}, len(cfg.BindingNames)),
		token:      cfg.CapabilityToken,
	}
	for _, name := range cfg.BindingNames {
		b.bindings[name] = struct{}{}
	}
	b.expiresAt, b.hasExpiry = parseExpiresAt(cfg.CapabilityExpiresAt)
	return b
}

func (b *bindingSession) lookupBinding(segment string) (string, bool) {
	if _, ok := b.bindings[segment]; ok {
		return segment, true
	}
	const prefix = "MOTHERBASE_BINDING_"
	if name, found := strings.CutPrefix(segment, prefix); found {
		if _, ok := b.bindings[name]; ok {
			return name, true
		}
	}
	return "", false
}

func (b *bindingSession) tokenForRequest(ctx context.Context) (string, error) {
	b.mu.Lock()
	needsRefresh := b.token == "" || (b.hasExpiry && time.Until(b.expiresAt) <= tokenRefreshWindow)
	if !needsRefresh {
		token := b.token
		b.mu.Unlock()
		if token == "" {
			return "", errors.New("capability token unavailable")
		}
		return token, nil
	}
	if b.refreshing != nil {
		wait := b.refreshing
		b.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return "", ctx.Err()
		}
		b.mu.Lock()
		token := b.token
		b.mu.Unlock()
		if token == "" {
			return "", errors.New("capability token unavailable")
		}
		return token, nil
	}
	refreshDone := make(chan struct{})
	b.refreshing = refreshDone
	b.mu.Unlock()

	cfg, _, err := b.server.fetchIsolateConfig(ctx, b.workload, b.digest)
	if err != nil {
		b.server.logger.Debug("isolate capability token refresh failed", "workload", b.workload, "error", err)
	}

	b.mu.Lock()
	if err == nil && cfg != nil &&
		(cfg.Workload == "" || cfg.Workload == b.workload) &&
		(cfg.ArtifactDigest == "" || cfg.ArtifactDigest == b.digest) && cfg.CapabilityToken != "" {
		b.token = cfg.CapabilityToken
		b.expiresAt, b.hasExpiry = parseExpiresAt(cfg.CapabilityExpiresAt)
	}
	b.refreshing = nil
	close(refreshDone)
	token := b.token
	b.mu.Unlock()
	if token == "" {
		return "", errors.New("capability token unavailable")
	}
	return token, nil
}

func parseExpiresAt(value string) (time.Time, bool) {
	if strings.TrimSpace(value) == "" {
		return time.Time{}, false
	}
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}, false
	}
	return parsed, true
}

func (s *Server) registerSession(session *bindingSession) (string, error) {
	for {
		nonce, err := newNonce()
		if err != nil {
			return "", err
		}
		s.proxyMu.Lock()
		if _, exists := s.proxies[nonce]; !exists {
			s.proxies[nonce] = session
			s.proxyMu.Unlock()
			return nonce, nil
		}
		s.proxyMu.Unlock()
	}
}

func (s *Server) unregisterSession(nonce string) {
	s.proxyMu.Lock()
	delete(s.proxies, nonce)
	s.proxyMu.Unlock()
}

func (s *Server) handleBindingProxy(w http.ResponseWriter, r *http.Request) {
	escaped := r.URL.EscapedPath()
	trimmed, ok := strings.CutPrefix(escaped, "/bindings/")
	if !ok || trimmed == "" {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	nonce, rest, ok := strings.Cut(trimmed, "/")
	if !ok || nonce == "" || rest == "" {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	bindingSegment, tail, _ := strings.Cut(rest, "/")
	if decoded, decodeErr := url.PathUnescape(bindingSegment); decodeErr == nil {
		bindingSegment = decoded
	}

	s.proxyMu.Lock()
	session := s.proxies[nonce]
	s.proxyMu.Unlock()
	if session == nil {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	if _, known := session.lookupBinding(bindingSegment); !known {
		writeError(w, http.StatusNotFound, "unknown binding")
		return
	}
	token, err := session.tokenForRequest(r.Context())
	if err != nil {
		writeError(w, http.StatusUnauthorized, "capability token unavailable")
		return
	}

	target := session.gatewayURL + "/" + tail
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	outReq, err := http.NewRequestWithContext(r.Context(), r.Method, target, r.Body) //nolint:gosec // Target is configured GatewayURL plus validated binding path.
	if err != nil {
		s.logger.Debug("build binding proxy request failed", "workload", session.workload, "error", err)
		writeError(w, http.StatusBadGateway, "binding gateway unavailable")
		return
	}
	outReq.ContentLength = r.ContentLength
	copyRequestHeaders(outReq.Header, r.Header, true)
	outReq.Header.Set("Authorization", "Bearer "+token)

	resp, err := s.forwardClient.Do(outReq) //nolint:gosec // Forwards only to the configured GatewayURL.
	if err != nil {
		s.logger.Debug("binding proxy request failed", "workload", session.workload, "error", err)
		writeError(w, http.StatusBadGateway, "binding gateway unavailable")
		return
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	copyResponseHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	if _, copyErr := io.Copy(w, resp.Body); copyErr != nil {
		s.logger.Debug("binding proxy response interrupted", "workload", session.workload, "error", copyErr)
	}
}

func copyRequestHeaders(dst, src http.Header, stripAuthorization bool) {
	connectionTokens := connectionHeaderTokens(src)
	for key, values := range src {
		lower := strings.ToLower(key)
		if isHopByHopHeader(lower) || strings.HasPrefix(lower, "x-motherbase-") ||
			lower == "content-length" || lower == "host" {
			continue
		}
		if _, listed := connectionTokens[lower]; listed {
			continue
		}
		if stripAuthorization && lower == "authorization" {
			continue
		}
		for _, value := range values {
			dst.Add(key, value)
		}
	}
}

func copyResponseHeaders(dst, src http.Header) {
	connectionTokens := connectionHeaderTokens(src)
	for key, values := range src {
		lower := strings.ToLower(key)
		if isHopByHopHeader(lower) || lower == "content-length" {
			continue
		}
		if _, listed := connectionTokens[lower]; listed {
			continue
		}
		for _, value := range values {
			dst.Add(key, value)
		}
	}
}

func connectionHeaderTokens(header http.Header) map[string]struct{} {
	tokens := make(map[string]struct{})
	for _, value := range header.Values("Connection") {
		for _, part := range strings.Split(value, ",") {
			if token := strings.ToLower(strings.TrimSpace(part)); token != "" {
				tokens[token] = struct{}{}
			}
		}
	}
	return tokens
}

func isHopByHopHeader(lower string) bool {
	switch lower {
	case "connection", "proxy-connection", "keep-alive", "proxy-authenticate",
		"proxy-authorization", "te", "trailer", "transfer-encoding", "upgrade":
		return true
	default:
		return false
	}
}
