package pod

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/tai-kun/motherbase/internal/runtime/protocol"
)

var (
	helperDigest string
	helperChunks [][]byte
)

func TestMain(m *testing.M) {
	if os.Getenv("GO_WANT_POD_HELPER") == "1" {
		runHelperProcess()
		return
	}
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "executable:", err)
		os.Exit(1)
	}
	digest, err := fileDigest(exe)
	if err != nil {
		fmt.Fprintln(os.Stderr, "digest:", err)
		os.Exit(1)
	}
	helperDigest = digest
	os.Exit(m.Run())
}

func fileDigest(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func runHelperProcess() {
	mode := os.Getenv("HELPER_MODE")
	switch mode {
	case "graceful":
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGTERM)
		fmt.Println("helper ready")
		<-sigCh
		fmt.Fprintln(os.Stderr, "graceful shutdown")
		os.Exit(0)
	case "ignore-term":
		signal.Ignore(syscall.SIGTERM)
		fmt.Println("helper ignoring term")
		for {
			time.Sleep(time.Second)
		}
	case "sleep":
		fmt.Println("helper sleeping")
		for {
			time.Sleep(time.Second)
		}
	case "print-env":
		env := make(map[string]string)
		for _, entry := range os.Environ() {
			key, value, ok := strings.Cut(entry, "=")
			if ok {
				env[key] = value
			}
		}
		data, err := json.Marshal(env)
		if err != nil {
			os.Exit(1)
		}
		fmt.Println(string(data))
		os.Exit(0)
	case "logs":
		fmt.Println("stdout line 1")
		fmt.Fprintln(os.Stderr, "stderr line 1")
		fmt.Println("stdout line 2")
		os.Exit(0)
	case "exit7":
		fmt.Println("exiting 7")
		os.Exit(7)
	case "memory":
		runHelperMemoryAlloc()
	case "memory-setsid":
		cmd := exec.Command(os.Args[0]) //nolint:gosec // Test helper re-executes itself.
		cmd.Env = append(os.Environ(), "HELPER_MODE=memory")
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			fmt.Fprintln(os.Stderr, "spawn setsid child:", err)
			os.Exit(2)
		}
		for {
			time.Sleep(time.Second)
		}
	case "http":
		os.Exit(runHelperHTTP(0))
	case "http-delayed":
		os.Exit(runHelperHTTP(150 * time.Millisecond))
	case "http-exit":
		time.Sleep(150 * time.Millisecond)
		os.Exit(3)
	case "daemon-pipe":
		cmd := exec.Command(os.Args[0]) //nolint:gosec // Test helper re-executes itself.
		cmd.Env = append(os.Environ(), "HELPER_MODE=grandchild-sleep")
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			fmt.Fprintln(os.Stderr, "spawn grandchild:", err)
			os.Exit(2)
		}
		fmt.Printf("grandchild pid=%d\n", cmd.Process.Pid)
		os.Exit(0)
	case "grandchild-sleep":
		for {
			time.Sleep(time.Second)
		}
	case "orphan-zombie":
		cmd := exec.Command(os.Args[0]) //nolint:gosec // Test helper re-executes itself.
		cmd.Env = append(os.Environ(), "HELPER_MODE=quick-exit")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			fmt.Fprintln(os.Stderr, "spawn orphan:", err)
			os.Exit(2)
		}
		fmt.Printf("orphan pid=%d\n", cmd.Process.Pid)
		time.Sleep(100 * time.Millisecond)
		os.Exit(0)
	case "quick-exit":
		os.Exit(0)
	case "binding":
		os.Exit(runHelperBinding())
	case "binding-expired":
		base := os.Getenv("MOTHERBASE_BINDING_DB")
		resp, err := (&http.Client{Timeout: 5 * time.Second}).Get(base + "/x")
		if err != nil {
			fmt.Fprintln(os.Stderr, "binding-expired request:", err)
			os.Exit(3)
		}
		_ = resp.Body.Close()
		fmt.Printf("expired status=%d\n", resp.StatusCode)
		if resp.StatusCode != http.StatusUnauthorized {
			os.Exit(4)
		}
		os.Exit(0)
	default:
		fmt.Fprintln(os.Stderr, "unknown helper mode", mode)
		os.Exit(2)
	}
}

func runHelperMemoryAlloc() {
	fmt.Println("allocating")
	for {
		chunk := make([]byte, 2<<20)
		for i := 0; i < len(chunk); i += 4096 {
			chunk[i] = byte(i)
		}
		helperChunks = append(helperChunks, chunk)
		time.Sleep(5 * time.Millisecond)
	}
}

func runHelperHTTP(delay time.Duration) int {
	if delay > 0 {
		fmt.Println("helper delaying")
		time.Sleep(delay)
	}
	port := os.Getenv(protocol.PodChildPortEnv)
	if port == "" {
		fmt.Fprintln(os.Stderr, "missing PORT")
		return 2
	}
	ln, err := net.Listen("tcp", "127.0.0.1:"+port)
	if err != nil {
		fmt.Fprintln(os.Stderr, "listen:", err)
		return 3
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/hello", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "hello port=%s path=%s", port, r.URL.Path)
	})
	server := &http.Server{Handler: mux}
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM)
	go func() {
		<-sigCh
		_ = server.Close()
	}()
	fmt.Println("helper listening")
	if err := server.Serve(ln); err != nil && err != http.ErrServerClosed {
		return 4
	}
	return 0
}

func runHelperBinding() int {
	base := os.Getenv("MOTHERBASE_BINDING_DB")
	if base == "" {
		return 2
	}
	req, err := http.NewRequest(http.MethodPost, base+"/motherbase.v1.SQLiteService/Query?q=1", strings.NewReader(`{"query":"select 1"}`))
	if err != nil {
		return 2
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer client-spoof")
	req.Header.Set("X-MotherBase-Workload", "spoof")
	req.Header.Set("X-Keep", "keep")
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		fmt.Fprintln(os.Stderr, "binding request:", err)
		return 3
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	fmt.Printf("binding status=%d body=%s upstream=%s\n", resp.StatusCode, body, resp.Header.Get("X-Upstream"))
	if resp.StatusCode != http.StatusOK || string(body) != "gateway-ok" {
		return 4
	}
	parsed, err := url.Parse(base)
	if err != nil {
		return 2
	}
	parsed.Path = strings.TrimSuffix(parsed.Path, "/DB") + "/NOPE"
	resp2, err := (&http.Client{Timeout: 5 * time.Second}).Get(parsed.String() + "/x")
	if err != nil {
		fmt.Fprintln(os.Stderr, "unknown binding request:", err)
		return 3
	}
	_ = resp2.Body.Close()
	fmt.Printf("unknown status=%d\n", resp2.StatusCode)
	if resp2.StatusCode != http.StatusNotFound {
		return 5
	}
	return 0
}

func installHelperArtifact(t *testing.T, dataDir string) (relPath, digest string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("executable: %v", err)
	}
	rel := "bin/helper"
	target := filepath.Join(dataDir, rel)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.Link(exe, target); err != nil {
		data, readErr := os.ReadFile(exe)
		if readErr != nil {
			t.Fatalf("read executable: %v", readErr)
		}
		if writeErr := os.WriteFile(target, data, 0o755); writeErr != nil {
			t.Fatalf("copy helper: %v", writeErr)
		}
	}
	return rel, helperDigest
}

func helperBootstrap(workload, runtime, rel, digest, gatewayURL, token, expiry, mode string) protocol.PodBootstrap {
	return protocol.PodBootstrap{
		Workload:            workload,
		Runtime:             runtime,
		ArtifactDigest:      digest,
		ArtifactRelPath:     rel,
		Secrets:             map[string]string{"GO_WANT_POD_HELPER": "1", "HELPER_MODE": mode},
		GatewayURL:          gatewayURL,
		CapabilityToken:     token,
		CapabilityExpiresAt: expiry,
		BindingNames:        nil,
		RefreshAfterSeconds: 60,
	}
}

type fakeControl struct {
	t        *testing.T
	workload string
	token    string
	server   *httptest.Server

	mu              sync.Mutex
	bootstrap       protocol.PodBootstrap
	bootstrapStatus int
	bootstrapCalls  int
	refreshStatus   int
	refreshResponse protocol.PodRefreshResponse
	refreshCalls    int
	artifactData    []byte
	artifactStatus  int
	artifactCalls   int
	logs            []protocol.LogBatch
	logNotify       chan struct{}
}

//nolint:gocritic // Test helper mirrors the value-based bootstrap type.
func newFakeControl(t *testing.T, workload, token string, boot protocol.PodBootstrap) *fakeControl {
	t.Helper()
	fc := &fakeControl{
		t:         t,
		workload:  workload,
		token:     token,
		bootstrap: boot,
		logNotify: make(chan struct{}, 1),
	}
	fc.server = httptest.NewServer(http.HandlerFunc(fc.handle))
	t.Cleanup(fc.server.Close)
	return fc
}

func (fc *fakeControl) handle(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get(protocol.WorkloadTokenHeader) != fc.token {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == protocol.PodBootstrapPath(fc.workload):
		fc.mu.Lock()
		fc.bootstrapCalls++
		status := fc.bootstrapStatus
		boot := fc.bootstrap
		fc.mu.Unlock()
		if status != 0 && status != http.StatusOK {
			http.Error(w, "bootstrap failed", status)
			return
		}
		writeTestJSON(w, http.StatusOK, boot)
	case r.Method == http.MethodPost && r.URL.Path == protocol.PodRefreshPath(fc.workload):
		fc.mu.Lock()
		fc.refreshCalls++
		status := fc.refreshStatus
		response := fc.refreshResponse
		fc.mu.Unlock()
		if status != 0 && status != http.StatusOK {
			http.Error(w, "refresh failed", status)
			return
		}
		writeTestJSON(w, http.StatusOK, response)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/internal/runtime/artifact/"):
		fc.mu.Lock()
		fc.artifactCalls++
		status := fc.artifactStatus
		data := fc.artifactData
		fc.mu.Unlock()
		if status != 0 && status != http.StatusOK {
			http.Error(w, "artifact failed", status)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	case r.Method == http.MethodPost && r.URL.Path == protocol.LogsPath:
		var batch protocol.LogBatch
		if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&batch); err != nil {
			http.Error(w, "bad batch", http.StatusBadRequest)
			return
		}
		fc.mu.Lock()
		fc.logs = append(fc.logs, batch)
		fc.mu.Unlock()
		select {
		case fc.logNotify <- struct{}{}:
		default:
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		http.NotFound(w, r)
	}
}

func (fc *fakeControl) setRefresh(status int, response protocol.PodRefreshResponse) {
	fc.mu.Lock()
	fc.refreshStatus = status
	fc.refreshResponse = response
	fc.mu.Unlock()
}

func (fc *fakeControl) logEntries() []protocol.LogLine {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	var entries []protocol.LogLine
	for _, batch := range fc.logs {
		if batch.Workload != fc.workload {
			fc.t.Errorf("log batch workload = %q, want %q", batch.Workload, fc.workload)
		}
		entries = append(entries, batch.Entries...)
	}
	return entries
}

func (fc *fakeControl) counts() (bootstrap, refresh int) {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	return fc.bootstrapCalls, fc.refreshCalls
}

func (fc *fakeControl) artifactCount() int {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	return fc.artifactCalls
}

func writeTestJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func waitForLogs(t *testing.T, fc *fakeControl, predicate func([]protocol.LogLine) bool) []protocol.LogLine {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		entries := fc.logEntries()
		if predicate(entries) {
			return entries
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for logs; got %+v", entries)
		}
		select {
		case <-fc.logNotify:
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func freeListenAddr(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.NotFoundHandler())
	addr := strings.TrimPrefix(srv.URL, "http://")
	srv.Close()
	return addr
}

func findLogContaining(entries []protocol.LogLine, stream, substring string) (protocol.LogLine, bool) {
	for _, entry := range entries {
		if entry.Stream == stream && strings.Contains(entry.Message, substring) {
			return entry, true
		}
	}
	return protocol.LogLine{}, false
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}
