package isolate

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tai-kun/motherbase/internal/runtime/protocol"
)

func TestConfigCacheTTLAndRefetch(t *testing.T) {
	// Arrange
	dataDir := t.TempDir()
	installWasmGuest(t, dataDir)
	var controlCalls atomic.Int32
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		controlCalls.Add(1)
		writeConfig(w, protocol.IsolateRuntimeConfig{
			Workload:            "app",
			Runtime:             "wasm-isolate",
			ArtifactDigest:      "d1",
			ArtifactRelPath:     "guest.wasm",
			Env:                 map[string]string{"GUEST_MODE": "minimal"},
			GatewayURL:          "http://127.0.0.1:1",
			CapabilityToken:     "tok",
			CapabilityExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			TimeoutMs:           5000,
			MaxResponseBytes:    1 << 20,
			MemoryLimitBytes:    256 << 20,
		})
	}))
	t.Cleanup(control.Close)
	server := newIsolateServer(t, control.URL, "secret", func(opts *Options) {
		opts.DataDir = dataDir
		opts.ConfigCacheTTL = 2 * time.Second
	})

	// Act
	for i := 0; i < 3; i++ {
		rec := doRequest(t, server.Handler(), http.MethodGet, "/", "", invocationHeaders("app", "d1"))
		if rec.Code != http.StatusOK {
			t.Fatalf("request %d status = %d (%s)", i, rec.Code, rec.Body.String())
		}
	}

	// Assert: within TTL config is fetched once.
	if got := controlCalls.Load(); got != 1 {
		t.Fatalf("control calls within TTL = %d, want 1", got)
	}

	// Act: expire cache.
	time.Sleep(2200 * time.Millisecond)
	rec := doRequest(t, server.Handler(), http.MethodGet, "/", "", invocationHeaders("app", "d1"))
	if rec.Code != http.StatusOK {
		t.Fatalf("post-TTL status = %d (%s)", rec.Code, rec.Body.String())
	}

	// Assert
	if got := controlCalls.Load(); got != 2 {
		t.Fatalf("control calls after TTL = %d, want 2", got)
	}
}

func workerdDirCount(t *testing.T, runtimeDir string) int {
	t.Helper()
	entries, err := os.ReadDir(runtimeDir)
	if err != nil {
		t.Fatalf("read runtime dir: %v", err)
	}
	count := 0
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "workerd-") {
			count++
		}
	}
	return count
}

func TestWorkerdSlotLifecycleOnSecretAndArtifactChanges(t *testing.T) {
	workerdBin := resolveWorkerd(t)
	const workerTemplate = `
export default {
  async fetch(req, env) {
    return Response.json({secret: env.TEST_SECRET, version: "%s"});
  },
};
`
	var mu sync.Mutex
	cfg := protocol.IsolateRuntimeConfig{
		Workload:            "app",
		Runtime:             "js-isolate",
		ArtifactDigest:      "d-0",
		ArtifactRelPath:     "worker-0.js",
		Secrets:             map[string]string{"TEST_SECRET": "secret-0"},
		GatewayURL:          "http://127.0.0.1:1",
		CapabilityToken:     "tok",
		CapabilityExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		TimeoutMs:           5000,
		MaxResponseBytes:    1 << 20,
		MemoryLimitBytes:    256 << 20,
	}
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		current := cfg
		current.Secrets = map[string]string{"TEST_SECRET": cfg.Secrets["TEST_SECRET"]}
		mu.Unlock()
		writeConfig(w, current)
	}))
	t.Cleanup(control.Close)
	dataDir := t.TempDir()
	for i := 0; i < 5; i++ {
		writeArtifact(t, dataDir, fmt.Sprintf("worker-%d.js", i), []byte(fmt.Sprintf(workerTemplate, fmt.Sprintf("v%d", i))))
	}
	server := newIsolateServer(t, control.URL, "secret", func(opts *Options) {
		opts.DataDir = dataDir
		opts.WorkerdBin = workerdBin
		opts.ConfigCacheTTL = time.Minute
		opts.WorkerdIdleTTL = time.Minute
	})

	var previous *workerdProcess
	for i := 0; i < 5; i++ {
		// Arrange: change both artifact digest/artifact and secret generation.
		mu.Lock()
		cfg.ArtifactDigest = fmt.Sprintf("d-%d", i)
		cfg.ArtifactRelPath = fmt.Sprintf("worker-%d.js", i)
		cfg.Secrets = map[string]string{"TEST_SECRET": fmt.Sprintf("secret-%d", i)}
		mu.Unlock()
		digest := fmt.Sprintf("d-%d", i)

		// Act
		rec := doRequest(t, server.Handler(), http.MethodGet, "/", "", invocationHeaders("app", digest))

		// Assert
		if rec.Code != http.StatusOK {
			t.Fatalf("iteration %d status = %d (%s)", i, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), fmt.Sprintf("secret-%d", i)) || !strings.Contains(rec.Body.String(), fmt.Sprintf("v%d", i)) {
			t.Fatalf("iteration %d body = %s", i, rec.Body.String())
		}
		proc := currentWorkerdProc(t, server, "app")
		if previous != nil {
			if proc.pid == previous.pid {
				t.Fatalf("iteration %d reused old workerd pid %d", i, proc.pid)
			}
			select {
			case <-previous.exited:
			case <-time.After(2 * time.Second):
				t.Fatalf("iteration %d old workerd %d did not exit", i, previous.pid)
			}
			if previous.alive() {
				t.Fatalf("iteration %d old workerd %d still alive", i, previous.pid)
			}
		}
		previous = proc
		server.workerdMu.Lock()
		slots := len(server.slots)
		server.workerdMu.Unlock()
		server.proxyMu.Lock()
		proxies := len(server.proxies)
		server.proxyMu.Unlock()
		server.semMu.Lock()
		sems := len(server.sems)
		server.semMu.Unlock()
		if slots != 1 || proxies != 1 || sems != 0 {
			t.Fatalf("iteration %d leaked state: slots=%d proxies=%d sems=%d", i, slots, proxies, sems)
		}
		if dirs := workerdDirCount(t, server.runtimeDir); dirs != 1 {
			t.Fatalf("iteration %d workerd dirs = %d, want 1", i, dirs)
		}
	}

	// Arrange: same digest, changed secret only, with cache entry invalidated.
	mu.Lock()
	cfg.Secrets = map[string]string{"TEST_SECRET": "secret-rotated"}
	mu.Unlock()
	server.configMu.Lock()
	delete(server.configCache, "app\x00d-4")
	server.configMu.Unlock()

	// Act
	rec := doRequest(t, server.Handler(), http.MethodGet, "/", "", invocationHeaders("app", "d-4"))

	// Assert
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "secret-rotated") {
		t.Fatalf("same-digest secret rotation status = %d body = %s", rec.Code, rec.Body.String())
	}
	rotated := currentWorkerdProc(t, server, "app")
	if rotated.pid == previous.pid {
		t.Fatal("secret rotation reused old workerd process")
	}
	select {
	case <-previous.exited:
	case <-time.After(2 * time.Second):
		t.Fatal("old workerd survived same-digest secret rotation")
	}
	if dirs := workerdDirCount(t, server.runtimeDir); dirs != 1 {
		t.Fatalf("workerd dirs after rotation = %d, want 1", dirs)
	}
}

func TestWorkerdIdleEviction(t *testing.T) {
	workerdBin := resolveWorkerd(t)
	const workerJS = `export default { async fetch() { return Response.json({ok: true}); } };`
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeConfig(w, protocol.IsolateRuntimeConfig{
			Workload:            "idle-app",
			Runtime:             "js-isolate",
			ArtifactDigest:      "d1",
			ArtifactRelPath:     "worker.js",
			GatewayURL:          "http://127.0.0.1:1",
			CapabilityToken:     "tok",
			CapabilityExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			TimeoutMs:           5000,
			MaxResponseBytes:    1 << 20,
			MemoryLimitBytes:    256 << 20,
		})
	}))
	t.Cleanup(control.Close)
	dataDir := t.TempDir()
	writeArtifact(t, dataDir, "worker.js", []byte(workerJS))
	server := newIsolateServer(t, control.URL, "secret", func(opts *Options) {
		opts.DataDir = dataDir
		opts.WorkerdBin = workerdBin
		opts.WorkerdIdleTTL = 40 * time.Millisecond
	})
	rec := doRequest(t, server.Handler(), http.MethodGet, "/", "", invocationHeaders("idle-app", "d1"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", rec.Code, rec.Body.String())
	}
	proc := currentWorkerdProc(t, server, "idle-app")

	select {
	case <-proc.exited:
	case <-time.After(3 * time.Second):
		t.Fatal("idle workerd was not evicted")
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		server.workerdMu.Lock()
		slots := len(server.slots)
		server.workerdMu.Unlock()
		server.proxyMu.Lock()
		proxies := len(server.proxies)
		server.proxyMu.Unlock()
		dirs := workerdDirCount(t, server.runtimeDir)
		if slots == 0 && proxies == 0 && dirs == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("idle eviction leaked state: slots=%d proxies=%d dirs=%d", slots, proxies, dirs)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestWorkerdMaxSlots(t *testing.T) {
	workerdBin := resolveWorkerd(t)
	const workerJS = `export default { async fetch(req) { return Response.json({path: new URL(req.url).pathname}); } };`
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		workload := strings.TrimPrefix(r.URL.Path, "/internal/runtime/isolate/")
		decoded, err := url.PathUnescape(workload)
		if err == nil {
			workload = decoded
		}
		writeConfig(w, protocol.IsolateRuntimeConfig{
			Workload:            workload,
			Runtime:             "js-isolate",
			ArtifactDigest:      "d1",
			ArtifactRelPath:     "worker.js",
			GatewayURL:          "http://127.0.0.1:1",
			CapabilityToken:     "tok",
			CapabilityExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			TimeoutMs:           5000,
			MaxResponseBytes:    1 << 20,
			MemoryLimitBytes:    256 << 20,
		})
	}))
	t.Cleanup(control.Close)
	dataDir := t.TempDir()
	writeArtifact(t, dataDir, "worker.js", []byte(workerJS))
	server := newIsolateServer(t, control.URL, "secret", func(opts *Options) {
		opts.DataDir = dataDir
		opts.WorkerdBin = workerdBin
		opts.MaxWorkerdSlots = 1
	})
	rec := doRequest(t, server.Handler(), http.MethodGet, "/one", "", invocationHeaders("w1", "d1"))
	if rec.Code != http.StatusOK {
		t.Fatalf("w1 status = %d (%s)", rec.Code, rec.Body.String())
	}
	proc1 := currentWorkerdProc(t, server, "w1")
	rec = doRequest(t, server.Handler(), http.MethodGet, "/two", "", invocationHeaders("w2", "d1"))
	if rec.Code != http.StatusOK {
		t.Fatalf("w2 status = %d (%s)", rec.Code, rec.Body.String())
	}
	select {
	case <-proc1.exited:
	case <-time.After(2 * time.Second):
		t.Fatal("w1 workerd was not evicted for max slots")
	}
	server.workerdMu.Lock()
	slots := len(server.slots)
	server.workerdMu.Unlock()
	if slots != 1 {
		t.Fatalf("slots = %d, want 1", slots)
	}
	if dirs := workerdDirCount(t, server.runtimeDir); dirs != 1 {
		t.Fatalf("workerd dirs = %d, want 1", dirs)
	}
}

func TestArtifactFetchCacheAndVerification(t *testing.T) {
	guestBytes, err := os.ReadFile(wasmGuestPath)
	if err != nil {
		t.Fatalf("read guest: %v", err)
	}
	guestDigest := sha256Hex(guestBytes)
	digestHeader := "sha256:" + guestDigest
	payloads := map[string][]byte{digestHeader: guestBytes}
	var mu sync.Mutex
	artifactCalls := map[string]int{}
	configCalls := 0
	failStatus := http.StatusOK
	badPayload := []byte(nil)
	badSize := int64(0)
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(protocol.InternalSecretHeader) != "secret" {
			t.Errorf("missing internal secret on %s", r.URL.Path)
		}
		if strings.HasPrefix(r.URL.Path, "/internal/runtime/artifact/") {
			mu.Lock()
			status := failStatus
			payload := payloads[r.URL.Query().Get("digest")]
			if badPayload != nil {
				payload = badPayload
			}
			artifactCalls[r.URL.Query().Get("digest")]++
			mu.Unlock()
			if status != http.StatusOK {
				http.Error(w, "artifact failed", status)
				return
			}
			_, _ = w.Write(payload)
			return
		}
		digest := r.URL.Query().Get("digest")
		mu.Lock()
		configCalls++
		size := int64(len(payloads[digest]))
		if badSize > 0 {
			size = badSize
		}
		mu.Unlock()
		writeConfig(w, protocol.IsolateRuntimeConfig{
			Workload:            "app",
			Runtime:             "wasm-isolate",
			ArtifactDigest:      digest,
			ArtifactFetchPath:   "/internal/runtime/artifact/app?digest=" + url.QueryEscape(digest),
			ArtifactSizeBytes:   size,
			Env:                 map[string]string{"GUEST_MODE": "minimal"},
			GatewayURL:          "http://127.0.0.1:1",
			CapabilityToken:     "tok",
			CapabilityExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			TimeoutMs:           5000,
			MaxResponseBytes:    1 << 20,
			MemoryLimitBytes:    256 << 20,
		})
	}))
	t.Cleanup(control.Close)
	server := newIsolateServer(t, control.URL, "secret", func(opts *Options) {
		opts.ConfigCacheTTL = 30 * time.Millisecond
	})

	rec := doRequest(t, server.Handler(), http.MethodGet, "/", "", invocationHeaders("app", digestHeader))
	if rec.Code != http.StatusOK || rec.Body.String() != "default-status" {
		t.Fatalf("first fetch status = %d body = %s", rec.Code, rec.Body.String())
	}
	cachePath := filepath.Join(server.runtimeDir, "artifacts", "app", digestHeader, "artifact")
	if _, err := os.Stat(cachePath); err != nil {
		t.Fatalf("artifact cache file missing: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	rec = doRequest(t, server.Handler(), http.MethodGet, "/", "", invocationHeaders("app", digestHeader))
	if rec.Code != http.StatusOK {
		t.Fatalf("cache hit status = %d (%s)", rec.Code, rec.Body.String())
	}
	mu.Lock()
	if artifactCalls[digestHeader] != 1 {
		t.Fatalf("artifact fetches = %d, want 1", artifactCalls[digestHeader])
	}
	if configCalls != 2 {
		t.Fatalf("config calls = %d, want 2", configCalls)
	}
	mu.Unlock()

	t.Run("digest and size mismatch", func(t *testing.T) {
		dataDir := t.TempDir()
		server := newIsolateServer(t, control.URL, "secret", func(opts *Options) { opts.DataDir = dataDir })
		mu.Lock()
		payloads["sha256:deadbeef"] = []byte("wrong")
		badPayload = []byte("wrong")
		mu.Unlock()
		rec := doRequest(t, server.Handler(), http.MethodGet, "/", "", invocationHeaders("app", "sha256:deadbeef"))
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("digest mismatch status = %d, want 502 (%s)", rec.Code, rec.Body.String())
		}
		mu.Lock()
		payloads["sha256:size"] = []byte("wrong")
		badSize = int64(len("wrong") + 1)
		mu.Unlock()
		rec = doRequest(t, server.Handler(), http.MethodGet, "/", "", invocationHeaders("app", "sha256:size"))
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("size mismatch status = %d, want 502 (%s)", rec.Code, rec.Body.String())
		}
		mu.Lock()
		badPayload = nil
		badSize = 0
		payloads["sha256:missing"] = nil
		failStatus = http.StatusNotFound
		mu.Unlock()
		rec = doRequest(t, server.Handler(), http.MethodGet, "/", "", invocationHeaders("app", "sha256:missing"))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("missing artifact status = %d, want 404 (%s)", rec.Code, rec.Body.String())
		}
		mu.Lock()
		failStatus = http.StatusOK
		mu.Unlock()
	})

	t.Run("cache max bytes evicts oldest", func(t *testing.T) {
		dataDir := t.TempDir()
		secondPayload := []byte("not-a-wasm-module")
		secondDigest := "sha256:" + sha256Hex(secondPayload)
		mu.Lock()
		payloads[secondDigest] = secondPayload
		// Track per-digest calls for this subtest.
		artifactCalls = map[string]int{}
		mu.Unlock()
		server := newIsolateServer(t, control.URL, "secret", func(opts *Options) {
			opts.DataDir = dataDir
			opts.ArtifactCacheMaxBytes = int64(len(guestBytes)) + 16
		})
		rec := doRequest(t, server.Handler(), http.MethodGet, "/", "", invocationHeaders("app", digestHeader))
		if rec.Code != http.StatusOK {
			t.Fatalf("d1 status = %d (%s)", rec.Code, rec.Body.String())
		}
		rec = doRequest(t, server.Handler(), http.MethodGet, "/", "", invocationHeaders("app", secondDigest))
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("d2 status = %d, want 502 (%s)", rec.Code, rec.Body.String())
		}
		firstPath := filepath.Join(server.runtimeDir, "artifacts", "app", digestHeader, "artifact")
		if _, err := os.Stat(firstPath); !os.IsNotExist(err) {
			t.Fatalf("oldest artifact was not evicted from cache: %v", err)
		}
		rec = doRequest(t, server.Handler(), http.MethodGet, "/", "", invocationHeaders("app", digestHeader))
		if rec.Code != http.StatusOK {
			t.Fatalf("d1 refetch status = %d (%s)", rec.Code, rec.Body.String())
		}
		mu.Lock()
		fetches := artifactCalls[digestHeader]
		mu.Unlock()
		if fetches != 2 {
			t.Fatalf("d1 fetch count = %d, want 2 after eviction", fetches)
		}
	})
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestReadyzChecks(t *testing.T) {
	// Arrange
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/readyz" {
			writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
			return
		}
		writeConfig(w, protocol.IsolateRuntimeConfig{})
	}))
	t.Cleanup(control.Close)
	workerdDir := t.TempDir()
	workerdBin := filepath.Join(workerdDir, "workerd")
	if err := os.WriteFile(workerdBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write fake workerd: %v", err)
	}
	server := newIsolateServer(t, control.URL, "secret", func(opts *Options) {
		opts.WorkerdBin = workerdBin
	})

	// Act + Assert: healthy.
	rec := doRequest(t, server.Handler(), http.MethodGet, "/readyz", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("readyz status = %d (%s)", rec.Code, rec.Body.String())
	}
	if rec := doRequest(t, server.Handler(), http.MethodPost, "/readyz", "", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST readyz status = %d, want 405", rec.Code)
	}

	// Missing workerd binary.
	missingServer := newIsolateServer(t, control.URL, "secret", func(opts *Options) {
		opts.WorkerdBin = filepath.Join(workerdDir, "missing-workerd")
	})
	rec = doRequest(t, missingServer.Handler(), http.MethodGet, "/readyz", "", nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("missing binary readyz status = %d, want 503", rec.Code)
	}
	if rec := doRequest(t, missingServer.Handler(), http.MethodGet, "/healthz", "", nil); rec.Code != http.StatusOK {
		t.Fatalf("healthz with missing binary status = %d, want 200", rec.Code)
	}

	// Runtime dir not writable (replaced with a regular file).
	runtimeDir := t.TempDir()
	badRuntimeServer := newIsolateServer(t, control.URL, "secret", func(opts *Options) {
		opts.WorkerdBin = workerdBin
		opts.RuntimeDir = runtimeDir
	})
	if err := os.RemoveAll(runtimeDir); err != nil {
		t.Fatalf("remove runtime dir: %v", err)
	}
	if err := os.WriteFile(runtimeDir, []byte("not-dir"), 0o600); err != nil {
		t.Fatalf("replace runtime dir: %v", err)
	}
	rec = doRequest(t, badRuntimeServer.Handler(), http.MethodGet, "/readyz", "", nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("bad runtime dir readyz status = %d, want 503", rec.Code)
	}
	if rec := doRequest(t, badRuntimeServer.Handler(), http.MethodGet, "/healthz", "", nil); rec.Code != http.StatusOK {
		t.Fatalf("healthz with bad runtime dir status = %d, want 200", rec.Code)
	}

	// Control unreachable.
	unreachableServer := newIsolateServer(t, "http://127.0.0.1:1", "secret", func(opts *Options) {
		opts.WorkerdBin = workerdBin
	})
	rec = doRequest(t, unreachableServer.Handler(), http.MethodGet, "/readyz", "", nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unreachable control readyz status = %d, want 503", rec.Code)
	}
}

func TestProbeHandlerServesOnlyHealthAndReady(t *testing.T) {
	// Arrange
	var configCalls atomic.Int32
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/readyz" {
			writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
			return
		}
		configCalls.Add(1)
		writeConfig(w, protocol.IsolateRuntimeConfig{})
	}))
	t.Cleanup(control.Close)
	workerdBin := filepath.Join(t.TempDir(), "workerd")
	if err := os.WriteFile(workerdBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write fake workerd: %v", err)
	}
	server := newIsolateServer(t, control.URL, "secret", func(opts *Options) {
		opts.WorkerdBin = workerdBin
	})
	probe := server.ProbeHandler()

	// Act + Assert: health and ready are unauthenticated.
	if rec := doRequest(t, probe, http.MethodGet, "/healthz", "", nil); rec.Code != http.StatusOK {
		t.Fatalf("probe healthz status = %d (%s)", rec.Code, rec.Body.String())
	}
	if rec := doRequest(t, probe, http.MethodGet, "/readyz", "", nil); rec.Code != http.StatusOK {
		t.Fatalf("probe readyz status = %d (%s)", rec.Code, rec.Body.String())
	}
	if rec := doRequest(t, probe, http.MethodPost, "/healthz", "", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("probe POST healthz status = %d, want 405", rec.Code)
	}
	if rec := doRequest(t, probe, http.MethodPost, "/readyz", "", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("probe POST readyz status = %d, want 405", rec.Code)
	}
	for _, target := range []string{"/", "/invoke", "/internal/runtime/isolate/app"} {
		rec := doRequest(t, probe, http.MethodGet, target, "", invocationHeaders("app", "d1"))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("probe %s status = %d, want 404", target, rec.Code)
		}
	}
	if configCalls.Load() != 0 {
		t.Fatalf("probe handler called control config %d times, want 0", configCalls.Load())
	}
}

func TestInvokeRequestBodyLimit(t *testing.T) {
	dataDir := t.TempDir()
	installWasmGuest(t, dataDir)
	var controlCalls atomic.Int32
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		controlCalls.Add(1)
		writeConfig(w, protocol.IsolateRuntimeConfig{
			Workload:            "app",
			Runtime:             "wasm-isolate",
			ArtifactDigest:      "d1",
			ArtifactRelPath:     "guest.wasm",
			GatewayURL:          "http://127.0.0.1:1",
			CapabilityToken:     "tok",
			CapabilityExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			TimeoutMs:           5000,
			MaxResponseBytes:    1 << 20,
			MemoryLimitBytes:    256 << 20,
		})
	}))
	t.Cleanup(control.Close)
	server := newIsolateServer(t, control.URL, "secret", func(opts *Options) {
		opts.DataDir = dataDir
		opts.MaxRequestBytes = 8
	})

	rec := doRequest(t, server.Handler(), http.MethodPost, "/", "0123456789", invocationHeaders("app", "d1"))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("known content length status = %d, want 413 (%s)", rec.Code, rec.Body.String())
	}
	if controlCalls.Load() != 0 {
		t.Fatalf("control was called %d times for oversized body, want 0", controlCalls.Load())
	}

	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("0123456789"))
	req.ContentLength = -1
	for key, value := range invocationHeaders("app", "d1") {
		req.Header.Set(key, value)
	}
	rec = httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("chunked oversized status = %d, want 413 (%s)", rec.Code, rec.Body.String())
	}
}

func TestWasmBindingsUnsupportedAndCacheBounded(t *testing.T) {
	t.Run("bindings rejected", func(t *testing.T) {
		dataDir := t.TempDir()
		installWasmGuest(t, dataDir)
		cfg := baseWasmConfig()
		cfg.Env = map[string]string{"GUEST_MODE": "minimal"}
		cfg.BindingNames = []string{"DB"}
		control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeConfig(w, cfg)
		}))
		t.Cleanup(control.Close)
		server := newIsolateServer(t, control.URL, "secret", func(opts *Options) { opts.DataDir = dataDir })
		rec := invokeWasm(t, server, cfg, http.MethodGet, "/", "", nil)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400 (%s)", rec.Code, rec.Body.String())
		}
	})

	t.Run("artifact cache stays single entry per workload and Close cleans cache", func(t *testing.T) {
		dataDir := t.TempDir()
		installWasmGuest(t, dataDir)
		var mu sync.Mutex
		digest := "d0"
		control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			current := digest
			mu.Unlock()
			writeConfig(w, protocol.IsolateRuntimeConfig{
				Workload:            "app",
				Runtime:             "wasm-isolate",
				ArtifactDigest:      current,
				ArtifactRelPath:     "guest.wasm",
				Env:                 map[string]string{"GUEST_MODE": "minimal"},
				GatewayURL:          "http://127.0.0.1:1",
				CapabilityToken:     "tok",
				CapabilityExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
				TimeoutMs:           5000,
				MaxResponseBytes:    1 << 20,
				MemoryLimitBytes:    256 << 20,
			})
		}))
		t.Cleanup(control.Close)
		server := newIsolateServer(t, control.URL, "secret", func(opts *Options) {
			opts.DataDir = dataDir
			opts.ConfigCacheTTL = time.Millisecond
		})
		for i := 0; i < 5; i++ {
			mu.Lock()
			digest = fmt.Sprintf("d%d", i)
			mu.Unlock()
			rec := doRequest(t, server.Handler(), http.MethodGet, "/", "", invocationHeaders("app", digest))
			if rec.Code != http.StatusOK {
				t.Fatalf("iteration %d status = %d (%s)", i, rec.Code, rec.Body.String())
			}
			server.wasmMu.Lock()
			entries := len(server.wasmArtifacts)
			entry := server.wasmArtifacts["app"]
			server.wasmMu.Unlock()
			if entries != 1 || entry == nil || entry.digest != digest {
				t.Fatalf("iteration %d wasm cache entries=%d entry=%+v", i, entries, entry)
			}
		}
		server.wasmMu.Lock()
		cacheDir := server.wasmCacheDir
		cache := server.wasmCompilationCache
		server.wasmMu.Unlock()
		if cache == nil || cacheDir == "" {
			t.Fatal("wasm compilation cache not initialized")
		}
		if _, err := os.Stat(cacheDir); err != nil {
			t.Fatalf("wasm cache dir missing: %v", err)
		}
		closeServer(t, server)
		server.wasmMu.Lock()
		cleared := len(server.wasmArtifacts)
		server.wasmMu.Unlock()
		if cleared != 0 {
			t.Fatalf("wasm cache entries after Close = %d, want 0", cleared)
		}
		if _, err := os.Stat(cacheDir); !os.IsNotExist(err) {
			t.Fatalf("wasm cache dir not removed on Close: %v", err)
		}
	})
}

func TestBindingProxyConcurrentRefreshSingleFlight(t *testing.T) {
	var gatewayCalls atomic.Int32
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gatewayCalls.Add(1)
		if got := r.Header.Get("Authorization"); got != "Bearer refreshed-token" {
			t.Errorf("gateway Authorization = %q", got)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(gateway.Close)
	started := make(chan struct{})
	release := make(chan struct{})
	var controlCalls atomic.Int32
	var startedOnce sync.Once
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := controlCalls.Add(1)
		if call == 1 {
			startedOnce.Do(func() { close(started) })
			<-release
		}
		writeConfig(w, protocol.IsolateRuntimeConfig{
			Workload:            "app",
			ArtifactDigest:      "d1",
			GatewayURL:          gateway.URL,
			CapabilityToken:     "refreshed-token",
			CapabilityExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			BindingNames:        []string{"DB"},
		})
	}))
	t.Cleanup(control.Close)
	server := newIsolateServer(t, control.URL, "secret", nil)
	session := newBindingSession(server, &protocol.IsolateRuntimeConfig{
		Workload:            "app",
		ArtifactDigest:      "d1",
		GatewayURL:          gateway.URL,
		CapabilityToken:     "initial-token",
		CapabilityExpiresAt: time.Now().Add(10 * time.Second).UTC().Format(time.RFC3339),
		BindingNames:        []string{"DB"},
	})
	nonce, err := server.registerSession(session)
	if err != nil {
		t.Fatalf("registerSession: %v", err)
	}
	t.Cleanup(func() { server.unregisterSession(nonce) })
	target := fmt.Sprintf("http://127.0.0.1:%d/bindings/%s/DB/x", server.proxyPort, nonce)
	client := &http.Client{Timeout: 5 * time.Second}
	results := make(chan int, 2)
	for i := 0; i < 2; i++ {
		go func() {
			resp, getErr := client.Get(target)
			if getErr != nil {
				results <- 0
				return
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			results <- resp.StatusCode
		}()
	}
	<-started
	time.Sleep(30 * time.Millisecond)
	if got := controlCalls.Load(); got != 1 {
		close(release)
		t.Fatalf("concurrent refresh made %d control calls, want 1", got)
	}
	close(release)
	for i := 0; i < 2; i++ {
		select {
		case status := <-results:
			if status != http.StatusOK {
				t.Fatalf("proxy status = %d, want 200", status)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("proxy request timed out")
		}
	}
	if got := controlCalls.Load(); got != 1 {
		t.Fatalf("control calls = %d, want 1", got)
	}
	if got := gatewayCalls.Load(); got != 2 {
		t.Fatalf("gateway calls = %d, want 2", got)
	}
}
