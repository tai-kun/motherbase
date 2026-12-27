package control

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tai-kun/motherbase/internal/configspec"
	"github.com/tai-kun/motherbase/internal/store"
)

// Spot audit D-6 contracts: the control plane must seed gateway.tls from the
// MOTHERBASE_GATEWAY_TLS_* deployment environment into the initial
// configuration (fresh store only), never overwrite a stored configuration,
// keep the off default when the environment is absent, and fail closed when
// the seeded values are invalid.

const seedTestInternalSecret = "test-internal-secret-0123456789abcdef" //gitleaks:allow test-only fake secret

const (
	seedTestModeEnv       = "MOTHERBASE_GATEWAY_TLS_MODE"
	seedTestEmailEnv      = "MOTHERBASE_GATEWAY_TLS_EMAIL"
	seedTestDomainsEnv    = "MOTHERBASE_GATEWAY_TLS_DOMAINS"
	seedTestStorageDirEnv = "MOTHERBASE_GATEWAY_TLS_STORAGE_DIR"
)

func seedSetEnv(t *testing.T, mode, email, domains, storageDir string) {
	t.Helper()
	// Explicitly blank t.Setenv calls pin the assertion even if the host
	// exports these variables.
	t.Setenv(seedTestModeEnv, mode)
	t.Setenv(seedTestEmailEnv, email)
	t.Setenv(seedTestDomainsEnv, domains)
	t.Setenv(seedTestStorageDirEnv, storageDir)
}

func seedOpenStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "control.db"))
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("store.Close() error = %v", closeErr)
		}
	})
	return st
}

func seedSaveConfig(t *testing.T, st *store.Store, yaml string) store.ConfigRevision {
	t.Helper()
	sum := sha256.Sum256([]byte(yaml))
	revision, err := st.SaveConfig(context.Background(), yaml, "seed test", hex.EncodeToString(sum[:]))
	if err != nil {
		t.Fatalf("SaveConfig() error = %v", err)
	}
	return revision
}

func seedLoad(t *testing.T, st *store.Store) *snapshot {
	t.Helper()
	snapshot, err := loadInitialState(context.Background(), st)
	if err != nil {
		t.Fatalf("loadInitialState() error = %v", err)
	}
	return snapshot
}

func seedAssertZeroTLS(t *testing.T, tls *configspec.TLSConfig) {
	t.Helper()
	// configspec.Parse canonicalizes an unset mode to "off".
	if tls.Mode != "off" || tls.Email != "" || tls.StorageDir != "" || tls.CertFile != "" || tls.KeyFile != "" || len(tls.Domains) != 0 {
		t.Fatalf("gateway.tls = %+v, want the off default (mode off, other fields empty)", tls)
	}
}

func TestGatewayTLSSeedInjectsFreshConfiguration(t *testing.T) {
	// Arrange
	storageDir := filepath.Join(t.TempDir(), "acme")
	seedSetEnv(t, "acme", "ops@example.com", "app.example.com, www.example.com", storageDir)
	st := seedOpenStore(t)

	// Act
	snapshot := seedLoad(t, st)

	// Assert
	tls := snapshot.spec.Gateway.TLS
	if tls.Mode != "acme" {
		t.Fatalf("gateway.tls.mode = %q, want acme", tls.Mode)
	}
	if tls.Email != "ops@example.com" {
		t.Fatalf("gateway.tls.email = %q, want the ACME account email", tls.Email)
	}
	if len(tls.Domains) != 2 || tls.Domains[0] != "app.example.com" || tls.Domains[1] != "www.example.com" {
		t.Fatalf("gateway.tls.domains = %v, want [app.example.com www.example.com]", tls.Domains)
	}
	if tls.StorageDir != storageDir {
		t.Fatalf("gateway.tls.storage_dir = %q, want %q", tls.StorageDir, storageDir)
	}
	if !strings.Contains(snapshot.canonicalYAML, "mode: acme") {
		t.Fatalf("initial config YAML = %q, want the seeded gateway.tls", snapshot.canonicalYAML)
	}
}

func TestGatewayTLSSeedReachesServerTLSConfig(t *testing.T) {
	// Arrange
	seedSetEnv(t, "acme", "ops@example.com", "app.example.com", "")
	srv, err := New(Options{
		DataDir:         t.TempDir(),
		InternalSecret:  seedTestInternalSecret,
		ControlPlaneURL: "http://localhost:8080",
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(func() {
		if closeErr := srv.Close(context.Background()); closeErr != nil {
			t.Errorf("Close() error = %v", closeErr)
		}
	})

	// Act / Assert
	tls := srv.TLSConfig()
	if tls.Mode != "acme" || tls.Email != "ops@example.com" || len(tls.Domains) != 1 || tls.Domains[0] != "app.example.com" {
		t.Fatalf("TLSConfig() = %+v, want the seeded acme configuration", tls)
	}
	wantStorage := filepath.Join(srv.opts.DataDir, "acme")
	if tls.StorageDir != wantStorage {
		t.Fatalf("TLSConfig().StorageDir = %q, want %q (data PVC path so ACME certificates persist)", tls.StorageDir, wantStorage)
	}
}

func TestGatewayTLSSeedDoesNotOverwriteStoredConfiguration(t *testing.T) {
	storedCustomYAML := "project:\n  name: motherbase\n  env: prod\ngateway:\n  tls:\n    mode: custom\n    cert_file: /certs/tls.crt\n    key_file: /certs/tls.key\n"
	storedPlainYAML := defaultConfigYAML
	tests := []struct {
		name string
		yaml string
	}{
		{name: "stored custom TLS config", yaml: storedCustomYAML},
		{name: "stored config without gateway.tls", yaml: storedPlainYAML},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			seedSetEnv(t, "acme", "ops@example.com", "app.example.com", filepath.Join(t.TempDir(), "acme"))
			st := seedOpenStore(t)
			seedSaveConfig(t, st, tt.yaml)

			// Act
			snapshot := seedLoad(t, st)

			// Assert
			tls := snapshot.spec.Gateway.TLS
			if strings.Contains(tt.yaml, "mode: custom") {
				if tls.Mode != "custom" || tls.CertFile != "/certs/tls.crt" || tls.KeyFile != "/certs/tls.key" {
					t.Fatalf("gateway.tls = %+v, want the stored custom configuration unchanged", tls)
				}
				if tls.Email != "" || tls.StorageDir != "" || len(tls.Domains) != 0 {
					t.Fatalf("gateway.tls = %+v, want no seeded ACME values", tls)
				}
			} else {
				seedAssertZeroTLS(t, &tls)
			}
			if strings.Contains(snapshot.canonicalYAML, "mode: acme") {
				t.Fatalf("initial config YAML = %q, want no acme seed over the stored configuration", snapshot.canonicalYAML)
			}
		})
	}
}

func TestGatewayTLSSeedOffWhenEnvUnset(t *testing.T) {
	// Arrange
	seedSetEnv(t, "", "", "", "")
	st := seedOpenStore(t)

	// Act / Assert
	snapshot := seedLoad(t, st)
	seedAssertZeroTLS(t, &snapshot.spec.Gateway.TLS)
	if !strings.Contains(snapshot.canonicalYAML, `mode: "off"`) {
		t.Fatalf("initial config YAML = %q, want gateway.tls.mode off", snapshot.canonicalYAML)
	}
	if strings.Contains(snapshot.canonicalYAML, "mode: acme") {
		t.Fatalf("initial config YAML = %q, want no seeded acme mode", snapshot.canonicalYAML)
	}
}

func TestGatewayTLSSeedFailsClosedOnInvalidConfiguration(t *testing.T) {
	tests := []struct {
		name    string
		mode    string
		email   string
		domains string
		want    string
	}{
		{name: "acme without email", mode: "acme", email: "", domains: "app.example.com", want: "gateway.tls.email"},
		{name: "acme without domains", mode: "acme", email: "ops@example.com", domains: "", want: "gateway.tls.domains"},
		{name: "empty domain entry", mode: "acme", email: "ops@example.com", domains: "app.example.com,,www.example.com", want: "empty entries"},
		{name: "unsupported mode", mode: "banana", email: "ops@example.com", domains: "app.example.com", want: "gateway.tls.mode"},
		{name: "email without mode", mode: "", email: "ops@example.com", domains: "", want: "requires MOTHERBASE_GATEWAY_TLS_MODE"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			seedSetEnv(t, tt.mode, tt.email, tt.domains, "")
			st := seedOpenStore(t)

			// Act / Assert
			snapshot, err := loadInitialState(context.Background(), st)
			if err == nil {
				t.Fatalf("loadInitialState() = %+v, want an error; seeding must fail closed on invalid gateway TLS configuration", snapshot)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("loadInitialState() error = %v, want it to mention %q", err, tt.want)
			}
		})
	}
}

func TestGatewayTLSSeedFailClosedAtStartup(t *testing.T) {
	// Arrange
	seedSetEnv(t, "acme", "", "app.example.com", "")

	// Act / Assert
	srv, err := New(Options{
		DataDir:         t.TempDir(),
		InternalSecret:  seedTestInternalSecret,
		ControlPlaneURL: "http://localhost:8080",
	})
	if err == nil {
		if closeErr := srv.Close(context.Background()); closeErr != nil {
			t.Errorf("Close() error = %v", closeErr)
		}
		t.Fatal("New() succeeded with an invalid seeded gateway TLS configuration; startup must fail closed")
	}
	if !strings.Contains(err.Error(), "gateway.tls.email") {
		t.Fatalf("New() error = %v, want it to mention gateway.tls.email", err)
	}
}
