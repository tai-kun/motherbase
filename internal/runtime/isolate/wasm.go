package isolate

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tai-kun/motherbase/internal/runtime/protocol"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
	"github.com/tetratelabs/wazero/sys"
)

const (
	wasmPageSize       = 64 << 10
	wasmMinPages       = 16
	wasmMaxPages       = 4096
	maxWasmStderrBytes = 64 << 10
)

type wasmArtifactEntry struct {
	digest string
	bytes  []byte
}

type trackingReadCloser struct {
	reader   io.Reader
	exceeded *atomic.Bool
}

func (t *trackingReadCloser) Read(p []byte) (int, error) {
	n, err := t.reader.Read(p)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			t.exceeded.Store(true)
		}
	}
	return n, err
}

type limitedBuffer struct {
	mu       sync.Mutex
	buf      bytes.Buffer
	max      int64
	exceeded bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.exceeded {
		return len(p), nil
	}
	remaining := b.max - int64(b.buf.Len())
	if remaining <= 0 {
		b.exceeded = true
		return len(p), nil
	}
	if int64(len(p)) > remaining {
		_, _ = b.buf.Write(p[:remaining])
		b.exceeded = true
		return len(p), nil
	}
	_, _ = b.buf.Write(p)
	return len(p), nil
}

func (b *limitedBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]byte(nil), b.buf.Bytes()...)
}

func (b *limitedBuffer) String() string {
	return string(b.Bytes())
}

func (b *limitedBuffer) overflowed() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.exceeded
}

type wasmEnvelope struct {
	Status     int               `json:"status"`
	Headers    map[string]string `json:"headers"`
	Body       string            `json:"body"`
	BodyBase64 string            `json:"body_base64"`
}

func wasmMemoryPages(limitBytes int64) uint32 {
	if limitBytes <= 0 {
		limitBytes = 256 << 20
	}
	pages := limitBytes / wasmPageSize
	if pages < wasmMinPages {
		pages = wasmMinPages
	}
	if pages > wasmMaxPages {
		pages = wasmMaxPages
	}
	return uint32(pages)
}

func (s *Server) loadWasmArtifact(cfg *protocol.IsolateRuntimeConfig, artifactPath string) ([]byte, error) {
	s.wasmMu.Lock()
	if entry := s.wasmArtifacts[cfg.Workload]; entry != nil && entry.digest == cfg.ArtifactDigest {
		data := entry.bytes
		s.wasmMu.Unlock()
		return data, nil
	}
	s.wasmMu.Unlock()
	data, err := os.ReadFile(artifactPath) //nolint:gosec // Artifact path is resolved under DataDir or runtime artifact cache before dispatch.
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > s.opts.MaxArtifactBytes {
		return nil, errArtifactTooLarge
	}
	s.wasmMu.Lock()
	s.wasmArtifacts[cfg.Workload] = &wasmArtifactEntry{digest: cfg.ArtifactDigest, bytes: data}
	s.wasmMu.Unlock()
	return data, nil
}

func (s *Server) wasmCache() wazero.CompilationCache {
	s.wasmMu.Lock()
	defer s.wasmMu.Unlock()
	return s.wasmCompilationCache
}

func (s *Server) pruneWasmCacheDir() {
	s.wasmPruneMu.Lock()
	defer s.wasmPruneMu.Unlock()
	limit := s.opts.WasmCacheMaxBytes
	if limit <= 0 || s.wasmCacheDir == "" {
		return
	}
	type cacheFile struct {
		path    string
		size    int64
		modTime time.Time
	}
	var files []cacheFile
	var total int64
	_ = filepath.WalkDir(s.wasmCacheDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil //nolint:nilerr // Best-effort pruning of the disk compilation cache.
		}
		if entry.IsDir() {
			return nil
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			return nil //nolint:nilerr // Best-effort pruning skips entries that disappear.
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		files = append(files, cacheFile{path: path, size: info.Size(), modTime: info.ModTime()})
		total += info.Size()
		return nil
	})
	if total <= limit {
		return
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].modTime.Equal(files[j].modTime) {
			return files[i].path < files[j].path
		}
		return files[i].modTime.Before(files[j].modTime)
	})
	for _, file := range files {
		if total <= limit {
			break
		}
		if err := os.Remove(file.path); err == nil {
			total -= file.size
		}
	}
}

func (s *Server) handleWasm(ctx context.Context, w http.ResponseWriter, r *http.Request, cfg *protocol.IsolateRuntimeConfig, artifactPath string, timeout time.Duration) {
	wasmBytes, err := s.loadWasmArtifact(cfg, artifactPath)
	if err != nil {
		s.logger.Warn("read wasm artifact failed", "workload", cfg.Workload, "error", err)
		writeError(w, http.StatusBadGateway, "runtime unavailable")
		return
	}
	cache := s.wasmCache()
	if cache == nil {
		writeError(w, http.StatusServiceUnavailable, "runtime closing")
		return
	}

	filteredHeaders := make(http.Header, len(r.Header))
	for key, values := range r.Header {
		lower := strings.ToLower(key)
		if lower == "authorization" || lower == "cookie" || strings.HasPrefix(lower, "x-motherbase-") {
			continue
		}
		filteredHeaders[key] = values
	}
	headersJSON, err := json.Marshal(filteredHeaders)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid request headers")
		return
	}
	env := make(map[string]string, len(cfg.Env)+len(cfg.Secrets)+6)
	for key, value := range cfg.Env {
		env[key] = value
	}
	for key, value := range cfg.Secrets {
		env[key] = value
	}
	env["MOTHERBASE_WORKLOAD"] = cfg.Workload
	env["MB_METHOD"] = r.Method
	requestPath := r.URL.Path
	if requestPath == "" {
		requestPath = "/"
	}
	env["MB_PATH"] = requestPath
	env["MB_QUERY"] = r.URL.RawQuery
	env["MB_HEADERS_JSON"] = string(headersJSON)

	maxResponse := cfg.MaxResponseBytes
	if maxResponse <= 0 {
		maxResponse = s.opts.MaxResponseBytes
	}
	stdoutLimit := maxResponse*2 + 64<<10
	if stdoutLimit < maxResponse {
		stdoutLimit = maxResponse
	}
	stdout := &limitedBuffer{max: stdoutLimit}
	stderr := &limitedBuffer{max: maxWasmStderrBytes}

	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	memoryLimit := cfg.MemoryLimitBytes
	if memoryLimit <= 0 {
		memoryLimit = s.opts.MemoryLimitBytes
	}
	runtimeConfig := wazero.NewRuntimeConfig().
		WithCompilationCache(cache).
		WithMemoryLimitPages(wasmMemoryPages(memoryLimit)).
		WithCloseOnContextDone(true)
	rt := wazero.NewRuntimeWithConfig(reqCtx, runtimeConfig)
	defer func() {
		_ = rt.Close(context.Background())
	}()
	wasi, err := wasi_snapshot_preview1.Instantiate(reqCtx, rt)
	if err != nil {
		s.logWasmFailure(cfg.Workload, reqCtx, stderr, err)
		s.writeWasmExecutionError(w, reqCtx)
		return
	}
	defer func() {
		_ = wasi.Close(context.Background())
	}()

	var bodyExceeded atomic.Bool
	stdin := &trackingReadCloser{reader: r.Body, exceeded: &bodyExceeded}
	moduleConfig := wazero.NewModuleConfig().
		WithName("main").
		WithStartFunctions().
		WithArgs().
		WithStdin(stdin).
		WithStdout(stdout).
		WithStderr(stderr)
	for key, value := range env {
		moduleConfig = moduleConfig.WithEnv(key, value)
	}
	compiled, err := rt.CompileModule(reqCtx, wasmBytes)
	if err != nil {
		s.logWasmFailure(cfg.Workload, reqCtx, stderr, err)
		s.writeWasmExecutionError(w, reqCtx)
		return
	}
	defer func() {
		_ = compiled.Close(context.Background())
	}()
	s.pruneWasmCacheDir()
	mod, err := rt.InstantiateModule(reqCtx, compiled, moduleConfig)
	if err != nil {
		if bodyExceeded.Load() {
			writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
			return
		}
		s.logWasmFailure(cfg.Workload, reqCtx, stderr, err)
		s.writeWasmExecutionError(w, reqCtx)
		return
	}
	defer func() {
		_ = mod.Close(context.Background())
	}()

	start := mod.ExportedFunction("_start")
	if start == nil {
		s.logger.Warn("wasm module missing _start export", "workload", cfg.Workload)
		writeError(w, http.StatusBadGateway, "runtime error")
		return
	}
	_, callErr := start.Call(reqCtx)
	if bodyExceeded.Load() {
		writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
		return
	}
	if reqCtx.Err() != nil {
		s.writeWasmExecutionError(w, reqCtx)
		return
	}
	if callErr != nil {
		var exitErr *sys.ExitError
		if !errors.As(callErr, &exitErr) || exitErr.ExitCode() != 0 {
			s.logWasmFailure(cfg.Workload, reqCtx, stderr, callErr)
			writeError(w, http.StatusBadGateway, "runtime error")
			return
		}
	}
	if stdout.overflowed() {
		s.logger.Warn("wasm stdout exceeded limit", "workload", cfg.Workload)
		writeError(w, http.StatusBadGateway, "response too large")
		return
	}

	var envelope wasmEnvelope
	if err := json.Unmarshal(stdout.Bytes(), &envelope); err != nil {
		s.logger.Warn("invalid wasm response envelope", "workload", cfg.Workload, "error", err, "stderr", truncateForLog(stderr.String(), 4096))
		writeError(w, http.StatusBadGateway, "invalid guest response")
		return
	}
	if envelope.Status == 0 {
		envelope.Status = http.StatusOK
	}
	if envelope.Status < 100 || envelope.Status > 599 {
		s.logger.Warn("invalid wasm response status", "workload", cfg.Workload, "status", envelope.Status)
		writeError(w, http.StatusBadGateway, "invalid guest response")
		return
	}
	var body []byte
	if envelope.BodyBase64 != "" {
		decoded, decodeErr := base64.StdEncoding.DecodeString(envelope.BodyBase64)
		if decodeErr != nil {
			s.logger.Warn("invalid wasm base64 body", "workload", cfg.Workload, "error", decodeErr)
			writeError(w, http.StatusBadGateway, "invalid guest response")
			return
		}
		body = decoded
	} else {
		body = []byte(envelope.Body)
	}
	if int64(len(body)) > maxResponse {
		s.logger.Warn("wasm response exceeded limit", "workload", cfg.Workload, "limit_bytes", maxResponse)
		writeError(w, http.StatusBadGateway, "response too large")
		return
	}
	for name, value := range envelope.Headers {
		lower := strings.ToLower(name)
		if isHopByHopHeader(lower) || lower == "content-length" || lower == "transfer-encoding" {
			continue
		}
		w.Header().Set(name, value)
	}
	w.WriteHeader(envelope.Status)
	if r.Method != http.MethodHead && len(body) > 0 {
		_, _ = w.Write(body)
	}
}

func (s *Server) logWasmFailure(workload string, ctx context.Context, stderr *limitedBuffer, err error) {
	if ctx.Err() != nil {
		s.logger.Debug("wasm invocation canceled", "workload", workload, "error", err)
		return
	}
	s.logger.Warn("wasm invocation failed", "workload", workload, "error", err, "stderr", truncateForLog(stderr.String(), 4096))
}

func (s *Server) writeWasmExecutionError(w http.ResponseWriter, ctx context.Context) {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		writeError(w, http.StatusGatewayTimeout, "request timeout")
		return
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		writeError(w, http.StatusGatewayTimeout, "request canceled")
		return
	}
	writeError(w, http.StatusBadGateway, "runtime error")
}

func truncateForLog(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	return value[:limit]
}
