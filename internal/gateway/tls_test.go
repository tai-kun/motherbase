package gateway

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caddyserver/certmagic"
)

func generateTestCertificate(t *testing.T) (certFile, keyFile string, roots *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "localhost"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{"localhost"},
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("CreateCertificate: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("MarshalECPrivateKey: %v", err)
	}
	dir := t.TempDir()
	certFile = filepath.Join(dir, "cert.pem")
	keyFile = filepath.Join(dir, "key.pem")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatalf("write cert: %v", err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	roots = x509.NewCertPool()
	roots.AppendCertsFromPEM(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	return certFile, keyFile, roots
}

func startInjectedServer(t *testing.T, opts ServerOptions) (addr string, cancel context.CancelFunc, serveErr <-chan error) { //nolint:gocritic // test helper mirrors public ServerOptions API
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	addr = listener.Addr().String()
	if opts.Addr == "" {
		opts.Addr = addr
	}
	ctx, cancel := context.WithCancel(context.Background())
	opts.Listen = func(network, address string) (net.Listener, error) {
		if network != "tcp" {
			return nil, errors.New("unexpected network")
		}
		if address != opts.Addr {
			return nil, errors.New("unexpected address")
		}
		return listener, nil
	}
	if opts.Logger == nil {
		opts.Logger = discardLogger()
	}
	errCh := make(chan error, 1)
	go func() {
		errCh <- Serve(ctx, opts)
	}()
	return addr, cancel, errCh
}

func waitServe(t *testing.T, errCh <-chan error) error {
	t.Helper()
	select {
	case err := <-errCh:
		return err
	case <-time.After(3 * time.Second):
		t.Fatal("Serve did not return")
		return nil
	}
}

func TestServeOffAndGracefulShutdown(t *testing.T) {
	t.Parallel()

	// Arrange
	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseHandler := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseHandler()

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/block" {
			close(started)
			<-release
			_, _ = w.Write([]byte("done"))
			return
		}
		if r.TLS != nil {
			t.Error("plain server received TLS request")
		}
		_, _ = w.Write([]byte("off"))
	})
	addr, cancel, serveErr := startInjectedServer(t, ServerOptions{Handler: handler})
	client := &http.Client{Timeout: 3 * time.Second}
	t.Cleanup(client.CloseIdleConnections)

	// Act plain request
	resp, err := client.Get("http://" + addr + "/hello")
	if err != nil {
		t.Fatalf("GET /hello: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("read /hello: %v", err)
	}

	// Assert plain response
	if resp.StatusCode != http.StatusOK || string(body) != "off" {
		t.Fatalf("/hello response = %d %q", resp.StatusCode, string(body))
	}

	// Arrange in-flight request
	type responseResult struct {
		status int
		body   string
		err    error
	}
	resultCh := make(chan responseResult, 1)
	go func() {
		blockResp, getErr := client.Get("http://" + addr + "/block")
		if getErr != nil {
			resultCh <- responseResult{err: getErr}
			return
		}
		defer blockResp.Body.Close()
		blockBody, readErr := io.ReadAll(blockResp.Body)
		resultCh <- responseResult{status: blockResp.StatusCode, body: string(blockBody), err: readErr}
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("blocking request did not reach handler")
	}

	// Act cancel while request is in flight
	cancel()
	select {
	case err := <-serveErr:
		t.Fatalf("Serve returned before in-flight request completed: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	releaseHandler()

	// Assert in-flight request completes and Serve returns nil
	select {
	case result := <-resultCh:
		if result.err != nil || result.status != http.StatusOK || result.body != "done" {
			t.Fatalf("in-flight result = %+v", result)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight request did not complete")
	}
	if err := waitServe(t, serveErr); err != nil {
		t.Fatalf("Serve() error = %v, want nil", err)
	}
}

func TestServeCustomTLS(t *testing.T) {
	t.Parallel()

	// Arrange
	certFile, keyFile, roots := generateTestCertificate(t)
	var sawTLS atomic.Bool
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS != nil {
			sawTLS.Store(true)
		}
		_, _ = w.Write([]byte("tls"))
	})
	addr, cancel, serveErr := startInjectedServer(t, ServerOptions{
		Handler: handler,
		TLS: TLSConfig{
			Mode:     "custom",
			CertFile: certFile,
			KeyFile:  keyFile,
		},
	})
	transport := &http.Transport{TLSClientConfig: &tls.Config{
		RootCAs:    roots,
		MinVersion: tls.VersionTLS12,
	}}
	client := &http.Client{Timeout: 3 * time.Second, Transport: transport}
	t.Cleanup(transport.CloseIdleConnections)

	// Act
	resp, err := client.Get("https://" + addr + "/secure")
	if err != nil {
		cancel()
		t.Fatalf("GET https: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		cancel()
		t.Fatalf("read body: %v", err)
	}
	cancel()
	serveDone := waitServe(t, serveErr)

	// Assert
	if resp.StatusCode != http.StatusOK || string(body) != "tls" || resp.TLS == nil {
		t.Fatalf("TLS response = %d %q tls=%v", resp.StatusCode, string(body), resp.TLS)
	}
	if !sawTLS.Load() {
		t.Fatal("handler did not observe r.TLS")
	}
	if serveDone != nil {
		t.Fatalf("Serve() error = %v, want nil", serveDone)
	}
}

func TestServeValidationAndListenError(t *testing.T) {
	t.Parallel()

	// Arrange
	certFile, keyFile, _ := generateTestCertificate(t)
	cases := []struct {
		name      string
		opts      ServerOptions
		wantError string
	}{
		{
			name:      "unsupported tls mode",
			opts:      ServerOptions{Addr: "127.0.0.1:0", TLS: TLSConfig{Mode: "bogus"}},
			wantError: "unsupported tls mode",
		},
		{
			name:      "custom missing cert",
			opts:      ServerOptions{Addr: "127.0.0.1:0", TLS: TLSConfig{Mode: "custom", KeyFile: keyFile}},
			wantError: "cert file is required",
		},
		{
			name:      "custom missing key",
			opts:      ServerOptions{Addr: "127.0.0.1:0", TLS: TLSConfig{Mode: "custom", CertFile: certFile}},
			wantError: "key file is required",
		},
		{
			name:      "custom load failure",
			opts:      ServerOptions{Addr: "127.0.0.1:0", TLS: TLSConfig{Mode: "custom", CertFile: "/missing/cert.pem", KeyFile: "/missing/key.pem"}},
			wantError: "load tls certificate",
		},
		{
			name:      "acme missing email",
			opts:      ServerOptions{Addr: "127.0.0.1:0", TLS: TLSConfig{Mode: "acme", Domains: []string{"app.example.com"}}},
			wantError: "acme email is required",
		},
		{
			name:      "acme missing domains",
			opts:      ServerOptions{Addr: "127.0.0.1:0", TLS: TLSConfig{Mode: "acme", Email: "ops@example.com"}},
			wantError: "acme domain is required",
		},
		{
			name:      "acme invalid domain",
			opts:      ServerOptions{Addr: "127.0.0.1:0", TLS: TLSConfig{Mode: "acme", Email: "ops@example.com", Domains: []string{"bad domain"}}},
			wantError: "invalid acme domain",
		},
		{
			name:      "missing address",
			opts:      ServerOptions{TLS: TLSConfig{Mode: "off"}},
			wantError: "listen address is required",
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			var listenCalled atomic.Bool
			tt.opts.Logger = discardLogger()
			tt.opts.Listen = func(string, string) (net.Listener, error) {
				listenCalled.Store(true)
				return nil, errors.New("should not listen")
			}

			// Act
			err := Serve(context.Background(), tt.opts)

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.wantError) {
				t.Fatalf("Serve() error = %v, want substring %q", err, tt.wantError)
			}
			if listenCalled.Load() {
				t.Fatal("Listen called despite validation failure")
			}
		})
	}

	// Arrange listen failure
	bindErr := errors.New("bind failed")
	opts := ServerOptions{
		Addr:   "127.0.0.1:0",
		Logger: discardLogger(),
		Listen: func(string, string) (net.Listener, error) {
			return nil, bindErr
		},
	}

	// Act
	err := Serve(context.Background(), opts)

	// Assert
	if !errors.Is(err, bindErr) {
		t.Fatalf("Serve() error = %v, want wrapped bind error", err)
	}
}

func TestACMEConfigValidationAndConstruction(t *testing.T) {
	t.Parallel()

	// Arrange
	logger := discardLogger()
	invalid := []struct {
		name string
		cfg  TLSConfig
	}{
		{name: "empty", cfg: TLSConfig{}},
		{name: "missing email", cfg: TLSConfig{Domains: []string{"app.example.com"}}},
		{name: "whitespace email", cfg: TLSConfig{Email: "   ", Domains: []string{"app.example.com"}}},
		{name: "missing domains", cfg: TLSConfig{Email: "ops@example.com"}},
		{name: "empty domain", cfg: TLSConfig{Email: "ops@example.com", Domains: []string{""}}},
		{name: "domain whitespace", cfg: TLSConfig{Email: "ops@example.com", Domains: []string{"bad domain"}}},
	}
	for _, tt := range invalid {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			runtime, err := newACMERuntime(&tt.cfg, logger)

			// Assert
			if err == nil || runtime != nil {
				t.Fatalf("newACMERuntime() = (%v, %v), want (nil, error)", runtime, err)
			}
		})
	}

	// Arrange valid non-network construction
	valid := TLSConfig{
		Mode:       "acme",
		Email:      "ops@example.com",
		Domains:    []string{"app.example.com", "www.example.com"},
		StorageDir: t.TempDir(),
	}

	// Act
	runtime, err := newACMERuntime(&valid, logger)

	// Assert
	if err != nil || runtime == nil {
		t.Fatalf("newACMERuntime(valid) = (%v, %v)", runtime, err)
	}
	t.Cleanup(runtime.cache.Stop)
	if runtime.tlsConfig == nil || runtime.tlsConfig.GetCertificate == nil {
		t.Fatalf("acme runtime tls config not fully constructed: %+v", runtime)
	}
	if runtime.tlsConfig.MinVersion < tls.VersionTLS12 {
		t.Fatalf("acme MinVersion = %x, want >= TLS 1.2", runtime.tlsConfig.MinVersion)
	}
	for _, proto := range []string{"h2", "http/1.1", "acme-tls/1"} {
		found := false
		for _, candidate := range runtime.tlsConfig.NextProtos {
			if candidate == proto {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("acme NextProtos = %v, missing %q", runtime.tlsConfig.NextProtos, proto)
		}
	}
	if runtime.magic == nil || len(runtime.magic.Issuers) != 1 {
		t.Fatalf("acme runtime issuers = %+v, want 1", runtime)
	}
	issuer, ok := runtime.magic.Issuers[0].(*certmagic.ACMEIssuer)
	if !ok {
		t.Fatalf("acme issuer type = %T", runtime.magic.Issuers[0])
	}
	if !issuer.Agreed || issuer.Email != valid.Email {
		t.Fatalf("acme issuer Agreed=%v Email=%q", issuer.Agreed, issuer.Email)
	}
	storage, ok := runtime.magic.Storage.(*certmagic.FileStorage)
	if !ok || storage.Path != valid.StorageDir {
		t.Fatalf("acme storage = %#v, want FileStorage at %q", runtime.magic.Storage, valid.StorageDir)
	}
}

func TestServeCustomTimeoutsAndHeaderLimit(t *testing.T) {
	t.Parallel()

	// Arrange
	bodyErrCh := make(chan error, 1)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			_, err := io.Copy(io.Discard, r.Body)
			bodyErrCh <- err
			return
		}
		_, _ = w.Write([]byte("ok"))
	})
	addr, cancel, serveErr := startInjectedServer(t, ServerOptions{
		Handler:           handler,
		ReadTimeout:       50 * time.Millisecond,
		ReadHeaderTimeout: time.Second,
		MaxHeaderBytes:    1024,
	})
	defer cancel()

	// Act oversized headers rejected
	conn, err := netDial(addr)
	if err != nil {
		cancel()
		t.Fatalf("dial: %v", err)
	}
	_, _ = io.WriteString(conn, "GET / HTTP/1.1\r\nHost: x\r\nX-Big: "+strings.Repeat("a", 16384)+"\r\n\r\n")
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	buf := make([]byte, 256)
	n, _ := conn.Read(buf)
	_ = conn.Close()
	if !bytes.Contains(buf[:n], []byte("431")) {
		cancel()
		t.Fatalf("oversized header response = %q, want 431", string(buf[:n]))
	}

	// Act read timeout closes slow body connection
	conn, err = netDial(addr)
	if err != nil {
		cancel()
		t.Fatalf("dial slow body: %v", err)
	}
	start := time.Now()
	_, _ = io.WriteString(conn, "POST / HTTP/1.1\r\nHost: x\r\nContent-Length: 10\r\n\r\n")
	select {
	case err := <-bodyErrCh:
		if err == nil {
			_ = conn.Close()
			cancel()
			t.Fatal("slow body read succeeded, want timeout error")
		}
		if elapsed := time.Since(start); elapsed > time.Second {
			_ = conn.Close()
			cancel()
			t.Fatalf("slow body timeout took %v", elapsed)
		}
	case <-time.After(2 * time.Second):
		_ = conn.Close()
		cancel()
		t.Fatal("slow body was not closed by ReadTimeout")
	}
	_ = conn.Close()
	cancel()
	if err := waitServe(t, serveErr); err != nil {
		t.Fatalf("Serve() error = %v", err)
	}
}

func netDial(addr string) (net.Conn, error) {
	return net.DialTimeout("tcp", addr, time.Second)
}

func TestServeCustomTLSReloadsCertificates(t *testing.T) {
	t.Parallel()

	// Arrange cert paths
	firstCert, firstKey, _ := generateTestCertificate(t)
	secondCert, secondKey, _ := generateTestCertificate(t)
	certPEM, err := os.ReadFile(firstCert)
	if err != nil {
		t.Fatalf("read first cert: %v", err)
	}
	keyPEM, err := os.ReadFile(firstKey)
	if err != nil {
		t.Fatalf("read first key: %v", err)
	}
	dir := t.TempDir()
	certPath := filepath.Join(dir, "cert.pem")
	keyPath := filepath.Join(dir, "key.pem")
	if err := os.WriteFile(certPath, certPEM, 0o600); err != nil {
		t.Fatalf("write cert: %v", err)
	}
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}

	var cfgMu sync.Mutex
	current := TLSConfig{Mode: "custom", CertFile: certPath, KeyFile: keyPath}
	var tlsCfg atomic.Pointer[TLSConfig]
	tlsCfg.Store(&current)
	addr, cancel, serveErr := startInjectedServer(t, ServerOptions{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("ok"))
		}),
		TLSConfigFunc: func() TLSConfig {
			cfgMu.Lock()
			defer cfgMu.Unlock()
			return *tlsCfg.Load()
		},
	})
	defer cancel()

	clientTLS := &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12} //nolint:gosec // Test compares peer certificate directly.

	// Act first connection
	firstRaw := peerCertificate(t, addr, clientTLS)

	// Act overwrite certificate files and reconnect
	secondCertPEM, err := os.ReadFile(secondCert)
	if err != nil {
		t.Fatalf("read second cert: %v", err)
	}
	secondKeyPEM, err := os.ReadFile(secondKey)
	if err != nil {
		t.Fatalf("read second key: %v", err)
	}
	if err := os.WriteFile(certPath, secondCertPEM, 0o600); err != nil {
		t.Fatalf("overwrite cert: %v", err)
	}
	if err := os.WriteFile(keyPath, secondKeyPEM, 0o600); err != nil {
		t.Fatalf("overwrite key: %v", err)
	}
	reloadedRaw := peerCertificate(t, addr, clientTLS)
	if bytes.Equal(firstRaw, reloadedRaw) {
		cancel()
		t.Fatal("custom certificate was not reloaded from disk")
	}

	// Act switch paths through TLSConfigFunc
	switchedPEM, err := os.ReadFile(firstCert)
	if err != nil {
		t.Fatalf("read switched cert: %v", err)
	}
	switchedKeyPEM, err := os.ReadFile(firstKey)
	if err != nil {
		t.Fatalf("read switched key: %v", err)
	}
	switchedCertPath := filepath.Join(dir, "switched-cert.pem")
	switchedKeyPath := filepath.Join(dir, "switched-key.pem")
	if err := os.WriteFile(switchedCertPath, switchedPEM, 0o600); err != nil {
		t.Fatalf("write switched cert: %v", err)
	}
	if err := os.WriteFile(switchedKeyPath, switchedKeyPEM, 0o600); err != nil {
		t.Fatalf("write switched key: %v", err)
	}
	cfgMu.Lock()
	tlsCfg.Store(&TLSConfig{Mode: "custom", CertFile: switchedCertPath, KeyFile: switchedKeyPath})
	cfgMu.Unlock()
	switchedRaw := peerCertificate(t, addr, clientTLS)
	if bytes.Equal(switchedRaw, reloadedRaw) || !bytes.Equal(switchedRaw, firstRaw) {
		cancel()
		t.Fatal("TLSConfigFunc certificate switch was not reflected")
	}

	cancel()
	if err := waitServe(t, serveErr); err != nil {
		t.Fatalf("Serve() error = %v", err)
	}
}

func peerCertificate(t *testing.T, addr string, config *tls.Config) []byte {
	t.Helper()
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: time.Second}, "tcp", addr, config.Clone())
	if err != nil {
		t.Fatalf("tls dial: %v", err)
	}
	defer func() {
		_ = conn.Close()
	}()
	state := conn.ConnectionState()
	if len(state.PeerCertificates) == 0 {
		t.Fatal("no peer certificate")
	}
	return state.PeerCertificates[0].Raw
}
