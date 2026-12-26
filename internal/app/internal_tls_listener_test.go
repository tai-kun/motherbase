package app

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func internalTLSListenerClient(t *testing.T, caPEM []byte) *http.Client {
	t.Helper()
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		t.Fatal("internal TLS listener test CA PEM contains no certificates")
	}
	return &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				RootCAs:    pool,
				ServerName: "motherbase-control",
				MinVersion: tls.VersionTLS12,
			},
		},
	}
}

func writeInternalTLSCertFiles(t *testing.T, dir string) (certPath, keyPath string, caPEM []byte) {
	t.Helper()
	caPub, caPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate test CA key: %v", err)
	}
	caTemplate := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "listener-test-ca"},
		NotBefore:             time.Now().Add(-time.Minute),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, caPub, caPriv)
	if err != nil {
		t.Fatalf("create test CA certificate: %v", err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatalf("parse test CA certificate: %v", err)
	}
	serverPub, serverPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate test server key: %v", err)
	}
	serverTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "motherbase-control"},
		NotBefore:    time.Now().Add(-time.Minute),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"motherbase-control", "localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	serverDER, err := x509.CreateCertificate(rand.Reader, serverTemplate, caCert, serverPub, caPriv)
	if err != nil {
		t.Fatalf("create test server certificate: %v", err)
	}
	serverKeyDER, err := x509.MarshalPKCS8PrivateKey(serverPriv)
	if err != nil {
		t.Fatalf("marshal test server key: %v", err)
	}
	certPath = filepath.Join(dir, "tls.crt")
	keyPath = filepath.Join(dir, "tls.key")
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: serverDER})
	certPEM = append(certPEM, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})...)
	if writeErr := os.WriteFile(certPath, certPEM, 0o600); writeErr != nil {
		t.Fatalf("write test server certificate: %v", writeErr)
	}
	if writeErr := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: serverKeyDER}), 0o600); writeErr != nil {
		t.Fatalf("write test server key: %v", writeErr)
	}
	return certPath, keyPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
}

func reserveInternalTLSPort(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve internal TLS test port: %v", err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatalf("close reserved port probe: %v", err)
	}
	return address
}

func TestInternalTLSListenerServesCertAndKey(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	certPath, keyPath, caPEM := writeInternalTLSCertFiles(t, dir)
	address := reserveInternalTLSPort(t)
	logger := newDiscardLogger()
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	// Act
	internalTLS, err := startInternalTLSListener(&ControlOptions{
		InternalTLSCert:   certPath,
		InternalTLSKey:    keyPath,
		InternalTLSListen: address,
	}, handler, logger)
	if err != nil {
		t.Fatalf("startInternalTLSListener() error = %v", err)
	}
	t.Cleanup(func() {
		if shutdownErr := internalTLS.shutdown(context.Background()); shutdownErr != nil {
			t.Errorf("internal TLS shutdown error = %v", shutdownErr)
		}
	})
	resp, err := internalTLSListenerClient(t, caPEM).Get("https://" + address + "/healthz")
	if err != nil {
		t.Fatalf("GET https listener error = %v", err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()

	// Assert
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("internal TLS listener status = %d, want 200", resp.StatusCode)
	}
	if resp.TLS == nil || len(resp.TLS.PeerCertificates) == 0 {
		t.Fatal("internal TLS listener did not present a certificate")
	}
	if got := resp.TLS.PeerCertificates[0].Subject.CommonName; got != "motherbase-control" {
		t.Fatalf("internal TLS listener certificate CN = %q, want motherbase-control", got)
	}
}

func TestInternalTLSListenerFailsClosedOnMissingMaterial(t *testing.T) {
	// Arrange
	logger := newDiscardLogger()

	// Act
	internalTLS, err := startInternalTLSListener(&ControlOptions{
		InternalTLSCert:   filepath.Join(t.TempDir(), "missing.crt"),
		InternalTLSKey:    filepath.Join(t.TempDir(), "missing.key"),
		InternalTLSListen: "127.0.0.1:0",
	}, http.NotFoundHandler(), logger)

	// Assert
	if err == nil {
		if shutdownErr := internalTLS.shutdown(context.Background()); shutdownErr != nil {
			t.Errorf("internal TLS shutdown error = %v", shutdownErr)
		}
		t.Fatal("startInternalTLSListener() succeeded with missing certificate material, want fail-closed error")
	}
}

func TestParseControlOptionsWithoutTLSKeepsPlaintextOnly(t *testing.T) {
	// Arrange
	env := map[string]string{
		"MOTHERBASE_INTERNAL_SECRET": "secret",
		"MOTHERBASE_BOOTSTRAP_TOKEN": "token",
	}

	// Act
	opts, err := ParseControlOptions([]string{"--data-dir", t.TempDir()}, getenvMap(env))
	if err != nil {
		t.Fatalf("ParseControlOptions() error = %v", err)
	}

	// Assert
	if opts.InternalTLSCert != "" || opts.InternalTLSKey != "" || opts.InternalTLSListen != "" {
		t.Fatalf("ParseControlOptions() without TLS material = %+v, want no internal TLS listener configured", opts)
	}
}

func TestParseControlOptionsInternalTLSRequiresBothCertAndKey(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	certPath, keyPath, _ := writeInternalTLSCertFiles(t, dir)
	env := map[string]string{
		"MOTHERBASE_INTERNAL_SECRET": "secret",
		"MOTHERBASE_BOOTSTRAP_TOKEN": "token",
	}

	// Act / Assert
	for _, tt := range []struct {
		name string
		args []string
	}{
		{name: "cert only", args: []string{"--internal-tls-cert", certPath}},
		{name: "key only", args: []string{"--internal-tls-key", keyPath}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseControlOptions(append([]string{"--data-dir", dir}, tt.args...), getenvMap(env))
			if err == nil {
				t.Fatalf("ParseControlOptions(%v) error = nil, want fail-closed error", tt.args)
			}
			if !containsBothCertAndKeyMessage(err) {
				t.Fatalf("ParseControlOptions(%v) error = %v, want both certificate and key requirement", tt.args, err)
			}
		})
	}

	// Both present parses and selects a TLS listen address.
	opts, err := ParseControlOptions([]string{
		"--data-dir", dir,
		"--internal-tls-cert", certPath,
		"--internal-tls-key", keyPath,
	}, getenvMap(env))
	if err != nil {
		t.Fatalf("ParseControlOptions(cert+key) error = %v", err)
	}
	if opts.InternalTLSListen == "" {
		t.Fatal("ParseControlOptions(cert+key) left InternalTLSListen empty")
	}
}

func containsBothCertAndKeyMessage(err error) bool {
	return err != nil && strings.Contains(err.Error(), "both certificate and key")
}

func newDiscardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}
