package isolate

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tai-kun/motherbase/internal/runtime/protocol"
)

//nolint:gocritic // Test helper mirrors the value-based runtime config type.
func newWasmTestServer(t *testing.T, cfg protocol.IsolateRuntimeConfig, modify func(*Options)) *Server {
	t.Helper()
	dataDir := t.TempDir()
	installWasmGuest(t, dataDir)
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeConfig(w, cfg)
	}))
	t.Cleanup(control.Close)
	return newIsolateServer(t, control.URL, "secret", func(opts *Options) {
		opts.DataDir = dataDir
		if modify != nil {
			modify(opts)
		}
	})
}

//nolint:gocritic // Test helper mirrors the value-based runtime config type.
func invokeWasm(t *testing.T, server *Server, cfg protocol.IsolateRuntimeConfig, method, target, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	merged := invocationHeaders(cfg.Workload, cfg.ArtifactDigest)
	for key, value := range headers {
		merged[key] = value
	}
	return doRequest(t, server.Handler(), method, target, body, merged)
}

func baseWasmConfig() protocol.IsolateRuntimeConfig {
	return protocol.IsolateRuntimeConfig{
		Workload:            "api",
		Runtime:             "wasm-isolate",
		ArtifactDigest:      "d1",
		ArtifactRelPath:     "guest.wasm",
		GatewayURL:          "http://gateway.invalid",
		CapabilityToken:     "tok-initial",
		CapabilityExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		TimeoutMs:           5000,
		MaxResponseBytes:    1 << 20,
		MemoryLimitBytes:    256 << 20,
	}
}

func TestWasmEchoInvocation(t *testing.T) {
	// Arrange
	cfg := baseWasmConfig()
	cfg.Secrets = map[string]string{"TEST_SECRET": "secret-value", "MOTHERBASE_WORKLOAD": "spoof-secret"}
	cfg.Env = map[string]string{
		"TEST_SECRET":         "env-value",
		"CUSTOM_ENV":          "from-env",
		"MOTHERBASE_WORKLOAD": "spoof-env",
	}
	server := newWasmTestServer(t, cfg, nil)

	// Act
	rec := invokeWasm(t, server, cfg, http.MethodPost, "/hello/world?x=1&y=two", "req-body", map[string]string{
		"Content-Type": "application/json",
		"X-Custom":     "abc",
	})

	// Assert
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201 (%s)", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("X-Guest") != "echo" {
		t.Fatalf("X-Guest = %q", rec.Header().Get("X-Guest"))
	}
	if rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("Content-Type = %q", rec.Header().Get("Content-Type"))
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode guest body: %v (%s)", err, rec.Body.String())
	}
	checks := map[string]string{
		"method":   http.MethodPost,
		"path":     "/hello/world",
		"query":    "x=1&y=two",
		"body":     "req-body",
		"secret":   "secret-value",
		"env":      "from-env",
		"workload": "api",
	}
	for key, want := range checks {
		if got, _ := payload[key].(string); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	if got, ok := payload["binding"]; ok && got != "" {
		t.Fatalf("wasm binding env should not be injected: %v", got)
	}
	headersJSON, _ := payload["headers"].(string)
	var headers map[string][]string
	if err := json.Unmarshal([]byte(headersJSON), &headers); err != nil {
		t.Fatalf("decode MB_HEADERS_JSON: %v", err)
	}
	if values := headers["X-Custom"]; len(values) != 1 || values[0] != "abc" {
		t.Fatalf("X-Custom header = %v", values)
	}
}

func TestWasmStripsSensitiveHeadersFromMBHeadersJSON(t *testing.T) {
	// Arrange
	cfg := baseWasmConfig()
	server := newWasmTestServer(t, cfg, nil)

	// Act
	rec := invokeWasm(t, server, cfg, http.MethodGet, "/headers", "", map[string]string{
		"Authorization":         "Bearer top-secret",
		"Cookie":                "session=secret-cookie",
		"X-MotherBase-Internal": "internal-val",
		"x-motherbase-workload": "api",
		"X-Custom":              "visible",
	})

	// Assert
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201 (%s)", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode guest body: %v (%s)", err, rec.Body.String())
	}
	headersJSON, _ := payload["headers"].(string)
	var headers map[string][]string
	if err := json.Unmarshal([]byte(headersJSON), &headers); err != nil {
		t.Fatalf("decode MB_HEADERS_JSON: %v", err)
	}
	for _, forbidden := range []string{"Authorization", "Cookie", "X-Motherbase-Internal", "X-Motherbase-Workload"} {
		if _, found := headers[forbidden]; found {
			t.Errorf("sensitive header %q leaked into MB_HEADERS_JSON: %v", forbidden, headers)
		}
	}
	if values := headers["X-Custom"]; len(values) != 1 || values[0] != "visible" {
		t.Fatalf("X-Custom header = %v, want [visible]", values)
	}
}

func TestWasmMinimalAndBinaryEnvelopes(t *testing.T) {
	t.Run("minimal defaults status 200", func(t *testing.T) {
		cfg := baseWasmConfig()
		cfg.Env = map[string]string{"GUEST_MODE": "minimal"}
		server := newWasmTestServer(t, cfg, nil)
		rec := invokeWasm(t, server, cfg, http.MethodGet, "/minimal", "", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if rec.Body.String() != "default-status" {
			t.Fatalf("body = %q", rec.Body.String())
		}
	})

	t.Run("binary body base64 and custom status", func(t *testing.T) {
		cfg := baseWasmConfig()
		cfg.Env = map[string]string{"GUEST_MODE": "binary"}
		server := newWasmTestServer(t, cfg, nil)
		rec := invokeWasm(t, server, cfg, http.MethodGet, "/binary", "", nil)
		if rec.Code != 206 {
			t.Fatalf("status = %d, want 206", rec.Code)
		}
		if rec.Header().Get("Content-Type") != "application/octet-stream" || rec.Header().Get("X-Guest") != "binary" {
			t.Fatalf("headers = %v", rec.Header())
		}
		want := []byte{0, 1, 2, 255}
		if !bytes.Equal(rec.Body.Bytes(), want) {
			t.Fatalf("body = %v, want %v", rec.Body.Bytes(), want)
		}
	})
}

func TestWasmExecutionErrors(t *testing.T) {
	cases := []struct {
		name             string
		mode             string
		maxResponseBytes int64
		wantStatus       int
	}{
		{name: "nonzero exit", mode: "exit7", wantStatus: http.StatusBadGateway},
		{name: "stderr nonzero exit", mode: "stderr", wantStatus: http.StatusBadGateway},
		{name: "invalid envelope", mode: "badjson", wantStatus: http.StatusBadGateway},
		{name: "response over limit", mode: "large", maxResponseBytes: 100, wantStatus: http.StatusBadGateway},
		{name: "decoded base64 over limit", mode: "binary", maxResponseBytes: 2, wantStatus: http.StatusBadGateway},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := baseWasmConfig()
			cfg.Env = map[string]string{"GUEST_MODE": tc.mode}
			if tc.maxResponseBytes > 0 {
				cfg.MaxResponseBytes = tc.maxResponseBytes
			}
			server := newWasmTestServer(t, cfg, nil)
			rec := invokeWasm(t, server, cfg, http.MethodGet, "/", "", nil)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (%s)", rec.Code, tc.wantStatus, rec.Body.String())
			}
			var body map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("error body is not JSON: %v (%s)", err, rec.Body.String())
			}
			if body["error"] == "" {
				t.Fatalf("empty error message: %s", rec.Body.String())
			}
		})
	}

	t.Run("invalid wasm artifact", func(t *testing.T) {
		dataDir := t.TempDir()
		writeArtifact(t, dataDir, "guest.wasm", []byte("not a wasm module"))
		cfg := baseWasmConfig()
		control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeConfig(w, cfg)
		}))
		t.Cleanup(control.Close)
		server := newIsolateServer(t, control.URL, "secret", func(opts *Options) { opts.DataDir = dataDir })
		rec := invokeWasm(t, server, cfg, http.MethodGet, "/", "", nil)
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502", rec.Code)
		}
	})
}

func TestWasmTimeout(t *testing.T) {
	// Arrange
	cfg := baseWasmConfig()
	cfg.Env = map[string]string{"GUEST_MODE": "loop"}
	cfg.TimeoutMs = 350
	server := newWasmTestServer(t, cfg, nil)

	// Act
	start := time.Now()
	rec := invokeWasm(t, server, cfg, http.MethodGet, "/loop", "", nil)
	elapsed := time.Since(start)

	// Assert
	if rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("status = %d, want 504 (%s)", rec.Code, rec.Body.String())
	}
	if elapsed > 4*time.Second {
		t.Fatalf("timeout took too long: %s", elapsed)
	}
}

func TestWasmMemoryLimit(t *testing.T) {
	// Arrange
	cfg := baseWasmConfig()
	cfg.Env = map[string]string{"GUEST_MODE": "oom"}
	cfg.MemoryLimitBytes = 16 << 20
	cfg.TimeoutMs = 4000
	server := newWasmTestServer(t, cfg, nil)

	// Act
	rec := invokeWasm(t, server, cfg, http.MethodGet, "/oom", "", nil)

	// Assert
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502 (%s)", rec.Code, rec.Body.String())
	}
}

func TestWasmMemoryPages(t *testing.T) {
	cases := []struct {
		limit int64
		want  uint32
	}{
		{limit: 1, want: 16},
		{limit: 1 << 20, want: 16},
		{limit: 16 << 20, want: 256},
		{limit: 256 << 20, want: 4096},
		{limit: 1 << 30, want: 4096},
		{limit: 0, want: 4096},
		{limit: -1, want: 4096},
	}
	for _, tc := range cases {
		if got := wasmMemoryPages(tc.limit); got != tc.want {
			t.Errorf("wasmMemoryPages(%d) = %d, want %d", tc.limit, got, tc.want)
		}
	}
}
