package isolate

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tai-kun/motherbase/internal/runtime/protocol"
)

// REQ-06 / M1-14 暴走防止ガード閉鎖。
// workerd 1.20261217.1 の capnp schema には per-worker CPU limit (cpuMs) が存在しないため、
// CPU 上限は isolate-runner 側が IsolateRuntimeConfig.cpu_ms（ms/request）を受け取り、
// 制限発動時にリクエストを決定論的に失敗させることで契約とする。

const cpuBurnWorkerJS = `
export default {
  async fetch(req) {
    const url = new URL(req.url);
    if (url.pathname === "/burn") {
      const end = Date.now() + 120000;
      let x = 0;
      while (Date.now() < end) { x += 1; }
      return new Response("burned " + x);
    }
    return new Response("ok");
  }
};
`

type recordingLogHandler struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (h *recordingLogHandler) Enabled(_ context.Context, _ slog.Level) bool { return true }

func (h *recordingLogHandler) Handle(_ context.Context, r slog.Record) error { //nolint:gocritic // slog.Handler interface requires slog.Record by value
	h.mu.Lock()
	defer h.mu.Unlock()
	h.buf.WriteString(r.Level.String())
	h.buf.WriteByte(' ')
	h.buf.WriteString(r.Message)
	r.Attrs(func(a slog.Attr) bool {
		h.buf.WriteByte(' ')
		h.buf.WriteString(a.Key)
		h.buf.WriteByte('=')
		h.buf.WriteString(a.Value.String())
		return true
	})
	h.buf.WriteByte('\n')
	return nil
}

func (h *recordingLogHandler) WithAttrs(attrs []slog.Attr) slog.Handler { return h }

func (h *recordingLogHandler) WithGroup(name string) slog.Handler { return h }

func (h *recordingLogHandler) containsIgnoreCase(substr string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return strings.Contains(strings.ToLower(h.buf.String()), substr)
}

func writeIsolateConfigWithCPU(t *testing.T, w http.ResponseWriter, cpuMs int64) {
	t.Helper()
	cfg := protocol.IsolateRuntimeConfig{
		Workload:         "js-app",
		Runtime:          "js-isolate",
		ArtifactDigest:   "d-cpu",
		ArtifactRelPath:  "worker.js",
		Secrets:          map[string]string{},
		Env:              map[string]string{},
		BindingNames:     []string{},
		TimeoutMs:        15000,
		MaxResponseBytes: 1 << 20,
		MemoryLimitBytes: 256 << 20,
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("unmarshal config: %v", err)
	}
	payload["cpu_ms"] = cpuMs
	writeConfig(w, payload)
}

func TestWorkerdCPULimitFailsBusyLoopDeterministically(t *testing.T) {
	workerdBin := resolveWorkerd(t)
	logs := &recordingLogHandler{}
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeIsolateConfigWithCPU(t, w, 300)
	}))
	t.Cleanup(control.Close)
	dataDir := t.TempDir()
	writeArtifact(t, dataDir, "worker.js", []byte(cpuBurnWorkerJS))
	server := newIsolateServer(t, control.URL, "secret", func(opts *Options) {
		opts.DataDir = dataDir
		opts.WorkerdBin = workerdBin
		opts.Logger = slog.New(logs)
	})

	// Act + Assert: busy loop は wall clock 120s を自走するが、cpu_ms=300 の制限発動で
	// wall timeout (15s) より早く決定論的に失敗する。静かな 200 継続や
	// 15s 満点の "request timeout" は契約違反（CPU ガードが効いていない証拠）。
	for i := 0; i < 2; i++ {
		start := time.Now()
		rec := doRequest(t, server.Handler(), http.MethodGet, "/burn", "", invocationHeaders("js-app", "d-cpu"))
		elapsed := time.Since(start)
		if rec.Code == http.StatusOK {
			t.Fatalf("iteration %d: CPU limit not enforced: busy loop returned 200 (%s)", i, rec.Body.String())
		}
		if elapsed >= 14*time.Second {
			t.Fatalf("iteration %d: failure took %v; CPU limit did not fire before wall timeout (status=%d body=%s)", i, elapsed, rec.Code, rec.Body.String())
		}
		if !strings.Contains(strings.ToLower(rec.Body.String()), "cpu") && !logs.containsIgnoreCase("cpu") {
			t.Fatalf("iteration %d: CPU limit failure is not observable (fail-closed): status=%d body=%q; logs=%q", i, rec.Code, rec.Body.String(), logs.buf.String())
		}
	}
}

func TestWorkerdCPULimitConfigKeepsNormalRequestsWorking(t *testing.T) {
	workerdBin := resolveWorkerd(t)
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeIsolateConfigWithCPU(t, w, 5000)
	}))
	t.Cleanup(control.Close)
	dataDir := t.TempDir()
	writeArtifact(t, dataDir, "worker.js", []byte(cpuBurnWorkerJS))
	server := newIsolateServer(t, control.URL, "secret", func(opts *Options) {
		opts.DataDir = dataDir
		opts.WorkerdBin = workerdBin
	})

	rec := doRequest(t, server.Handler(), http.MethodGet, "/ok", "", invocationHeaders("js-app", "d-cpu"))
	if rec.Code != http.StatusOK {
		t.Fatalf("normal request with cpu_ms set failed: %d (%s)", rec.Code, rec.Body.String())
	}
	if got := rec.Body.String(); got != "ok" {
		t.Fatalf("unexpected body: %q", got)
	}
}
