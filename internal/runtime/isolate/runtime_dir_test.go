package isolate

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tai-kun/motherbase/internal/runtime/protocol"
)

func closeServer(t *testing.T, server *Server) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := server.Close(ctx); err != nil {
		t.Errorf("Close: %v", err)
	}
}

func TestNewDefaultRuntimeDir(t *testing.T) {
	// Arrange
	dataDir := t.TempDir()

	// Act
	server, err := New(Options{
		DataDir:        dataDir,
		ControlURL:     "http://127.0.0.1:1",
		InternalSecret: "secret",
		Logger:         discardLogger(),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	seedWasmCache(t, server.runtimeDir)
	t.Cleanup(func() { closeServer(t, server) })

	// Assert
	want := filepath.Join(server.dataDir, ".runtime")
	if server.runtimeDir != want {
		t.Fatalf("runtimeDir = %q, want %q", server.runtimeDir, want)
	}
	info, err := os.Stat(want)
	if err != nil {
		t.Fatalf("stat default runtime dir: %v", err)
	}
	if !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatalf("default runtime dir mode = %v, want dir 0700", info.Mode())
	}
}

func TestReadOnlyDataDirWithExternalRuntimeDir(t *testing.T) {
	// Arrange
	dataDir := t.TempDir()
	runtimeDir := t.TempDir()
	installWasmGuest(t, dataDir)
	artifactPath := filepath.Join(dataDir, "guest.wasm")
	if err := os.Chmod(artifactPath, 0o444); err != nil {
		t.Fatalf("chmod artifact: %v", err)
	}
	if err := os.Chmod(dataDir, 0o555); err != nil {
		t.Fatalf("chmod data dir: %v", err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(dataDir, 0o755)
		_ = os.Chmod(artifactPath, 0o644)
	})
	cfg := baseWasmConfig()
	cfg.Env = map[string]string{"GUEST_MODE": "minimal"}
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeConfig(w, cfg)
	}))
	t.Cleanup(control.Close)

	// Act
	server, err := New(Options{
		DataDir:        dataDir,
		RuntimeDir:     runtimeDir,
		ControlURL:     control.URL,
		InternalSecret: "secret",
		Logger:         discardLogger(),
		HTTPClient:     &http.Client{Timeout: 3 * time.Second},
	})
	if err != nil {
		t.Fatalf("New with read-only DataDir and external RuntimeDir: %v", err)
	}
	seedWasmCache(t, server.runtimeDir)
	t.Cleanup(func() { closeServer(t, server) })

	// Assert
	wantRuntime := runtimeDir
	if resolved, resolveErr := filepath.EvalSymlinks(runtimeDir); resolveErr == nil {
		wantRuntime = resolved
	}
	if server.runtimeDir != wantRuntime {
		t.Fatalf("runtimeDir = %q, want %q", server.runtimeDir, wantRuntime)
	}
	if _, err := os.Stat(filepath.Join(dataDir, ".runtime")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("DataDir/.runtime unexpectedly created: %v", err)
	}
	rec := invokeWasm(t, server, cfg, http.MethodGet, "/minimal", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("invocation status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != "default-status" {
		t.Fatalf("invocation body = %q", rec.Body.String())
	}
}

func TestReadOnlyDataDirWorkerdUsesRuntimeDir(t *testing.T) {
	// Arrange
	workerdBin := resolveWorkerd(t)
	dataDir := t.TempDir()
	runtimeDir := t.TempDir()
	const workerJS = `
export default {
  async fetch(req, env) {
    return Response.json({ok: true, secret: env.TEST_SECRET});
  },
};
`
	writeArtifact(t, dataDir, "worker.js", []byte(workerJS))
	artifactPath := filepath.Join(dataDir, "worker.js")
	if err := os.Chmod(artifactPath, 0o444); err != nil {
		t.Fatalf("chmod artifact: %v", err)
	}
	if err := os.Chmod(dataDir, 0o555); err != nil {
		t.Fatalf("chmod data dir: %v", err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(dataDir, 0o755)
		_ = os.Chmod(artifactPath, 0o644)
	})
	cfg := protocol.IsolateRuntimeConfig{
		Workload:            "js-ro",
		Runtime:             "js-isolate",
		ArtifactDigest:      "d1",
		ArtifactRelPath:     "worker.js",
		Secrets:             map[string]string{"TEST_SECRET": "read-only-secret"},
		GatewayURL:          "http://127.0.0.1:1",
		CapabilityToken:     "tok",
		CapabilityExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		TimeoutMs:           5000,
		MaxResponseBytes:    1 << 20,
		MemoryLimitBytes:    256 << 20,
	}
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeConfig(w, cfg)
	}))
	t.Cleanup(control.Close)
	server, err := New(Options{
		DataDir:        dataDir,
		RuntimeDir:     runtimeDir,
		ControlURL:     control.URL,
		InternalSecret: "secret",
		WorkerdBin:     workerdBin,
		Logger:         discardLogger(),
		HTTPClient:     &http.Client{Timeout: 3 * time.Second},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	seedWasmCache(t, server.runtimeDir)
	t.Cleanup(func() { closeServer(t, server) })

	// Act
	rec := doRequest(t, server.Handler(), http.MethodGet, "/", "", invocationHeaders("js-ro", "d1"))

	// Assert
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"ok":true`) || !strings.Contains(rec.Body.String(), "read-only-secret") {
		t.Fatalf("unexpected body: %s", rec.Body.String())
	}
	entries, err := os.ReadDir(runtimeDir)
	if err != nil {
		t.Fatalf("read runtime dir: %v", err)
	}
	foundWorkerdDir := false
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "workerd-") {
			foundWorkerdDir = true
		}
	}
	if !foundWorkerdDir {
		t.Fatalf("expected workerd temp dir under RuntimeDir, got %+v", entries)
	}
	if _, err := os.Stat(filepath.Join(dataDir, ".runtime")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("DataDir/.runtime unexpectedly created: %v", err)
	}
	closeServer(t, server)
	entries, err = os.ReadDir(runtimeDir)
	if err != nil {
		t.Fatalf("read runtime dir after Close: %v", err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "workerd-") {
			t.Fatalf("workerd temp dir leaked after Close: %s", entry.Name())
		}
	}
}
