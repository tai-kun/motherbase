// Package secrets provides AES-256-GCM envelope encryption and two-generation
// secret rotation on top of the control-plane store.
package secrets

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/tai-kun/motherbase/internal/store"
)

// ErrSecretNotFound indicates a requested secret does not exist.
var ErrSecretNotFound = errors.New("secrets: secret not found")

// ErrDecrypt indicates secret ciphertext failed authentication or decryption.
var ErrDecrypt = errors.New("secrets: decryption failed")

// ErrInvalidKey indicates a master key is malformed or has the wrong length.
var ErrInvalidKey = errors.New("secrets: invalid master key")

// ErrInvalidSecret indicates an invalid secret name or value.
var ErrInvalidSecret = errors.New("secrets: invalid secret")

// ErrInvalidCiphertext indicates malformed key ring input.
var ErrInvalidCiphertext = errors.New("secrets: invalid ciphertext")

const (
	keySize           = 32
	nonceSize         = 12
	masterKeyEnv      = "MOTHERBASE_MASTER_KEY"
	masterKeyFilename = "master.key"
	previousSuffix    = "_PREVIOUS"
)

var secretNamePattern = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)

func parseKey(encoded string) ([]byte, error) {
	value := strings.TrimSpace(encoded)
	if value == "" {
		return nil, fmt.Errorf("%w: empty key", ErrInvalidKey)
	}
	encodings := []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding}
	for _, encoding := range encodings {
		decoded, err := encoding.DecodeString(value)
		if err != nil {
			continue
		}
		if len(decoded) != keySize {
			return nil, fmt.Errorf("%w: got %d bytes, want %d", ErrInvalidKey, len(decoded), keySize)
		}
		return decoded, nil
	}
	return nil, fmt.Errorf("%w: not valid base64", ErrInvalidKey)
}

// LoadOrCreateMasterKey returns the master key from the
// MOTHERBASE_MASTER_KEY environment variable when set, otherwise it loads or
// creates <dataDir>/master.key with 0600 permissions.
func LoadOrCreateMasterKey(dataDir string) ([]byte, error) {
	if env := strings.TrimSpace(os.Getenv(masterKeyEnv)); env != "" {
		key, err := parseKey(env)
		if err != nil {
			return nil, fmt.Errorf("load %s: %w", masterKeyEnv, err)
		}
		return key, nil
	}
	if dataDir == "" {
		return nil, fmt.Errorf("%w: empty data directory", ErrInvalidKey)
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("secrets: create data directory: %w", err)
	}
	cleanupMasterKeyTemps(dataDir)
	path := filepath.Join(dataDir, masterKeyFilename)
	if data, err := readMasterKeyFile(path); err == nil {
		if chmodErr := os.Chmod(path, 0o600); chmodErr != nil {
			return nil, fmt.Errorf("secrets: secure master key file: %w", chmodErr)
		}
		key, parseErr := parseKey(string(data))
		if parseErr != nil {
			return nil, fmt.Errorf("secrets: parse master key file: %w", parseErr)
		}
		return key, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("secrets: read master key file: %w", err)
	}

	key := make([]byte, keySize)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("secrets: generate master key: %w", err)
	}
	encoded := base64.StdEncoding.EncodeToString(key) + "\n"
	existing, created, err := createMasterKeyFile(
		dataDir,
		path,
		encoded,
		func(file *os.File) error { return file.Sync() },
		os.Link,
		syncMasterKeyDirectory,
	)
	if err != nil {
		return nil, err
	}
	if !created {
		if chmodErr := os.Chmod(path, 0o600); chmodErr != nil {
			return nil, fmt.Errorf("secrets: secure master key file: %w", chmodErr)
		}
		parsed, parseErr := parseKey(string(existing))
		if parseErr != nil {
			return nil, fmt.Errorf("secrets: parse master key file: %w", parseErr)
		}
		return parsed, nil
	}
	return key, nil
}

func syncMasterKeyDirectory(path string) error {
	handle, err := os.Open(path) //nolint:gosec // path is the configured secret data directory
	if err != nil {
		return err
	}
	syncErr := handle.Sync()
	closeErr := handle.Close()
	if syncErr != nil && !errors.Is(syncErr, syscall.EINVAL) && !errors.Is(syncErr, syscall.ENOTSUP) {
		return syncErr
	}
	return closeErr
}

func cleanupMasterKeyTemps(dataDir string) {
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		return
	}
	const prefix = ".master.key.tmp-"
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), prefix) {
			_ = os.Remove(filepath.Join(dataDir, entry.Name()))
		}
	}
}

func createMasterKeyFile(
	dataDir, path, encoded string,
	fileSync func(*os.File) error,
	link func(string, string) error,
	dirSync func(string) error,
) (data []byte, created bool, err error) {
	temp, err := os.CreateTemp(dataDir, ".master.key.tmp-*")
	if err != nil {
		return nil, false, fmt.Errorf("secrets: create master key temp file: %w", err)
	}
	tempName := temp.Name()
	closed := false
	defer func() {
		if !closed {
			_ = temp.Close()
		}
		_ = os.Remove(tempName)
	}()
	if err := temp.Chmod(0o600); err != nil {
		return nil, false, fmt.Errorf("secrets: secure master key temp file: %w", err)
	}
	if _, err := temp.WriteString(encoded); err != nil {
		return nil, false, fmt.Errorf("secrets: write master key file: %w", err)
	}
	if err := fileSync(temp); err != nil {
		return nil, false, fmt.Errorf("secrets: sync master key file: %w", err)
	}
	if err := temp.Close(); err != nil {
		return nil, false, fmt.Errorf("secrets: close master key file: %w", err)
	}
	closed = true
	if err := link(tempName, path); err != nil {
		if errors.Is(err, os.ErrExist) {
			data, readErr := readMasterKeyFile(path)
			if readErr != nil {
				return nil, false, fmt.Errorf("secrets: read master key file: %w", readErr)
			}
			return data, false, nil
		}
		return nil, false, fmt.Errorf("secrets: create master key file: %w", err)
	}
	_ = os.Remove(tempName)
	if err := dirSync(dataDir); err != nil {
		return nil, false, fmt.Errorf("secrets: sync data directory: %w", err)
	}
	return nil, true, nil
}

//nolint:gosec // fixed master.key filename under configured dataDir
func readMasterKeyFile(path string) ([]byte, error) {
	return os.ReadFile(path)
}

type keyRing struct {
	primary  cipher.AEAD
	previous []cipher.AEAD
}

func newKeyRing(primary []byte, previous ...[]byte) (*keyRing, error) {
	if len(primary) != keySize {
		return nil, fmt.Errorf("%w: primary key must be %d bytes", ErrInvalidKey, keySize)
	}
	primaryAEAD, err := newAEAD(primary)
	if err != nil {
		return nil, err
	}
	ring := &keyRing{primary: primaryAEAD, previous: make([]cipher.AEAD, 0, len(previous))}
	for _, key := range previous {
		if len(key) != keySize {
			return nil, fmt.Errorf("%w: previous key must be %d bytes", ErrInvalidKey, keySize)
		}
		aead, err := newAEAD(key)
		if err != nil {
			return nil, err
		}
		ring.previous = append(ring.previous, aead)
	}
	return ring, nil
}

func newAEAD(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidKey, err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidKey, err)
	}
	return aead, nil
}

func (k *keyRing) encrypt(plaintext, aad []byte) (nonce, ciphertext []byte, err error) {
	nonce = make([]byte, nonceSize)
	if _, err := rand.Read(nonce); err != nil {
		return nil, nil, fmt.Errorf("secrets: generate nonce: %w", err)
	}
	ciphertext = k.primary.Seal(nil, nonce, plaintext, aad)
	return nonce, ciphertext, nil
}

func (k *keyRing) decrypt(nonce, ciphertext, aad []byte) ([]byte, error) {
	if len(nonce) != nonceSize {
		return nil, ErrDecrypt
	}
	if plaintext, err := k.primary.Open(nil, nonce, ciphertext, aad); err == nil {
		return plaintext, nil
	}
	for _, aead := range k.previous {
		if plaintext, err := aead.Open(nil, nonce, ciphertext, aad); err == nil {
			return plaintext, nil
		}
	}
	return nil, ErrDecrypt
}

// Store encrypts secret values before persisting them in the control-plane
// store.
type Store struct {
	st   *store.Store
	mu   sync.RWMutex
	ring *keyRing
}

// New creates a secrets store using key as the primary key and optional
// previous keys for decryption during key rotation.
func New(st *store.Store, key []byte, previousKeys ...[]byte) (*Store, error) {
	if st == nil {
		return nil, fmt.Errorf("%w: store is required", ErrInvalidSecret)
	}
	ring, err := newKeyRing(key, previousKeys...)
	if err != nil {
		return nil, err
	}
	return &Store{st: st, ring: ring}, nil
}

func validateSecretName(name string) error {
	if !secretNamePattern.MatchString(name) {
		return fmt.Errorf("%w: invalid name %q", ErrInvalidSecret, name)
	}
	return nil
}

func secretAAD(name string, version uint32) []byte {
	return []byte(name + "\x00" + strconv.FormatUint(uint64(version), 10))
}

// Set validates and encrypts value as the next version of name.
func (s *Store) Set(ctx context.Context, name, value string) (store.SecretMetadata, error) {
	if err := validateSecretName(name); err != nil {
		return store.SecretMetadata{}, err
	}
	if value == "" {
		return store.SecretMetadata{}, fmt.Errorf("%w: value is required", ErrInvalidSecret)
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	meta, err := s.st.AddSecretVersionWith(ctx, name, time.Now().UTC(), func(nextVersion uint32) ([]byte, []byte, error) {
		return s.ring.encrypt([]byte(value), secretAAD(name, nextVersion))
	})
	if err != nil {
		return store.SecretMetadata{}, err
	}
	return meta, nil
}

// List returns metadata for all secrets sorted by name.
func (s *Store) List(ctx context.Context) ([]store.SecretMetadata, error) {
	return s.st.ListSecretMetadata(ctx)
}

// Delete removes all versions of name.
func (s *Store) Delete(ctx context.Context, name string) error {
	if err := validateSecretName(name); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.st.DeleteSecret(ctx, name)
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("%w: %s", ErrSecretNotFound, name)
	}
	return err
}

// Resolve decrypts and returns the current value of name.
func (s *Store) Resolve(ctx context.Context, name string) (string, error) {
	current, _, _, err := s.ResolveCurrentAndPrevious(ctx, name)
	return current, err
}

// ResolveCurrentAndPrevious decrypts the active and previous versions of name.
func (s *Store) ResolveCurrentAndPrevious(ctx context.Context, name string) (current, previous string, hasPrevious bool, err error) {
	if err := validateSecretName(name); err != nil {
		return "", "", false, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	versions, err := s.st.SecretVersions(ctx, name)
	if errors.Is(err, store.ErrNotFound) {
		return "", "", false, fmt.Errorf("%w: %s", ErrSecretNotFound, name)
	}
	if err != nil {
		return "", "", false, err
	}
	currentPlain, err := s.decryptVersion(name, versions[0])
	if err != nil {
		return "", "", false, err
	}
	if len(versions) < 2 {
		return string(currentPlain), "", false, nil
	}
	previousPlain, err := s.decryptVersion(name, versions[1])
	if err != nil {
		return "", "", false, err
	}
	return string(currentPlain), string(previousPlain), true, nil
}

func (s *Store) decryptVersion(name string, version store.SecretCiphertext) ([]byte, error) {
	if version.Name != name {
		return nil, fmt.Errorf("%w: %s", ErrDecrypt, name)
	}
	plain, err := s.ring.decrypt(version.Nonce, version.Ciphertext, secretAAD(name, version.Version))
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrDecrypt, name)
	}
	return plain, nil
}

// ForRuntime resolves requested secrets into runtime environment variables.
// Each name maps to its current value and, when present, NAME_PREVIOUS maps to
// the previous generation. The "_PREVIOUS" suffix is reserved for that
// generated value; requested names that would collide fail closed.
func (s *Store) ForRuntime(ctx context.Context, names []string) (map[string]string, error) {
	if err := validateRuntimeSecretNames(names); err != nil {
		return nil, err
	}
	resolved := make(map[string]string, len(names)*2)
	for _, name := range names {
		current, previous, hasPrevious, err := s.ResolveCurrentAndPrevious(ctx, name)
		if err != nil {
			return nil, err
		}
		resolved[name] = current
		if hasPrevious {
			resolved[name+previousSuffix] = previous
		}
	}
	return resolved, nil
}

func validateRuntimeSecretNames(names []string) error {
	requested := make(map[string]struct{}, len(names))
	for _, name := range names {
		if err := validateSecretName(name); err != nil {
			return err
		}
		if _, duplicate := requested[name]; duplicate {
			return fmt.Errorf("%w: duplicate runtime secret %q", ErrInvalidSecret, name)
		}
		requested[name] = struct{}{}
	}
	for _, name := range names {
		generated := name + previousSuffix
		if _, collision := requested[generated]; collision {
			return fmt.Errorf("%w: secret %q collides with reserved generated name %q", ErrInvalidSecret, name, generated)
		}
	}
	return nil
}

// RotateKey re-encrypts every stored secret version with newKey and makes it
// the primary key. It returns the number of ciphertext versions rotated.
func (s *Store) RotateKey(ctx context.Context, newKey []byte) (int, error) {
	newRing, err := newKeyRing(newKey)
	if err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	metas, err := s.st.ListSecretMetadata(ctx)
	if err != nil {
		return 0, err
	}
	updates := make(map[string][]store.SecretCiphertext, len(metas))
	rotated := 0
	for _, meta := range metas {
		versions, err := s.st.SecretVersions(ctx, meta.Name)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return 0, err
		}
		entries := make([]store.SecretCiphertext, 0, len(versions))
		for _, version := range versions {
			plain, err := s.decryptVersion(meta.Name, version)
			if err != nil {
				return 0, err
			}
			nonce, ciphertext, err := newRing.encrypt(plain, secretAAD(meta.Name, version.Version))
			if err != nil {
				return 0, err
			}
			entries = append(entries, store.SecretCiphertext{
				Name:       meta.Name,
				Version:    version.Version,
				Nonce:      nonce,
				Ciphertext: ciphertext,
			})
			rotated++
		}
		updates[meta.Name] = entries
	}
	if len(updates) > 0 {
		if err := s.st.ReplaceAllSecretCiphertexts(ctx, updates, time.Now().UTC()); err != nil {
			return 0, err
		}
	}
	s.ring = newRing
	return rotated, nil
}
