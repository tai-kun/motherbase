package pod

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tai-kun/motherbase/internal/runtime/protocol"
)

type certFixture struct {
	PEM  []byte
	priv ed25519.PrivateKey
	cert *x509.Certificate
}

type tlsBundleFixture struct {
	systemPEM      []byte
	internalCAPEM  []byte
	publicLeaf     *certFixture
	internalLeaf   *certFixture
	internalCAFile string
}

func makeCertificate(t *testing.T, commonName string, dnsNames []string, isCA bool, parent *certFixture) *certFixture {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate %s key: %v", commonName, err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(time.Now().UnixNano()),
		Subject:               pkix.Name{CommonName: commonName},
		NotBefore:             time.Now().Add(-time.Minute),
		NotAfter:              time.Now().Add(time.Hour),
		DNSNames:              dnsNames,
		BasicConstraintsValid: true,
		IsCA:                  isCA,
	}
	if isCA {
		template.KeyUsage = x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature
	} else {
		template.KeyUsage = x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment
		template.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	}
	signer := template
	signerKey := priv
	if parent != nil {
		signer = parent.cert
		signerKey = parent.priv
	}
	der, err := x509.CreateCertificate(rand.Reader, template, signer, pub, signerKey)
	if err != nil {
		t.Fatalf("create %s certificate: %v", commonName, err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse %s certificate: %v", commonName, err)
	}
	return &certFixture{
		PEM:  pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		priv: priv,
		cert: cert,
	}
}

func writeTLSBundleFixture(t *testing.T) (internalCAFile string, fixture tlsBundleFixture) {
	t.Helper()
	dir := t.TempDir()

	systemRoot := makeCertificate(t, "fixture-public-root", nil, true, nil)
	publicLeaf := makeCertificate(t, "public.example.com", []string{"public.example.com"}, false, systemRoot)
	internalCA := makeCertificate(t, "motherbase-internal-ca", nil, true, nil)
	internalLeaf := makeCertificate(t, "motherbase-control", []string{"motherbase-control"}, false, internalCA)

	internalCAFile = filepath.Join(dir, "internal-ca.crt")
	if err := os.WriteFile(internalCAFile, internalCA.PEM, 0o600); err != nil {
		t.Fatalf("write internal CA fixture: %v", err)
	}
	return internalCAFile, tlsBundleFixture{
		systemPEM:      systemRoot.PEM,
		internalCAPEM:  internalCA.PEM,
		publicLeaf:     publicLeaf,
		internalLeaf:   internalLeaf,
		internalCAFile: internalCAFile,
	}
}

func injectSystemBundlePath(t *testing.T, path string) {
	t.Helper()
	original := systemCABundlePaths
	systemCABundlePaths = []string{path}
	t.Cleanup(func() {
		systemCABundlePaths = original
	})
}

func parseBundleEnv(t *testing.T, envList []string) map[string]string {
	t.Helper()
	env := map[string]string{}
	for _, entry := range envList {
		key, value, found := strings.Cut(entry, "=")
		if !found {
			t.Fatalf("child env entry %q is not KEY=VALUE", entry)
		}
		env[key] = value
	}
	return env
}

func TestWriteCombinedCABundleCombinesSystemAndInternalCA(t *testing.T) {
	// Arrange: inject a fixture system bundle path so the combined file is
	// fully determined by the test.
	internalCAFile, fixture := writeTLSBundleFixture(t)
	systemFile := filepath.Join(t.TempDir(), "system-ca.crt")
	if err := os.WriteFile(systemFile, fixture.systemPEM, 0o600); err != nil {
		t.Fatalf("write system bundle fixture: %v", err)
	}
	injectSystemBundlePath(t, systemFile)

	// Act
	bundlePath, err := writeCombinedCABundle(internalCAFile)
	if err != nil {
		t.Fatalf("writeCombinedCABundle() error = %v", err)
	}
	t.Cleanup(func() {
		_ = os.Remove(bundlePath)
	})

	// Assert (a): 0600 bundle file.
	info, err := os.Stat(bundlePath)
	if err != nil {
		t.Fatalf("stat combined CA bundle: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("combined CA bundle mode = %v, want 0600", info.Mode().Perm())
	}

	// Assert (b): system bundle first, internal CA last.
	combined, err := os.ReadFile(bundlePath)
	if err != nil {
		t.Fatalf("read combined CA bundle: %v", err)
	}
	if !bytes.HasPrefix(combined, fixture.systemPEM) {
		t.Fatal("combined CA bundle does not start with the system root bundle")
	}
	if !bytes.HasSuffix(combined, fixture.internalCAPEM) {
		t.Fatal("combined CA bundle does not end with the internal CA")
	}
	if len(combined) != len(fixture.systemPEM)+len(fixture.internalCAPEM) {
		t.Fatalf("combined CA bundle length = %d, want system %d + internal %d", len(combined), len(fixture.systemPEM), len(fixture.internalCAPEM))
	}
}

func TestWriteCombinedCABundleCreatesUnique0600Files(t *testing.T) {
	// Arrange
	internalCAFile, fixture := writeTLSBundleFixture(t)
	systemFile := filepath.Join(t.TempDir(), "system-ca.crt")
	if err := os.WriteFile(systemFile, fixture.systemPEM, 0o600); err != nil {
		t.Fatalf("write system bundle fixture: %v", err)
	}
	injectSystemBundlePath(t, systemFile)

	// Act
	firstPath, err := writeCombinedCABundle(internalCAFile)
	if err != nil {
		t.Fatalf("first writeCombinedCABundle() error = %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(firstPath) })
	secondPath, err := writeCombinedCABundle(internalCAFile)
	if err != nil {
		t.Fatalf("second writeCombinedCABundle() error = %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(secondPath) })

	// Assert
	if firstPath == secondPath {
		t.Fatalf("writeCombinedCABundle() reused path %q, want unique paths", firstPath)
	}
	for _, p := range []string{firstPath, secondPath} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatalf("stat %q: %v", p, err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("%q mode = %v, want 0600", p, info.Mode().Perm())
		}
	}
}

func TestCombinedCABundleVerifiesPublicAndInternalHTTPS(t *testing.T) {
	// Arrange
	internalCAFile, fixture := writeTLSBundleFixture(t)
	systemFile := filepath.Join(t.TempDir(), "system-ca.crt")
	if err := os.WriteFile(systemFile, fixture.systemPEM, 0o600); err != nil {
		t.Fatalf("write system bundle fixture: %v", err)
	}
	injectSystemBundlePath(t, systemFile)
	bundlePath, err := writeCombinedCABundle(internalCAFile)
	if err != nil {
		t.Fatalf("writeCombinedCABundle() error = %v", err)
	}
	t.Cleanup(func() {
		_ = os.Remove(bundlePath)
	})
	combined, err := os.ReadFile(bundlePath)
	if err != nil {
		t.Fatalf("read combined CA bundle: %v", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(combined) {
		t.Fatal("combined CA bundle contains no PEM certificates")
	}

	// Act / Assert: public HTTPS endpoints keep verifying with the combined
	// bundle (the internal CA alone would have broken this).
	publicChain, err := fixture.publicLeaf.cert.Verify(x509.VerifyOptions{
		Roots:       pool,
		DNSName:     "public.example.com",
		CurrentTime: fixture.publicLeaf.cert.NotBefore.Add(time.Second),
	})
	if err != nil || len(publicChain) == 0 {
		t.Fatalf("public HTTPS verification with combined bundle failed: chain=%v err=%v", publicChain, err)
	}

	// The internal control plane certificate also verifies.
	internalChain, err := fixture.internalLeaf.cert.Verify(x509.VerifyOptions{
		Roots:       pool,
		DNSName:     "motherbase-control",
		CurrentTime: fixture.internalLeaf.cert.NotBefore.Add(time.Second),
	})
	if err != nil || len(internalChain) == 0 {
		t.Fatalf("internal HTTPS verification with combined bundle failed: chain=%v err=%v", internalChain, err)
	}
}

func TestBuildChildEnvPointsSSL_CERT_FILEAtCombinedBundle(t *testing.T) {
	// Arrange
	boot := &protocol.PodBootstrap{
		GatewayURL: "https://motherbase-control",
		Secrets:    map[string]string{"API_KEY": "value"},
	}
	internalCAFile := "/etc/motherbase/internal-tls/ca.crt"
	combinedPath := "/tmp/motherbase-ca-bundle.pem"

	// Act
	envList, err := buildChildEnv("worker", boot, "http://127.0.0.1:9", "mbcap.test", 9100, internalCAFile, combinedPath)
	if err != nil {
		t.Fatalf("buildChildEnv() error = %v", err)
	}
	env := parseBundleEnv(t, envList)

	// Assert (c): SSL_CERT_FILE points at the combined bundle.
	if env[sslCertFileEnvName] != combinedPath {
		t.Fatalf("child env SSL_CERT_FILE = %q, want the combined bundle %q", env[sslCertFileEnvName], combinedPath)
	}
	if env[nodeExtraCACertsEnvName] != internalCAFile {
		t.Fatalf("child env NODE_EXTRA_CA_CERTS = %q, want the internal CA %q", env[nodeExtraCACertsEnvName], internalCAFile)
	}

	// Workload secrets must never override the trust anchors (fail-closed).
	boot.Secrets["SSL_CERT_FILE"] = "/evil/bundle.pem"
	if _, err = buildChildEnv("worker", boot, "http://127.0.0.1:9", "mbcap.test", 9100, internalCAFile, combinedPath); err == nil {
		t.Fatal("buildChildEnv() accepted a secret named SSL_CERT_FILE, want fail-closed error")
	}
}

func TestCombinedCABundleFailsClosedOnInvalidPEM(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	invalidCAFile := filepath.Join(dir, "invalid.crt")
	if err := os.WriteFile(invalidCAFile, []byte("not a pem bundle"), 0o600); err != nil {
		t.Fatalf("write invalid CA fixture: %v", err)
	}

	// Act / Assert (d): invalid internal CA material is rejected.
	if _, err := writeCombinedCABundle(invalidCAFile); err == nil {
		t.Fatal("writeCombinedCABundle() accepted non-PEM CA material, want fail-closed error")
	}

	// A missing system bundle is also rejected: the combined file must never
	// silently contain the internal CA alone.
	internalCAFile, _ := writeTLSBundleFixture(t)
	injectSystemBundlePath(t, filepath.Join(dir, "nonexistent-system.crt"))
	if _, err := writeCombinedCABundle(internalCAFile); err == nil {
		t.Fatal("writeCombinedCABundle() succeeded without a system bundle, want fail-closed error")
	}

	// The control client pool rejects invalid CA material as well.
	if _, err := systemPlusCACAPool(invalidCAFile); err == nil {
		t.Fatal("systemPlusCACAPool() accepted non-PEM CA material, want fail-closed error")
	}
}
