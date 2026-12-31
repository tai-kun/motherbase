package pod

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tai-kun/motherbase/internal/runtime/protocol"
)

func baseOptions(t *testing.T, fc *fakeControl, dataDir string) Options {
	t.Helper()
	return Options{
		Workload:         fc.workload,
		DataDir:          dataDir,
		ControlURL:       fc.server.URL,
		WorkloadToken:    fc.token,
		ShutdownTimeout:  2 * time.Second,
		MemoryLimitBytes: 512 << 20,
		PollInterval:     20 * time.Millisecond,
		Logger:           discardLogger(),
		HTTPClient:       &http.Client{Timeout: 3 * time.Second},
	}
}

func waitReady(t *testing.T, addr string) {
	t.Helper()
	waitStatus(t, "http://"+addr+"/readyz", http.StatusOK, 5*time.Second)
}

func waitHealthz(t *testing.T, addr string) {
	t.Helper()
	waitStatus(t, "http://"+addr+"/healthz", http.StatusOK, 5*time.Second)
}

func waitStatus(t *testing.T, target string, wantStatus int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	client := &http.Client{Timeout: 200 * time.Millisecond}
	for time.Now().Before(deadline) {
		resp, err := client.Get(target)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == wantStatus {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("did not observe status %d at %s", wantStatus, target)
}

func httpStatus(t *testing.T, target string) int {
	t.Helper()
	resp, err := (&http.Client{Timeout: time.Second}).Get(target)
	if err != nil {
		return 0
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

func TestRunEnvInjectionAndMinimalHostEnv(t *testing.T) {
	// Arrange
	dataDir := t.TempDir()
	rel, digest := installHelperArtifact(t, dataDir)
	boot := helperBootstrap("print-app", "go-pod", rel, digest, "http://gateway.test:8080", "cap-token", time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "print-env")
	boot.Secrets["MY_SECRET"] = "secret-value"
	boot.BindingNames = []string{"DB"}
	fc := newFakeControl(t, "print-app", "wtok", boot)
	t.Setenv("HOST_ONLY_SECRET", "host-secret")
	t.Setenv("UNRELATED_APP_ENV", "should-not-leak")

	// Act
	err := Run(context.Background(), baseOptions(t, fc, dataDir))

	// Assert
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	bootstrapCalls, _ := fc.counts()
	if bootstrapCalls != 1 {
		t.Fatalf("bootstrap calls = %d, want 1", bootstrapCalls)
	}
	entries := fc.logEntries()
	line, ok := findLogContaining(entries, "stdout", `"MOTHERBASE_BINDING_DB"`)
	if !ok {
		t.Fatalf("print-env output not found in logs: %+v", entries)
	}
	var env map[string]string
	if err := json.Unmarshal([]byte(line.Message), &env); err != nil {
		t.Fatalf("decode child env %q: %v", line.Message, err)
	}
	if _, leaked := env["HOST_ONLY_SECRET"]; leaked {
		t.Fatal("host-only secret leaked to child")
	}
	if _, leaked := env["UNRELATED_APP_ENV"]; leaked {
		t.Fatal("unrelated host env leaked to child")
	}
	if env["MY_SECRET"] != "secret-value" {
		t.Fatalf("MY_SECRET = %q", env["MY_SECRET"])
	}
	if env["MOTHERBASE_WORKLOAD"] != "print-app" {
		t.Fatalf("MOTHERBASE_WORKLOAD = %q", env["MOTHERBASE_WORKLOAD"])
	}
	if env["MOTHERBASE_GATEWAY_URL"] != "http://gateway.test:8080" {
		t.Fatalf("MOTHERBASE_GATEWAY_URL = %q", env["MOTHERBASE_GATEWAY_URL"])
	}
	if env["MOTHERBASE_CAPABILITY_TOKEN"] != "cap-token" {
		t.Fatalf("MOTHERBASE_CAPABILITY_TOKEN = %q", env["MOTHERBASE_CAPABILITY_TOKEN"])
	}
	bindingURL := env["MOTHERBASE_BINDING_DB"]
	if !strings.HasPrefix(bindingURL, "http://127.0.0.1:") || !strings.HasSuffix(bindingURL, "/bindings/DB") {
		t.Fatalf("binding URL = %q", bindingURL)
	}
	if _, ok := env["PATH"]; !ok {
		t.Fatal("PATH was not inherited")
	}
	if env["PORT"] == "" || env["PORT"] != env["MOTHERBASE_PORT"] {
		t.Fatalf("PORT=%q MOTHERBASE_PORT=%q, want equal non-empty", env["PORT"], env["MOTHERBASE_PORT"])
	}
	if env["PORT"] == "8080" {
		t.Fatalf("child port must be ephemeral, got 8080")
	}
	allowed := map[string]bool{
		"PATH": true, "HOME": true, "TMPDIR": true,
		"GO_WANT_POD_HELPER": true, "HELPER_MODE": true, "MY_SECRET": true,
		"MOTHERBASE_WORKLOAD": true, "MOTHERBASE_GATEWAY_URL": true,
		"MOTHERBASE_CAPABILITY_TOKEN": true, "MOTHERBASE_BINDING_DB": true,
		"PORT": true, "MOTHERBASE_PORT": true,
	}
	for key := range env {
		if !allowed[key] {
			t.Errorf("unexpected child env key %q", key)
		}
	}
}

func TestRunGracefulShutdownAndReady(t *testing.T) {
	// Arrange
	dataDir := t.TempDir()
	rel, digest := installHelperArtifact(t, dataDir)
	boot := helperBootstrap("graceful-app", "go-pod", rel, digest, "http://gateway.test:8080", "cap-token", time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "graceful")
	fc := newFakeControl(t, "graceful-app", "wtok", boot)
	opts := baseOptions(t, fc, dataDir)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	listenAddr := freeListenAddr(t)
	opts.ListenAddr = listenAddr
	go func() {
		errCh <- Run(ctx, opts)
	}()
	waitHealthz(t, listenAddr)
	if status := httpStatus(t, "http://"+listenAddr+"/readyz"); status != http.StatusServiceUnavailable {
		t.Fatalf("readyz status = %d before child listens, want 503", status)
	}
	resp, err := (&http.Client{Timeout: time.Second}).Get("http://" + listenAddr + "/healthz")
	if err != nil {
		t.Fatalf("healthz: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("healthz status = %d", resp.StatusCode)
	}
	waitForLogs(t, fc, func(entries []protocol.LogLine) bool {
		_, ok := findLogContaining(entries, "stdout", "helper ready")
		return ok
	})

	// Act
	cancel()

	// Assert
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("Run after graceful shutdown = %v, want nil", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("Run did not return after graceful shutdown")
	}
	entries := fc.logEntries()
	if _, ok := findLogContaining(entries, "stdout", "helper ready"); !ok {
		t.Fatalf("missing stdout helper ready: %+v", entries)
	}
	if _, ok := findLogContaining(entries, "stderr", "graceful shutdown"); !ok {
		t.Fatalf("missing stderr graceful shutdown: %+v", entries)
	}
}

func TestRunForcedKillAfterIgnoringSIGTERM(t *testing.T) {
	// Arrange
	dataDir := t.TempDir()
	rel, digest := installHelperArtifact(t, dataDir)
	boot := helperBootstrap("stubborn-app", "go-pod", rel, digest, "http://gateway.test:8080", "cap-token", time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "ignore-term")
	fc := newFakeControl(t, "stubborn-app", "wtok", boot)
	opts := baseOptions(t, fc, dataDir)
	opts.ShutdownTimeout = 250 * time.Millisecond
	listenAddr := freeListenAddr(t)
	opts.ListenAddr = listenAddr
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- Run(ctx, opts) }()
	waitHealthz(t, listenAddr)
	waitForLogs(t, fc, func(entries []protocol.LogLine) bool {
		_, ok := findLogContaining(entries, "stdout", "helper ignoring term")
		return ok
	})

	// Act
	start := time.Now()
	cancel()
	var runErr error
	select {
	case runErr = <-errCh:
	case <-time.After(4 * time.Second):
		t.Fatal("Run did not return after forced kill")
	}
	elapsed := time.Since(start)

	// Assert
	if runErr == nil {
		t.Fatal("Run error = nil, want forced kill error")
	}
	if elapsed < 200*time.Millisecond {
		t.Fatalf("Run returned too quickly (%s), ShutdownTimeout was not honored", elapsed)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("Run took too long to force kill: %s", elapsed)
	}
	var exitErr *ExitError
	if !errors.As(runErr, &exitErr) || exitErr.Code != 137 {
		t.Fatalf("Run error = %v, want wrapped ExitError code 137", runErr)
	}
}

func TestRunNonzeroExitCode(t *testing.T) {
	// Arrange
	dataDir := t.TempDir()
	rel, digest := installHelperArtifact(t, dataDir)
	boot := helperBootstrap("exit-app", "go-pod", rel, digest, "http://gateway.test:8080", "cap-token", time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "exit7")
	fc := newFakeControl(t, "exit-app", "wtok", boot)

	// Act
	err := Run(context.Background(), baseOptions(t, fc, dataDir))

	// Assert
	if err == nil {
		t.Fatal("Run error = nil, want exit error")
	}
	var exitErr *ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("Run error = %T %v, want *ExitError", err, err)
	}
	if exitErr.Code != 7 {
		t.Fatalf("exit code = %d, want 7", exitErr.Code)
	}
}

func TestRunRejectsInvalidBootstrapAndArtifacts(t *testing.T) {
	t.Run("digest mismatch", func(t *testing.T) {
		dataDir := t.TempDir()
		rel, _ := installHelperArtifact(t, dataDir)
		boot := helperBootstrap("bad-digest", "go-pod", rel, strings.Repeat("0", 64), "http://gateway.test", "tok", time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "print-env")
		fc := newFakeControl(t, "bad-digest", "wtok", boot)
		err := Run(context.Background(), baseOptions(t, fc, dataDir))
		if err == nil || !strings.Contains(err.Error(), "digest mismatch") {
			t.Fatalf("Run error = %v, want digest mismatch", err)
		}
		if len(fc.logEntries()) != 0 {
			t.Fatalf("child ran despite digest mismatch: %+v", fc.logEntries())
		}
	})

	t.Run("traversal", func(t *testing.T) {
		dataDir := t.TempDir()
		boot := helperBootstrap("trav", "go-pod", "../outside", helperDigest, "http://gateway.test", "tok", time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "print-env")
		fc := newFakeControl(t, "trav", "wtok", boot)
		err := Run(context.Background(), baseOptions(t, fc, dataDir))
		if err == nil || !strings.Contains(err.Error(), "resolve artifact") {
			t.Fatalf("Run error = %v, want artifact path rejection", err)
		}
		if len(fc.logEntries()) != 0 {
			t.Fatalf("child ran despite traversal")
		}
	})

	t.Run("absolute path", func(t *testing.T) {
		dataDir := t.TempDir()
		exe, _ := os.Executable()
		boot := helperBootstrap("abs", "go-pod", exe, helperDigest, "http://gateway.test", "tok", time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "print-env")
		fc := newFakeControl(t, "abs", "wtok", boot)
		if err := Run(context.Background(), baseOptions(t, fc, dataDir)); err == nil {
			t.Fatal("Run succeeded with absolute artifact path")
		}
	})

	t.Run("symlink escape", func(t *testing.T) {
		dataDir := t.TempDir()
		exe, _ := os.Executable()
		if err := os.Symlink(exe, filepath.Join(dataDir, "link")); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		boot := helperBootstrap("link", "go-pod", "link", helperDigest, "http://gateway.test", "tok", time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "print-env")
		fc := newFakeControl(t, "link", "wtok", boot)
		if err := Run(context.Background(), baseOptions(t, fc, dataDir)); err == nil {
			t.Fatal("Run succeeded with escaping symlink")
		}
	})

	t.Run("unsupported runtime", func(t *testing.T) {
		dataDir := t.TempDir()
		rel, digest := installHelperArtifact(t, dataDir)
		boot := helperBootstrap("oci", "oci-pod", rel, digest, "http://gateway.test", "tok", time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "print-env")
		fc := newFakeControl(t, "oci", "wtok", boot)
		if err := Run(context.Background(), baseOptions(t, fc, dataDir)); err == nil {
			t.Fatal("Run succeeded with unsupported runtime")
		}
	})

	t.Run("bootstrap non-200", func(t *testing.T) {
		dataDir := t.TempDir()
		rel, digest := installHelperArtifact(t, dataDir)
		boot := helperBootstrap("denied", "go-pod", rel, digest, "http://gateway.test", "tok", time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "print-env")
		fc := newFakeControl(t, "denied", "wtok", boot)
		fc.mu.Lock()
		fc.bootstrapStatus = http.StatusForbidden
		fc.mu.Unlock()
		if err := Run(context.Background(), baseOptions(t, fc, dataDir)); err == nil {
			t.Fatal("Run succeeded with 403 bootstrap")
		}
	})

	t.Run("reserved secret name", func(t *testing.T) {
		for _, name := range []string{"PATH", "HOME", "TMPDIR", "PORT", "MOTHERBASE_WORKLOAD", "MOTHERBASE_BINDING_DB"} {
			dataDir := t.TempDir()
			rel, digest := installHelperArtifact(t, dataDir)
			boot := helperBootstrap("reserved", "go-pod", rel, digest, "http://gateway.test", "tok", time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "print-env")
			boot.Secrets = map[string]string{name: "value"}
			fc := newFakeControl(t, "reserved", "wtok", boot)
			err := Run(context.Background(), baseOptions(t, fc, dataDir))
			if err == nil || !strings.Contains(err.Error(), "reserved secret name") {
				t.Fatalf("Run with reserved secret %q error = %v, want reserved secret name", name, err)
			}
			if len(fc.logEntries()) != 0 {
				t.Fatalf("child ran with reserved secret %q: %+v", name, fc.logEntries())
			}
		}
	})
}

func TestRunLogForwarding(t *testing.T) {
	// Arrange
	dataDir := t.TempDir()
	rel, digest := installHelperArtifact(t, dataDir)
	boot := helperBootstrap("log-app", "go-pod", rel, digest, "http://gateway.test", "cap-token", time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "logs")
	fc := newFakeControl(t, "log-app", "wtok", boot)

	// Act
	err := Run(context.Background(), baseOptions(t, fc, dataDir))

	// Assert
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	entries := fc.logEntries()
	want := map[string]string{
		"stdout line 1": "stdout",
		"stderr line 1": "stderr",
		"stdout line 2": "stdout",
	}
	for message, stream := range want {
		found := false
		for _, entry := range entries {
			if entry.Message == message && entry.Stream == stream {
				found = true
				if _, err := time.Parse(time.RFC3339Nano, entry.Timestamp); err != nil {
					t.Errorf("invalid timestamp %q: %v", entry.Timestamp, err)
				}
			}
		}
		if !found {
			t.Errorf("missing log entry %q on %s; got %+v", message, stream, entries)
		}
	}
}

func TestRunBindingProxyAndTokenRefresh(t *testing.T) {
	// Arrange
	var gatewayCalls atomic.Int32
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gatewayCalls.Add(1)
		body, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPost || r.URL.Path != "/motherbase.v1.SQLiteService/Query" || r.URL.RawQuery != "q=1" {
			t.Errorf("unexpected gateway request %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
		}
		if string(body) != `{"query":"select 1"}` {
			t.Errorf("gateway body = %q", body)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer refreshed-token" {
			t.Errorf("gateway Authorization = %q", got)
		}
		if got := r.Header.Get("X-Keep"); got != "keep" {
			t.Errorf("gateway X-Keep = %q", got)
		}
		if got := r.Header.Get("X-MotherBase-Workload"); got != "" {
			t.Errorf("gateway leaked X-MotherBase header %q", got)
		}
		w.Header().Set("X-Upstream", "yes")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("gateway-ok"))
	}))
	t.Cleanup(gateway.Close)

	dataDir := t.TempDir()
	rel, digest := installHelperArtifact(t, dataDir)
	boot := helperBootstrap("bind-app", "go-pod", rel, digest, gateway.URL, "initial-token", time.Now().Add(10*time.Second).UTC().Format(time.RFC3339), "binding")
	boot.BindingNames = []string{"DB"}
	fc := newFakeControl(t, "bind-app", "wtok", boot)
	refreshedExpiry := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	fc.setRefresh(http.StatusOK, protocol.PodRefreshResponse{CapabilityToken: "refreshed-token", CapabilityExpiresAt: refreshedExpiry})

	// Act
	err := Run(context.Background(), baseOptions(t, fc, dataDir))

	// Assert
	if err != nil {
		t.Fatalf("Run: %v (logs: %+v)", err, fc.logEntries())
	}
	if gatewayCalls.Load() != 1 {
		t.Fatalf("gateway calls = %d, want 1", gatewayCalls.Load())
	}
	_, refreshCalls := fc.counts()
	if refreshCalls != 1 {
		t.Fatalf("refresh calls = %d, want 1", refreshCalls)
	}
	entries := fc.logEntries()
	if _, ok := findLogContaining(entries, "stdout", "binding status=200 body=gateway-ok upstream=yes"); !ok {
		t.Fatalf("missing binding success log: %+v", entries)
	}
	if _, ok := findLogContaining(entries, "stdout", "unknown status=404"); !ok {
		t.Fatalf("missing unknown binding 404 log: %+v", entries)
	}
}

func TestRunBindingProxyExpiredRefreshFailure(t *testing.T) {
	// Arrange
	var gatewayCalls atomic.Int32
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gatewayCalls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(gateway.Close)
	dataDir := t.TempDir()
	rel, digest := installHelperArtifact(t, dataDir)
	boot := helperBootstrap("expired-app", "go-pod", rel, digest, gateway.URL, "expired-token", time.Now().Add(-time.Minute).UTC().Format(time.RFC3339), "binding-expired")
	boot.BindingNames = []string{"DB"}
	fc := newFakeControl(t, "expired-app", "wtok", boot)
	fc.setRefresh(http.StatusInternalServerError, protocol.PodRefreshResponse{})

	// Act
	err := Run(context.Background(), baseOptions(t, fc, dataDir))

	// Assert
	if err != nil {
		t.Fatalf("Run: %v (logs: %+v)", err, fc.logEntries())
	}
	_, refreshCalls := fc.counts()
	if refreshCalls == 0 {
		t.Fatal("refresh endpoint was not called")
	}
	if gatewayCalls.Load() != 0 {
		t.Fatalf("gateway called %d times despite expired token", gatewayCalls.Load())
	}
	if _, ok := findLogContaining(fc.logEntries(), "stdout", "expired status=401"); !ok {
		t.Fatalf("missing 401 log: %+v", fc.logEntries())
	}
}

func TestRunBindingProxyRefreshFailureUsesUnexpiredToken(t *testing.T) {
	// Arrange
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer existing-token" {
			t.Errorf("gateway Authorization = %q", got)
		}
		w.Header().Set("X-Upstream", "yes")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("gateway-ok"))
	}))
	t.Cleanup(gateway.Close)
	dataDir := t.TempDir()
	rel, digest := installHelperArtifact(t, dataDir)
	boot := helperBootstrap("existing-app", "go-pod", rel, digest, gateway.URL, "existing-token", time.Now().Add(20*time.Second).UTC().Format(time.RFC3339), "binding")
	boot.BindingNames = []string{"DB"}
	fc := newFakeControl(t, "existing-app", "wtok", boot)
	fc.setRefresh(http.StatusInternalServerError, protocol.PodRefreshResponse{})

	// Act
	err := Run(context.Background(), baseOptions(t, fc, dataDir))

	// Assert
	if err != nil {
		t.Fatalf("Run: %v (logs: %+v)", err, fc.logEntries())
	}
	_, refreshCalls := fc.counts()
	if refreshCalls == 0 {
		t.Fatal("refresh endpoint was not called")
	}
}

func TestRunMemoryGuard(t *testing.T) {
	// Arrange
	dataDir := t.TempDir()
	rel, digest := installHelperArtifact(t, dataDir)
	boot := helperBootstrap("memory-app", "go-pod", rel, digest, "http://gateway.test", "cap-token", time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "memory")
	fc := newFakeControl(t, "memory-app", "wtok", boot)
	opts := baseOptions(t, fc, dataDir)
	opts.MemoryLimitBytes = 96 << 20
	opts.PollInterval = 20 * time.Millisecond
	opts.ShutdownTimeout = 2 * time.Second

	// Act
	start := time.Now()
	err := Run(context.Background(), opts)
	elapsed := time.Since(start)

	// Assert
	if err == nil {
		t.Fatal("Run error = nil, want memory limit error")
	}
	if !errors.Is(err, ErrMemoryLimitExceeded) {
		t.Fatalf("Run error = %v, want ErrMemoryLimitExceeded", err)
	}
	if elapsed > 10*time.Second {
		t.Fatalf("memory guard took too long: %s", elapsed)
	}
}

func TestRunJSPodWithNode(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node binary not available")
	}
	// Arrange
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/motherbase.v1.SQLiteService/Query" || r.URL.RawQuery != "z=9" {
			t.Errorf("unexpected gateway request %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer node-token" {
			t.Errorf("gateway Authorization = %q", got)
		}
		body, _ := io.ReadAll(r.Body)
		if string(body) != "{}" {
			t.Errorf("gateway body = %q", body)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("gateway-ok"))
	}))
	t.Cleanup(gateway.Close)

	const script = `
async function main() {
  if (process.env.MY_SECRET !== "node-secret") process.exit(2);
  const res = await fetch(process.env.MOTHERBASE_BINDING_DB + "/motherbase.v1.SQLiteService/Query?z=9", {
    method: "POST",
    headers: {"content-type": "application/json"},
    body: "{}",
  });
  const text = await res.text();
  if (res.status !== 200 || text !== "gateway-ok") process.exit(3);
  console.log("node-ok");
}
main().catch((err) => { console.error(err); process.exit(4); });
`
	dataDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dataDir, "app.js"), []byte(script), 0o644); err != nil {
		t.Fatalf("write js artifact: %v", err)
	}
	digest, err := fileDigest(filepath.Join(dataDir, "app.js"))
	if err != nil {
		t.Fatalf("digest: %v", err)
	}
	boot := protocol.PodBootstrap{
		Workload:            "js-app",
		Runtime:             "js-pod",
		ArtifactDigest:      digest,
		ArtifactRelPath:     "app.js",
		Secrets:             map[string]string{"MY_SECRET": "node-secret"},
		BindingNames:        []string{"DB"},
		GatewayURL:          gateway.URL,
		CapabilityToken:     "node-token",
		CapabilityExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		RefreshAfterSeconds: 60,
	}
	fc := newFakeControl(t, "js-app", "wtok", boot)

	// Act
	err = Run(context.Background(), baseOptions(t, fc, dataDir))

	// Assert
	if err != nil {
		t.Fatalf("Run: %v (logs: %+v)", err, fc.logEntries())
	}
	if _, ok := findLogContaining(fc.logEntries(), "stdout", "node-ok"); !ok {
		t.Fatalf("missing node output: %+v", fc.logEntries())
	}
}

func copyHelperArtifact(t *testing.T, dataDir string) (relPath, digest string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("executable: %v", err)
	}
	relPath = "bin/helper"
	target := filepath.Join(dataDir, relPath)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	src, err := os.Open(exe)
	if err != nil {
		t.Fatalf("open executable: %v", err)
	}
	defer func() { _ = src.Close() }()
	dst, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o755)
	if err != nil {
		t.Fatalf("create helper: %v", err)
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		t.Fatalf("copy helper: %v", err)
	}
	if err := dst.Close(); err != nil {
		t.Fatalf("close helper: %v", err)
	}
	return relPath, helperDigest
}

func TestRunStagesArtifactFromReadOnlyDataDir(t *testing.T) {
	// Arrange
	dataDir := t.TempDir()
	tempRoot := t.TempDir()
	t.Setenv("TMPDIR", tempRoot)
	rel, digest := copyHelperArtifact(t, dataDir)
	artifactPath := filepath.Join(dataDir, rel)
	artifactDir := filepath.Dir(artifactPath)
	if err := os.Chmod(artifactPath, 0o444); err != nil {
		t.Fatalf("chmod artifact: %v", err)
	}
	if err := os.Chmod(artifactDir, 0o555); err != nil {
		t.Fatalf("chmod artifact dir: %v", err)
	}
	if err := os.Chmod(dataDir, 0o555); err != nil {
		t.Fatalf("chmod data dir: %v", err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(dataDir, 0o755)
		_ = os.Chmod(artifactDir, 0o755)
		_ = os.Chmod(artifactPath, 0o644)
	})
	boot := helperBootstrap("readonly-app", "go-pod", rel, digest, "http://gateway.test", "cap-token", time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "graceful")
	fc := newFakeControl(t, "readonly-app", "wtok", boot)
	opts := baseOptions(t, fc, dataDir)
	listenAddr := freeListenAddr(t)
	opts.ListenAddr = listenAddr
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- Run(ctx, opts) }()
	waitHealthz(t, listenAddr)

	entries, err := os.ReadDir(tempRoot)
	if err != nil {
		t.Fatalf("read temp root: %v", err)
	}
	var stagedDir string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "motherbase-artifact-") {
			stagedDir = entry.Name()
			info, infoErr := entry.Info()
			if infoErr != nil {
				t.Fatalf("stat staged dir: %v", infoErr)
			}
			if info.Mode().Perm() != 0o700 {
				t.Fatalf("staged dir mode = %o, want 700", info.Mode().Perm())
			}
		}
	}
	if stagedDir == "" {
		t.Fatal("staged artifact temp dir not found while child running")
	}
	stagedInfo, err := os.Stat(filepath.Join(tempRoot, stagedDir, "helper"))
	if err != nil {
		t.Fatalf("stat staged artifact: %v", err)
	}
	if stagedInfo.Mode().Perm() != 0o700 {
		t.Fatalf("staged go-pod artifact mode = %o, want 700", stagedInfo.Mode().Perm())
	}
	waitForLogs(t, fc, func(entries []protocol.LogLine) bool {
		_, ok := findLogContaining(entries, "stdout", "helper ready")
		return ok
	})

	// Act
	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("Run after graceful shutdown = %v, want nil", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("Run did not return after graceful shutdown")
	}

	// Assert
	info, err := os.Stat(artifactPath)
	if err != nil {
		t.Fatalf("stat original artifact: %v", err)
	}
	if info.Mode().Perm() != 0o444 {
		t.Fatalf("original artifact mode changed to %o, want 444", info.Mode().Perm())
	}
	dirInfo, err := os.Stat(dataDir)
	if err != nil {
		t.Fatalf("stat data dir: %v", err)
	}
	if dirInfo.Mode().Perm() != 0o555 {
		t.Fatalf("DataDir mode changed to %o, want 555", dirInfo.Mode().Perm())
	}
	entries, err = os.ReadDir(tempRoot)
	if err != nil {
		t.Fatalf("read temp root after Run: %v", err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "motherbase-artifact-") {
			t.Fatalf("staged temp dir leaked after Run: %s", entry.Name())
		}
	}
	logEntries := fc.logEntries()
	if _, ok := findLogContaining(logEntries, "stdout", "helper ready"); !ok {
		t.Fatalf("missing helper ready log: %+v", logEntries)
	}
	if _, ok := findLogContaining(logEntries, "stderr", "graceful shutdown"); !ok {
		t.Fatalf("missing graceful shutdown log: %+v", logEntries)
	}
}

func TestRunDigestMismatchCleansUpStagedDir(t *testing.T) {
	// Arrange
	dataDir := t.TempDir()
	tempRoot := t.TempDir()
	t.Setenv("TMPDIR", tempRoot)
	rel, _ := installHelperArtifact(t, dataDir)
	boot := helperBootstrap("bad-staged-digest", "go-pod", rel, strings.Repeat("0", 64), "http://gateway.test", "tok", time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "print-env")
	fc := newFakeControl(t, "bad-staged-digest", "wtok", boot)

	// Act
	err := Run(context.Background(), baseOptions(t, fc, dataDir))

	// Assert
	if err == nil || !strings.Contains(err.Error(), "digest mismatch") {
		t.Fatalf("Run error = %v, want digest mismatch", err)
	}
	entries, err := os.ReadDir(tempRoot)
	if err != nil {
		t.Fatalf("read temp root: %v", err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "motherbase-artifact-") {
			t.Fatalf("staged temp dir leaked after digest mismatch: %s", entry.Name())
		}
	}
}

func TestRunInvalidArguments(t *testing.T) {
	base := func(t *testing.T) Options {
		t.Helper()
		return Options{
			Workload:      "app",
			DataDir:       t.TempDir(),
			ControlURL:    "http://127.0.0.1:1",
			WorkloadToken: "tok",
		}
	}
	cases := []struct {
		name    string
		modify  func(*Options)
		wantErr string
	}{
		{name: "missing workload", modify: func(o *Options) { o.Workload = "" }, wantErr: "Workload is required"},
		{name: "missing datadir", modify: func(o *Options) { o.DataDir = "" }, wantErr: "DataDir is required"},
		{name: "invalid control url", modify: func(o *Options) { o.ControlURL = "://bad" }, wantErr: "invalid ControlURL"},
		{name: "missing token", modify: func(o *Options) { o.WorkloadToken = "" }, wantErr: "WorkloadToken is required"},
		{name: "valid defaults reach bootstrap", wantErr: "fetch bootstrap"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts := base(t)
			if tc.modify != nil {
				tc.modify(&opts)
			}
			if tc.wantErr == "fetch bootstrap" {
				normalized := opts
				if err := normalizeOptions(&normalized); err != nil {
					t.Fatalf("normalizeOptions error = %v", err)
				}
				if normalized.MemoryLimitBytes != 0 {
					t.Fatalf("MemoryLimitBytes = %d, want 0 (disabled)", normalized.MemoryLimitBytes)
				}
				if normalized.ListenAddr != "127.0.0.1:0" {
					t.Fatalf("ListenAddr = %q, want 127.0.0.1:0", normalized.ListenAddr)
				}
				if normalized.ProbeListen != "" {
					t.Fatalf("ProbeListen = %q, want empty (disabled)", normalized.ProbeListen)
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			err := Run(ctx, opts)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Run error = %v, want substring %q", err, tc.wantErr)
			}
		})
	}
}

func TestRunWrapperProxyPortAndReadiness(t *testing.T) {
	// Arrange
	dataDir := t.TempDir()
	rel, digest := installHelperArtifact(t, dataDir)
	boot := helperBootstrap("proxy-app", "go-pod", rel, digest, "http://gateway.test", "cap-token", time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "http-delayed")
	fc := newFakeControl(t, "proxy-app", "wtok", boot)
	opts := baseOptions(t, fc, dataDir)
	listenAddr := freeListenAddr(t)
	opts.ListenAddr = listenAddr
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- Run(ctx, opts) }()

	// Act + Assert: child is delayed before listening, so wrapper is alive but not ready.
	waitHealthz(t, listenAddr)
	if status := httpStatus(t, "http://"+listenAddr+"/readyz"); status != http.StatusServiceUnavailable {
		t.Fatalf("initial readyz status = %d, want 503", status)
	}
	if status := httpStatus(t, "http://"+listenAddr+"/hello"); status != http.StatusServiceUnavailable {
		t.Fatalf("app proxy before ready status = %d, want 503", status)
	}
	waitReady(t, listenAddr)
	resp, err := (&http.Client{Timeout: 2 * time.Second}).Get("http://" + listenAddr + "/hello")
	if err != nil {
		t.Fatalf("proxy request: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("proxy status = %d (%s)", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), "hello port=") || !strings.Contains(string(body), "path=/hello") {
		t.Fatalf("unexpected proxy body %q", body)
	}

	// Act
	cancel()
	select {
	case runErr := <-errCh:
		if runErr != nil {
			t.Fatalf("Run after shutdown = %v", runErr)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("Run did not stop")
	}
}

func TestRunChildExitsWhileStartingStaysNotReady(t *testing.T) {
	dataDir := t.TempDir()
	rel, digest := installHelperArtifact(t, dataDir)
	boot := helperBootstrap("starting-exit", "go-pod", rel, digest, "http://gateway.test", "cap-token", time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "http-exit")
	fc := newFakeControl(t, "starting-exit", "wtok", boot)
	opts := baseOptions(t, fc, dataDir)
	listenAddr := freeListenAddr(t)
	opts.ListenAddr = listenAddr
	errCh := make(chan error, 1)
	go func() { errCh <- Run(context.Background(), opts) }()

	waitHealthz(t, listenAddr)
	if status := httpStatus(t, "http://"+listenAddr+"/readyz"); status != http.StatusServiceUnavailable {
		t.Fatalf("readyz status = %d, want 503", status)
	}
	select {
	case err := <-errCh:
		var exitErr *ExitError
		if !errors.As(err, &exitErr) || exitErr.Code != 3 {
			t.Fatalf("Run error = %v, want ExitError 3", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("Run did not return after child exit")
	}
}

func TestRunArtifactFetchFromControl(t *testing.T) {
	// Arrange
	dataDir := t.TempDir()
	rel, digest := installHelperArtifact(t, dataDir)
	artifactBytes, err := os.ReadFile(filepath.Join(dataDir, rel))
	if err != nil {
		t.Fatalf("read helper artifact: %v", err)
	}
	boot := helperBootstrap("fetch-app", "go-pod", rel, digest, "http://gateway.test", "cap-token", time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "print-env")
	boot.ArtifactFetchPath = "/internal/runtime/artifact/fetch-app?digest=" + digest
	boot.ArtifactSizeBytes = int64(len(artifactBytes))
	fc := newFakeControl(t, "fetch-app", "wtok", boot)
	fc.mu.Lock()
	fc.artifactData = artifactBytes
	fc.mu.Unlock()
	emptyDataDir := t.TempDir()
	tempRoot := t.TempDir()
	t.Setenv("TMPDIR", tempRoot)

	// Act
	err = Run(context.Background(), baseOptions(t, fc, emptyDataDir))

	// Assert
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if fc.artifactCount() != 1 {
		t.Fatalf("artifact calls = %d, want 1", fc.artifactCount())
	}
	if _, ok := findLogContaining(fc.logEntries(), "stdout", `"MOTHERBASE_WORKLOAD":"fetch-app"`); !ok {
		t.Fatalf("child did not run from fetched artifact: %+v", fc.logEntries())
	}
	entries, err := os.ReadDir(tempRoot)
	if err != nil {
		t.Fatalf("read temp root: %v", err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "motherbase-artifact-") {
			t.Fatalf("staged dir leaked: %s", entry.Name())
		}
	}

	t.Run("digest mismatch", func(t *testing.T) {
		badBoot := boot
		badBoot.ArtifactDigest = strings.Repeat("0", 64)
		badFC := newFakeControl(t, "fetch-app", "wtok", badBoot)
		badFC.mu.Lock()
		badFC.artifactData = artifactBytes
		badFC.mu.Unlock()
		if err := Run(context.Background(), baseOptions(t, badFC, t.TempDir())); err == nil || !strings.Contains(err.Error(), "digest mismatch") {
			t.Fatalf("Run error = %v, want digest mismatch", err)
		}
		if len(badFC.logEntries()) != 0 {
			t.Fatalf("child ran despite digest mismatch")
		}
	})

	t.Run("size mismatch", func(t *testing.T) {
		badBoot := boot
		badBoot.ArtifactSizeBytes = int64(len(artifactBytes) + 1)
		badFC := newFakeControl(t, "fetch-app", "wtok", badBoot)
		badFC.mu.Lock()
		badFC.artifactData = artifactBytes
		badFC.mu.Unlock()
		if err := Run(context.Background(), baseOptions(t, badFC, t.TempDir())); err == nil || !strings.Contains(err.Error(), "mismatch") {
			t.Fatalf("Run error = %v, want size mismatch", err)
		}
	})

	t.Run("control error", func(t *testing.T) {
		badFC := newFakeControl(t, "fetch-app", "wtok", boot)
		badFC.mu.Lock()
		badFC.artifactStatus = http.StatusNotFound
		badFC.mu.Unlock()
		if err := Run(context.Background(), baseOptions(t, badFC, t.TempDir())); err == nil || !strings.Contains(err.Error(), "404") {
			t.Fatalf("Run error = %v, want control 404", err)
		}
	})
}

func TestRunMemoryGuardSetsidEscape(t *testing.T) {
	dataDir := t.TempDir()
	rel, digest := installHelperArtifact(t, dataDir)
	boot := helperBootstrap("memory-setsid-app", "go-pod", rel, digest, "http://gateway.test", "cap-token", time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "memory-setsid")
	fc := newFakeControl(t, "memory-setsid-app", "wtok", boot)
	opts := baseOptions(t, fc, dataDir)
	opts.MemoryLimitBytes = 96 << 20
	opts.PollInterval = 20 * time.Millisecond
	opts.ShutdownTimeout = 2 * time.Second

	start := time.Now()
	err := Run(context.Background(), opts)
	if err == nil || !errors.Is(err, ErrMemoryLimitExceeded) {
		t.Fatalf("Run error = %v, want ErrMemoryLimitExceeded", err)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("setsid memory guard took too long: %s", elapsed)
	}
}

func TestRunDaemonHoldingPipesDoesNotBlockExit(t *testing.T) {
	dataDir := t.TempDir()
	rel, digest := installHelperArtifact(t, dataDir)
	boot := helperBootstrap("daemon-pipe-app", "go-pod", rel, digest, "http://gateway.test", "cap-token", time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "daemon-pipe")
	fc := newFakeControl(t, "daemon-pipe-app", "wtok", boot)

	start := time.Now()
	err := Run(context.Background(), baseOptions(t, fc, dataDir))
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("Run blocked on inherited pipes for %s", elapsed)
	}
	line, ok := findLogContaining(fc.logEntries(), "stdout", "grandchild pid=")
	if !ok {
		t.Fatalf("grandchild pid not logged: %+v", fc.logEntries())
	}
	pid, convErr := strconv.Atoi(strings.TrimPrefix(strings.TrimSpace(strings.Split(line.Message, "=")[1]), ""))
	if convErr != nil {
		t.Fatalf("parse grandchild pid from %q: %v", line.Message, convErr)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, statErr := os.Stat("/proc/" + strconv.Itoa(pid)); errors.Is(statErr, os.ErrNotExist) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("grandchild %d still exists after wrapper exit", pid)
}

func TestRunReapsOrphanZombie(t *testing.T) {
	dataDir := t.TempDir()
	rel, digest := installHelperArtifact(t, dataDir)
	boot := helperBootstrap("orphan-app", "go-pod", rel, digest, "http://gateway.test", "cap-token", time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "orphan-zombie")
	fc := newFakeControl(t, "orphan-app", "wtok", boot)

	if err := Run(context.Background(), baseOptions(t, fc, dataDir)); err != nil {
		t.Fatalf("Run: %v", err)
	}
	line, ok := findLogContaining(fc.logEntries(), "stdout", "orphan pid=")
	if !ok {
		t.Fatalf("orphan pid not logged: %+v", fc.logEntries())
	}
	pidText := strings.TrimSpace(strings.Split(line.Message, "=")[1])
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile("/proc/" + pidText + "/stat")
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		if err == nil {
			if idx := strings.LastIndexByte(string(data), ')'); idx >= 0 && idx+2 < len(data) && data[idx+2] != 'Z' {
				time.Sleep(10 * time.Millisecond)
				continue
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("orphan %s was not reaped", pidText)
}

func TestRunProbeListenerAndMainProxy(t *testing.T) {
	// Arrange
	dataDir := t.TempDir()
	rel, digest := installHelperArtifact(t, dataDir)
	boot := helperBootstrap("probe-app", "go-pod", rel, digest, "http://gateway.test", "cap-token", time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "http-delayed")
	fc := newFakeControl(t, "probe-app", "wtok", boot)
	opts := baseOptions(t, fc, dataDir)
	mainAddr := freeListenAddr(t)
	probeAddr := freeListenAddr(t)
	for probeAddr == mainAddr {
		probeAddr = freeListenAddr(t)
	}
	opts.ListenAddr = mainAddr
	opts.ProbeListen = probeAddr
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- Run(ctx, opts) }()

	// Act + Assert: both listeners start; probe lives on the dedicated listener with same readiness.
	waitHealthz(t, probeAddr)
	waitHealthz(t, mainAddr)
	if status := httpStatus(t, "http://"+probeAddr+"/readyz"); status != http.StatusServiceUnavailable {
		t.Fatalf("initial probe readyz = %d, want 503", status)
	}
	waitReady(t, probeAddr)
	if status := httpStatus(t, "http://"+mainAddr+"/readyz"); status != http.StatusOK {
		t.Fatalf("main readyz = %d, want 200", status)
	}
	resp, err := (&http.Client{Timeout: 2 * time.Second}).Get("http://" + mainAddr + "/hello")
	if err != nil {
		t.Fatalf("main proxy request: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "hello port=") {
		t.Fatalf("main proxy status = %d body = %q", resp.StatusCode, body)
	}
	for _, tc := range []struct {
		method string
		path   string
		want   int
	}{
		{http.MethodGet, "/healthz", http.StatusOK},
		{http.MethodHead, "/healthz", http.StatusOK},
		{http.MethodGet, "/readyz", http.StatusOK},
		{http.MethodHead, "/readyz", http.StatusOK},
		{http.MethodPost, "/healthz", http.StatusMethodNotAllowed},
		{http.MethodPost, "/readyz", http.StatusMethodNotAllowed},
		{http.MethodPut, "/healthz", http.StatusMethodNotAllowed},
		{http.MethodPut, "/readyz", http.StatusMethodNotAllowed},
		{http.MethodDelete, "/healthz", http.StatusMethodNotAllowed},
		{http.MethodDelete, "/readyz", http.StatusMethodNotAllowed},
		{http.MethodGet, "/hello", http.StatusNotFound},
		{http.MethodGet, "/bindings/DB/x", http.StatusNotFound},
		{http.MethodGet, "/bindings/DB/motherbase.v1.SQLiteService/Query", http.StatusNotFound},
		{http.MethodGet, "/internal/runtime/logs", http.StatusNotFound},
	} {
		req, reqErr := http.NewRequest(tc.method, "http://"+probeAddr+tc.path, http.NoBody)
		if reqErr != nil {
			t.Fatalf("new request %s %s: %v", tc.method, tc.path, reqErr)
		}
		resp, doErr := (&http.Client{Timeout: 2 * time.Second}).Do(req)
		if doErr != nil {
			t.Fatalf("%s %s: %v", tc.method, tc.path, doErr)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Fatalf("%s %s status = %d, want %d", tc.method, tc.path, resp.StatusCode, tc.want)
		}
	}

	// Act: graceful shutdown.
	cancel()
	select {
	case runErr := <-errCh:
		if runErr != nil {
			t.Fatalf("Run after shutdown = %v", runErr)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("Run did not stop")
	}

	// Assert: both listeners are closed (no port leak).
	assertAddrBindable(t, mainAddr)
	assertAddrBindable(t, probeAddr)
}

func TestProbeReadyRequiresLiveChild(t *testing.T) {
	// Arrange
	r := &runner{}
	r.ready.Store(true)
	handlers := map[string]http.Handler{
		"probe": r.probeHandler(),
		"proxy": http.HandlerFunc(r.handleProxy),
	}

	// Act + Assert: ready child reports ready on both endpoints.
	for name, handler := range handlers {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", http.NoBody))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s /readyz with ready child status = %d, want 200", name, rec.Code)
		}
	}

	// Act: child exits while the ready flag remains set.
	r.childExited.Store(true)

	// Assert: both endpoints report not ready.
	for name, handler := range handlers {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", http.NoBody))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s /readyz with ready=true childExited=true status = %d, want 503", name, rec.Code)
		}
	}
}

func TestRunProbeBindFailureClosesMainListener(t *testing.T) {
	// Arrange
	dataDir := t.TempDir()
	rel, digest := installHelperArtifact(t, dataDir)
	boot := helperBootstrap("probe-bind-fail", "go-pod", rel, digest, "http://gateway.test", "cap-token", time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "print-env")
	fc := newFakeControl(t, "probe-bind-fail", "wtok", boot)
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen occupied: %v", err)
	}
	t.Cleanup(func() { _ = occupied.Close() })
	opts := baseOptions(t, fc, dataDir)
	mainAddr := freeListenAddr(t)
	opts.ListenAddr = mainAddr
	opts.ProbeListen = occupied.Addr().String()

	// Act
	err = Run(context.Background(), opts)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "listen probe") {
		t.Fatalf("Run error = %v, want probe listen failure", err)
	}
	assertAddrBindable(t, mainAddr)
	if len(fc.logEntries()) != 0 {
		t.Fatalf("child ran despite probe bind failure: %+v", fc.logEntries())
	}
}

func assertAddrBindable(t *testing.T, addr string) {
	t.Helper()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("address %s leaked after shutdown: %v", addr, err)
	}
	_ = ln.Close()
}

func TestPodBindingSessionConcurrentRefreshSingleFlight(t *testing.T) {
	// Arrange
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	var startedOnce sync.Once
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(protocol.WorkloadTokenHeader) != "wtok" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		call := calls.Add(1)
		if call == 1 {
			startedOnce.Do(func() { close(started) })
			<-release
		}
		writeTestJSON(w, http.StatusOK, protocol.PodRefreshResponse{
			CapabilityToken:     "refreshed-token",
			CapabilityExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		})
	}))
	t.Cleanup(control.Close)
	var gatewayMu sync.Mutex
	var gatewayAuths []string
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gatewayMu.Lock()
		gatewayAuths = append(gatewayAuths, r.Header.Get("Authorization"))
		gatewayMu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(gateway.Close)
	r := &runner{
		opts: Options{
			Workload:      "app",
			ControlURL:    control.URL,
			WorkloadToken: "wtok",
			Logger:        discardLogger(),
		},
		logger:        discardLogger(),
		client:        &http.Client{Timeout: 5 * time.Second},
		forwardClient: &http.Client{Timeout: 5 * time.Second},
	}
	r.session = newPodBindingSession(r, &protocol.PodBootstrap{
		Workload:            "app",
		GatewayURL:          gateway.URL,
		CapabilityToken:     "initial-token",
		CapabilityExpiresAt: time.Now().Add(10 * time.Second).UTC().Format(time.RFC3339),
		BindingNames:        []string{"DB"},
	})
	proxy := httptest.NewServer(http.HandlerFunc(r.handleProxy))
	t.Cleanup(proxy.Close)
	type result struct {
		status int
		err    error
	}
	results := make(chan result, 2)
	for i := 0; i < 2; i++ {
		go func() {
			resp, err := (&http.Client{Timeout: 5 * time.Second}).Get(proxy.URL + "/bindings/DB/motherbase.v1.SQLiteService/Query")
			if err != nil {
				results <- result{err: err}
				return
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			results <- result{status: resp.StatusCode}
		}()
	}

	// Act
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("refresh did not start")
	}
	time.Sleep(30 * time.Millisecond)
	if got := calls.Load(); got != 1 {
		close(release)
		t.Fatalf("concurrent refresh calls = %d, want 1", got)
	}
	close(release)
	for i := 0; i < 2; i++ {
		select {
		case res := <-results:
			if res.err != nil || res.status != http.StatusOK {
				t.Fatalf("proxy response = (%d, %v), want 200", res.status, res.err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("proxy request timed out")
		}
	}

	// Assert
	if got := calls.Load(); got != 1 {
		t.Fatalf("refresh calls = %d, want 1", got)
	}
	gatewayMu.Lock()
	defer gatewayMu.Unlock()
	if len(gatewayAuths) != 2 {
		t.Fatalf("gateway auth count = %d, want 2", len(gatewayAuths))
	}
	for _, got := range gatewayAuths {
		if got != "Bearer refreshed-token" {
			t.Fatalf("gateway Authorization = %q, want Bearer refreshed-token", got)
		}
	}
}
