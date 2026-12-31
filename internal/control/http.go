package control

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/tai-kun/motherbase/gen/go/motherbase/v1/motherbasev1connect"
	"github.com/tai-kun/motherbase/internal/artifacts"
	"github.com/tai-kun/motherbase/internal/configspec"
	"github.com/tai-kun/motherbase/internal/mesh"
	"github.com/tai-kun/motherbase/internal/principal"
	"github.com/tai-kun/motherbase/internal/runtime/protocol"
	"github.com/tai-kun/motherbase/internal/secrets"
	"github.com/tai-kun/motherbase/internal/store"
)

const (
	authReadMaxBytes     = 1 << 20
	configReadMaxBytes   = 4 << 20
	workloadReadMaxBytes = 1 << 20
	secretReadMaxBytes   = 256 << 10
	hostReadMaxBytes     = 64 << 10
	logsReadMaxBytes     = 1 << 20
	sqliteReadMaxBytes   = 8 << 20
	kvReadMaxBytes       = 8 << 20
	s3ReadMaxBytes       = 32 << 20
)

func (s *Server) apiHandler() http.Handler {
	mux := http.NewServeMux()

	path, handler := motherbasev1connect.NewAuthServiceHandler(s.authService, connect.WithReadMaxBytes(authReadMaxBytes))
	mux.Handle(path, noStoreHandler(handler))
	path, handler = motherbasev1connect.NewConfigServiceHandler(s, connect.WithReadMaxBytes(configReadMaxBytes))
	mux.Handle(path, handler)
	path, handler = motherbasev1connect.NewWorkloadServiceHandler(s, connect.WithReadMaxBytes(workloadReadMaxBytes))
	mux.Handle(path, handler)
	path, handler = motherbasev1connect.NewArtifactServiceHandler(s, connect.WithReadMaxBytes(artifactReadMaxBytes))
	mux.Handle(path, handler)
	path, handler = motherbasev1connect.NewSecretServiceHandler(s, connect.WithReadMaxBytes(secretReadMaxBytes))
	mux.Handle(path, handler)
	path, handler = motherbasev1connect.NewHostServiceHandler(s, connect.WithReadMaxBytes(hostReadMaxBytes))
	mux.Handle(path, handler)
	path, handler = motherbasev1connect.NewLogServiceHandler(s.logService, connect.WithReadMaxBytes(logsReadMaxBytes))
	mux.Handle(path, handler)
	path, handler = motherbasev1connect.NewSQLiteServiceHandler(s.sqliteService, connect.WithReadMaxBytes(sqliteReadMaxBytes))
	mux.Handle(path, handler)
	path, handler = motherbasev1connect.NewKVServiceHandler(s.kvService, connect.WithReadMaxBytes(kvReadMaxBytes))
	mux.Handle(path, handler)
	path, handler = motherbasev1connect.NewS3ServiceHandler(s.s3Service, connect.WithReadMaxBytes(s3ReadMaxBytes))
	mux.Handle(path, handler)

	mux.HandleFunc("/auth/oidc/callback", s.authService.HandleOIDCCallback)
	s3HTTPHandler := s.s3Service.HTTPHandler()
	mux.Handle("/s3/", s3HTTPHandler)
	mux.HandleFunc("/healthz", s.handleHealthz)
	mux.HandleFunc("/readyz", s.handleReadyz)
	mux.HandleFunc("/internal/runtime/isolate/{workload}", s.handleIsolateRuntimeConfig)
	mux.HandleFunc("/internal/runtime/pod/{workload}/bootstrap", s.handlePodBootstrap)
	mux.HandleFunc("/internal/runtime/pod/{workload}/refresh", s.handlePodRefresh)
	mux.HandleFunc("/internal/runtime/artifact/{workload}", s.handleArtifactFetch)
	mux.HandleFunc("/internal/runtime/logs", s.handleRuntimeLogs)
	mux.HandleFunc("/", s.handleUI)

	dispatch := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.isAdminHost(r.Host) {
			if strings.HasPrefix(r.URL.Path, "/s3/") || strings.HasPrefix(rawPathForRouting(r), "/s3/") {
				writeJSONError(w, http.StatusNotFound, "not found")
				return
			}
		} else if isManagementPlanePath(r.URL.Path) {
			writeJSONError(w, http.StatusNotFound, "not found")
			return
		}
		if strings.HasPrefix(rawPathForRouting(r), "/s3/") {
			s3HTTPHandler.ServeHTTP(w, r)
			return
		}
		if s.earlyAuthorizeRPC(w, r) {
			return
		}
		mux.ServeHTTP(w, r)
	})
	return s.withPrincipal(dispatch)
}

func isManagementPlanePath(path string) bool {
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

func rawPathForRouting(r *http.Request) string {
	raw := r.RequestURI
	if raw != "" {
		if idx := strings.IndexByte(raw, '?'); idx >= 0 {
			raw = raw[:idx]
		}
		if raw != "" {
			return raw
		}
	}
	path := r.URL.EscapedPath()
	if path == "" {
		return "/"
	}
	return path
}

func (s *Server) earlyAuthorizeRPC(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	path := r.URL.Path
	if !isProtectedConnectPath(path) {
		return false
	}
	p, _ := principal.FromContext(r.Context())
	if !p.IsAuthenticated() {
		writeConnectError(w, r, connect.NewError(connect.CodeUnauthenticated, principal.ErrUnauthenticated))
		return true
	}
	switch path {
	case "/motherbase.v1.ArtifactService/UploadArtifact":
		if !p.IsHuman() || (p.Role != principal.RoleAdmin && p.Role != principal.RoleOperator) {
			writeConnectError(w, r, connect.NewError(connect.CodePermissionDenied, fmt.Errorf("%w: write on workloads", principal.ErrForbidden)))
			return true
		}
	case "/motherbase.v1.ArtifactService/ListArtifacts":
		if !p.IsHuman() {
			writeConnectError(w, r, connect.NewError(connect.CodePermissionDenied, fmt.Errorf("%w: read on artifacts", principal.ErrForbidden)))
			return true
		}
	case "/motherbase.v1.S3Service/PutObject":
		if !canWriteS3Early(&p) {
			writeConnectError(w, r, connect.NewError(connect.CodePermissionDenied, fmt.Errorf("%w: write on s3", principal.ErrForbidden)))
			return true
		}
	}
	return false
}

func isProtectedConnectPath(path string) bool {
	for _, prefix := range []string{
		"/motherbase.v1.ConfigService/",
		"/motherbase.v1.WorkloadService/",
		"/motherbase.v1.ArtifactService/",
		"/motherbase.v1.SecretService/",
		"/motherbase.v1.HostService/",
		"/motherbase.v1.LogService/",
		"/motherbase.v1.SQLiteService/",
		"/motherbase.v1.KVService/",
		"/motherbase.v1.S3Service/",
	} {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

func canWriteS3Early(p *principal.Principal) bool {
	if p == nil {
		return false
	}
	if !p.IsHuman() {
		return p.Kind == principal.KindCapability && p.Workload != ""
	}
	return p.Role == principal.RoleAdmin || p.Role == principal.RoleOperator
}

func writeConnectError(w http.ResponseWriter, r *http.Request, err error) {
	_ = connect.NewErrorWriter().Write(w, r, err)
}

func noStoreHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) withPrincipal(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" || r.URL.Path == "/readyz" {
			next.ServeHTTP(w, r.WithContext(principal.WithContext(r.Context(), principal.Anonymous())))
			return
		}
		p, resolved := principal.FromContext(r.Context())
		if !resolved {
			p = principal.Anonymous()
			if authenticated, err := s.authService.AuthenticateRequest(r.Context(), r); err == nil && authenticated.IsAuthenticated() {
				p = authenticated
			}
		}
		if !p.IsAuthenticated() {
			if token, ok := capabilityBearerToken(r.Header.Get("Authorization")); ok {
				if capability, err := s.capabilities.VerifyPrincipal(token, s.now()); err == nil {
					p = capability
				}
			}
		}
		if !p.IsAuthenticated() {
			p = principal.Anonymous()
		}
		next.ServeHTTP(w, r.WithContext(principal.WithContext(r.Context(), p)))
	})
}

func capabilityBearerToken(header string) (string, bool) {
	fields := strings.Fields(header)
	if len(fields) != 2 || !strings.EqualFold(fields[0], "Bearer") {
		return "", false
	}
	token := fields[1]
	if !strings.HasPrefix(token, "mbcap.") {
		return "", false
	}
	return token, true
}

func constantTimeEqual(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	aHash := sha256.Sum256([]byte(a))
	bHash := sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(aHash[:], bHash[:]) == 1
}

func writeJSON(w http.ResponseWriter, status int, payload any, headOnly bool) {
	data, err := json.Marshal(payload)
	if err != nil {
		data = []byte(`{"error":"internal server error"}`)
		status = http.StatusInternalServerError
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if !headOnly {
		_, _ = w.Write(data)
	}
}

func writeJSONError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, struct {
		Error string `json:"error"`
	}{Error: message}, false)
}

func methodNotAllowed(w http.ResponseWriter, allow string) {
	w.Header().Set("Allow", allow)
	writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		methodNotAllowed(w, "GET, HEAD")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"}, r.Method == http.MethodHead)
}

func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		methodNotAllowed(w, "GET, HEAD")
		return
	}
	if s.store == nil || s.store.Ping(r.Context()) != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"}, r.Method == http.MethodHead)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"}, r.Method == http.MethodHead)
}

func (s *Server) handleUI(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if path == "/" || path == "/index.html" || path == "/favicon.ico" || strings.HasPrefix(path, "/assets/") {
		s.webUI.ServeHTTP(w, r)
		return
	}
	writeJSONError(w, http.StatusNotFound, "not found")
}

func (s *Server) handleIsolateRuntimeConfig(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		methodNotAllowed(w, "GET")
		return
	}
	if !constantTimeEqual(r.Header.Get(protocol.InternalSecretHeader), s.opts.InternalSecret) {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	workloadName := r.PathValue("workload")
	if err := store.ValidateWorkloadName(workloadName); err != nil {
		writeJSONError(w, http.StatusNotFound, "workload not found")
		return
	}
	snap := s.currentState()
	if snap == nil {
		writeJSONError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	workload, exists := snap.spec.Workloads[workloadName]
	if !exists || !isIsolate(workload.Runtime) {
		writeJSONError(w, http.StatusNotFound, "workload not found")
		return
	}
	active, ok := snap.active[workloadName]
	if !ok || active.Digest == "" {
		writeJSONError(w, http.StatusNotFound, "workload has no active artifact")
		return
	}
	if digest := r.URL.Query().Get("digest"); digest != "" && digest != active.Digest {
		writeJSONError(w, http.StatusConflict, "artifact digest mismatch")
		return
	}
	artifact, err := s.store.ArtifactByDigest(r.Context(), workloadName, active.Digest)
	if errors.Is(err, store.ErrNotFound) {
		writeJSONError(w, http.StatusConflict, "active artifact metadata not found")
		return
	}
	if err != nil {
		s.logger.Error("load isolate artifact metadata failed", "workload", workloadName, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	resolved, err := s.secretStore.ForRuntime(r.Context(), workload.Secrets)
	if err != nil {
		if errors.Is(err, secrets.ErrSecretNotFound) {
			writeJSONError(w, http.StatusConflict, err.Error())
			return
		}
		s.logger.Error("resolve isolate secrets failed", "workload", workloadName, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	token, expires, err := s.capabilities.Issue(workloadName, s.now())
	if err != nil {
		s.logger.Error("issue isolate capability failed", "workload", workloadName, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	memoryLimit := int64(256 << 20)
	if workload.Resources.Memory != "" {
		if quantity, parseErr := resource.ParseQuantity(workload.Resources.Memory); parseErr == nil && quantity.Value() > 0 {
			memoryLimit = quantity.Value()
		}
	}
	timeoutMs := workload.TimeoutMs
	if timeoutMs <= 0 {
		timeoutMs = configspec.DefaultTimeoutMs
	}
	cpuMs := int64(0)
	if workload.Resources.CPU != "" {
		quantity, parseErr := resource.ParseQuantity(workload.Resources.CPU)
		if parseErr != nil || quantity.Sign() <= 0 {
			s.logger.Error("parse isolate cpu limit failed", "workload", workloadName, "cpu", workload.Resources.CPU, "error", parseErr)
			writeJSONError(w, http.StatusInternalServerError, "internal server error")
			return
		}
		if workload.Runtime != "js-isolate" {
			s.logger.Error("cpu limit unsupported for isolate runtime", "workload", workloadName, "runtime", workload.Runtime)
			writeJSONError(w, http.StatusInternalServerError, "internal server error")
			return
		}
		cpuMs = quantity.MilliValue()
		if cpuMs < 1 {
			cpuMs = 1
		}
	}
	cfg := protocol.IsolateRuntimeConfig{
		Workload:            workloadName,
		Runtime:             workload.Runtime,
		ArtifactDigest:      artifact.Digest,
		ArtifactRelPath:     s.artifactStore.RelativePath(workloadName, artifact.Digest, artifact.Filename),
		ArtifactFetchPath:   artifactFetchPath(workloadName, artifact.Digest),
		ArtifactSizeBytes:   artifact.SizeBytes,
		Secrets:             resolved,
		Env:                 map[string]string{},
		BindingNames:        sortedMapKeys(workload.Bindings),
		GatewayURL:          s.opts.ControlPlaneURL,
		CapabilityToken:     token,
		CapabilityExpiresAt: expires.UTC().Format(time.RFC3339),
		TimeoutMs:           timeoutMs,
		CPUMs:               cpuMs,
		MaxResponseBytes:    4 << 20,
		MemoryLimitBytes:    memoryLimit,
		AllowEgress:         !workload.Egress.IsDeny(),
	}
	writeJSON(w, http.StatusOK, cfg, false)
}

func (s *Server) verifyPodWorkloadToken(r *http.Request, workloadName string) bool {
	return s.workloadTokenAuthorized(r.Header.Get(protocol.WorkloadTokenHeader), workloadName)
}

// workloadTokenAuthorized validates a workload bootstrap token against the
// deterministic HMAC value and rejects it once the configuration revision the
// token was minted under is older than workloadBootstrapTokenTTL (fail-closed).
func (s *Server) workloadTokenAuthorized(token, workloadName string) bool {
	snap := s.currentState()
	if snap == nil || snap.revision.UpdatedAt.IsZero() {
		return false
	}
	if s.now().After(snap.revision.UpdatedAt.Add(workloadBootstrapTokenTTL)) {
		return false
	}
	return constantTimeEqual(token, WorkloadBootstrapToken(s.opts.InternalSecret, workloadName))
}

func (s *Server) anyWorkloadTokenAuthorized(token string) bool {
	if token == "" {
		return false
	}
	snap := s.currentState()
	if snap == nil || snap.revision.UpdatedAt.IsZero() {
		return false
	}
	if s.now().After(snap.revision.UpdatedAt.Add(workloadBootstrapTokenTTL)) {
		return false
	}
	matched := false
	for workloadName := range snap.spec.Workloads {
		if constantTimeEqual(token, WorkloadBootstrapToken(s.opts.InternalSecret, workloadName)) {
			matched = true
		}
	}
	return matched
}

func artifactFetchPath(workload, digest string) string {
	return "/internal/runtime/artifact/" + url.PathEscape(workload) + "?digest=" + url.QueryEscape(digest)
}

func (s *Server) handlePodBootstrap(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		methodNotAllowed(w, "GET")
		return
	}
	workloadName := r.PathValue("workload")
	if err := store.ValidateWorkloadName(workloadName); err != nil {
		writeJSONError(w, http.StatusNotFound, "workload not found")
		return
	}
	if !s.verifyPodWorkloadToken(r, workloadName) {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	snap := s.currentState()
	if snap == nil {
		writeJSONError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	workload, exists := snap.spec.Workloads[workloadName]
	if !exists || (workload.Runtime != "go-pod" && workload.Runtime != "js-pod") {
		writeJSONError(w, http.StatusNotFound, "workload not found")
		return
	}
	active, ok := snap.active[workloadName]
	if !ok || active.Digest == "" {
		writeJSONError(w, http.StatusNotFound, "workload has no active artifact")
		return
	}
	artifact, err := s.store.ArtifactByDigest(r.Context(), workloadName, active.Digest)
	if errors.Is(err, store.ErrNotFound) {
		writeJSONError(w, http.StatusConflict, "active artifact metadata not found")
		return
	}
	if err != nil {
		s.logger.Error("load pod artifact metadata failed", "workload", workloadName, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	resolved, err := s.secretStore.ForRuntime(r.Context(), workload.Secrets)
	if err != nil {
		if errors.Is(err, secrets.ErrSecretNotFound) {
			writeJSONError(w, http.StatusConflict, err.Error())
			return
		}
		s.logger.Error("resolve pod secrets failed", "workload", workloadName, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	token, expires, err := s.capabilities.Issue(workloadName, s.now())
	if err != nil {
		s.logger.Error("issue pod capability failed", "workload", workloadName, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	refreshAfter := int64(mesh.DefaultCapabilityTTL/time.Second) - capabilityRefreshLead
	if refreshAfter < minCapabilityRefresh {
		refreshAfter = minCapabilityRefresh
	}
	writeJSON(w, http.StatusOK, protocol.PodBootstrap{
		Workload:            workloadName,
		Runtime:             workload.Runtime,
		ArtifactDigest:      artifact.Digest,
		ArtifactRelPath:     s.artifactStore.RelativePath(workloadName, artifact.Digest, artifact.Filename),
		ArtifactFetchPath:   artifactFetchPath(workloadName, artifact.Digest),
		ArtifactSizeBytes:   artifact.SizeBytes,
		Secrets:             resolved,
		BindingNames:        sortedMapKeys(workload.Bindings),
		GatewayURL:          s.opts.ControlPlaneURL,
		CapabilityToken:     token,
		CapabilityExpiresAt: expires.UTC().Format(time.RFC3339),
		RefreshAfterSeconds: refreshAfter,
	}, false)
}

func (s *Server) handlePodRefresh(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		methodNotAllowed(w, "POST")
		return
	}
	workloadName := r.PathValue("workload")
	if err := store.ValidateWorkloadName(workloadName); err != nil {
		writeJSONError(w, http.StatusNotFound, "workload not found")
		return
	}
	if !s.verifyPodWorkloadToken(r, workloadName) {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	snap := s.currentState()
	if snap == nil {
		writeJSONError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	workload, exists := snap.spec.Workloads[workloadName]
	if !exists || (workload.Runtime != "go-pod" && workload.Runtime != "js-pod") {
		writeJSONError(w, http.StatusNotFound, "workload not found")
		return
	}
	token, expires, err := s.capabilities.Issue(workloadName, s.now())
	if err != nil {
		s.logger.Error("issue refreshed capability failed", "workload", workloadName, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	writeJSON(w, http.StatusOK, protocol.PodRefreshResponse{
		CapabilityToken:     token,
		CapabilityExpiresAt: expires.UTC().Format(time.RFC3339),
	}, false)
}

func (s *Server) handleArtifactFetch(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		methodNotAllowed(w, "GET")
		return
	}
	workloadName := r.PathValue("workload")
	if err := store.ValidateWorkloadName(workloadName); err != nil {
		writeJSONError(w, http.StatusNotFound, "workload not found")
		return
	}
	secretAuthorized := constantTimeEqual(r.Header.Get(protocol.InternalSecretHeader), s.opts.InternalSecret)
	if !secretAuthorized && !s.verifyPodWorkloadToken(r, workloadName) {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	snap := s.currentState()
	if snap == nil {
		writeJSONError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	if _, exists := snap.spec.Workloads[workloadName]; !exists {
		writeJSONError(w, http.StatusNotFound, "workload not found")
		return
	}
	active, ok := snap.active[workloadName]
	if !ok || active.Digest == "" {
		writeJSONError(w, http.StatusNotFound, "workload has no active artifact")
		return
	}
	if digest := r.URL.Query().Get("digest"); digest != active.Digest {
		writeJSONError(w, http.StatusConflict, "artifact digest mismatch")
		return
	}
	artifact, err := s.store.ArtifactByDigest(r.Context(), workloadName, active.Digest)
	if errors.Is(err, store.ErrNotFound) {
		writeJSONError(w, http.StatusNotFound, "active artifact metadata not found")
		return
	}
	if err != nil {
		s.logger.Error("load artifact metadata failed", "workload", workloadName, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	relPath := s.artifactStore.RelativePath(workloadName, artifact.Digest, artifact.Filename)
	if err := artifacts.EnsureValidRelativePath(relPath); err != nil {
		s.logger.Error("invalid artifact relative path", "workload", workloadName, "error", err)
		writeJSONError(w, http.StatusNotFound, "artifact not found")
		return
	}
	artifactsRoot := filepath.Clean(filepath.Join(s.opts.DataDir, "artifacts"))
	filePath := filepath.Clean(filepath.Join(s.opts.DataDir, filepath.FromSlash(relPath)))
	if !strings.HasPrefix(filePath, artifactsRoot+string(filepath.Separator)) {
		writeJSONError(w, http.StatusNotFound, "artifact not found")
		return
	}
	file, err := os.Open(filePath) //nolint:gosec // Path is validated under the artifacts directory.
	if errors.Is(err, os.ErrNotExist) {
		writeJSONError(w, http.StatusNotFound, "artifact file not found")
		return
	}
	if err != nil {
		s.logger.Error("open artifact file failed", "workload", workloadName, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	defer func() {
		_ = file.Close()
	}()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		writeJSONError(w, http.StatusNotFound, "artifact file not found")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	w.Header().Set(protocol.ArtifactDigestHeader, artifact.Digest)
	w.WriteHeader(http.StatusOK)
	if _, err := io.Copy(w, file); err != nil {
		s.logger.Debug("stream artifact failed", "workload", workloadName, "error", err)
	}
}

func (s *Server) handleRuntimeLogs(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		methodNotAllowed(w, "POST")
		return
	}
	token := strings.TrimSpace(r.Header.Get(protocol.WorkloadTokenHeader))
	if !s.anyWorkloadTokenAuthorized(token) {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	limited := http.MaxBytesReader(w, r.Body, runtimeLogBodyMaxBytes)
	data, err := io.ReadAll(limited)
	if err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "request body too large")
			return
		}
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	var batch protocol.LogBatch
	if err := json.Unmarshal(data, &batch); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid log batch")
		return
	}
	if err := store.ValidateWorkloadName(batch.Workload); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid workload")
		return
	}
	if !s.workloadTokenAuthorized(r.Header.Get(protocol.WorkloadTokenHeader), batch.Workload) {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if len(batch.Entries) > maxRuntimeLogEntries {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "too many log entries")
		return
	}
	for i := range batch.Entries {
		if len(batch.Entries[i].Message) > maxRuntimeLogMessage {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "log message too large")
			return
		}
	}
	now := s.now()
	for i := range batch.Entries {
		line := batch.Entries[i]
		timestamp := now.Format(time.RFC3339Nano)
		if line.Timestamp != "" {
			if parsed, parseErr := time.Parse(time.RFC3339Nano, line.Timestamp); parseErr == nil {
				timestamp = parsed.UTC().Format(time.RFC3339Nano)
			}
		}
		level := "INFO"
		if strings.EqualFold(line.Stream, "stderr") {
			level = "WARN"
		}
		message := line.Message
		attrs, err := json.Marshal(map[string]string{"stream": line.Stream})
		if err != nil {
			attrs = []byte("{}")
		}
		stored, err := s.store.AppendLog(r.Context(), store.LogEntry{
			Timestamp: timestamp,
			Level:     level,
			Source:    "workload",
			Workload:  batch.Workload,
			Message:   message,
			AttrsJSON: string(attrs),
		})
		if err != nil {
			s.logger.Error("append runtime log failed", "workload", batch.Workload, "error", err)
			writeJSONError(w, http.StatusInternalServerError, "failed to store logs")
			return
		}
		s.broadcaster.Publish(stored)
	}
	w.WriteHeader(http.StatusNoContent)
}
