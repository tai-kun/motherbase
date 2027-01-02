package isolate

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tai-kun/motherbase/internal/runtime/protocol"
)

func TestHealthz(t *testing.T) {
	// Arrange
	var controlCalled atomic.Bool
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		controlCalled.Store(true)
		http.Error(w, "unexpected", http.StatusInternalServerError)
	}))
	t.Cleanup(control.Close)
	server := newIsolateServer(t, control.URL, "secret", nil)

	// Act
	rec := doRequest(t, server.Handler(), http.MethodGet, "/healthz", "", nil)
	// Assert
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body["status"] != "ok" {
		t.Fatalf("body = %v", body)
	}
	if controlCalled.Load() {
		t.Fatal("healthz must not call control plane")
	}
	if rec := doRequest(t, server.Handler(), http.MethodPost, "/healthz", "", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST healthz status = %d, want 405", rec.Code)
	}
}

func TestHandlerAuthAndControlFailures(t *testing.T) {
	t.Run("missing headers", func(t *testing.T) {
		server := newIsolateServer(t, "http://127.0.0.1:1", "secret", nil)
		rec := doRequest(t, server.Handler(), http.MethodGet, "/invoke", "", nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rec.Code)
		}
	})

	t.Run("missing or wrong internal secret rejected before control fetch", func(t *testing.T) {
		var controlCalls atomic.Int32
		control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			controlCalls.Add(1)
			http.Error(w, "unexpected", http.StatusInternalServerError)
		}))
		t.Cleanup(control.Close)
		server := newIsolateServer(t, control.URL, "internal-secret", nil)
		cases := []struct {
			name    string
			headers map[string]string
		}{
			{name: "missing secret", headers: map[string]string{
				protocol.WorkloadHeader:       "app",
				protocol.ArtifactDigestHeader: "d",
			}},
			{name: "wrong secret", headers: map[string]string{
				protocol.WorkloadHeader:       "app",
				protocol.ArtifactDigestHeader: "d",
				protocol.InternalSecretHeader: "wrong",
			}},
			{name: "empty secret", headers: map[string]string{
				protocol.WorkloadHeader:       "app",
				protocol.ArtifactDigestHeader: "d",
				protocol.InternalSecretHeader: "",
			}},
		}
		for _, tc := range cases {
			rec := doRequest(t, server.Handler(), http.MethodGet, "/", "", tc.headers)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("%s: status = %d, want 401", tc.name, rec.Code)
			}
		}
		if controlCalls.Load() != 0 {
			t.Fatalf("control calls = %d, want 0", controlCalls.Load())
		}
	})

	t.Run("control status mapping", func(t *testing.T) {
		cases := []struct {
			controlStatus int
			wantStatus    int
		}{
			{http.StatusUnauthorized, http.StatusUnauthorized},
			{http.StatusForbidden, http.StatusForbidden},
			{http.StatusNotFound, http.StatusNotFound},
			{http.StatusInternalServerError, http.StatusBadGateway},
			{http.StatusBadRequest, http.StatusBadGateway},
		}
		for _, tc := range cases {
			var gotSecret atomic.Value
			control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotSecret.Store(r.Header.Get(protocol.InternalSecretHeader))
				if r.URL.Path != protocol.IsolateConfigPath("app") {
					t.Errorf("path = %q", r.URL.Path)
				}
				if r.URL.Query().Get("digest") != "sha256:abc" {
					t.Errorf("digest query = %q", r.URL.Query().Get("digest"))
				}
				http.Error(w, "nope", tc.controlStatus)
			}))
			server := newIsolateServer(t, control.URL, "internal-secret", nil)
			headers := invocationHeaders("app", "sha256:abc")
			headers[protocol.InternalSecretHeader] = "internal-secret"
			rec := doRequest(t, server.Handler(), http.MethodGet, "/", "", headers)
			control.Close()
			if rec.Code != tc.wantStatus {
				t.Fatalf("control=%d: status = %d, want %d", tc.controlStatus, rec.Code, tc.wantStatus)
			}
			if gotSecret.Load() != "internal-secret" {
				t.Fatalf("internal secret header = %v", gotSecret.Load())
			}
		}
	})

	t.Run("control unreachable", func(t *testing.T) {
		server := newIsolateServer(t, "http://127.0.0.1:1", "secret", nil)
		rec := doRequest(t, server.Handler(), http.MethodGet, "/", "", invocationHeaders("app", "d"))
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502", rec.Code)
		}
	})

	t.Run("config mismatch and unsupported runtime", func(t *testing.T) {
		configs := map[string]protocol.IsolateRuntimeConfig{
			"d-workload": {Workload: "other", ArtifactDigest: "d-workload", Runtime: "wasm-isolate", ArtifactRelPath: "x"},
			"d-digest":   {Workload: "app", ArtifactDigest: "other", Runtime: "wasm-isolate", ArtifactRelPath: "x"},
			"d-runtime":  {Workload: "app", ArtifactDigest: "d-runtime", Runtime: "oci-pod", ArtifactRelPath: "x"},
		}
		control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			digest := r.URL.Query().Get("digest")
			cfg, ok := configs[digest]
			if !ok {
				http.NotFound(w, r)
				return
			}
			writeConfig(w, cfg)
		}))
		t.Cleanup(control.Close)
		server := newIsolateServer(t, control.URL, "secret", nil)
		for digest := range configs {
			rec := doRequest(t, server.Handler(), http.MethodGet, "/", "", invocationHeaders("app", digest))
			if rec.Code != http.StatusBadGateway {
				t.Fatalf("digest %s: status = %d, want 502 (%s)", digest, rec.Code, rec.Body.String())
			}
		}
	})

	t.Run("invalid json config", func(t *testing.T) {
		control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("not-json"))
		}))
		t.Cleanup(control.Close)
		server := newIsolateServer(t, control.URL, "secret", nil)
		rec := doRequest(t, server.Handler(), http.MethodGet, "/", "", invocationHeaders("app", "d"))
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502", rec.Code)
		}
	})
}

func TestArtifactPathValidation(t *testing.T) {
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "outside.wasm")
	if err := os.WriteFile(outsideFile, []byte("outside"), 0o644); err != nil {
		t.Fatalf("write outside: %v", err)
	}

	cases := []struct {
		name     string
		setup    func(t *testing.T, dataDir string) string
		wantCode int
	}{
		{
			name:     "parent traversal",
			setup:    func(t *testing.T, dataDir string) string { return "../outside.wasm" },
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "nested traversal",
			setup:    func(t *testing.T, dataDir string) string { return "sub/../../outside.wasm" },
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "absolute path",
			setup:    func(t *testing.T, dataDir string) string { return outsideFile },
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "empty path",
			setup:    func(t *testing.T, dataDir string) string { return "" },
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "dot path",
			setup:    func(t *testing.T, dataDir string) string { return "." },
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "missing artifact",
			setup:    func(t *testing.T, dataDir string) string { return "missing.wasm" },
			wantCode: http.StatusNotFound,
		},
		{
			name: "directory artifact",
			setup: func(t *testing.T, dataDir string) string {
				if err := os.Mkdir(filepath.Join(dataDir, "subdir"), 0o755); err != nil {
					t.Fatalf("mkdir: %v", err)
				}
				return "subdir"
			},
			wantCode: http.StatusBadRequest,
		},
		{
			name: "symlink escaping data dir",
			setup: func(t *testing.T, dataDir string) string {
				if err := os.Symlink(outsideFile, filepath.Join(dataDir, "escape.wasm")); err != nil {
					t.Fatalf("symlink: %v", err)
				}
				return "escape.wasm"
			},
			wantCode: http.StatusBadRequest,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dataDir := t.TempDir()
			rel := tc.setup(t, dataDir)
			control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				writeConfig(w, protocol.IsolateRuntimeConfig{
					Workload:        "app",
					Runtime:         "wasm-isolate",
					ArtifactDigest:  "d1",
					ArtifactRelPath: rel,
				})
			}))
			t.Cleanup(control.Close)
			server := newIsolateServer(t, control.URL, "secret", func(opts *Options) { opts.DataDir = dataDir })
			rec := doRequest(t, server.Handler(), http.MethodGet, "/", "", invocationHeaders("app", "d1"))
			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d (%s)", rec.Code, tc.wantCode, rec.Body.String())
			}
		})
	}
}

func TestResolveArtifactValidNestedPath(t *testing.T) {
	// Arrange
	dataDir := t.TempDir()
	artifactPath := writeArtifact(t, dataDir, "artifacts/app.bin", []byte("artifact"))
	want, err := filepath.EvalSymlinks(artifactPath)
	if err != nil {
		t.Fatalf("EvalSymlinks(artifact) error = %v", err)
	}

	// Act
	got, err := resolveArtifact(dataDir, "artifacts/app.bin")

	// Assert
	if err != nil {
		t.Fatalf("resolveArtifact() error = %v, want nil", err)
	}
	if got != want {
		t.Fatalf("resolveArtifact() = %q, want %q", got, want)
	}
}

func TestConcurrencyLimit(t *testing.T) {
	// Arrange
	dataDir := t.TempDir()
	installWasmGuest(t, dataDir)
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeConfig(w, protocol.IsolateRuntimeConfig{
			Workload:         "app",
			Runtime:          "wasm-isolate",
			ArtifactDigest:   "d1",
			ArtifactRelPath:  "guest.wasm",
			Env:              map[string]string{"GUEST_MODE": "loop"},
			TimeoutMs:        1200,
			MemoryLimitBytes: 256 << 20,
		})
	}))
	t.Cleanup(control.Close)
	server := newIsolateServer(t, control.URL, "secret", func(opts *Options) {
		opts.DataDir = dataDir
		opts.MaxConcurrent = 1
	})
	httpServer := httptest.NewServer(server.Handler())
	t.Cleanup(httpServer.Close)
	client := http.Client{Timeout: 5 * time.Second}

	firstResult := make(chan int, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodGet, httpServer.URL+"/loop", http.NoBody)
		for k, v := range invocationHeaders("app", "d1") {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			firstResult <- -1
			return
		}
		defer resp.Body.Close()
		firstResult <- resp.StatusCode
	}()

	// Act
	deadline := time.Now().Add(3 * time.Second)
	acquired := false
	for time.Now().Before(deadline) {
		server.semMu.Lock()
		for _, sem := range server.sems {
			if len(sem) == 1 {
				acquired = true
			}
		}
		server.semMu.Unlock()
		if acquired {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !acquired {
		t.Fatal("first request never acquired concurrency semaphore")
	}
	req, _ := http.NewRequest(http.MethodGet, httpServer.URL+"/second", http.NoBody)
	for k, v := range invocationHeaders("app", "d1") {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("second request: %v", err)
	}
	defer resp.Body.Close()
	secondStatus := resp.StatusCode

	// Assert
	if secondStatus != http.StatusTooManyRequests {
		t.Fatalf("second status = %d, want 429", secondStatus)
	}
	select {
	case firstStatus := <-firstResult:
		if firstStatus != http.StatusGatewayTimeout {
			t.Fatalf("first status = %d, want 504", firstStatus)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("first request did not finish")
	}
}

func TestCloseDrainTimeoutCancelsInflight(t *testing.T) {
	// Arrange
	dataDir := t.TempDir()
	installWasmGuest(t, dataDir)
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeConfig(w, protocol.IsolateRuntimeConfig{
			Workload:         "app",
			Runtime:          "wasm-isolate",
			ArtifactDigest:   "d1",
			ArtifactRelPath:  "guest.wasm",
			Env:              map[string]string{"GUEST_MODE": "loop"},
			TimeoutMs:        5000,
			MemoryLimitBytes: 256 << 20,
		})
	}))
	t.Cleanup(control.Close)
	server := newIsolateServer(t, control.URL, "secret", func(opts *Options) { opts.DataDir = dataDir })
	handler := server.Handler()
	done := make(chan int, 1)
	go func() {
		rec := doRequest(t, handler, http.MethodGet, "/loop", "", invocationHeaders("app", "d1"))
		done <- rec.Code
	}()
	deadline := time.Now().Add(3 * time.Second)
	for {
		server.semMu.Lock()
		active := 0
		for _, sem := range server.sems {
			active += len(sem)
		}
		server.semMu.Unlock()
		if active > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("inflight request never started")
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Act
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	start := time.Now()
	closeErr := server.Close(ctx)
	elapsed := time.Since(start)

	// Assert
	if !errors.Is(closeErr, context.DeadlineExceeded) {
		t.Fatalf("Close error = %v, want DeadlineExceeded", closeErr)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("Close took too long: %s", elapsed)
	}
	select {
	case status := <-done:
		if status != http.StatusGatewayTimeout {
			t.Fatalf("inflight status = %d, want 504", status)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("inflight request did not return after Close")
	}
	rec := doRequest(t, handler, http.MethodGet, "/after", "", invocationHeaders("app", "d1"))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("request after Close status = %d, want 503", rec.Code)
	}
	if err := server.Close(context.Background()); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

func TestSemaphoreKeyChangesWithSecretsAndEnv(t *testing.T) {
	base := &protocol.IsolateRuntimeConfig{
		Workload:        "app",
		ArtifactDigest:  "d",
		Runtime:         "js-isolate",
		ArtifactRelPath: "worker.js",
		Secrets:         map[string]string{"S": "1"},
		Env:             map[string]string{"E": "1"},
		BindingNames:    []string{"B", "A"},
		GatewayURL:      "http://gw",
	}
	changedEnv := *base
	changedEnv.Env = map[string]string{"E": "2"}
	if semaphoreKey(base) == semaphoreKey(&changedEnv) {
		t.Fatal("env change must change fingerprint")
	}
	reordered := *base
	reordered.BindingNames = []string{"A", "B"}
	if semaphoreKey(base) != semaphoreKey(&reordered) {
		t.Fatal("binding name order must not change fingerprint")
	}
}

func TestConfigCacheSingleflightFirstCallerCancelDoesNotAbortWaiter(t *testing.T) {
	// Arrange
	var calls atomic.Int32
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
		writeConfig(w, protocol.IsolateRuntimeConfig{
			Workload:         "app",
			Runtime:          "wasm-isolate",
			ArtifactDigest:   "d1",
			ArtifactRelPath:  "guest.wasm",
			TimeoutMs:        5000,
			MemoryLimitBytes: 256 << 20,
		})
	}))
	t.Cleanup(control.Close)
	server := newIsolateServer(t, control.URL, "secret", nil)

	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	err1Ch := make(chan error, 1)
	go func() {
		_, _, _, err := server.fetchIsolateConfigCached(ctx1, "app", "d1")
		err1Ch <- err
	}()
	<-started

	type result struct {
		cfg *protocol.IsolateRuntimeConfig
		err error
	}
	res2Ch := make(chan result, 1)
	go func() {
		cfg, _, _, err := server.fetchIsolateConfigCached(context.Background(), "app", "d1")
		res2Ch <- result{cfg: cfg, err: err}
	}()
	time.Sleep(20 * time.Millisecond)

	// Act
	cancel1()
	select {
	case err1 := <-err1Ch:
		if !errors.Is(err1, context.Canceled) {
			t.Fatalf("first caller error = %v, want context.Canceled", err1)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("first caller did not return after cancel")
	}
	close(release)

	// Assert
	select {
	case res2 := <-res2Ch:
		if res2.err != nil {
			t.Fatalf("second caller error = %v", res2.err)
		}
		if res2.cfg == nil || res2.cfg.Workload != "app" {
			t.Fatalf("second caller cfg = %+v, want workload app", res2.cfg)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("second caller did not finish")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("control server calls = %d, want 1", got)
	}
}
