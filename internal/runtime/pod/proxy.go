package pod

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/tai-kun/callonce"

	"github.com/tai-kun/motherbase/internal/runtime/protocol"
)

const podTokenRefreshWindow = 60 * time.Second

type bindingSession struct {
	runner     *runner
	gatewayURL string
	bindings   map[string]struct{}

	mu           sync.Mutex
	token        string
	expiresAt    time.Time
	hasExpiry    bool
	refreshGroup *callonce.Group[struct{}, struct{}]
}

func newPodBindingSession(r *runner, boot *protocol.PodBootstrap) *bindingSession {
	b := &bindingSession{
		runner:       r,
		gatewayURL:   strings.TrimRight(boot.GatewayURL, "/"),
		bindings:     make(map[string]struct{}, len(boot.BindingNames)),
		token:        boot.CapabilityToken,
		refreshGroup: callonce.New(callonce.WithCache[struct{}, struct{}](podNoopCache{})),
	}
	for _, name := range boot.BindingNames {
		b.bindings[name] = struct{}{}
	}
	b.expiresAt, b.hasExpiry = parseExpiresAt(boot.CapabilityExpiresAt)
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

type podNoopCache struct{}

func (podNoopCache) Get(struct{}) (struct{}, bool) { return struct{}{}, false }

func (podNoopCache) Set(struct{}, struct{}) {}

func (podNoopCache) Delete(struct{}) {}

func (b *bindingSession) tokenForRequest(ctx context.Context) (string, error) {
	b.mu.Lock()
	needsRefresh := b.token == "" || (b.hasExpiry && time.Until(b.expiresAt) <= podTokenRefreshWindow)
	if !needsRefresh {
		token := b.token
		b.mu.Unlock()
		return token, nil
	}
	b.mu.Unlock()

	_, refreshErr := b.refreshGroup.Do(ctx, struct{}{}, func(fnCtx context.Context) (struct{}, error) {
		resp, err := b.runner.refreshCapabilityToken(fnCtx)
		if err != nil {
			b.runner.logger.Debug("pod capability token refresh failed", "workload", b.runner.opts.Workload, "error", err)
			return struct{}{}, err
		}
		b.mu.Lock()
		if resp != nil {
			b.token = resp.CapabilityToken
			b.expiresAt, b.hasExpiry = parseExpiresAt(resp.CapabilityExpiresAt)
		}
		b.mu.Unlock()
		return struct{}{}, nil
	})
	if refreshErr != nil && ctx.Err() != nil {
		return "", ctx.Err()
	}

	b.mu.Lock()
	token := b.token
	expired := token == "" || (b.hasExpiry && !time.Now().Before(b.expiresAt))
	b.mu.Unlock()
	if refreshErr != nil && expired {
		return "", fmt.Errorf("capability token unavailable: %w", refreshErr)
	}
	if expired {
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

func (r *runner) refreshCapabilityToken(ctx context.Context) (*protocol.PodRefreshResponse, error) {
	endpoint := strings.TrimRight(r.opts.ControlURL, "/") + protocol.PodRefreshPath(r.opts.Workload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, http.NoBody)
	if err != nil {
		return nil, err
	}
	req.Header.Set(protocol.WorkloadTokenHeader, r.opts.WorkloadToken)
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return nil, fmt.Errorf("control plane returned %d", resp.StatusCode)
	}
	var out protocol.PodRefreshResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode refresh response: %w", err)
	}
	if out.CapabilityToken == "" {
		return nil, errors.New("empty capability token in refresh response")
	}
	return &out, nil
}

func (r *runner) isReady() bool {
	return r.ready.Load() && !r.childExited.Load()
}

func (r *runner) probeHandler() http.Handler {
	return http.HandlerFunc(r.handleProbe)
}

func (r *runner) handleProbe(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	switch req.URL.Path {
	case "/healthz":
		writeProbeJSON(w, req, http.StatusOK, map[string]string{"status": "ok"})
	case "/readyz":
		if r.isReady() {
			writeProbeJSON(w, req, http.StatusOK, map[string]string{"status": "ready"})
		} else {
			writeProbeJSON(w, req, http.StatusServiceUnavailable, map[string]string{"status": "not ready"})
		}
	default:
		writeError(w, http.StatusNotFound, "not found")
	}
}

func writeProbeJSON(w http.ResponseWriter, req *http.Request, status int, value any) {
	data, err := json.Marshal(value)
	if err != nil {
		data = []byte(`{"error":"internal error"}`)
		status = http.StatusInternalServerError
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if req.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(data)
}

func (r *runner) handleProxy(w http.ResponseWriter, req *http.Request) {
	switch req.URL.Path {
	case "/healthz":
		if req.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
		return
	case "/readyz":
		if req.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if r.isReady() {
			writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
		} else {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "not ready"})
		}
		return
	}

	escaped := req.URL.EscapedPath()
	if trimmed, ok := strings.CutPrefix(escaped, "/bindings/"); ok {
		if trimmed == "" {
			writeError(w, http.StatusNotFound, "not found")
			return
		}
		r.handleBindingProxy(w, req, trimmed)
		return
	}
	if r.appProxy == nil {
		writeError(w, http.StatusBadGateway, "workload unavailable")
		return
	}
	if !r.isReady() {
		writeError(w, http.StatusServiceUnavailable, "workload not ready")
		return
	}
	r.appProxy.ServeHTTP(w, req)
}

func (r *runner) handleBindingProxy(w http.ResponseWriter, req *http.Request, trimmed string) {
	bindingSegment, tail, _ := strings.Cut(trimmed, "/")
	if decoded, decodeErr := url.PathUnescape(bindingSegment); decodeErr == nil {
		bindingSegment = decoded
	}
	if _, known := r.session.lookupBinding(bindingSegment); !known {
		writeError(w, http.StatusNotFound, "unknown binding")
		return
	}
	token, err := r.session.tokenForRequest(req.Context())
	if err != nil {
		writeError(w, http.StatusUnauthorized, "capability token unavailable")
		return
	}

	target := r.session.gatewayURL + "/" + tail
	if req.URL.RawQuery != "" {
		target += "?" + req.URL.RawQuery
	}
	outReq, err := http.NewRequestWithContext(req.Context(), req.Method, target, req.Body) //nolint:gosec // Target is configured GatewayURL plus validated binding path.
	if err != nil {
		r.logger.Debug("build binding proxy request failed", "workload", r.opts.Workload, "error", err)
		writeError(w, http.StatusBadGateway, "binding gateway unavailable")
		return
	}
	outReq.ContentLength = req.ContentLength
	copyRequestHeaders(outReq.Header, req.Header, true)
	outReq.Header.Set("Authorization", "Bearer "+token)

	resp, err := r.forwardClient.Do(outReq) //nolint:gosec // Forwards only to the configured GatewayURL.
	if err != nil {
		r.logger.Debug("binding proxy request failed", "workload", r.opts.Workload, "error", err)
		writeError(w, http.StatusBadGateway, "binding gateway unavailable")
		return
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	copyResponseHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	if _, copyErr := io.Copy(w, resp.Body); copyErr != nil {
		r.logger.Debug("binding proxy response interrupted", "workload", r.opts.Workload, "error", copyErr)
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

func writeJSON(w http.ResponseWriter, status int, value any) {
	data, err := json.Marshal(value)
	if err != nil {
		data = []byte(`{"error":"internal error"}`)
		status = http.StatusInternalServerError
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}
