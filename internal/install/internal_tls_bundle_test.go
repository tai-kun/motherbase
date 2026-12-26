package install

import (
	"context"
	"crypto"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"testing"
	"time"
)

func tlsParseCertificatePEMs(t *testing.T, blobs []string) []*x509.Certificate {
	t.Helper()
	var certs []*x509.Certificate
	for _, blob := range blobs {
		rest := []byte(blob)
		for {
			block, remaining := pem.Decode(rest)
			if block == nil {
				break
			}
			rest = remaining
			if block.Type != "CERTIFICATE" {
				continue
			}
			cert, err := x509.ParseCertificate(block.Bytes)
			if err != nil {
				t.Fatalf("parse certificate PEM: %v", err)
			}
			certs = append(certs, cert)
		}
	}
	return certs
}

func resolveFreshInstallerCredentials(t *testing.T) credentials {
	t.Helper()
	installer := New(&fakeRunner{outputHook: func(string, []string) ([]byte, error) {
		return nil, nil
	}}, nil, nil)
	creds, err := installer.resolveCredentials(context.Background(), "/tmp/kubeconfig", "custom-ns")
	if err != nil {
		t.Fatalf("resolveCredentials() error = %v", err)
	}
	if creds.InternalTLS == nil {
		t.Fatal("resolveCredentials() returned no internal TLS bundle")
	}
	return creds
}

func TestInternalTLSSecretDistributesPublicRoots(t *testing.T) {
	// Arrange: the installer generates the apply-time bundle for a fresh
	// install; the Secret is the only distribution vehicle for trust material.
	creds := resolveFreshInstallerCredentials(t)
	normalized := Options{Namespace: "custom-ns", HostPort: 8080}
	if err := normalizeOptions(&normalized); err != nil {
		t.Fatalf("normalizeOptions() error = %v", err)
	}
	rendered, err := renderManifests(&normalized, creds)
	if err != nil {
		t.Fatalf("renderManifests() error = %v", err)
	}
	secret := findDoc(t, parseDocs(t, rendered), "Secret", "motherbase-internal-tls")
	var blobs []string
	for key, encoded := range secret["data"].(map[string]any) {
		decoded, decodeErr := base64.StdEncoding.DecodeString(encoded.(string))
		if decodeErr != nil {
			t.Fatalf("decode internal TLS secret key %q: %v", key, decodeErr)
		}
		blobs = append(blobs, string(decoded))
	}

	// Act
	certs := tlsParseCertificatePEMs(t, blobs)

	// Assert: the trust material must contain the internal CA and at least one
	// public-style root, so workloads keep verifying public HTTPS endpoints.
	var internalCA *x509.Certificate
	publicRoots := 0
	for _, cert := range certs {
		if cert.Subject.CommonName == "motherbase-internal-ca" {
			internalCA = cert
		}
		if cert.CheckSignatureFrom(cert) == nil &&
			cert.Subject.CommonName != "motherbase-internal-ca" &&
			cert.Subject.CommonName != "motherbase-control" {
			publicRoots++
		}
	}
	if internalCA == nil {
		t.Fatal("internal TLS Secret does not contain the internal CA certificate (CN motherbase-internal-ca)")
	}
	if publicRoots == 0 {
		t.Fatalf("internal TLS Secret carries no public-style root besides the internal CA (certs=%v)", len(certs))
	}
}

func TestGenerateInternalTLSBundleCertificateProperties(t *testing.T) {
	// Arrange
	caPEM, serverPEM, serverKeyPEM, err := generateInternalTLSBundle("custom-ns")
	if err != nil {
		t.Fatalf("generateInternalTLSBundle() error = %v", err)
	}
	now := time.Now()

	// Act
	caCerts := tlsParseCertificatePEMs(t, []string{string(caPEM)})
	serverCerts := tlsParseCertificatePEMs(t, []string{string(serverPEM)})

	// Assert: CA
	if len(caCerts) != 1 {
		t.Fatalf("CA PEM contains %d certificates, want 1", len(caCerts))
	}
	caCert := caCerts[0]
	if !caCert.IsCA {
		t.Fatal("internal CA certificate is not a CA")
	}
	if caCert.Subject.CommonName != "motherbase-internal-ca" {
		t.Fatalf("internal CA subject CN = %q, want motherbase-internal-ca", caCert.Subject.CommonName)
	}
	if err := caCert.CheckSignatureFrom(caCert); err != nil {
		t.Fatalf("internal CA is not self-signed: %v", err)
	}
	if !caCert.NotAfter.After(now) {
		t.Fatalf("internal CA NotAfter = %v, want in the future", caCert.NotAfter)
	}

	// Assert: server certificate chain
	if len(serverCerts) < 2 {
		t.Fatalf("server PEM contains %d certificates, want the server plus the CA", len(serverCerts))
	}
	var serverCert *x509.Certificate
	for _, cert := range serverCerts {
		if cert.Subject.CommonName == "motherbase-control" {
			serverCert = cert
		}
	}
	if serverCert == nil {
		t.Fatal("server chain has no certificate with CN motherbase-control")
	}
	if !serverCert.NotAfter.After(now) {
		t.Fatalf("server certificate NotAfter = %v, want in the future", serverCert.NotAfter)
	}
	if err := serverCert.CheckSignatureFrom(caCert); err != nil {
		t.Fatalf("server certificate is not signed by the internal CA: %v", err)
	}
	dnsNames := map[string]bool{}
	for _, name := range serverCert.DNSNames {
		dnsNames[name] = true
	}
	for _, want := range []string{"motherbase-control", "motherbase-control.custom-ns.svc.cluster.local", "localhost"} {
		if !dnsNames[want] {
			t.Fatalf("server certificate SANs %v missing %q", serverCert.DNSNames, want)
		}
	}
	if !hasExtKeyUsageServerAuth(serverCert) {
		t.Fatal("server certificate lacks ExtKeyUsage ServerAuth")
	}

	// Assert: server private key matches the certificate
	keyBlock, _ := pem.Decode(serverKeyPEM)
	if keyBlock == nil {
		t.Fatal("server key PEM is empty")
	}
	parsedKey, err := x509.ParsePKCS8PrivateKey(keyBlock.Bytes)
	if err != nil {
		t.Fatalf("parse server private key: %v", err)
	}
	matches, matchErr := publicKeyMatchesCertificate(parsedKey, serverCert)
	if matchErr != nil || !matches {
		t.Fatalf("server private key does not match the server certificate: equal=%v err=%v", matches, matchErr)
	}
}

func hasExtKeyUsageServerAuth(cert *x509.Certificate) bool {
	for _, usage := range cert.ExtKeyUsage {
		if usage == x509.ExtKeyUsageServerAuth {
			return true
		}
	}
	return false
}

func publicKeyMatchesCertificate(key any, cert *x509.Certificate) (bool, error) {
	typed, ok := key.(interface {
		Public() crypto.PublicKey
	})
	if !ok {
		return false, errors.New("key has no public key")
	}
	equaler, ok := cert.PublicKey.(interface {
		Equal(crypto.PublicKey) bool
	})
	if !ok {
		return false, errors.New("certificate key cannot be compared")
	}
	return equaler.Equal(typed.Public()), nil
}
