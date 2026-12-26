package gateway

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type capturedRequest struct {
	method      string
	host        string
	path        string
	escapedPath string
	rawQuery    string
	body        string
	header      http.Header
}

func TestExternalProxyForwarding(t *testing.T) {
	t.Parallel()

	// Arrange
	var mu sync.Mutex
	var captured capturedRequest
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		captured = capturedRequest{
			method:      r.Method,
			host:        r.Host,
			path:        r.URL.Path,
			escapedPath: r.URL.EscapedPath(),
			rawQuery:    r.URL.RawQuery,
			body:        string(body),
			header:      r.Header.Clone(),
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Upstream", "yes")
		w.Header().Set("X-Frame-Options", "ALLOWALL")
		w.Header().Set("Strict-Transport-Security", "max-age=1")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		w.Header().Add("Set-Cookie", "session=upstream-injected; Path=/")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"created":true}`))
	}))
	t.Cleanup(upstream.Close)

	provider := &routeProvider{match: func(host, method, path string) (Route, bool) {
		if host == "app.example.com" && method == http.MethodPost && path == "/items/a/b" {
			return Route{
				Workload:   "api",
				Visibility: "public",
				TargetURL:  upstream.URL + "/base?token=1",
				TargetHeaders: map[string]string{
					"X-Target":              "configured",
					"X-MotherBase-Workload": "runner-api",
				},
				Timeout: 2 * time.Second,
			}, true
		}
		return Route{}, false
	}}
	g := newTestGateway(t, Options{Routes: provider})
	settings := DefaultSecuritySettings()
	settings.CORS.AllowedOrigins = []string{"https://good.example"}
	updateSecurity(t, g, settings)

	// Act
	req := httpRequest(http.MethodPost, "http://app.example.com/items/a%2Fb?x=1&y=%2F", strings.NewReader("payload"))
	req.Host = "app.example.com"
	req.Header.Set("Authorization", "Bearer secret-token")
	req.Header.Set("Cookie", "session=secret")
	req.Header.Set("Content-Type", "text/plain")
	req.Header.Set("X-Custom", "kept")
	req.Header.Set("X-MotherBase-Workload", "spoof")
	req.Header.Set("X-MotherBase-Evil", "spoof")
	req.Header.Set("Connection", "X-Hop")
	req.Header.Set("X-Hop", "drop")
	req.Header.Set("Forwarded", "for=1.2.3.4")
	req.Header.Set("X-Forwarded-For", "1.2.3.4")
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("Origin", "https://evil.example")
	rec := serveRequest(g, req)

	// Assert response
	if rec.Code != http.StatusCreated || rec.Body.String() != `{"created":true}` {
		t.Fatalf("proxy response = %d %q", rec.Code, rec.Body.String())
	}
	requireHeader(t, rec.Header(), "X-Upstream", "yes")
	requireHeader(t, rec.Header(), "Content-Type", "application/json")
	requireHeader(t, rec.Header(), "X-Content-Type-Options", "nosniff")
	requireHeader(t, rec.Header(), "X-Frame-Options", "DENY")
	if values := rec.Header().Values("X-Frame-Options"); len(values) != 1 {
		t.Fatalf("X-Frame-Options values = %v, want single gateway value", values)
	}
	if got := rec.Header().Get("Strict-Transport-Security"); got != "" {
		t.Fatalf("Strict-Transport-Security on plain HTTP = %q, want empty", got)
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("upstream CORS leaked: %q", got)
	}
	if got := rec.Header().Get("Access-Control-Allow-Credentials"); got != "" {
		t.Fatalf("upstream CORS credentials leaked: %q", got)
	}
	if got := rec.Header().Values("Set-Cookie"); len(got) != 0 {
		t.Fatalf("upstream Set-Cookie leaked: %v", got)
	}
	if got := rec.Header().Get("Content-Security-Policy"); got != "" {
		t.Fatalf("management CSP leaked onto workload proxy response: %q", got)
	}

	// Assert upstream request capture
	mu.Lock()
	got := captured
	mu.Unlock()
	if got.method != http.MethodPost {
		t.Fatalf("upstream method = %q", got.method)
	}
	if got.host != strings.TrimPrefix(upstream.URL, "http://") {
		t.Fatalf("upstream Host = %q, want target host", got.host)
	}
	if got.path != "/base/items/a/b" {
		t.Fatalf("upstream path = %q, want /base/items/a/b", got.path)
	}
	if got.escapedPath != "/base/items/a%2Fb" {
		t.Fatalf("upstream escaped path = %q, want /base/items/a%%2Fb", got.escapedPath)
	}
	if got.rawQuery != "token=1&x=1&y=%2F" {
		t.Fatalf("upstream raw query = %q", got.rawQuery)
	}
	if got.body != "payload" {
		t.Fatalf("upstream body = %q", got.body)
	}
	if value := got.header.Get("Authorization"); value != "" {
		t.Fatalf("upstream Authorization = %q, want stripped", value)
	}
	if value := got.header.Get("Cookie"); value != "" {
		t.Fatalf("upstream Cookie = %q, want stripped", value)
	}
	if value := got.header.Get("X-MotherBase-Workload"); value != "runner-api" {
		t.Fatalf("upstream X-MotherBase-Workload = %q, want configured runner-api", value)
	}
	if value := got.header.Get("X-MotherBase-Evil"); value != "" {
		t.Fatalf("upstream X-MotherBase-Evil = %q, want stripped", value)
	}
	if value := got.header.Get("X-Custom"); value != "kept" {
		t.Fatalf("upstream X-Custom = %q", value)
	}
	if value := got.header.Get("X-Target"); value != "configured" {
		t.Fatalf("upstream X-Target = %q", value)
	}
	if value := got.header.Get("X-Hop"); value != "" {
		t.Fatalf("upstream X-Hop = %q, want stripped", value)
	}
	if value := got.header.Get("Forwarded"); value != "" {
		t.Fatalf("upstream Forwarded = %q, want stripped", value)
	}
	if values := got.header.Values("X-Forwarded-For"); len(values) != 1 || values[0] != "192.0.2.1" {
		t.Fatalf("upstream X-Forwarded-For = %v, want [192.0.2.1]", values)
	}
	requireHeader(t, got.header, "X-Forwarded-Proto", "http")
	requireHeader(t, got.header, "X-Forwarded-Host", "app.example.com")

	// Act second request with allowed origin
	req = httpRequest(http.MethodPost, "http://app.example.com/items/a%2Fb?x=1", strings.NewReader("payload"))
	req.Host = "app.example.com"
	req.Header.Set("Origin", "https://good.example")
	rec = serveRequest(g, req)

	// Assert gateway CORS wins over upstream CORS
	if rec.Code != http.StatusCreated {
		t.Fatalf("second proxy status = %d, want 201", rec.Code)
	}
	if values := rec.Header().Values("Access-Control-Allow-Origin"); len(values) != 1 || values[0] != "https://good.example" {
		t.Fatalf("Access-Control-Allow-Origin values = %v, want single gateway value", values)
	}
	if got := rec.Header().Get("Access-Control-Allow-Credentials"); got != "" {
		t.Fatalf("upstream Access-Control-Allow-Credentials leaked: %q", got)
	}
}

func TestProxyErrorsAndTimeout(t *testing.T) {
	t.Parallel()

	t.Run("invalid target", func(t *testing.T) {
		for _, target := range []string{"://bad", "ftp://example.com", "http://"} {
			// Arrange
			provider := &routeProvider{match: func(_, _, _ string) (Route, bool) {
				return Route{Workload: "api", Visibility: "public", TargetURL: target}, true
			}}
			g := newTestGateway(t, Options{Routes: provider})

			// Act
			rec := request(t, g, http.MethodGet, "http://app.example.com/x", nil, nil)

			// Assert
			requireJSONError(t, rec, http.StatusBadGateway, "bad gateway")
		}
	})

	t.Run("unreachable upstream", func(t *testing.T) {
		// Arrange
		closed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		target := closed.URL
		closed.Close()
		provider := &routeProvider{match: func(_, _, _ string) (Route, bool) {
			return Route{Workload: "api", Visibility: "public", TargetURL: target}, true
		}}
		g := newTestGateway(t, Options{Routes: provider})

		// Act
		rec := request(t, g, http.MethodGet, "http://app.example.com/x", nil, nil)

		// Assert
		requireJSONError(t, rec, http.StatusBadGateway, "bad gateway")
	})

	t.Run("timeout returns 504", func(t *testing.T) {
		// Arrange
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(500 * time.Millisecond):
				w.WriteHeader(http.StatusOK)
			}
		}))
		t.Cleanup(upstream.Close)
		provider := &routeProvider{match: func(_, _, _ string) (Route, bool) {
			return Route{Workload: "api", Visibility: "public", TargetURL: upstream.URL, Timeout: 30 * time.Millisecond}, true
		}}
		g := newTestGateway(t, Options{Routes: provider})

		// Act
		start := time.Now()
		rec := request(t, g, http.MethodGet, "http://app.example.com/slow", nil, nil)

		// Assert
		requireJSONError(t, rec, http.StatusGatewayTimeout, "gateway timeout")
		if elapsed := time.Since(start); elapsed > 400*time.Millisecond {
			t.Fatalf("timeout took %v, want ~30ms", elapsed)
		}
	})
}

func TestProxyStreamingResponse(t *testing.T) {
	t.Parallel()

	// Arrange
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "no flusher", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte("data: one\n\n"))
		flusher.Flush()
		<-release
		_, _ = w.Write([]byte("data: two\n\n"))
		flusher.Flush()
	}))
	t.Cleanup(upstream.Close)

	provider := &routeProvider{match: func(_, _, _ string) (Route, bool) {
		return Route{Workload: "api", Visibility: "public", TargetURL: upstream.URL}, true
	}}
	g := newTestGateway(t, Options{Routes: provider})
	server := httptest.NewServer(g)
	t.Cleanup(server.Close)

	// Act
	req, err := http.NewRequest(http.MethodGet, server.URL+"/stream", http.NoBody)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Host = "app.example.com"
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatalf("stream request: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stream status = %d, want 200", resp.StatusCode)
	}
	requireHeader(t, resp.Header, "Content-Type", "text/event-stream")

	reader := bufio.NewReader(resp.Body)
	type lineResult struct {
		line string
		err  error
	}
	firstLine := make(chan lineResult, 1)
	go func() {
		line, readErr := reader.ReadString('\n')
		firstLine <- lineResult{line: line, err: readErr}
	}()

	var first lineResult
	select {
	case first = <-firstLine:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("first streamed line was buffered")
	}
	close(release)
	if first.err != nil {
		t.Fatalf("read first line: %v", first.err)
	}
	if first.line != "data: one\n" {
		t.Fatalf("first line = %q", first.line)
	}
	rest, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read rest: %v", err)
	}
	if string(rest) != "\ndata: two\n\n" {
		t.Fatalf("rest of stream = %q", string(rest))
	}
}

func TestProxyWebSocketUpgrade(t *testing.T) {
	t.Parallel()

	// Arrange
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") != "testproto" {
			http.Error(w, "missing upgrade", http.StatusBadRequest)
			return
		}
		if r.Header.Get("Authorization") != "" {
			http.Error(w, "authorization leaked", http.StatusBadRequest)
			return
		}
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "no hijacker", http.StatusInternalServerError)
			return
		}
		conn, rw, err := hijacker.Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: testproto\r\n\r\n")
		if err := rw.Flush(); err != nil {
			return
		}
		buf := make([]byte, 4)
		if _, err := io.ReadFull(rw, buf); err != nil {
			return
		}
		_, _ = conn.Write([]byte("pong"))
	}))
	t.Cleanup(upstream.Close)

	provider := &routeProvider{match: func(_, _, _ string) (Route, bool) {
		return Route{Workload: "api", Visibility: "public", TargetURL: upstream.URL}, true
	}}
	g := newTestGateway(t, Options{Routes: provider})
	server := httptest.NewServer(g)
	t.Cleanup(server.Close)

	// Act
	conn, err := net.DialTimeout("tcp", strings.TrimPrefix(server.URL, "http://"), 2*time.Second)
	if err != nil {
		t.Fatalf("dial gateway: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	requestText := "GET /ws HTTP/1.1\r\nHost: app.example.com\r\nConnection: Upgrade\r\nUpgrade: testproto\r\nAuthorization: Bearer secret\r\n\r\n"
	if _, err := io.WriteString(conn, requestText); err != nil {
		t.Fatalf("write upgrade request: %v", err)
	}
	reader := bufio.NewReader(conn)
	statusLine, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read status: %v", err)
	}
	if !strings.Contains(statusLine, "101") {
		t.Fatalf("status line = %q, want 101", statusLine)
	}
	for {
		line, readErr := reader.ReadString('\n')
		if readErr != nil {
			t.Fatalf("read headers: %v", readErr)
		}
		if line == "\r\n" {
			break
		}
	}
	if _, err := io.WriteString(conn, "ping"); err != nil {
		t.Fatalf("write ping: %v", err)
	}
	reply := make([]byte, 4)
	if _, err := io.ReadFull(reader, reply); err != nil {
		t.Fatalf("read pong: %v", err)
	}

	// Assert
	if string(reply) != "pong" {
		t.Fatalf("upgrade reply = %q, want pong", string(reply))
	}
}
