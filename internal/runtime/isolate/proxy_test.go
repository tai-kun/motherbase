package isolate

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tai-kun/motherbase/internal/runtime/protocol"
)

func TestCapnpQuote(t *testing.T) {
	cases := []struct {
		input string
		want  string
	}{
		{input: "plain", want: `"plain"`},
		{input: "a\"b\\c", want: `"a\"b\\c"`},
		{input: "line1\nline2\r\t", want: `"line1\nline2\r\t"`},
		{input: "ctrl\x01\x1f\x7f", want: `"ctrl\x01\x1f\x7f"`},
		{input: "日本語", want: `"日本語"`},
		{input: string([]byte{'a', 0xff, 'b'}), want: `"a\xffb"`},
	}
	for _, tc := range cases {
		if got := capnpQuote(tc.input); got != tc.want {
			t.Errorf("capnpQuote(%q) = %s, want %s", tc.input, got, tc.want)
		}
	}
}

func TestBuildWorkerdConfig(t *testing.T) {
	// Arrange
	cfg := &protocol.IsolateRuntimeConfig{
		Workload: "js app",
		Env: map[string]string{
			"A": "line1\nline2",
			"B": "quote\"slash\\",
		},
		Secrets:      map[string]string{"C": "secret-value"},
		BindingNames: []string{"DB", "A_B"},
	}

	// Act
	config := buildWorkerdConfig(cfg, "nonce123", 1234, 5678)

	// Assert
	expected := `using Workerd = import "/workerd/workerd.capnp";
const config :Workerd.Config = (
  services = [
    (name = "main", worker = (
      modules = [(name = "worker.js", esModule = embed "worker.js")],
      compatibilityDate = "2026-12-17",
      bindings = [
        (name = "A", text = "line1\nline2"),
        (name = "B", text = "quote\"slash\\"),
        (name = "C", text = "secret-value"),
        (name = "MOTHERBASE_BINDING_A_B", text = "http://127.0.0.1:1234/bindings/nonce123/A_B"),
        (name = "MOTHERBASE_BINDING_DB", text = "http://127.0.0.1:1234/bindings/nonce123/DB"),
        (name = "MOTHERBASE_WORKLOAD", text = "js app"),
      ],
      globalOutbound = "bindingsProxy")),
    (name = "bindingsProxy", external = (address = "127.0.0.1:1234", http = ())),
  ],
  sockets = [
    (name = "http", address = "127.0.0.1:5678", http = (), service = "main"),
  ]);
`
	if config != expected {
		t.Fatalf("unexpected config:\n--- got ---\n%s\n--- want ---\n%s", config, expected)
	}
}

func TestBindingProxyForwardingAndRefresh(t *testing.T) {
	// Arrange
	var controlCalls atomic.Int32
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPost || r.URL.Path != "/motherbase.v1.SQLiteService/Query" || r.URL.RawQuery != "x=1&y=2" {
			t.Errorf("unexpected gateway request: %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
		}
		if string(body) != `{"query":"select 1"}` {
			t.Errorf("gateway body = %q", body)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer refreshed-token" {
			t.Errorf("gateway Authorization = %q, want Bearer refreshed-token", got)
		}
		if got := r.Header.Get("X-Custom"); got != "value" {
			t.Errorf("gateway X-Custom = %q", got)
		}
		if got := r.Header.Get("X-MotherBase-Workload"); got != "" {
			t.Errorf("gateway leaked X-MotherBase header %q", got)
		}
		if got := r.Header.Get("X-Remove"); got != "" {
			t.Errorf("gateway leaked Connection-listed header %q", got)
		}
		if got := r.Header.Get("Content-Type"); got != "application/json" {
			t.Errorf("gateway Content-Type = %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Upstream", "yes")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(gateway.Close)

	initialExpiry := time.Now().Add(10 * time.Second).UTC().Format(time.RFC3339)
	refreshedExpiry := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(protocol.InternalSecretHeader) != "secret" {
			t.Errorf("missing internal secret header")
		}
		controlCalls.Add(1)
		writeConfig(w, protocol.IsolateRuntimeConfig{
			Workload:            "app",
			Runtime:             "js-isolate",
			ArtifactDigest:      "d1",
			ArtifactRelPath:     "worker.js",
			GatewayURL:          gateway.URL,
			CapabilityToken:     "refreshed-token",
			CapabilityExpiresAt: refreshedExpiry,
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
		CapabilityExpiresAt: initialExpiry,
		BindingNames:        []string{"DB"},
	})
	nonce, err := server.registerSession(session)
	if err != nil {
		t.Fatalf("registerSession: %v", err)
	}
	t.Cleanup(func() { server.unregisterSession(nonce) })
	client := &http.Client{Timeout: 3 * time.Second}

	// Act
	req, err := http.NewRequest(http.MethodPost,
		fmt.Sprintf("http://127.0.0.1:%d/bindings/%s/DB/motherbase.v1.SQLiteService/Query?x=1&y=2", server.proxyPort, nonce),
		strings.NewReader(`{"query":"select 1"}`))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer client-token")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Custom", "value")
	req.Header.Set("X-MotherBase-Workload", "spoof")
	req.Header.Set("Connection", "X-Remove")
	req.Header.Set("X-Remove", "drop-me")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("proxy request: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)

	// Assert
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if string(body) != `{"ok":true}` {
		t.Fatalf("body = %q", body)
	}
	if resp.Header.Get("X-Upstream") != "yes" {
		t.Fatalf("response header not forwarded")
	}
	if controlCalls.Load() != 1 {
		t.Fatalf("control calls = %d, want 1 after refresh", controlCalls.Load())
	}

	// Act again using the MOTHERBASE_BINDING_* alias and verify token is reused.
	req2, err := http.NewRequest(http.MethodPost,
		fmt.Sprintf("http://127.0.0.1:%d/bindings/%s/MOTHERBASE_BINDING_DB/motherbase.v1.SQLiteService/Query?x=1&y=2", server.proxyPort, nonce),
		strings.NewReader(`{"query":"select 1"}`))
	if err != nil {
		t.Fatalf("new request 2: %v", err)
	}
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("X-Custom", "value")
	resp2, err := client.Do(req2)
	if err != nil {
		t.Fatalf("proxy request 2: %v", err)
	}
	defer resp2.Body.Close()
	_, _ = io.ReadAll(resp2.Body)
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("second status = %d", resp2.StatusCode)
	}
	if controlCalls.Load() != 1 {
		t.Fatalf("control calls = %d, want 1 (no repeat refresh)", controlCalls.Load())
	}
}

func assertProxyJSONError(t *testing.T, resp *http.Response, wantStatus int, wantError string) {
	t.Helper()
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != wantStatus {
		t.Fatalf("status = %d, want %d", resp.StatusCode, wantStatus)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Fatalf("Content-Type = %q, want application/json", ct)
	}
	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read error body: %v", err)
	}
	var body map[string]string
	if err := json.Unmarshal(bodyBytes, &body); err != nil {
		t.Fatalf("decode error body %q: %v", bodyBytes, err)
	}
	if body["error"] != wantError {
		t.Fatalf("error body = %v, want error %q", body, wantError)
	}
}

func TestBindingProxyNotFoundAndTokenFailures(t *testing.T) {
	t.Run("unknown binding and nonce", func(t *testing.T) {
		control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeConfig(w, protocol.IsolateRuntimeConfig{Workload: "app", ArtifactDigest: "d1", GatewayURL: "http://127.0.0.1:1", CapabilityToken: "t"})
		}))
		t.Cleanup(control.Close)
		server := newIsolateServer(t, control.URL, "secret", nil)
		client := &http.Client{Timeout: 2 * time.Second}
		resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/bindings/unknown/DB/x", server.proxyPort))
		if err != nil {
			t.Fatalf("request: %v", err)
		}
		assertProxyJSONError(t, resp, http.StatusNotFound, "not found")

		session := newBindingSession(server, &protocol.IsolateRuntimeConfig{Workload: "app", ArtifactDigest: "d1", GatewayURL: "http://127.0.0.1:1", CapabilityToken: "t", BindingNames: []string{"DB"}})
		nonce, err := server.registerSession(session)
		if err != nil {
			t.Fatalf("register: %v", err)
		}
		for _, tc := range []struct {
			target  string
			wantErr string
		}{
			{target: fmt.Sprintf("http://127.0.0.1:%d/bindings/%s/NOPE/x", server.proxyPort, nonce), wantErr: "unknown binding"},
			{target: fmt.Sprintf("http://127.0.0.1:%d/other", server.proxyPort), wantErr: "not found"},
		} {
			resp, err := client.Get(tc.target)
			if err != nil {
				t.Fatalf("request %s: %v", tc.target, err)
			}
			assertProxyJSONError(t, resp, http.StatusNotFound, tc.wantErr)
		}
	})

	t.Run("refresh failure uses existing token before expiry", func(t *testing.T) {
		var gatewayAuth atomic.Value
		gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gatewayAuth.Store(r.Header.Get("Authorization"))
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(gateway.Close)
		control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "refresh failed", http.StatusInternalServerError)
		}))
		t.Cleanup(control.Close)
		server := newIsolateServer(t, control.URL, "secret", nil)
		session := newBindingSession(server, &protocol.IsolateRuntimeConfig{
			Workload:            "app",
			ArtifactDigest:      "d1",
			GatewayURL:          gateway.URL,
			CapabilityToken:     "existing-token",
			CapabilityExpiresAt: time.Now().Add(15 * time.Second).UTC().Format(time.RFC3339),
			BindingNames:        []string{"DB"},
		})
		nonce, _ := server.registerSession(session)
		resp, err := (&http.Client{Timeout: 2 * time.Second}).Get(fmt.Sprintf("http://127.0.0.1:%d/bindings/%s/DB/x", server.proxyPort, nonce))
		if err != nil {
			t.Fatalf("request: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want 200", resp.StatusCode)
		}
		if got, _ := gatewayAuth.Load().(string); got != "Bearer existing-token" {
			t.Fatalf("gateway auth = %q", got)
		}
	})

	t.Run("missing token and failed refresh returns 401", func(t *testing.T) {
		var gatewayCalls atomic.Int32
		gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gatewayCalls.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(gateway.Close)
		control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "refresh failed", http.StatusInternalServerError)
		}))
		t.Cleanup(control.Close)
		server := newIsolateServer(t, control.URL, "secret", nil)
		session := newBindingSession(server, &protocol.IsolateRuntimeConfig{
			Workload:        "app",
			ArtifactDigest:  "d1",
			GatewayURL:      gateway.URL,
			BindingNames:    []string{"DB"},
			CapabilityToken: "",
		})
		nonce, _ := server.registerSession(session)
		resp, err := (&http.Client{Timeout: 2 * time.Second}).Get(fmt.Sprintf("http://127.0.0.1:%d/bindings/%s/DB/x", server.proxyPort, nonce))
		if err != nil {
			t.Fatalf("request: %v", err)
		}
		assertProxyJSONError(t, resp, http.StatusUnauthorized, "capability token unavailable")
		if gatewayCalls.Load() != 0 {
			t.Fatalf("gateway called %d times, want 0", gatewayCalls.Load())
		}
	})
}

func TestBindingSessionExpiredTokenForwardedForGateway401(t *testing.T) {
	var gatewayAuth atomic.Value
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gatewayAuth.Store(r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"expired"}`))
	}))
	t.Cleanup(gateway.Close)
	var calls sync.Mutex
	controlCalls := 0
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Lock()
		controlCalls++
		calls.Unlock()
		http.Error(w, "refresh failed", http.StatusInternalServerError)
	}))
	t.Cleanup(control.Close)
	server := newIsolateServer(t, control.URL, "secret", nil)
	session := newBindingSession(server, &protocol.IsolateRuntimeConfig{
		Workload:            "app",
		ArtifactDigest:      "d1",
		GatewayURL:          gateway.URL,
		CapabilityToken:     "expired-token",
		CapabilityExpiresAt: time.Now().Add(-time.Minute).UTC().Format(time.RFC3339),
		BindingNames:        []string{"DB"},
	})
	nonce, _ := server.registerSession(session)
	resp, err := (&http.Client{Timeout: 2 * time.Second}).Get(fmt.Sprintf("http://127.0.0.1:%d/bindings/%s/DB/x", server.proxyPort, nonce))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 through gateway", resp.StatusCode)
	}
	if got, _ := gatewayAuth.Load().(string); got != "Bearer expired-token" {
		t.Fatalf("gateway auth = %q, want expired token forwarded", got)
	}
	calls.Lock()
	defer calls.Unlock()
	if controlCalls != 1 {
		t.Fatalf("control calls = %d, want 1", controlCalls)
	}
}

func TestTokenForRequestRejectsEmptyWorkloadOrArtifactDigest(t *testing.T) {
	cases := []struct {
		name     string
		workload string
		digest   string
		token    string
		wantErr  bool
	}{
		{name: "empty workload", workload: "", digest: "sha256:abc", token: "tok-1", wantErr: true},
		{name: "empty digest", workload: "app", digest: "", token: "tok-1", wantErr: true},
		{name: "mismatched workload", workload: "other", digest: "sha256:abc", token: "tok-1", wantErr: true},
		{name: "mismatched digest", workload: "app", digest: "sha256:other", token: "tok-1", wantErr: true},
		{name: "matching workload and digest", workload: "app", digest: "sha256:abc", token: "tok-ok", wantErr: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				writeConfig(w, protocol.IsolateRuntimeConfig{
					Workload:            tc.workload,
					ArtifactDigest:      tc.digest,
					CapabilityToken:     tc.token,
					CapabilityExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
				})
			}))
			t.Cleanup(control.Close)

			server := newIsolateServer(t, control.URL, "secret", nil)
			session := newBindingSession(server, &protocol.IsolateRuntimeConfig{
				Workload:       "app",
				ArtifactDigest: "sha256:abc",
				BindingNames:   []string{"DB"},
			})

			// Act
			got, err := session.tokenForRequest(context.Background())

			// Assert
			if tc.wantErr {
				if err == nil {
					t.Fatalf("tokenForRequest() = %q, nil; want error", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("tokenForRequest() error = %v, want nil", err)
			}
			if got != tc.token {
				t.Fatalf("tokenForRequest() = %q, want %q", got, tc.token)
			}
		})
	}
}
