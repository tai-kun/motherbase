package isolate

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tai-kun/callonce"
	"github.com/tai-kun/motherbase/internal/runtime/protocol"
	"github.com/tetratelabs/wazero"
)

const (
	defaultConfigCacheTTL      = 2 * time.Second
	defaultArtifactCacheMax    = int64(2 << 30)
	defaultMaxArtifactBytes    = int64(512 << 20)
	defaultMaxRequestBytes     = int64(8 << 20)
	defaultWorkerdIdleTTL      = 5 * time.Minute
	defaultMaxWorkerdSlots     = 32
	defaultWasmCacheMaxBytes   = int64(256 << 20)
	controlReadinessCacheTTL   = 2 * time.Second
	controlReadinessProbeLimit = 500 * time.Millisecond
	maxIsolateTimeoutMs        = 300000
	defaultIsolateCPUMs        = 30000
)

// Options configures an isolate runtime server.
//
// Defaults: RuntimeDir to <DataDir>/.runtime, WorkerdBin from MOTHERBASE_WORKERD_BIN or
// "workerd", NodeBin from MOTHERBASE_NODE_BIN or "node", MaxConcurrent 16, DefaultTimeout 30s,
// MaxResponseBytes 4MiB, MemoryLimitBytes 256MiB, MaxRequestBytes 8MiB, ConfigCacheTTL 2s,
// ArtifactCacheMaxBytes 2GiB, WorkerdIdleTTL 5m, MaxWorkerdSlots 32, Logger slog.Default, and
// HTTPClient with a 10s timeout.
type Options struct {
	DataDir string
	// RuntimeDir is the writable directory for workerd configs and processes; it defaults to
	// <DataDir>/.runtime when empty.
	RuntimeDir string
	ControlURL string
	// InternalSecret authenticates runner-to-control requests.
	InternalSecret string
	// ControlCAFile is the PEM CA bundle used to verify the control plane's
	// TLS certificate when ControlURL is https. Empty uses the system roots.
	ControlCAFile         string
	WorkerdBin            string
	NodeBin               string
	MaxConcurrent         int
	DefaultTimeout        time.Duration
	MaxResponseBytes      int64
	MemoryLimitBytes      int64
	MaxRequestBytes       int64
	ConfigCacheTTL        time.Duration
	ArtifactCacheMaxBytes int64
	MaxArtifactBytes      int64
	WorkerdIdleTTL        time.Duration
	MaxWorkerdSlots       int
	WasmCacheMaxBytes     int64
	Logger                *slog.Logger
	HTTPClient            *http.Client
}

// Server serves isolate HTTP invocations for JS (workerd) and Wasm (wazero) workloads.
type Server struct {
	opts          Options
	logger        *slog.Logger
	client        *http.Client
	forwardClient *http.Client
	dataDir       string
	runtimeDir    string

	proxySrv      *http.Server
	proxyLn       net.Listener
	proxyDone     chan struct{}
	proxyPort     int
	proxyShutdown chan struct{}

	lifeMu     sync.Mutex
	closed     bool
	inflight   sync.WaitGroup
	baseCtx    context.Context
	baseCancel context.CancelFunc

	procWG sync.WaitGroup

	semMu sync.Mutex
	sems  map[string]chan struct{}

	workerdMu sync.Mutex
	slots     map[string]*workerdSlot
	evictDone chan struct{}

	wasmMu               sync.Mutex
	wasmPruneMu          sync.Mutex
	wasmArtifacts        map[string]*wasmArtifactEntry
	wasmCompilationCache wazero.CompilationCache
	wasmCacheDir         string

	proxyMu sync.Mutex
	proxies map[string]*bindingSession

	configGroup   *callonce.Group[string, configCacheValue]
	artifactGroup *callonce.Group[string, string]

	readyMu        sync.Mutex
	controlReadyAt time.Time
	controlReady   bool
}

// New validates options, starts the internal binding proxy listener on 127.0.0.1:0, and returns a ready Server.
//
//nolint:gocritic // Options is accepted by value as part of the public API contract.
func New(opts Options) (*Server, error) {
	if strings.TrimSpace(opts.DataDir) == "" {
		return nil, errors.New("isolate: DataDir is required")
	}
	if strings.TrimSpace(opts.ControlURL) == "" {
		return nil, errors.New("isolate: ControlURL is required")
	}
	if opts.InternalSecret == "" {
		return nil, errors.New("isolate: InternalSecret is required")
	}
	controlURL, err := url.Parse(opts.ControlURL)
	if err != nil || (controlURL.Scheme != "http" && controlURL.Scheme != "https") || controlURL.Host == "" {
		return nil, fmt.Errorf("isolate: invalid ControlURL %q", opts.ControlURL)
	}
	if opts.WorkerdBin == "" {
		opts.WorkerdBin = os.Getenv("MOTHERBASE_WORKERD_BIN")
	}
	if opts.WorkerdBin == "" {
		opts.WorkerdBin = "workerd"
	}
	if opts.NodeBin == "" {
		opts.NodeBin = os.Getenv("MOTHERBASE_NODE_BIN")
	}
	if opts.NodeBin == "" {
		opts.NodeBin = "node"
	}
	if opts.MaxConcurrent <= 0 {
		opts.MaxConcurrent = 16
	}
	if opts.DefaultTimeout <= 0 {
		opts.DefaultTimeout = 30 * time.Second
	}
	if opts.MaxResponseBytes <= 0 {
		opts.MaxResponseBytes = 4 << 20
	}
	if opts.MemoryLimitBytes <= 0 {
		opts.MemoryLimitBytes = 256 << 20
	}
	if opts.MaxRequestBytes <= 0 {
		opts.MaxRequestBytes = defaultMaxRequestBytes
	}
	if opts.ConfigCacheTTL <= 0 {
		opts.ConfigCacheTTL = defaultConfigCacheTTL
	}
	if opts.ArtifactCacheMaxBytes <= 0 {
		opts.ArtifactCacheMaxBytes = defaultArtifactCacheMax
	}
	if opts.MaxArtifactBytes <= 0 {
		opts.MaxArtifactBytes = defaultMaxArtifactBytes
	}
	if opts.WorkerdIdleTTL <= 0 {
		opts.WorkerdIdleTTL = defaultWorkerdIdleTTL
	}
	if opts.MaxWorkerdSlots <= 0 {
		opts.MaxWorkerdSlots = defaultMaxWorkerdSlots
	}
	if opts.WasmCacheMaxBytes <= 0 {
		opts.WasmCacheMaxBytes = defaultWasmCacheMaxBytes
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.HTTPClient == nil {
		opts.HTTPClient = &http.Client{Timeout: 10 * time.Second}
	}
	if strings.TrimSpace(opts.ControlCAFile) != "" {
		client, err := controlCAPoolClient(opts.ControlCAFile, opts.HTTPClient.Timeout)
		if err != nil {
			return nil, fmt.Errorf("isolate: load control CA: %w", err)
		}
		opts.HTTPClient = client
	}
	forwardClient := *opts.HTTPClient
	forwardClient.Timeout = 0

	dataDir, err := filepath.Abs(opts.DataDir)
	if err != nil {
		return nil, fmt.Errorf("isolate: resolve DataDir: %w", err)
	}
	if resolved, resolveErr := filepath.EvalSymlinks(dataDir); resolveErr == nil {
		dataDir = resolved
	}
	runtimeDir := filepath.Join(dataDir, ".runtime")
	if opts.RuntimeDir != "" {
		absRuntimeDir, absErr := filepath.Abs(opts.RuntimeDir)
		if absErr != nil {
			return nil, fmt.Errorf("isolate: resolve RuntimeDir: %w", absErr)
		}
		if resolved, resolveErr := filepath.EvalSymlinks(absRuntimeDir); resolveErr == nil {
			absRuntimeDir = resolved
		}
		runtimeDir = absRuntimeDir
	}
	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		return nil, fmt.Errorf("isolate: create runtime dir: %w", err)
	}
	wasmCacheDir := filepath.Join(runtimeDir, "wasm-cache")
	wasmCache, err := wazero.NewCompilationCacheWithDir(wasmCacheDir)
	if err != nil {
		return nil, fmt.Errorf("isolate: create wasm compilation cache: %w", err)
	}

	baseCtx, baseCancel := context.WithCancel(context.Background())
	s := &Server{
		opts:                 opts,
		logger:               opts.Logger,
		client:               opts.HTTPClient,
		forwardClient:        &forwardClient,
		dataDir:              dataDir,
		runtimeDir:           runtimeDir,
		baseCtx:              baseCtx,
		baseCancel:           baseCancel,
		sems:                 make(map[string]chan struct{}),
		slots:                make(map[string]*workerdSlot),
		evictDone:            make(chan struct{}),
		wasmArtifacts:        make(map[string]*wasmArtifactEntry),
		wasmCompilationCache: wasmCache,
		wasmCacheDir:         wasmCacheDir,
		proxies:              make(map[string]*bindingSession),
		configGroup:          callonce.New(callonce.WithCache[string, configCacheValue](newConfigTTLCache(opts.ConfigCacheTTL))),
		artifactGroup:        callonce.New(callonce.WithCache[string, string](noopCache[string, string]{})),
		proxyDone:            make(chan struct{}),
		proxyShutdown:        make(chan struct{}),
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		baseCancel()
		_ = wasmCache.Close(context.Background())
		return nil, fmt.Errorf("isolate: listen binding proxy: %w", err)
	}
	s.proxyLn = ln
	_, portString, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		_ = ln.Close()
		baseCancel()
		_ = wasmCache.Close(context.Background())
		return nil, fmt.Errorf("isolate: parse proxy address: %w", err)
	}
	s.proxyPort, err = strconv.Atoi(portString)
	if err != nil {
		_ = ln.Close()
		baseCancel()
		_ = wasmCache.Close(context.Background())
		return nil, fmt.Errorf("isolate: parse proxy port: %w", err)
	}
	s.proxySrv = &http.Server{
		Handler:           http.HandlerFunc(s.handleBindingProxy),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       120 * time.Second,
		MaxHeaderBytes:    32 << 10,
		IdleTimeout:       120 * time.Second,
	}
	go func() {
		defer close(s.proxyDone)
		if serveErr := s.proxySrv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			s.logger.Debug("isolate binding proxy stopped", "error", serveErr)
		}
	}()
	go s.workerdEvictor()
	return s, nil
}

// Handler returns the HTTP handler for isolate invocations.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(s.handleInvoke)
}

// ProbeHandler returns an unauthenticated handler serving only /healthz and /readyz for kubelet probes.
func (s *Server) ProbeHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			s.handleHealthz(w, r)
		case "/readyz":
			s.handleReadyz(w, r)
		default:
			writeError(w, http.StatusNotFound, "not found")
		}
	})
}

// Close stops accepting invocations, drains in-flight requests until ctx expires, then kills workerd processes.
func (s *Server) Close(ctx context.Context) error {
	s.lifeMu.Lock()
	if s.closed {
		s.lifeMu.Unlock()
		return nil
	}
	s.closed = true
	s.lifeMu.Unlock()

	go func() {
		defer close(s.proxyShutdown)
		_ = s.proxySrv.Shutdown(ctx)
	}()

	drained := make(chan struct{})
	go func() {
		s.inflight.Wait()
		close(drained)
	}()

	timedOut := false
	select {
	case <-drained:
	default:
		select {
		case <-drained:
		case <-ctx.Done():
			timedOut = true
		}
	}

	s.baseCancel()
	s.killAllWorkerd()
	const forceCloseGrace = 2 * time.Second
	waitChanWithTimeout(drained, forceCloseGrace)
	_ = s.proxySrv.Close()
	waitChanWithTimeout(s.proxyDone, forceCloseGrace)
	waitChanWithTimeout(s.proxyShutdown, forceCloseGrace)
	s.killAllWorkerd()
	s.procWG.Wait()
	<-s.evictDone
	s.closeWasmResources()

	s.proxyMu.Lock()
	clear(s.proxies)
	s.proxyMu.Unlock()

	if timedOut {
		return ctx.Err()
	}
	return nil
}

func waitChanWithTimeout(ch <-chan struct{}, timeout time.Duration) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ch:
	case <-timer.C:
	}
}

func (s *Server) closeWasmResources() {
	s.wasmMu.Lock()
	clear(s.wasmArtifacts)
	cache := s.wasmCompilationCache
	s.wasmCompilationCache = nil
	cacheDir := s.wasmCacheDir
	s.wasmMu.Unlock()
	if cache != nil {
		_ = cache.Close(context.Background())
	}
	if cacheDir != "" {
		_ = os.RemoveAll(cacheDir)
	}
}

func (s *Server) begin() bool {
	s.lifeMu.Lock()
	defer s.lifeMu.Unlock()
	if s.closed {
		return false
	}
	s.inflight.Add(1)
	return true
}

func (s *Server) isClosed() bool {
	s.lifeMu.Lock()
	defer s.lifeMu.Unlock()
	return s.closed
}

func (s *Server) authorized(r *http.Request) bool {
	provided := r.Header.Get(protocol.InternalSecretHeader)
	return constantTimeEqual(provided, s.opts.InternalSecret)
}

func constantTimeEqual(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func (s *Server) handleInvoke(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/healthz":
		s.handleHealthz(w, r)
		return
	case "/readyz":
		s.handleReadyz(w, r)
		return
	}
	if !s.authorized(r) {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if !s.begin() {
		writeError(w, http.StatusServiceUnavailable, "server closing")
		return
	}
	defer s.inflight.Done()

	if r.ContentLength > s.opts.MaxRequestBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, s.opts.MaxRequestBytes)

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stop := context.AfterFunc(s.baseCtx, cancel)
	defer stop()

	s.serveInvocation(ctx, w, r)
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.isClosed() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "not ready", "reason": "shutting down"})
		return
	}
	if err := s.checkWorkerdBinary(); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "not ready", "reason": "workerd binary unavailable"})
		return
	}
	if err := s.probeRuntimeDir(); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "not ready", "reason": "runtime dir not writable"})
		return
	}
	if !s.controlReachable() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "not ready", "reason": "control unavailable"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

func (s *Server) checkWorkerdBinary() error {
	path := s.opts.WorkerdBin
	if strings.ContainsRune(path, filepath.Separator) {
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		if info.IsDir() || info.Mode().Perm()&0o111 == 0 {
			return errors.New("workerd binary not executable")
		}
		return nil
	}
	resolved, err := exec.LookPath(path)
	if err != nil {
		return err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return err
	}
	if info.IsDir() || info.Mode().Perm()&0o111 == 0 {
		return errors.New("workerd binary not executable")
	}
	return nil
}

func (s *Server) probeRuntimeDir() error {
	file, err := os.CreateTemp(s.runtimeDir, ".readyz-*")
	if err != nil {
		return err
	}
	name := file.Name()
	if closeErr := file.Close(); closeErr != nil {
		_ = os.Remove(name)
		return closeErr
	}
	if removeErr := os.Remove(name); removeErr != nil {
		return removeErr
	}
	return nil
}

func (s *Server) controlReachable() bool {
	s.readyMu.Lock()
	if !s.controlReadyAt.IsZero() && time.Now().Before(s.controlReadyAt) {
		ready := s.controlReady
		s.readyMu.Unlock()
		return ready
	}
	s.readyMu.Unlock()

	ctx, cancel := context.WithTimeout(s.baseCtx, controlReadinessProbeLimit)
	defer cancel()
	endpoint := strings.TrimRight(s.opts.ControlURL, "/") + "/readyz"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, http.NoBody)
	ready := false
	if err == nil {
		probeClient := *s.client
		probeClient.Timeout = controlReadinessProbeLimit
		resp, doErr := probeClient.Do(req)
		if doErr == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			ready = resp.StatusCode >= 200 && resp.StatusCode < 300
		}
	}
	s.readyMu.Lock()
	s.controlReady = ready
	s.controlReadyAt = time.Now().Add(controlReadinessCacheTTL)
	s.readyMu.Unlock()
	return ready
}

func (s *Server) serveInvocation(ctx context.Context, w http.ResponseWriter, r *http.Request) {
	workload := strings.TrimSpace(r.Header.Get(protocol.WorkloadHeader))
	digest := strings.TrimSpace(r.Header.Get(protocol.ArtifactDigestHeader))
	if workload == "" || digest == "" {
		writeError(w, http.StatusBadRequest, "missing workload or artifact digest header")
		return
	}
	cfg, fingerprint, status, err := s.fetchIsolateConfigCached(ctx, workload, digest)
	if err != nil {
		s.logger.Warn("fetch isolate config failed", "workload", workload, "status", status, "error", err)
		switch status {
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
			writeError(w, status, http.StatusText(status))
		default:
			writeError(w, http.StatusBadGateway, "runtime configuration unavailable")
		}
		return
	}
	if cfg.Workload != workload || cfg.ArtifactDigest != digest {
		s.logger.Warn("isolate config mismatch", "workload", workload, "config_workload", cfg.Workload, "digest", digest, "config_digest", cfg.ArtifactDigest)
		writeError(w, http.StatusBadGateway, "runtime configuration mismatch")
		return
	}
	switch cfg.Runtime {
	case "js-isolate", "wasm-isolate":
	default:
		s.logger.Warn("unsupported isolate runtime", "workload", workload, "runtime", cfg.Runtime)
		writeError(w, http.StatusBadGateway, "unsupported runtime")
		return
	}
	if cfg.Runtime == "wasm-isolate" && len(cfg.BindingNames) > 0 {
		s.logger.Warn("wasm-isolate bindings are not supported", "workload", workload)
		writeError(w, http.StatusBadRequest, "wasm-isolate bindings are not supported")
		return
	}
	if cfg.TimeoutMs < 0 || cfg.TimeoutMs > maxIsolateTimeoutMs {
		s.logger.Warn("invalid isolate timeout configuration", "workload", workload, "timeout_ms", cfg.TimeoutMs)
		writeError(w, http.StatusBadGateway, "invalid timeout configuration")
		return
	}
	if cfg.CPUMs < 0 || (cfg.Runtime == "wasm-isolate" && cfg.CPUMs > 0) {
		s.logger.Warn("unsupported isolate cpu configuration", "workload", workload, "runtime", cfg.Runtime, "cpu_ms", cfg.CPUMs)
		writeError(w, http.StatusBadGateway, "unsupported cpu configuration")
		return
	}
	artifactPath, err := s.resolveArtifactForConfig(ctx, cfg)
	if err != nil {
		switch {
		case errors.Is(err, errInvalidArtifactPath):
			writeError(w, http.StatusBadRequest, "invalid artifact path")
		case errors.Is(err, errArtifactNotFound):
			writeError(w, http.StatusNotFound, "artifact not found")
		default:
			s.logger.Warn("resolve artifact failed", "workload", workload, "error", err)
			writeError(w, http.StatusBadGateway, "artifact unavailable")
		}
		return
	}

	configKey := semaphoreKeyWithFingerprint(workload, digest, fingerprint)
	release, ok := s.acquireSemaphore(configKey)
	if !ok {
		writeError(w, http.StatusTooManyRequests, "concurrency limit exceeded")
		return
	}
	defer release()

	timeout := s.opts.DefaultTimeout
	if cfg.TimeoutMs > 0 {
		timeout = time.Duration(cfg.TimeoutMs) * time.Millisecond
	}
	switch cfg.Runtime {
	case "js-isolate":
		s.handleWorkerd(ctx, w, r, cfg, artifactPath, timeout, configKey)
	case "wasm-isolate":
		s.handleWasm(ctx, w, r, cfg, artifactPath, timeout)
	}
}

func (s *Server) fetchIsolateConfig(ctx context.Context, workload, digest string) (*protocol.IsolateRuntimeConfig, int, error) {
	endpoint := strings.TrimRight(s.opts.ControlURL, "/") + protocol.IsolateConfigPath(workload)
	if digest != "" {
		endpoint += "?digest=" + url.QueryEscape(digest)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, http.NoBody) //nolint:gosec // Endpoint is the configured control URL plus escaped path.
	if err != nil {
		return nil, http.StatusBadGateway, err
	}
	req.Header.Set(protocol.InternalSecretHeader, s.opts.InternalSecret)
	resp, err := s.client.Do(req) //nolint:gosec // Requests go only to the configured control URL.
	if err != nil {
		return nil, http.StatusBadGateway, err
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return nil, resp.StatusCode, fmt.Errorf("control plane returned %d", resp.StatusCode)
	}
	var cfg protocol.IsolateRuntimeConfig
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&cfg); err != nil {
		return nil, http.StatusBadGateway, fmt.Errorf("decode isolate config: %w", err)
	}
	return &cfg, http.StatusOK, nil
}

func (s *Server) acquireSemaphore(key string) (func(), bool) {
	s.semMu.Lock()
	defer s.semMu.Unlock()
	sem := s.sems[key]
	if sem == nil {
		sem = make(chan struct{}, s.opts.MaxConcurrent)
		s.sems[key] = sem
	}
	select {
	case sem <- struct{}{}:
		return func() {
			s.semMu.Lock()
			<-sem
			if len(sem) == 0 {
				if current := s.sems[key]; current == sem {
					delete(s.sems, key)
				}
			}
			s.semMu.Unlock()
		}, true
	default:
		return nil, false
	}
}

//nolint:unused // Package tests pin the configuration fingerprint contract through this helper.
func semaphoreKey(cfg *protocol.IsolateRuntimeConfig) string {
	return semaphoreKeyWithFingerprint(cfg.Workload, cfg.ArtifactDigest, configFingerprint(cfg))
}

func semaphoreKeyWithFingerprint(workload, digest, fingerprint string) string {
	return workload + "\x00" + digest + "\x00" + fingerprint
}

func configFingerprint(cfg *protocol.IsolateRuntimeConfig) string {
	payload := struct {
		Workload          string            `json:"workload"`
		Digest            string            `json:"digest"`
		Runtime           string            `json:"runtime"`
		ArtifactRelPath   string            `json:"artifact_rel_path"`
		ArtifactFetchPath string            `json:"artifact_fetch_path"`
		ArtifactSizeBytes int64             `json:"artifact_size_bytes"`
		Secrets           map[string]string `json:"secrets"`
		Env               map[string]string `json:"env"`
		BindingNames      []string          `json:"binding_names"`
		GatewayURL        string            `json:"gateway_url"`
		TimeoutMs         int64             `json:"timeout_ms"`
		CPUMs             int64             `json:"cpu_ms,omitempty"`
		MaxResponseBytes  int64             `json:"max_response_bytes"`
		MemoryLimitBytes  int64             `json:"memory_limit_bytes"`
		AllowEgress       bool              `json:"allow_egress"`
	}{
		Workload:          cfg.Workload,
		Digest:            cfg.ArtifactDigest,
		Runtime:           cfg.Runtime,
		ArtifactRelPath:   cfg.ArtifactRelPath,
		ArtifactFetchPath: cfg.ArtifactFetchPath,
		ArtifactSizeBytes: cfg.ArtifactSizeBytes,
		Secrets:           cfg.Secrets,
		Env:               cfg.Env,
		BindingNames:      append([]string(nil), cfg.BindingNames...),
		GatewayURL:        cfg.GatewayURL,
		TimeoutMs:         cfg.TimeoutMs,
		CPUMs:             cfg.CPUMs,
		MaxResponseBytes:  cfg.MaxResponseBytes,
		MemoryLimitBytes:  cfg.MemoryLimitBytes,
		AllowEgress:       cfg.AllowEgress,
	}
	sort.Strings(payload.BindingNames)
	raw, _ := json.Marshal(payload)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func newNonce() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

var (
	errInvalidArtifactPath = errors.New("invalid artifact path")
	errArtifactNotFound    = errors.New("artifact not found")
)

func resolveArtifact(dataDir, rel string) (string, error) {
	if rel == "" || strings.ContainsRune(rel, 0) || filepath.IsAbs(rel) {
		return "", errInvalidArtifactPath
	}
	clean := filepath.Clean(filepath.FromSlash(rel))
	if clean == "." || clean == ".." || filepath.IsAbs(clean) ||
		strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", errInvalidArtifactPath
	}
	joined := filepath.Join(dataDir, clean)
	if !pathWithin(dataDir, joined) {
		return "", errInvalidArtifactPath
	}
	resolved, err := filepath.EvalSymlinks(joined)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", errArtifactNotFound
		}
		return "", err
	}
	baseResolved := dataDir
	if r, resolveErr := filepath.EvalSymlinks(dataDir); resolveErr == nil {
		baseResolved = r
	}
	if !pathWithin(baseResolved, resolved) {
		return "", errInvalidArtifactPath
	}
	info, err := os.Stat(resolved) //nolint:gosec // resolved is validated to remain within DataDir.
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", errArtifactNotFound
		}
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errInvalidArtifactPath
	}
	return resolved, nil
}

func pathWithin(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !filepath.IsAbs(rel) &&
		!strings.HasPrefix(rel, ".."+string(filepath.Separator))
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

// controlCAPoolClient returns a client whose TLS transport trusts the system
// roots plus the internal CA bundle at caFile (additive), preserving the given
// timeout.
func controlCAPoolClient(caFile string, timeout time.Duration) (*http.Client, error) {
	caPEM, err := os.ReadFile(caFile) //nolint:gosec // CA path comes from the readOnly mounted Secret volume.
	if err != nil {
		return nil, fmt.Errorf("read control CA file: %w", err)
	}
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, fmt.Errorf("control CA file %s contains no PEM certificates", caFile)
	}
	transport, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, errors.New("default transport is not *http.Transport")
	}
	tlsTransport := transport.Clone()
	tlsTransport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12} //nolint:gosec // minimum TLS version is pinned explicitly
	return &http.Client{Timeout: timeout, Transport: tlsTransport}, nil
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}
