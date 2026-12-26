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
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Spot audit D-8 contracts: the protocol sniffing listener must wrap TLS
// handshake bytes (first byte 0x16) in tls.Server, replay the already-read
// prefix byte to the handler without double consumption or loss, and abandon
// silent connections via the sniff deadline without hanging Accept.

const listenerTestRequest = "POST /echo HTTP/1.1\r\nHost: sniffer.test\r\nContent-Length: 5\r\n\r\nhello"

func listenerTestServerConfig(t *testing.T) *tls.Config {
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
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	dir := t.TempDir()
	certFile := filepath.Join(dir, "tls.crt")
	keyFile := filepath.Join(dir, "tls.key")
	if err := os.WriteFile(certFile, certPEM, 0o600); err != nil {
		t.Fatalf("write certificate: %v", err)
	}
	if err := os.WriteFile(keyFile, keyPEM, 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	certificate, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		t.Fatalf("LoadX509KeyPair: %v", err)
	}
	return &tls.Config{
		Certificates: []tls.Certificate{certificate},
		MinVersion:   tls.VersionTLS12,
	}
}

func listenerTestStart(t *testing.T, serverConfig *tls.Config) (sniffing net.Listener, address string) {
	t.Helper()
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = inner.Close() })
	listener := newHTTPOrTLSListener(inner, serverConfig)
	t.Cleanup(func() { _ = listener.Close() })
	return listener, inner.Addr().String()
}

func TestProtocolSniffListenerWrapsTLSHandshake(t *testing.T) {
	// Arrange
	sniffing, address := listenerTestStart(t, listenerTestServerConfig(t))
	type accepted struct {
		conn net.Conn
		err  error
	}
	acceptedCh := make(chan accepted, 1)
	go func() {
		conn, err := sniffing.Accept()
		acceptedCh <- accepted{conn: conn, err: err}
	}()
	clientDone := make(chan error, 1)
	go func() {
		clientConn, err := net.Dial("tcp", address)
		if err != nil {
			clientDone <- err
			return
		}
		defer func() { _ = clientConn.Close() }()
		client := tls.Client(clientConn, &tls.Config{InsecureSkipVerify: true, ServerName: "localhost", NextProtos: []string{"http/1.1"}}) //nolint:gosec // test-only self-signed server
		if err := client.HandshakeContext(context.Background()); err != nil {
			clientDone <- err
			return
		}
		if _, err := client.Write([]byte("ping")); err != nil {
			clientDone <- err
			return
		}
		pong := make([]byte, 4)
		if _, err := io.ReadFull(client, pong); err != nil {
			clientDone <- err
			return
		}
		if string(pong) != "pong" {
			clientDone <- fmt.Errorf("client read over TLS = %q, want pong", pong)
			return
		}
		clientDone <- nil
	}()

	// Act / Assert
	result := <-acceptedCh
	if result.err != nil {
		t.Fatalf("Accept() error = %v", result.err)
	}
	tlsConn, ok := result.conn.(*tls.Conn)
	if !ok {
		t.Fatalf("Accept() returned %T, want *tls.Conn for a 0x16 first byte", result.conn)
	}
	if err := tlsConn.HandshakeContext(context.Background()); err != nil {
		t.Fatalf("server TLS handshake: %v", err)
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(tlsConn, buf); err != nil {
		t.Fatalf("read over TLS: %v", err)
	}
	if string(buf) != "ping" {
		t.Fatalf("read over TLS = %q, want ping", buf)
	}
	if _, err := tlsConn.Write([]byte("pong")); err != nil {
		t.Fatalf("write over TLS: %v", err)
	}
	if err := <-clientDone; err != nil {
		t.Fatalf("client flow: %v", err)
	}
}

func TestProtocolSniffListenerReplaysPlaintextPrefix(t *testing.T) {
	// Arrange
	sniffing, address := listenerTestStart(t, nil)
	type accepted struct {
		conn net.Conn
		err  error
	}
	acceptedCh := make(chan accepted, 1)
	go func() {
		conn, err := sniffing.Accept()
		acceptedCh <- accepted{conn: conn, err: err}
	}()
	clientConn, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = clientConn.Close() }()

	// Act
	// Split the request so the sniffed prefix and the remainder arrive in
	// separate writes.
	if _, err := clientConn.Write([]byte("P")); err != nil {
		t.Fatalf("write prefix: %v", err)
	}
	if _, err := clientConn.Write([]byte(listenerTestRequest[1:])); err != nil {
		t.Fatalf("write remainder: %v", err)
	}

	// Assert
	result := <-acceptedCh
	if result.err != nil {
		t.Fatalf("Accept() error = %v", result.err)
	}
	if _, ok := result.conn.(*tls.Conn); ok {
		t.Fatalf("plaintext connection was wrapped in %T", result.conn)
	}
	replayed := make([]byte, len(listenerTestRequest))
	if _, err := io.ReadFull(result.conn, replayed); err != nil {
		t.Fatalf("read replayed request: %v", err)
	}
	if string(replayed) != listenerTestRequest {
		t.Fatalf("replayed request = %q, want %q (prefix must be replayed exactly once)", replayed, listenerTestRequest)
	}
	if _, err := clientConn.Write([]byte("more")); err != nil {
		t.Fatalf("write follow-up: %v", err)
	}
	followUp := make([]byte, 4)
	if _, err := io.ReadFull(result.conn, followUp); err != nil {
		t.Fatalf("read follow-up: %v", err)
	}
	if string(followUp) != "more" {
		t.Fatalf("follow-up = %q, want more (underlying stream must be intact after prefix replay)", followUp)
	}
}

func TestProtocolSniffListenerServesPlaintextAndTLS(t *testing.T) {
	// Arrange
	type echoRecord struct {
		path string
		body string
	}
	records := make(chan echoRecord, 2)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		records <- echoRecord{path: r.URL.Path, body: string(body)}
		_, _ = w.Write([]byte("served"))
	})
	serverConfig := listenerTestServerConfig(t)
	sniffing, address := listenerTestStart(t, serverConfig)
	httpServer := &http.Server{Handler: handler} //nolint:gosec // test-only server with no timeouts needed
	go func() { _ = httpServer.Serve(sniffing) }()
	t.Cleanup(func() { _ = httpServer.Close() })

	// Act / Assert
	payload := bytes.Repeat([]byte("payload-"), 1024) // 8 KiB body integrity check
	plaintextClient := &http.Client{Transport: &http.Transport{DialContext: (&net.Dialer{}).DialContext}}
	resp, err := plaintextClient.Post("http://"+address+"/plaintext", "application/octet-stream", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("plaintext POST: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read plaintext response: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "served" {
		t.Fatalf("plaintext response = %d %q", resp.StatusCode, body)
	}
	record := <-records
	if record.path != "/plaintext" || !bytes.Equal([]byte(record.body), payload) {
		t.Fatalf("plaintext handler received path=%q body-len=%d, want /plaintext with the full 8 KiB body (prefix replay must not lose or duplicate bytes)", record.path, len(record.body))
	}

	tlsClient := &http.Client{Transport: &http.Transport{DialContext: (&net.Dialer{}).DialContext, TLSClientConfig: &tls.Config{InsecureSkipVerify: true, ServerName: "localhost"}}} //nolint:gosec // test-only self-signed server
	tlsResp, err := tlsClient.Get("https://" + address + "/tls")
	if err != nil {
		t.Fatalf("TLS GET: %v", err)
	}
	tlsBody, err := io.ReadAll(tlsResp.Body)
	if err != nil {
		t.Fatalf("read TLS response: %v", err)
	}
	_ = tlsResp.Body.Close()
	if tlsResp.StatusCode != http.StatusOK || string(tlsBody) != "served" {
		t.Fatalf("TLS response = %d %q", tlsResp.StatusCode, tlsBody)
	}
	record = <-records
	if record.path != "/tls" || record.body != "" {
		t.Fatalf("TLS handler received path=%q body=%q, want /tls with an empty body", record.path, record.body)
	}
}

func TestProtocolSniffListenerSkipsClosedConnections(t *testing.T) {
	// Arrange
	sniffing, address := listenerTestStart(t, nil)
	type accepted struct {
		conn net.Conn
		err  error
	}
	acceptedCh := make(chan accepted, 1)
	go func() {
		conn, err := sniffing.Accept()
		acceptedCh <- accepted{conn: conn, err: err}
	}()

	// Act
	// A client that closes without sending anything must be discarded by the
	// sniffer without wedging Accept.
	aborted, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatalf("dial aborted client: %v", err)
	}
	if err := aborted.Close(); err != nil {
		t.Fatalf("close aborted client: %v", err)
	}
	time.Sleep(100 * time.Millisecond)
	validConn, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatalf("dial valid client: %v", err)
	}
	defer func() { _ = validConn.Close() }()
	if _, err := validConn.Write([]byte(listenerTestRequest)); err != nil {
		t.Fatalf("write request: %v", err)
	}

	// Assert
	result := <-acceptedCh
	if result.err != nil {
		t.Fatalf("Accept() error = %v", result.err)
	}
	replayed := make([]byte, len(listenerTestRequest))
	if _, err := io.ReadFull(result.conn, replayed); err != nil {
		t.Fatalf("read replayed request: %v", err)
	}
	if string(replayed) != listenerTestRequest {
		t.Fatalf("replayed request = %q, want %q", replayed, listenerTestRequest)
	}
}

func TestProtocolSniffListenerTimesOutSilentConnections(t *testing.T) {
	// Arrange
	sniffing, address := listenerTestStart(t, nil)
	type accepted struct {
		conn net.Conn
		err  error
	}
	acceptedCh := make(chan accepted, 1)
	started := time.Now()
	go func() {
		conn, err := sniffing.Accept()
		acceptedCh <- accepted{conn: conn, err: err}
	}()

	// Act
	silentConn, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatalf("dial silent client: %v", err)
	}
	defer func() { _ = silentConn.Close() }()
	time.Sleep(200 * time.Millisecond)
	validConn, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatalf("dial valid client: %v", err)
	}
	defer func() { _ = validConn.Close() }()
	if _, err := validConn.Write([]byte(listenerTestRequest)); err != nil {
		t.Fatalf("write request: %v", err)
	}

	// Assert
	result := <-acceptedCh
	elapsed := time.Since(started)
	if result.err != nil {
		t.Fatalf("Accept() error = %v", result.err)
	}
	if elapsed < 4*time.Second {
		t.Fatalf("Accept() returned after %v; the sniff read deadline (%v) must gate silent connections instead of failing open immediately", elapsed, sniffReadTimeout)
	}
	replayed := make([]byte, len(listenerTestRequest))
	if _, err := io.ReadFull(result.conn, replayed); err != nil {
		t.Fatalf("read replayed request: %v", err)
	}
	if string(replayed) != listenerTestRequest {
		t.Fatalf("replayed request = %q, want %q", replayed, listenerTestRequest)
	}
	// The silent connection must be closed by the sniffer so the client is not
	// left hanging forever.
	if err := silentConn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatalf("set client deadline: %v", err)
	}
	eof := make([]byte, 1)
	if _, err := silentConn.Read(eof); err == nil {
		t.Fatalf("silent client still readable after sniff deadline; connection was not closed")
	}
}
