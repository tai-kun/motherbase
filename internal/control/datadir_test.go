package control

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestEnsurePrivateDataDirModes(t *testing.T) {
	cases := []struct {
		name     string
		existing bool
	}{
		{name: "nested missing directory", existing: false},
		{name: "existing directory corrected", existing: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "nested", "data")
			if tc.existing {
				path = filepath.Join(t.TempDir(), "data")
				if err := os.Mkdir(path, 0o755); err != nil {
					t.Fatalf("Mkdir() error = %v", err)
				}
			}
			if err := ensurePrivateDataDir(path); err != nil {
				t.Fatalf("ensurePrivateDataDir() error = %v", err)
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatalf("Stat() error = %v", err)
			}
			if !info.IsDir() || info.Mode().Perm() != 0o700 {
				t.Fatalf("data dir mode = %v, want directory 0700", info.Mode())
			}
		})
	}
}

func TestEnsurePrivateDataDirPermissionFallbackProbesWritableDirectory(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{"os permission", os.ErrPermission},
		{"wrapped permission", fmt.Errorf("chmod failed: %w", os.ErrPermission)},
		{"eperm", syscall.EPERM},
		{"eacces", syscall.EACCES},
		{"erofs", syscall.EROFS},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "data")
			if err := os.Mkdir(path, 0o755); err != nil {
				t.Fatalf("Mkdir() error = %v", err)
			}
			chmod := func(string, fs.FileMode) error {
				return tc.err
			}
			probe := func(string) error {
				return probeDataDirWritable(path)
			}
			if err := ensurePrivateDataDirWith(path, chmod, probe); err != nil {
				t.Fatalf("ensurePrivateDataDirWith() error = %v", err)
			}
			entries, err := os.ReadDir(path)
			if err != nil {
				t.Fatalf("ReadDir() error = %v", err)
			}
			if len(entries) != 0 {
				t.Fatalf("probe left files behind: %+v", entries)
			}
		})
	}
}

func TestEnsurePrivateDataDirPermissionFallbackProbeFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatalf("Mkdir() error = %v", err)
	}
	probeErr := errors.New("probe boom")
	err := ensurePrivateDataDirWith(path,
		func(string, fs.FileMode) error { return os.ErrPermission },
		func(got string) error {
			if got != path {
				t.Fatalf("probe(%q), want %q", got, path)
			}
			return probeErr
		},
	)
	if err == nil {
		t.Fatal("ensurePrivateDataDirWith() succeeded with failing probe")
	}
	if !strings.Contains(err.Error(), "data directory is not writable") {
		t.Fatalf("error = %v, want not writable message", err)
	}
	if !errors.Is(err, os.ErrPermission) || !errors.Is(err, probeErr) {
		t.Fatalf("error = %v, want joined chmod and probe errors", err)
	}
}

func TestEnsurePrivateDataDirUnexpectedChmodErrorFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data")
	chmodErr := errors.New("unexpected io failure")
	err := ensurePrivateDataDirWith(path,
		func(string, fs.FileMode) error { return chmodErr },
		func(string) error { return nil },
	)
	if err == nil {
		t.Fatal("ensurePrivateDataDirWith() succeeded with unexpected chmod error")
	}
	if !errors.Is(err, chmodErr) || !strings.Contains(err.Error(), "secure data directory") {
		t.Fatalf("error = %v, want wrapped chmod error", err)
	}
}

func TestEnsurePrivateDataDirRejectsNonDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data-file")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	err := ensurePrivateDataDirWith(path,
		func(string, fs.FileMode) error { return nil },
		nil,
	)
	if err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("error = %v, want not a directory", err)
	}
}
