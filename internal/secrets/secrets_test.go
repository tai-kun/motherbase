package secrets_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tai-kun/motherbase/internal/secrets"
	"github.com/tai-kun/motherbase/internal/store"
)

func openStores(t *testing.T, key []byte) (metadataStore *store.Store, encryptedStore *secrets.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "motherbase.db"))
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ss, err := secrets.New(st, key)
	if err != nil {
		t.Fatalf("secrets.New() error = %v", err)
	}
	return st, ss
}

func testKey(t *testing.T, fill byte) []byte {
	t.Helper()
	key := bytes.Repeat([]byte{fill}, 32)
	return key
}

func TestLoadOrCreateMasterKey(t *testing.T) {
	// Arrange
	t.Setenv("MOTHERBASE_MASTER_KEY", "")
	dataDir := filepath.Join(t.TempDir(), "data")
	keyPath := filepath.Join(dataDir, "master.key")

	// Act
	first, err := secrets.LoadOrCreateMasterKey(dataDir)

	// Assert
	if err != nil {
		t.Fatalf("LoadOrCreateMasterKey() error = %v", err)
	}
	if len(first) != 32 {
		t.Fatalf("key length = %d, want 32", len(first))
	}
	info, err := os.Stat(keyPath)
	if err != nil {
		t.Fatalf("stat master.key: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("master.key mode = %o, want 600", got)
	}
	second, err := secrets.LoadOrCreateMasterKey(dataDir)
	if err != nil {
		t.Fatalf("LoadOrCreateMasterKey() second error = %v", err)
	}
	if !bytes.Equal(first, second) {
		t.Error("expected persisted key to be reused")
	}
	dirInfo, err := os.Stat(dataDir)
	if err != nil {
		t.Fatalf("stat data dir: %v", err)
	}
	if got := dirInfo.Mode().Perm(); got != 0o700 {
		t.Errorf("data dir mode = %o, want 700", got)
	}
}

func TestLoadOrCreateMasterKeyEnvironmentOverride(t *testing.T) {
	// Arrange
	t.Setenv("MOTHERBASE_MASTER_KEY", "")
	envKey := testKey(t, 0x24)
	t.Setenv("MOTHERBASE_MASTER_KEY", base64.RawStdEncoding.EncodeToString(envKey))
	dataDir := filepath.Join(t.TempDir(), "data")

	// Act
	key, err := secrets.LoadOrCreateMasterKey(dataDir)

	// Assert
	if err != nil {
		t.Fatalf("LoadOrCreateMasterKey() error = %v", err)
	}
	if !bytes.Equal(key, envKey) {
		t.Error("expected environment key")
	}
	if _, err := os.Stat(filepath.Join(dataDir, "master.key")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("master.key should not be created when env is set: %v", err)
	}
}

func TestLoadOrCreateMasterKeyErrors(t *testing.T) {
	t.Run("invalid env", func(t *testing.T) {
		t.Setenv("MOTHERBASE_MASTER_KEY", "bad!")
		if _, err := secrets.LoadOrCreateMasterKey(t.TempDir()); !errors.Is(err, secrets.ErrInvalidKey) {
			t.Fatalf("error = %v, want ErrInvalidKey", err)
		}
	})
	t.Run("empty dir", func(t *testing.T) {
		t.Setenv("MOTHERBASE_MASTER_KEY", "")
		if _, err := secrets.LoadOrCreateMasterKey(""); !errors.Is(err, secrets.ErrInvalidKey) {
			t.Fatalf("error = %v, want ErrInvalidKey", err)
		}
	})
	t.Run("corrupt file", func(t *testing.T) {
		t.Setenv("MOTHERBASE_MASTER_KEY", "")
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "master.key"), []byte("corrupt-secret-material"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := secrets.LoadOrCreateMasterKey(dir)
		if !errors.Is(err, secrets.ErrInvalidKey) {
			t.Fatalf("error = %v, want ErrInvalidKey", err)
		}
		if strings.Contains(err.Error(), "corrupt-secret-material") {
			t.Error("error leaked file contents")
		}
	})
}

func TestNewValidation(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	if _, err := secrets.New(nil, testKey(t, 1)); err == nil {
		t.Error("nil store should fail")
	}
	if _, err := secrets.New(st, make([]byte, 16)); !errors.Is(err, secrets.ErrInvalidKey) {
		t.Errorf("short key error = %v, want ErrInvalidKey", err)
	}
	if _, err := secrets.New(st, testKey(t, 1), make([]byte, 5)); !errors.Is(err, secrets.ErrInvalidKey) {
		t.Errorf("bad previous key error = %v, want ErrInvalidKey", err)
	}
}

func TestSetResolveListDelete(t *testing.T) {
	// Arrange
	ctx := context.Background()
	key := testKey(t, 7)
	st, ss := openStores(t, key)

	// Act
	meta1, err := ss.Set(ctx, "DATABASE_URL", "postgres://user:pass@example/db")
	if err != nil {
		t.Fatalf("Set() error = %v", err)
	}
	meta2, err := ss.Set(ctx, "API_KEY", "super-secret-value")
	if err != nil {
		t.Fatalf("Set() second error = %v", err)
	}

	// Assert
	if meta1.Name != "DATABASE_URL" || meta1.Generation != 1 || meta1.PreviousVersion != 0 {
		t.Errorf("meta1 = %+v", meta1)
	}
	if meta2.Generation != 1 {
		t.Errorf("meta2 = %+v", meta2)
	}
	resolved, err := ss.Resolve(ctx, "DATABASE_URL")
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	if resolved != "postgres://user:pass@example/db" {
		t.Errorf("resolved = %q", resolved)
	}
	current, previous, hasPrevious, err := ss.ResolveCurrentAndPrevious(ctx, "DATABASE_URL")
	if err != nil || hasPrevious || previous != "" || current != resolved {
		t.Errorf("ResolveCurrentAndPrevious() = %q, %q, %v, %v", current, previous, hasPrevious, err)
	}
	versions, err := st.SecretVersions(ctx, "DATABASE_URL")
	if err != nil {
		t.Fatalf("SecretVersions() error = %v", err)
	}
	if len(versions) != 1 {
		t.Fatalf("versions len = %d, want 1", len(versions))
	}
	if bytes.Contains(versions[0].Ciphertext, []byte("postgres")) || bytes.Contains(versions[0].Nonce, []byte("postgres")) {
		t.Error("stored ciphertext contains plaintext")
	}
	listed, err := ss.List(ctx)
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(listed) != 2 || listed[0].Name != "API_KEY" || listed[1].Name != "DATABASE_URL" {
		t.Errorf("listed = %+v", listed)
	}
	if _, err := ss.Resolve(ctx, "MISSING"); !errors.Is(err, secrets.ErrSecretNotFound) {
		t.Errorf("Resolve(missing) error = %v, want ErrSecretNotFound", err)
	}
	if _, _, _, err := ss.ResolveCurrentAndPrevious(ctx, "MISSING"); !errors.Is(err, secrets.ErrSecretNotFound) {
		t.Errorf("ResolveCurrentAndPrevious(missing) error = %v, want ErrSecretNotFound", err)
	}
	if _, err := ss.Resolve(ctx, "bad-name"); !errors.Is(err, secrets.ErrInvalidSecret) {
		t.Errorf("Resolve(bad name) error = %v, want ErrInvalidSecret", err)
	}
	if err := ss.Delete(ctx, "API_KEY"); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	if err := ss.Delete(ctx, "API_KEY"); !errors.Is(err, secrets.ErrSecretNotFound) {
		t.Errorf("Delete() missing error = %v, want ErrSecretNotFound", err)
	}
}

func TestSetValidation(t *testing.T) {
	// Arrange
	ctx := context.Background()
	_, ss := openStores(t, testKey(t, 3))

	tests := []struct {
		name  string
		key   string
		value string
	}{
		{name: "lowercase", key: "api_key", value: "v"},
		{name: "leading digit", key: "1KEY", value: "v"},
		{name: "dash", key: "API-KEY", value: "v"},
		{name: "empty value", key: "API_KEY", value: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := ss.Set(ctx, tt.key, tt.value); !errors.Is(err, secrets.ErrInvalidSecret) {
				t.Fatalf("Set() error = %v, want ErrInvalidSecret", err)
			}
		})
	}
}

func TestRotationGenerationAndRuntime(t *testing.T) {
	// Arrange
	ctx := context.Background()
	key := testKey(t, 9)
	st, ss := openStores(t, key)
	values := []string{"value-one", "value-two", "value-three"}
	var nonces [][]byte
	for _, value := range values {
		if _, err := ss.Set(ctx, "JWT_KEY", value); err != nil {
			t.Fatalf("Set(%q) error = %v", value, err)
		}
	}
	versions, err := st.SecretVersions(ctx, "JWT_KEY")
	if err != nil {
		t.Fatal(err)
	}
	if len(versions) != 2 {
		t.Fatalf("versions len = %d, want 2 (two-generation retention)", len(versions))
	}
	if versions[0].Version != 3 || versions[1].Version != 2 {
		t.Errorf("versions = %d, %d, want 3, 2", versions[0].Version, versions[1].Version)
	}
	for i := 0; i < 5; i++ {
		if _, err := ss.Set(ctx, "OTHER_SECRET", strings.Repeat("x", i+1)); err != nil {
			t.Fatal(err)
		}
	}
	otherVersions, err := st.SecretVersions(ctx, "OTHER_SECRET")
	if err != nil {
		t.Fatal(err)
	}
	for _, version := range []store.SecretCiphertext{versions[0], versions[1], otherVersions[0], otherVersions[1]} {
		nonces = append(nonces, version.Nonce)
	}
	for i := range nonces {
		for j := i + 1; j < len(nonces); j++ {
			if bytes.Equal(nonces[i], nonces[j]) {
				t.Error("nonce reused across encryptions")
			}
		}
	}

	// Act
	current, previous, hasPrevious, err := ss.ResolveCurrentAndPrevious(ctx, "JWT_KEY")

	// Assert
	if err != nil {
		t.Fatalf("ResolveCurrentAndPrevious() error = %v", err)
	}
	if current != "value-three" || previous != "value-two" || !hasPrevious {
		t.Errorf("current=%q previous=%q hasPrevious=%v", current, previous, hasPrevious)
	}
	runtimeEnv, err := ss.ForRuntime(ctx, []string{"JWT_KEY"})
	if err != nil {
		t.Fatalf("ForRuntime() error = %v", err)
	}
	if runtimeEnv["JWT_KEY"] != "value-three" || runtimeEnv["JWT_KEY_PREVIOUS"] != "value-two" || len(runtimeEnv) != 2 {
		t.Errorf("ForRuntime() = %v", runtimeEnv)
	}
	if _, err := ss.ForRuntime(ctx, []string{"JWT_KEY", "MISSING"}); !errors.Is(err, secrets.ErrSecretNotFound) {
		t.Errorf("ForRuntime(missing) error = %v, want ErrSecretNotFound", err)
	}
}

func TestTamperAndAADBinding(t *testing.T) {
	// Arrange
	ctx := context.Background()
	st, ss := openStores(t, testKey(t, 11))
	if _, err := ss.Set(ctx, "SECRET_A", "alpha-secret"); err != nil {
		t.Fatal(err)
	}
	if _, err := ss.Set(ctx, "SECRET_B", "beta-secret"); err != nil {
		t.Fatal(err)
	}
	versionsA, err := st.SecretVersions(ctx, "SECRET_A")
	if err != nil {
		t.Fatal(err)
	}
	if len(versionsA[0].Nonce) != 12 {
		t.Errorf("nonce length = %d, want 12", len(versionsA[0].Nonce))
	}
	versionsB, err := st.SecretVersions(ctx, "SECRET_B")
	if err != nil {
		t.Fatal(err)
	}
	original, err := st.SecretVersions(ctx, "SECRET_A")
	if err != nil {
		t.Fatal(err)
	}

	// Act & Assert: name swap
	if err := st.ReplaceSecretCiphertexts(ctx, "SECRET_B", []store.SecretCiphertext{{
		Name:       "SECRET_B",
		Version:    versionsB[0].Version,
		Nonce:      versionsA[0].Nonce,
		Ciphertext: versionsA[0].Ciphertext,
	}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := ss.Resolve(ctx, "SECRET_B"); !errors.Is(err, secrets.ErrDecrypt) {
		t.Errorf("swapped ciphertext error = %v, want ErrDecrypt", err)
	}
	if err := st.ReplaceSecretCiphertexts(ctx, "SECRET_B", versionsB, time.Now()); err != nil {
		t.Fatal(err)
	}

	// Act & Assert: version swap
	if err := st.ReplaceSecretCiphertexts(ctx, "SECRET_A", []store.SecretCiphertext{{
		Name:       "SECRET_A",
		Version:    original[0].Version + 1,
		Nonce:      original[0].Nonce,
		Ciphertext: original[0].Ciphertext,
	}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := ss.Resolve(ctx, "SECRET_A"); !errors.Is(err, secrets.ErrDecrypt) {
		t.Errorf("version swapped ciphertext error = %v, want ErrDecrypt", err)
	}

	// Act & Assert: tampered ciphertext
	tampered := append([]byte(nil), original[0].Ciphertext...)
	tampered[len(tampered)-1] ^= 0x01
	if err := st.ReplaceSecretCiphertexts(ctx, "SECRET_A", []store.SecretCiphertext{{
		Name:       "SECRET_A",
		Version:    original[0].Version,
		Nonce:      original[0].Nonce,
		Ciphertext: tampered,
	}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	_, err = ss.Resolve(ctx, "SECRET_A")
	if !errors.Is(err, secrets.ErrDecrypt) {
		t.Errorf("tampered ciphertext error = %v, want ErrDecrypt", err)
	}
	if err != nil && (strings.Contains(err.Error(), "alpha-secret") || strings.Contains(err.Error(), string(original[0].Ciphertext))) {
		t.Error("error leaked secret material")
	}

	// Act & Assert: short nonce rejected on decrypt
	if err := st.ReplaceSecretCiphertexts(ctx, "SECRET_A", []store.SecretCiphertext{{
		Name:       "SECRET_A",
		Version:    original[0].Version,
		Nonce:      []byte("short"),
		Ciphertext: original[0].Ciphertext,
	}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := ss.Resolve(ctx, "SECRET_A"); !errors.Is(err, secrets.ErrDecrypt) {
		t.Errorf("short nonce error = %v, want ErrDecrypt", err)
	}
}

func TestWrongKeyFails(t *testing.T) {
	// Arrange
	ctx := context.Background()
	st, ss := openStores(t, testKey(t, 21))
	if _, err := ss.Set(ctx, "SECRET", "plain-value"); err != nil {
		t.Fatal(err)
	}
	wrong, err := secrets.New(st, testKey(t, 22))
	if err != nil {
		t.Fatal(err)
	}

	// Act
	_, err = wrong.Resolve(ctx, "SECRET")

	// Assert
	if !errors.Is(err, secrets.ErrDecrypt) {
		t.Fatalf("Resolve() wrong key error = %v, want ErrDecrypt", err)
	}
	withPrevious, err := secrets.New(st, testKey(t, 22), testKey(t, 21))
	if err != nil {
		t.Fatal(err)
	}
	value, err := withPrevious.Resolve(ctx, "SECRET")
	if err != nil || value != "plain-value" {
		t.Errorf("Resolve() with previous key = %q, %v", value, err)
	}
}

func TestRotateKey(t *testing.T) {
	// Arrange
	ctx := context.Background()
	oldKey := testKey(t, 31)
	newKey := testKey(t, 32)
	st, ss := openStores(t, oldKey)
	for _, value := range []string{"old-one", "old-two", "cur-one"} {
		if _, err := ss.Set(ctx, "SECRET_ONE", value); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ss.Set(ctx, "SECRET_TWO", "second-value"); err != nil {
		t.Fatal(err)
	}
	beforeVersions, err := st.SecretVersions(ctx, "SECRET_ONE")
	if err != nil {
		t.Fatal(err)
	}

	// Act
	rotated, err := ss.RotateKey(ctx, newKey)

	// Assert
	if err != nil {
		t.Fatalf("RotateKey() error = %v", err)
	}
	if rotated != 3 {
		t.Errorf("rotated = %d, want 3", rotated)
	}
	afterVersions, err := st.SecretVersions(ctx, "SECRET_ONE")
	if err != nil {
		t.Fatal(err)
	}
	if len(afterVersions) != len(beforeVersions) {
		t.Fatalf("version count changed: %d, want %d", len(afterVersions), len(beforeVersions))
	}
	for i := range afterVersions {
		if afterVersions[i].Version != beforeVersions[i].Version {
			t.Errorf("version %d changed to %d", beforeVersions[i].Version, afterVersions[i].Version)
		}
		if bytes.Equal(afterVersions[i].Nonce, beforeVersions[i].Nonce) || bytes.Equal(afterVersions[i].Ciphertext, beforeVersions[i].Ciphertext) {
			t.Error("ciphertext was not re-encrypted")
		}
	}
	current, previous, hasPrevious, err := ss.ResolveCurrentAndPrevious(ctx, "SECRET_ONE")
	if err != nil || current != "cur-one" || previous != "old-two" || !hasPrevious {
		t.Errorf("after rotation current=%q previous=%q hasPrevious=%v err=%v", current, previous, hasPrevious, err)
	}
	second, err := ss.Resolve(ctx, "SECRET_TWO")
	if err != nil || second != "second-value" {
		t.Errorf("SECRET_TWO after rotation = %q, %v", second, err)
	}
	newStore, err := secrets.New(st, newKey)
	if err != nil {
		t.Fatal(err)
	}
	if value, err := newStore.Resolve(ctx, "SECRET_ONE"); err != nil || value != "cur-one" {
		t.Errorf("new key store resolve = %q, %v", value, err)
	}
	oldStore, err := secrets.New(st, oldKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := oldStore.Resolve(ctx, "SECRET_ONE"); !errors.Is(err, secrets.ErrDecrypt) {
		t.Errorf("old key resolve error = %v, want ErrDecrypt", err)
	}
	if _, err := ss.Set(ctx, "SECRET_THREE", "post-rotate"); err != nil {
		t.Fatalf("Set() after rotation error = %v", err)
	}
	if value, err := newStore.Resolve(ctx, "SECRET_THREE"); err != nil || value != "post-rotate" {
		t.Errorf("post-rotation secret = %q, %v", value, err)
	}
	if _, err := ss.RotateKey(ctx, make([]byte, 16)); !errors.Is(err, secrets.ErrInvalidKey) {
		t.Errorf("RotateKey(short) error = %v, want ErrInvalidKey", err)
	}
}

func TestConcurrentSetAcrossStoresPreservesAAD(t *testing.T) {
	// Arrange
	ctx := context.Background()
	key := testKey(t, 41)
	st, first := openStores(t, key)
	second, err := secrets.New(st, key)
	if err != nil {
		t.Fatalf("secrets.New(second) error = %v", err)
	}
	const workers = 4
	const rounds = 15
	var wg sync.WaitGroup
	errs := make(chan error, workers*rounds)

	// Act
	for worker := 0; worker < workers; worker++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for round := 0; round < rounds; round++ {
				value := fmt.Sprintf("value-%d-%d", id, round)
				storeInstance := first
				if (id+round)%2 == 1 {
					storeInstance = second
				}
				if _, setErr := storeInstance.Set(ctx, "RACE_KEY", value); setErr != nil {
					errs <- setErr
				}
			}
		}(worker)
	}
	wg.Wait()
	close(errs)

	// Assert
	for setErr := range errs {
		t.Fatalf("concurrent Set() error = %v", setErr)
	}
	versions, err := st.SecretVersions(ctx, "RACE_KEY")
	if err != nil {
		t.Fatalf("SecretVersions() error = %v", err)
	}
	total := uint32(workers * rounds)
	if len(versions) != 2 || versions[0].Version != total || versions[1].Version != total-1 {
		t.Fatalf("retained versions = %+v, want %d and %d", versions, total, total-1)
	}
	resolved, err := first.Resolve(ctx, "RACE_KEY")
	if err != nil {
		t.Fatalf("Resolve() after concurrent Set error = %v", err)
	}
	if !strings.HasPrefix(resolved, "value-") {
		t.Fatalf("resolved value = %q, want stored value", resolved)
	}
	previous, hasPrevious, err := func() (string, bool, error) {
		_, prev, ok, resolveErr := second.ResolveCurrentAndPrevious(ctx, "RACE_KEY")
		return prev, ok, resolveErr
	}()
	if err != nil || !hasPrevious || !strings.HasPrefix(previous, "value-") {
		t.Fatalf("ResolveCurrentAndPrevious() = %q, %v, %v", previous, hasPrevious, err)
	}
}

func TestConcurrentSetDeleteNoResurrection(t *testing.T) {
	// Arrange
	ctx := context.Background()
	st, ss := openStores(t, testKey(t, 42))
	const workers = 8
	const rounds = 25
	var wg sync.WaitGroup
	errs := make(chan error, workers*rounds*2)

	// Act
	for worker := 0; worker < workers; worker++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for round := 0; round < rounds; round++ {
				if (id+round)%2 == 0 {
					if _, err := ss.Set(ctx, "STORM_KEY", fmt.Sprintf("v-%d-%d", id, round)); err != nil {
						errs <- err
					}
					continue
				}
				if err := ss.Delete(ctx, "STORM_KEY"); err != nil && !errors.Is(err, secrets.ErrSecretNotFound) {
					errs <- err
				}
				if _, err := ss.Resolve(ctx, "STORM_KEY"); err != nil && !errors.Is(err, secrets.ErrSecretNotFound) {
					errs <- err
				}
			}
		}(worker)
	}
	wg.Wait()
	close(errs)

	// Assert
	for stormErr := range errs {
		t.Fatalf("concurrent Set/Delete error = %v", stormErr)
	}
	if err := ss.Delete(ctx, "STORM_KEY"); err != nil && !errors.Is(err, secrets.ErrSecretNotFound) {
		t.Fatalf("final Delete() error = %v", err)
	}
	if _, err := ss.Resolve(ctx, "STORM_KEY"); !errors.Is(err, secrets.ErrSecretNotFound) {
		t.Fatalf("Resolve() after final Delete error = %v, want ErrSecretNotFound", err)
	}
	if _, err := st.SecretVersions(ctx, "STORM_KEY"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("SecretVersions() after final Delete error = %v, want ErrNotFound", err)
	}
	if _, err := ss.Set(ctx, "STORM_KEY", "final-value"); err != nil {
		t.Fatalf("Set() after storm error = %v", err)
	}
	if value, err := ss.Resolve(ctx, "STORM_KEY"); err != nil || value != "final-value" {
		t.Fatalf("Resolve() after storm Set = %q, %v", value, err)
	}
}

func TestConcurrentDeleteSetAndRotateKey(t *testing.T) {
	// Arrange
	ctx := context.Background()
	_, ss := openStores(t, testKey(t, 43))
	if _, err := ss.Set(ctx, "KEEP_KEY", "keep-value"); err != nil {
		t.Fatalf("Set(KEEP_KEY) error = %v", err)
	}
	rotationKeys := [][]byte{testKey(t, 44), testKey(t, 45)}
	var wg sync.WaitGroup
	errs := make(chan error, 64)

	// Act
	for worker := 0; worker < 4; worker++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for round := 0; round < 10; round++ {
				switch id % 3 {
				case 0:
					if _, err := ss.Set(ctx, "RACE_KEY", fmt.Sprintf("race-%d-%d", id, round)); err != nil {
						errs <- err
					}
				case 1:
					if err := ss.Delete(ctx, "RACE_KEY"); err != nil && !errors.Is(err, secrets.ErrSecretNotFound) {
						errs <- err
					}
				default:
					if _, err := ss.RotateKey(ctx, rotationKeys[(id+round)%len(rotationKeys)]); err != nil {
						errs <- err
					}
				}
			}
		}(worker)
	}
	wg.Wait()
	close(errs)

	// Assert
	for raceErr := range errs {
		t.Fatalf("concurrent delete/set/rotate error = %v", raceErr)
	}
	if value, err := ss.Resolve(ctx, "KEEP_KEY"); err != nil || value != "keep-value" {
		t.Fatalf("Resolve(KEEP_KEY) = %q, %v", value, err)
	}
	if _, err := ss.Resolve(ctx, "RACE_KEY"); err != nil && !errors.Is(err, secrets.ErrSecretNotFound) {
		t.Fatalf("Resolve(RACE_KEY) unexpected error = %v", err)
	}
}

func TestForRuntimeRejectsPreviousSuffixCollision(t *testing.T) {
	// Arrange
	ctx := context.Background()
	_, ss := openStores(t, testKey(t, 46))
	for _, value := range []string{"first", "second"} {
		if _, err := ss.Set(ctx, "API_KEY", value); err != nil {
			t.Fatalf("Set(API_KEY=%q) error = %v", value, err)
		}
	}
	if _, err := ss.Set(ctx, "API_KEY_PREVIOUS", "independent"); err != nil {
		t.Fatalf("Set(API_KEY_PREVIOUS) error = %v", err)
	}

	// Act & Assert
	for _, names := range [][]string{
		{"API_KEY", "API_KEY_PREVIOUS"},
		{"API_KEY_PREVIOUS", "API_KEY"},
	} {
		resolved, err := ss.ForRuntime(ctx, names)
		if !errors.Is(err, secrets.ErrInvalidSecret) {
			t.Fatalf("ForRuntime(%v) error = %v, want ErrInvalidSecret", names, err)
		}
		if resolved != nil {
			t.Fatalf("ForRuntime(%v) result = %v, want nil on collision", names, resolved)
		}
	}
	if _, err := ss.ForRuntime(ctx, []string{"API_KEY", "API_KEY"}); !errors.Is(err, secrets.ErrInvalidSecret) {
		t.Fatalf("ForRuntime(duplicate) error = %v, want ErrInvalidSecret", err)
	}

	normal, err := ss.ForRuntime(ctx, []string{"API_KEY"})
	if err != nil {
		t.Fatalf("ForRuntime(API_KEY) error = %v", err)
	}
	if normal["API_KEY"] != "second" || normal["API_KEY_PREVIOUS"] != "first" {
		t.Fatalf("ForRuntime(API_KEY) = %v", normal)
	}
	independent, err := ss.ForRuntime(ctx, []string{"API_KEY_PREVIOUS"})
	if err != nil {
		t.Fatalf("ForRuntime(API_KEY_PREVIOUS) error = %v", err)
	}
	if independent["API_KEY_PREVIOUS"] != "independent" {
		t.Fatalf("ForRuntime(API_KEY_PREVIOUS) = %v", independent)
	}
}
