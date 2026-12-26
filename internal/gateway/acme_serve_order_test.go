package gateway

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/caddyserver/certmagic"
)

// Contract: gateway.Serve must mount the ACME HTTP-01 challenge handler and
// start accepting connections BEFORE the ACME order runs, so health probes
// and challenges reach the gateway while the first issuance is pending, and
// an order failure must shut the gateway down with an explicit error instead
// of being swallowed.

const acmeOrderTestEmail = "ops@example.com"

// acmeOrderFakeCA runs a CA endpoint that holds every request for delay and
// then answers with an error, so ManageSync blocks while the gateway is
// already serving and afterwards fails deterministically without touching
// any real ACME infrastructure.
func acmeOrderFakeCA(t *testing.T, delay time.Duration) *httptest.Server {
	t.Helper()
	ca := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(delay)
		http.Error(w, "acme order test CA is unavailable", http.StatusServiceUnavailable)
	}))
	t.Cleanup(ca.Close)
	return ca
}

func acmeOrderUseTestCA(t *testing.T, caURL string) {
	t.Helper()
	prevCA := certmagic.DefaultACME.CA
	prevTestCA := certmagic.DefaultACME.TestCA
	certmagic.DefaultACME.CA = caURL
	certmagic.DefaultACME.TestCA = caURL
	t.Cleanup(func() {
		certmagic.DefaultACME.CA = prevCA
		certmagic.DefaultACME.TestCA = prevTestCA
	})
}

func acmeOrderServe(t *testing.T, orderDelay time.Duration) (serveErrCh <-chan error, address string) {
	t.Helper()
	acmeOrderUseTestCA(t, acmeOrderFakeCA(t, orderDelay).URL)
	// Empty proxy settings keep the loopback ACME calls direct; a host proxy
	// would otherwise intercept the fake CA requests.
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("HTTPS_PROXY", "")

	listenerCh := make(chan net.Listener, 1)
	opts := ServerOptions{
		Addr: "127.0.0.1:0",
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("gateway-serving"))
		}),
		TLS: TLSConfig{
			Mode:       "acme",
			Email:      acmeOrderTestEmail,
			Domains:    []string{"app.example.com"},
			StorageDir: t.TempDir(),
		},
		Listen: func(network, bindAddress string) (net.Listener, error) {
			listener, err := net.Listen(network, bindAddress)
			if err == nil {
				listenerCh <- listener
			}
			return listener, err
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	serveCh := make(chan error, 1)
	servedDone := make(chan struct{})
	go func() {
		err := Serve(ctx, opts)
		select {
		case serveCh <- err:
		default:
		}
		close(servedDone)
	}()
	t.Cleanup(func() {
		select {
		case <-servedDone:
		case <-time.After(15 * time.Second):
			t.Error("gateway.Serve did not return before test cleanup finished")
		}
	})
	select {
	case listener := <-listenerCh:
		return serveCh, listener.Addr().String()
	case <-time.After(3 * time.Second):
		t.Fatal("gateway.Serve did not bind a listener")
		return nil, ""
	}
}

func TestServeACMEGatewayServesWhileOrderPending(t *testing.T) {
	// Arrange
	serveErrCh, address := acmeOrderServe(t, 1*time.Second)
	client := &http.Client{Timeout: 500 * time.Millisecond}

	// Act
	// Poll instead of sleeping so the assertion is deterministic and stays
	// inside the pending-order window.
	deadline := time.Now().Add(800 * time.Millisecond)
	status := 0
	var body []byte
	for time.Now().Before(deadline) {
		resp, err := client.Get("http://" + address + "/healthz")
		if err == nil {
			status = resp.StatusCode
			body, _ = io.ReadAll(io.LimitReader(resp.Body, 256))
			_ = resp.Body.Close()
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Assert
	if status != http.StatusOK {
		t.Fatalf("gateway returned no HTTP response while the ACME order was pending (last status %d, body %q); Serve must start accepting connections before ManageSync blocks the order", status, body)
	}
	if !strings.Contains(string(body), "gateway-serving") {
		t.Fatalf("gateway response body = %q, want the gateway handler response", body)
	}
	select {
	case err := <-serveErrCh:
		if err == nil {
			t.Fatal("gateway.Serve returned nil after the ACME order failed; the failure must be reported")
		}
		if !strings.Contains(err.Error(), "acme certificate management") {
			t.Fatalf("Serve error = %v, want the ACME order failure", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("gateway.Serve did not return after the fake CA answered")
	}
}

func TestServeACMEOrderFailureFailsClosed(t *testing.T) {
	// Arrange
	serveErrCh, address := acmeOrderServe(t, 300*time.Millisecond)

	// Act
	select {
	case err := <-serveErrCh:
		// Assert
		if err == nil {
			t.Fatal("gateway.Serve returned nil after the ACME order failed; the failure must not be swallowed")
		}
		if !strings.Contains(err.Error(), "acme certificate management") {
			t.Fatalf("Serve error = %v, want the ACME order failure", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("gateway.Serve did not return after the ACME order failure")
	}

	// The graceful shutdown must stop the listener so no connections are
	// served by a gateway whose certificates cannot be issued.
	refused := false
	for attempt := 0; attempt < 20; attempt++ {
		conn, dialErr := net.DialTimeout("tcp", address, 500*time.Millisecond)
		if dialErr != nil {
			refused = true
			break
		}
		_ = conn.Close()
		time.Sleep(50 * time.Millisecond)
	}
	if !refused {
		t.Fatalf("gateway listener at %s still accepts connections after Serve returned; the shutdown after the ACME order failure did not complete", address)
	}
}
