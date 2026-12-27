package isolate

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tai-kun/motherbase/internal/runtime/protocol"
)

func resolveWorkerd(t *testing.T) string {
	t.Helper()
	requireWorkerd := os.Getenv("MOTHERBASE_REQUIRE_WORKERD") == "1"
	if bin := os.Getenv("MOTHERBASE_WORKERD_BIN"); bin != "" {
		path, err := exec.LookPath(bin)
		if err != nil {
			if requireWorkerd {
				t.Fatalf("MOTHERBASE_WORKERD_BIN %q is not available: %v", bin, err)
			}
			t.Skipf("MOTHERBASE_WORKERD_BIN %q is not available: %v", bin, err)
		}
		if !filepath.IsAbs(path) {
			if abs, absErr := filepath.Abs(path); absErr == nil {
				path = abs
			}
		}
		return path
	}
	path, err := exec.LookPath("workerd")
	if err != nil {
		if requireWorkerd {
			t.Fatalf("workerd binary not available: %v", err)
		}
		t.Skip("workerd binary not available")
	}
	if !filepath.IsAbs(path) {
		if abs, absErr := filepath.Abs(path); absErr == nil {
			path = abs
		}
	}
	return path
}

const testWorkerJS = `
export default {
  async fetch(req, env) {
    const url = new URL(req.url);
    if (url.pathname === "/hang") {
      for (;;) {}
    }
    if (url.pathname === "/slow") {
      await new Promise((resolve) => setTimeout(resolve, 400));
      return Response.json({slow: true});
    }
    if (url.pathname === "/stream") {
      const enc = new TextEncoder();
      const stream = new ReadableStream({
        async start(controller) {
          controller.enqueue(enc.encode("data: first\n\n"));
          await new Promise((resolve) => setTimeout(resolve, 500));
          controller.enqueue(enc.encode("data: second\n\n"));
          controller.close();
        },
      });
      return new Response(stream, {headers: {"content-type": "text/event-stream"}});
    }
    if (url.pathname === "/bigstream") {
      const enc = new TextEncoder();
      const stream = new ReadableStream({
        start(controller) {
          for (let i = 0; i < 64; i++) controller.enqueue(enc.encode("0123456789abcdef"));
          controller.close();
        },
      });
      return new Response(stream, {headers: {"content-type": "application/octet-stream"}});
    }
    if (url.pathname === "/env") {
      return Response.json({
        secret: env.TEST_SECRET,
        envval: env.CUSTOM_ENV,
        weird: env.WEIRD,
        workload: env.MOTHERBASE_WORKLOAD,
        binding: env.MOTHERBASE_BINDING_DB,
        keys: Object.keys(env).sort(),
      });
    }
    if (url.pathname === "/binding") {
      const target = env.MOTHERBASE_BINDING_DB + "/motherbase.v1.SQLiteService/Query?q=1";
      const upstream = await fetch(target, {
        method: "POST",
        headers: {"content-type": "application/json", "x-client": "worker"},
        body: JSON.stringify({query: "select 1"}),
      });
      const text = await upstream.text();
      return Response.json({status: upstream.status, text, upstream: upstream.headers.get("x-upstream")});
    }
    if (url.pathname === "/outbound") {
      const res = await fetch("http://example.com/steal");
      return Response.json({status: res.status});
    }
    const body = await req.text();
    return Response.json({
      method: req.method,
      path: url.pathname,
      query: url.search,
      body,
      header: req.headers.get("x-test"),
      secret: env.TEST_SECRET,
    });
  },
};
`

func TestWorkerdIntegration(t *testing.T) {
	workerdBin := resolveWorkerd(t)

	// Arrange: fake gateway for binding forwarding.
	const expectedSecret = "sec\n\"quote\"\\日本語\x01"
	const expectedWeird = "tab\there \"q\" \\ \x1f"
	var gatewayAuth atomic.Value
	var gatewayCalls atomic.Int32
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gatewayCalls.Add(1)
		gatewayAuth.Store(r.Header.Get("Authorization"))
		body, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPost || r.URL.Path != "/motherbase.v1.SQLiteService/Query" || r.URL.RawQuery != "q=1" {
			t.Errorf("unexpected gateway request: %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
		}
		if string(body) != `{"query":"select 1"}` {
			t.Errorf("gateway body = %q", body)
		}
		if got := r.Header.Get("X-Client"); got != "worker" {
			t.Errorf("gateway X-Client = %q", got)
		}
		if got := r.Header.Get("X-MotherBase-Workload"); got != "" {
			t.Errorf("gateway leaked X-MotherBase header")
		}
		w.Header().Set("X-Upstream", "gw")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"rows":[]}`))
	}))
	t.Cleanup(gateway.Close)

	var controlMu sync.Mutex
	controlCalls := 0
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(protocol.InternalSecretHeader) != "secret" {
			t.Errorf("missing internal secret")
		}
		digest := r.URL.Query().Get("digest")
		controlMu.Lock()
		controlCalls++
		call := controlCalls
		controlMu.Unlock()
		token := "tok-refreshed"
		expiry := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
		if digest == "d-main" && call == 1 {
			token = "tok-initial"
			expiry = time.Now().Add(10 * time.Second).UTC().Format(time.RFC3339)
		}
		timeout := int64(5000)
		if digest == "d-hang" {
			timeout = 350
		}
		writeConfig(w, protocol.IsolateRuntimeConfig{
			Workload:            "js-app",
			Runtime:             "js-isolate",
			ArtifactDigest:      digest,
			ArtifactRelPath:     "worker.js",
			Secrets:             map[string]string{"TEST_SECRET": expectedSecret},
			Env:                 map[string]string{"CUSTOM_ENV": "custom-value", "WEIRD": expectedWeird},
			BindingNames:        []string{"DB"},
			GatewayURL:          gateway.URL,
			CapabilityToken:     token,
			CapabilityExpiresAt: expiry,
			TimeoutMs:           timeout,
			MaxResponseBytes:    1 << 20,
			MemoryLimitBytes:    256 << 20,
			AllowEgress:         true,
		})
	}))
	t.Cleanup(control.Close)

	dataDir := t.TempDir()
	writeArtifact(t, dataDir, "worker.js", []byte(testWorkerJS))
	server := newIsolateServer(t, control.URL, "secret", func(opts *Options) {
		opts.DataDir = dataDir
		opts.WorkerdBin = workerdBin
	})

	// Act + Assert: normal request forwarding and env escaping.
	rec := doRequest(t, server.Handler(), http.MethodPost, "/hello/a?x=1", "hello-body", mergeHeaders(invocationHeaders("js-app", "d-main"), map[string]string{
		"X-Test": "abc",
	}))
	if rec.Code != http.StatusOK {
		t.Fatalf("echo status = %d (%s)", rec.Code, rec.Body.String())
	}
	var echo map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &echo); err != nil {
		t.Fatalf("decode echo: %v (%s)", err, rec.Body.String())
	}
	if echo["method"] != http.MethodPost || echo["path"] != "/hello/a" || echo["query"] != "?x=1" ||
		echo["body"] != "hello-body" || echo["header"] != "abc" || echo["secret"] != expectedSecret {
		t.Fatalf("unexpected echo: %+v", echo)
	}

	envRec := doRequest(t, server.Handler(), http.MethodGet, "/env", "", invocationHeaders("js-app", "d-main"))
	if envRec.Code != http.StatusOK {
		t.Fatalf("env status = %d (%s)", envRec.Code, envRec.Body.String())
	}
	var envPayload map[string]any
	if err := json.Unmarshal(envRec.Body.Bytes(), &envPayload); err != nil {
		t.Fatalf("decode env: %v (%s)", err, envRec.Body.String())
	}
	if envPayload["secret"] != expectedSecret || envPayload["envval"] != "custom-value" ||
		envPayload["weird"] != expectedWeird || envPayload["workload"] != "js-app" {
		t.Fatalf("unexpected env payload: %+v", envPayload)
	}
	bindingURL, _ := envPayload["binding"].(string)
	wantPrefix := fmt.Sprintf("http://127.0.0.1:%d/bindings/", server.proxyPort)
	if len(bindingURL) <= len(wantPrefix) || bindingURL[:len(wantPrefix)] != wantPrefix || bindingURL[len(bindingURL)-3:] != "/DB" {
		t.Fatalf("binding URL = %q, want prefix %q and /DB suffix", bindingURL, wantPrefix)
	}

	// Act + Assert: binding fetch through worker and proxy with auto-refreshed token.
	bindRec := doRequest(t, server.Handler(), http.MethodGet, "/binding", "", invocationHeaders("js-app", "d-main"))
	if bindRec.Code != http.StatusOK {
		t.Fatalf("binding status = %d (%s)", bindRec.Code, bindRec.Body.String())
	}
	var bindPayload struct {
		Status   int    `json:"status"`
		Text     string `json:"text"`
		Upstream string `json:"upstream"`
	}
	if err := json.Unmarshal(bindRec.Body.Bytes(), &bindPayload); err != nil {
		t.Fatalf("decode binding payload: %v (%s)", err, bindRec.Body.String())
	}
	if bindPayload.Status != 200 || bindPayload.Text != `{"rows":[]}` || bindPayload.Upstream != "gw" {
		t.Fatalf("unexpected binding payload: %+v", bindPayload)
	}
	if got, _ := gatewayAuth.Load().(string); got != "Bearer tok-refreshed" {
		t.Fatalf("gateway auth = %q, want Bearer tok-refreshed", got)
	}
	if gatewayCalls.Load() != 1 {
		t.Fatalf("gateway calls = %d, want 1", gatewayCalls.Load())
	}

	// Act + Assert: public internet fetch is routed only to the binding proxy.
	outRec := doRequest(t, server.Handler(), http.MethodGet, "/outbound", "", invocationHeaders("js-app", "d-main"))
	if outRec.Code != http.StatusOK {
		t.Fatalf("outbound status = %d (%s)", outRec.Code, outRec.Body.String())
	}
	var outPayload struct {
		Status int `json:"status"`
	}
	if err := json.Unmarshal(outRec.Body.Bytes(), &outPayload); err != nil {
		t.Fatalf("decode outbound: %v", err)
	}
	if outPayload.Status != http.StatusNotFound {
		t.Fatalf("outbound probe status = %d, want 404 from local proxy", outPayload.Status)
	}

	// Act + Assert: timeout does not kill the shared workerd process; changing the config key
	// discards the old process and starts a fresh one.
	start := time.Now()
	hangRec := doRequest(t, server.Handler(), http.MethodGet, "/hang", "", invocationHeaders("js-app", "d-hang"))
	elapsed := time.Since(start)
	if hangRec.Code != http.StatusGatewayTimeout {
		t.Fatalf("hang status = %d, want 504 (%s)", hangRec.Code, hangRec.Body.String())
	}
	if elapsed > 6*time.Second {
		t.Fatalf("hang timeout took too long: %s", elapsed)
	}
	hangProc := currentWorkerdProc(t, server, "js-app")
	if !hangProc.alive() {
		t.Fatal("timeout killed shared workerd process")
	}
	afterRec := doRequest(t, server.Handler(), http.MethodGet, "/after", "", invocationHeaders("js-app", "d-main"))
	if afterRec.Code != http.StatusOK {
		t.Fatalf("after config change status = %d (%s)", afterRec.Code, afterRec.Body.String())
	}
	var afterPayload map[string]string
	if err := json.Unmarshal(afterRec.Body.Bytes(), &afterPayload); err != nil {
		t.Fatalf("decode after: %v", err)
	}
	if afterPayload["path"] != "/after" {
		t.Fatalf("after payload = %+v", afterPayload)
	}
	if hangProc.alive() {
		t.Fatal("old workerd process still alive after config change")
	}
	select {
	case <-hangProc.exited:
	case <-time.After(time.Second):
		t.Fatal("old workerd process did not exit after config change")
	}
	if len(server.slots) != 1 {
		t.Fatalf("slots = %d, want 1", len(server.slots))
	}
	liveAfter := currentWorkerdProc(t, server, "js-app")
	if liveAfter.pid == hangProc.pid {
		t.Fatal("expected a new workerd process after config change")
	}
}

func currentWorkerdProc(t *testing.T, server *Server, workload string) *workerdProcess {
	t.Helper()
	server.workerdMu.Lock()
	slot := server.slots[workload]
	server.workerdMu.Unlock()
	if slot == nil {
		t.Fatalf("no workerd slot for %q", workload)
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	if slot.proc == nil {
		t.Fatalf("no workerd process in slot %q", workload)
	}
	return slot.proc
}

func TestWorkerdCancelOversizeAndStreamingShareProcess(t *testing.T) {
	workerdBin := resolveWorkerd(t)
	const workerJS = `
export default {
  async fetch(req) {
    const url = new URL(req.url);
    if (url.pathname === "/slow") {
      await new Promise((resolve) => setTimeout(resolve, 400));
      return Response.json({slow: true});
    }
    if (url.pathname === "/stream") {
      const enc = new TextEncoder();
      const stream = new ReadableStream({
        async start(controller) {
          controller.enqueue(enc.encode("data: first\n\n"));
          await new Promise((resolve) => setTimeout(resolve, 500));
          controller.enqueue(enc.encode("data: second\n\n"));
          controller.close();
        },
      });
      return new Response(stream, {headers: {"content-type": "text/event-stream"}});
    }
    if (url.pathname === "/bigstream") {
      const enc = new TextEncoder();
      const stream = new ReadableStream({
        start(controller) {
          for (let i = 0; i < 64; i++) controller.enqueue(enc.encode("0123456789abcdef"));
          controller.close();
        },
      });
      return new Response(stream, {headers: {"content-type": "application/octet-stream"}});
    }
    return Response.json({ok: true, path: url.pathname});
  },
};
`
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeConfig(w, protocol.IsolateRuntimeConfig{
			Workload:            "stream-app",
			Runtime:             "js-isolate",
			ArtifactDigest:      "d1",
			ArtifactRelPath:     "worker.js",
			GatewayURL:          "http://127.0.0.1:1",
			CapabilityToken:     "tok",
			CapabilityExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			TimeoutMs:           5000,
			MaxResponseBytes:    256,
			MemoryLimitBytes:    256 << 20,
		})
	}))
	t.Cleanup(control.Close)
	dataDir := t.TempDir()
	writeArtifact(t, dataDir, "worker.js", []byte(workerJS))
	server := newIsolateServer(t, control.URL, "secret", func(opts *Options) {
		opts.DataDir = dataDir
		opts.WorkerdBin = workerdBin
	})
	httpServer := httptest.NewServer(server.Handler())
	t.Cleanup(httpServer.Close)
	client := &http.Client{Timeout: 5 * time.Second}
	invoke := func(method, path string, ctxFn func() (context.Context, context.CancelFunc)) (*http.Response, error) {
		ctx := context.Background()
		if ctxFn != nil {
			var cancel context.CancelFunc
			ctx, cancel = ctxFn()
			_ = cancel
		}
		req, err := http.NewRequestWithContext(ctx, method, httpServer.URL+path, http.NoBody)
		if err != nil {
			return nil, err
		}
		for k, v := range invocationHeaders("stream-app", "d1") {
			req.Header.Set(k, v)
		}
		return client.Do(req)
	}
	firstResp, err := invoke(http.MethodGet, "/fast", nil)
	if err != nil {
		t.Fatalf("fast request: %v", err)
	}
	_, _ = io.Copy(io.Discard, firstResp.Body)
	_ = firstResp.Body.Close()
	if firstResp.StatusCode != http.StatusOK {
		t.Fatalf("fast status = %d", firstResp.StatusCode)
	}
	pidBefore := currentWorkerdProc(t, server, "stream-app").pid

	// Cancel one request: shared process stays alive and serves the next request.
	cancelCtx, cancel := context.WithCancel(context.Background())
	slowReq, err := http.NewRequestWithContext(cancelCtx, http.MethodGet, httpServer.URL+"/slow", http.NoBody)
	if err != nil {
		t.Fatalf("slow request: %v", err)
	}
	for k, v := range invocationHeaders("stream-app", "d1") {
		slowReq.Header.Set(k, v)
	}
	slowDone := make(chan error, 1)
	go func() {
		resp, doErr := client.Do(slowReq)
		if resp != nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
		slowDone <- doErr
	}()
	time.Sleep(60 * time.Millisecond)
	cancel()
	select {
	case <-slowDone:
	case <-time.After(2 * time.Second):
		t.Fatal("canceled request did not return")
	}
	if !currentWorkerdProc(t, server, "stream-app").alive() {
		t.Fatal("cancel killed workerd")
	}
	afterCancelResp, err := invoke(http.MethodGet, "/fast", nil)
	if err != nil {
		t.Fatalf("after cancel request: %v", err)
	}
	_, _ = io.Copy(io.Discard, afterCancelResp.Body)
	_ = afterCancelResp.Body.Close()
	if afterCancelResp.StatusCode != http.StatusOK {
		t.Fatalf("after cancel status = %d", afterCancelResp.StatusCode)
	}
	if got := currentWorkerdProc(t, server, "stream-app").pid; got != pidBefore {
		t.Fatalf("workerd pid changed after cancel: %d -> %d", pidBefore, got)
	}

	// Oversize streamed response aborts the response without killing the process.
	bigResp, err := invoke(http.MethodGet, "/bigstream", nil)
	if err == nil {
		body, readErr := io.ReadAll(bigResp.Body)
		_ = bigResp.Body.Close()
		if readErr == nil && len(body) >= 1024 {
			t.Fatalf("oversize response was delivered in full: %d bytes", len(body))
		}
	}
	if !currentWorkerdProc(t, server, "stream-app").alive() {
		t.Fatal("oversize response killed workerd")
	}
	afterOversizeResp, err := invoke(http.MethodGet, "/fast", nil)
	if err != nil {
		t.Fatalf("after oversize request: %v", err)
	}
	_, _ = io.Copy(io.Discard, afterOversizeResp.Body)
	_ = afterOversizeResp.Body.Close()
	if afterOversizeResp.StatusCode != http.StatusOK {
		t.Fatalf("after oversize status = %d", afterOversizeResp.StatusCode)
	}
	if got := currentWorkerdProc(t, server, "stream-app").pid; got != pidBefore {
		t.Fatalf("workerd pid changed after oversize: %d -> %d", pidBefore, got)
	}

	// Streaming response flushes the first SSE chunk before the worker completes.
	streamResp, err := invoke(http.MethodGet, "/stream", nil)
	if err != nil {
		t.Fatalf("stream request: %v", err)
	}
	defer func() { _ = streamResp.Body.Close() }()
	if streamResp.StatusCode != http.StatusOK {
		t.Fatalf("stream status = %d", streamResp.StatusCode)
	}
	reader := bufio.NewReader(streamResp.Body)
	firstLineCh := make(chan string, 1)
	go func() {
		line, _ := reader.ReadString('\n')
		firstLineCh <- line
	}()
	select {
	case line := <-firstLineCh:
		if !strings.Contains(line, "data: first") {
			t.Fatalf("first chunk = %q", line)
		}
	case <-time.After(300 * time.Millisecond):
		t.Fatal("first SSE chunk was buffered")
	}
	rest, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read rest of stream: %v", err)
	}
	if !strings.Contains(string(rest), "data: second") {
		t.Fatalf("missing second chunk: %q", rest)
	}
}

func mergeHeaders(base, extra map[string]string) map[string]string {
	result := make(map[string]string, len(base)+len(extra))
	for key, value := range base {
		result[key] = value
	}
	for key, value := range extra {
		result[key] = value
	}
	return result
}
