package artifacts

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tai-kun/motherbase/internal/store"
)

//nolint:gocritic // test helper returns multiple values
func newInternalTestStore(t *testing.T) (*Store, *store.Store, string) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "metadata.db"))
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	as, err := New(dir, st)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return as, st, dir
}

func testDigest(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

func assertNoUploadTemps(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		t.Fatalf("ReadDir(%s) error = %v", dir, err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".upload-") {
			t.Fatalf("leftover upload temp file %q in %s", entry.Name(), dir)
		}
	}
}

func TestWriteFileAtomicFaultInjection(t *testing.T) {
	content := []byte("artifact-content")
	cases := []struct {
		name  string
		apply func(*Store)
	}{
		{
			name: "file sync failure",
			apply: func(s *Store) {
				s.fileSync = func(*os.File) error { return errors.New("sync boom") }
			},
		},
		{
			name: "rename failure",
			apply: func(s *Store) {
				s.rename = func(string, string) error { return errors.New("rename boom") }
			},
		},
		{
			name: "directory sync failure",
			apply: func(s *Store) {
				s.dirSync = func(string) error { return errors.New("dir sync boom") }
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			as, _, dir := newInternalTestStore(t)
			tc.apply(as)
			targetDir := filepath.Join(dir, "artifacts", "api", testDigest(content))
			target := filepath.Join(targetDir, "app.js")

			_, err := as.Upload(context.Background(), "api", "app.js", content, "")
			if err == nil {
				t.Fatal("Upload() error = nil, want injected failure")
			}
			if _, statErr := os.Stat(target); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("target exists after failed upload: %v", statErr)
			}
			assertNoUploadTemps(t, targetDir)
		})
	}
}

func TestUploadRegisterFailureCleansNewFileOnly(t *testing.T) {
	t.Run("new file cleanup", func(t *testing.T) {
		as, _, dir := newInternalTestStore(t)
		as.register = func(context.Context, *store.Store, string, string, string, string, int64, time.Time) (store.Artifact, error) {
			return store.Artifact{}, errors.New("register boom")
		}
		content := []byte("new-artifact")
		targetDir := filepath.Join(dir, "artifacts", "api", testDigest(content))
		target := filepath.Join(targetDir, "app.js")

		_, err := as.Upload(context.Background(), "api", "app.js", content, "")
		if err == nil {
			t.Fatal("Upload() error = nil, want register failure")
		}
		if _, statErr := os.Stat(target); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("new artifact file not cleaned up: %v", statErr)
		}
		assertNoUploadTemps(t, targetDir)
	})

	t.Run("preexisting file preserved", func(t *testing.T) {
		as, _, dir := newInternalTestStore(t)
		as.register = func(context.Context, *store.Store, string, string, string, string, int64, time.Time) (store.Artifact, error) {
			return store.Artifact{}, errors.New("register boom")
		}
		content := []byte("existing-artifact")
		targetDir := filepath.Join(dir, "artifacts", "api", testDigest(content))
		target := filepath.Join(targetDir, "app.js")
		if err := os.MkdirAll(targetDir, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte("preexisting"), 0o640); err != nil {
			t.Fatal(err)
		}

		if _, err := as.Upload(context.Background(), "api", "app.js", content, ""); err == nil {
			t.Fatal("Upload() error = nil, want register failure")
		}
		if _, statErr := os.Stat(target); statErr != nil {
			t.Fatalf("preexisting artifact file was removed: %v", statErr)
		}
		assertNoUploadTemps(t, targetDir)
	})
}
