package isolate

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tai-kun/motherbase/internal/runtime/protocol"
	"github.com/tetratelabs/wazero"
)

var (
	wasmGuestPath    string
	warmWasmCacheDir string
)

func TestMain(m *testing.M) {
	code := setupAndRun(m)
	os.Exit(code)
}

func setupAndRun(m *testing.M) int {
	dir, err := os.MkdirTemp("", "isolate-guest-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, "create guest dir:", err)
		return 1
	}
	defer os.RemoveAll(dir)
	goBin := findGoBinary()
	guestOut := filepath.Join(dir, "guest.wasm")
	cmd := exec.Command(goBin, "build", "-o", guestOut, "./testdata/guest")
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "CGO_ENABLED=0")
	if out, buildErr := cmd.CombinedOutput(); buildErr != nil {
		fmt.Fprintf(os.Stderr, "build wasm guest: %v\n%s\n", buildErr, out)
		return 1
	}
	wasmGuestPath = guestOut
	warmCache, err := os.MkdirTemp("", "isolate-warm-cache-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, "create warm cache:", err)
		return 1
	}
	defer os.RemoveAll(warmCache)
	cache, err := wazero.NewCompilationCacheWithDir(warmCache)
	if err != nil {
		fmt.Fprintln(os.Stderr, "warm cache dir:", err)
		return 1
	}
	ctx := context.Background()
	warmRT := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfig().
		WithCompilationCache(cache).
		WithCloseOnContextDone(true))
	guestBytes, err := os.ReadFile(guestOut)
	if err != nil {
		fmt.Fprintln(os.Stderr, "read guest:", err)
		return 1
	}
	warmCompiled, err := warmRT.CompileModule(ctx, guestBytes)
	if err != nil {
		fmt.Fprintln(os.Stderr, "warm wasm cache:", err)
		return 1
	}
	_ = warmCompiled.Close(ctx)
	_ = warmRT.Close(ctx)
	_ = cache.Close(ctx)
	warmWasmCacheDir = warmCache
	return m.Run()
}

func seedWasmCache(t *testing.T, runtimeDir string) {
	t.Helper()
	if warmWasmCacheDir == "" {
		return
	}
	target := filepath.Join(runtimeDir, "wasm-cache")
	if err := filepath.WalkDir(warmWasmCacheDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, relErr := filepath.Rel(warmWasmCacheDir, path)
		if relErr != nil {
			return relErr
		}
		dest := filepath.Join(target, rel)
		if entry.IsDir() {
			return os.MkdirAll(dest, 0o700)
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		return os.WriteFile(dest, data, 0o600)
	}); err != nil {
		t.Fatalf("seed wasm cache: %v", err)
	}
}

func findGoBinary() string {
	if path, err := exec.LookPath("go"); err == nil {
		return path
	}
	return "go"
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func newIsolateServer(t *testing.T, controlURL, secret string, modify func(*Options)) *Server {
	t.Helper()
	dataDir := t.TempDir()
	opts := Options{
		DataDir:        dataDir,
		ControlURL:     controlURL,
		InternalSecret: secret,
		Logger:         discardLogger(),
		HTTPClient:     &http.Client{Timeout: 3 * time.Second},
	}
	if modify != nil {
		modify(&opts)
	}
	server, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	seedWasmCache(t, server.runtimeDir)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Close(ctx); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return server
}

func writeArtifact(t *testing.T, dir, rel string, data []byte) string {
	t.Helper()
	full := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(full, data, 0o644); err != nil {
		t.Fatalf("write artifact: %v", err)
	}
	return full
}

func installWasmGuest(t *testing.T, dir string) {
	t.Helper()
	data, err := os.ReadFile(wasmGuestPath)
	if err != nil {
		t.Fatalf("read wasm guest: %v", err)
	}
	writeArtifact(t, dir, "guest.wasm", data)
}

func writeConfig(w http.ResponseWriter, cfg any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(cfg)
}

func doRequest(t *testing.T, handler http.Handler, method, target, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, target, reader)
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func invocationHeaders(workload, digest string) map[string]string {
	return map[string]string{
		protocol.WorkloadHeader:       workload,
		protocol.ArtifactDigestHeader: digest,
		protocol.InternalSecretHeader: "secret",
	}
}
