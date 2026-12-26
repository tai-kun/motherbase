package secrets

import (
	"bytes"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func assertNoMasterKeyTemps(t *testing.T, dataDir string) {
	t.Helper()
	entries, err := os.ReadDir(dataDir)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		t.Fatalf("ReadDir(%s) error = %v", dataDir, err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".master.key.tmp-") {
			t.Fatalf("leftover master key temp file %q", entry.Name())
		}
	}
}

func TestParseKey(t *testing.T) {
	// Arrange
	raw := bytes.Repeat([]byte{0x42}, 32)
	tests := []struct {
		name    string
		input   string
		wantErr bool
	}{
		{name: "standard", input: base64.StdEncoding.EncodeToString(raw)},
		{name: "standard with whitespace", input: "  " + base64.StdEncoding.EncodeToString(raw) + "\n"},
		{name: "raw", input: base64.RawStdEncoding.EncodeToString(raw)},
		{name: "empty", input: "  ", wantErr: true},
		{name: "invalid base64", input: "not base64!!!", wantErr: true},
		{name: "short key", input: base64.StdEncoding.EncodeToString(make([]byte, 16)), wantErr: true},
		{name: "long key", input: base64.StdEncoding.EncodeToString(make([]byte, 33)), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			key, err := parseKey(tt.input)

			// Assert
			if tt.wantErr {
				if !errors.Is(err, ErrInvalidKey) {
					t.Fatalf("ParseKey() error = %v, want ErrInvalidKey", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseKey() error = %v", err)
			}
			if !bytes.Equal(key, raw) {
				t.Errorf("key mismatch")
			}
		})
	}
}

func TestLoadOrCreateMasterKeyFaultInjection(t *testing.T) {
	t.Setenv(masterKeyEnv, "")
	syncFile := func(file *os.File) error { return file.Sync() }
	newKey := bytes.Repeat([]byte{0x11}, keySize)
	newEncoded := base64.StdEncoding.EncodeToString(newKey) + "\n"
	makeDataDir := func(t *testing.T) string {
		t.Helper()
		dir := filepath.Join(t.TempDir(), "data")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("MkdirAll() error = %v", err)
		}
		return dir
	}

	t.Run("file sync failure", func(t *testing.T) {
		dir := makeDataDir(t)
		path := filepath.Join(dir, masterKeyFilename)
		syncErr := errors.New("sync boom")
		if _, _, err := createMasterKeyFile(dir, path, newEncoded, func(*os.File) error { return syncErr }, os.Link, syncMasterKeyDirectory); err == nil {
			t.Fatal("createMasterKeyFile() error = nil, want sync failure")
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("master.key exists after sync failure: %v", err)
		}
		assertNoMasterKeyTemps(t, dir)
	})

	t.Run("link failure", func(t *testing.T) {
		dir := makeDataDir(t)
		path := filepath.Join(dir, masterKeyFilename)
		linkErr := errors.New("link boom")
		if _, _, err := createMasterKeyFile(dir, path, newEncoded, syncFile, func(string, string) error { return linkErr }, syncMasterKeyDirectory); err == nil {
			t.Fatal("createMasterKeyFile() error = nil, want link failure")
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("master.key exists after link failure: %v", err)
		}
		assertNoMasterKeyTemps(t, dir)
	})

	t.Run("directory sync failure", func(t *testing.T) {
		dir := makeDataDir(t)
		path := filepath.Join(dir, masterKeyFilename)
		dirSyncErr := errors.New("dir sync boom")
		if _, _, err := createMasterKeyFile(dir, path, newEncoded, syncFile, os.Link, func(string) error { return dirSyncErr }); err == nil {
			t.Fatal("createMasterKeyFile() error = nil, want dir sync failure")
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("master.key missing after committed link: %v", err)
		}
		assertNoMasterKeyTemps(t, dir)
	})

	t.Run("existing race", func(t *testing.T) {
		dir := makeDataDir(t)
		path := filepath.Join(dir, masterKeyFilename)
		existingKey := bytes.Repeat([]byte{0x5a}, keySize)
		existingEncoded := base64.StdEncoding.EncodeToString(existingKey) + "\n"
		linkWinner := func(_, newPath string) error {
			if err := os.WriteFile(newPath, []byte(existingEncoded), 0o600); err != nil {
				return err
			}
			return os.ErrExist
		}

		data, created, err := createMasterKeyFile(dir, path, newEncoded, syncFile, linkWinner, syncMasterKeyDirectory)
		if err != nil {
			t.Fatalf("createMasterKeyFile() error = %v", err)
		}
		if created {
			t.Fatal("createMasterKeyFile() created = true, want false")
		}
		parsed, err := parseKey(string(data))
		if err != nil {
			t.Fatalf("parseKey() error = %v", err)
		}
		if !bytes.Equal(parsed, existingKey) {
			t.Fatal("createMasterKeyFile() did not return existing race winner")
		}
		assertNoMasterKeyTemps(t, dir)
	})

	t.Run("stale temp cleanup", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "data")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		stale := filepath.Join(dir, ".master.key.tmp-stale")
		if err := os.WriteFile(stale, []byte("partial"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadOrCreateMasterKey(dir); err != nil {
			t.Fatalf("LoadOrCreateMasterKey() error = %v", err)
		}
		if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("stale temp not removed: %v", err)
		}
	})
}
