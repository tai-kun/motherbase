package artifacts_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tai-kun/motherbase/internal/artifacts"
	"github.com/tai-kun/motherbase/internal/store"
)

type testEnv struct {
	st  *store.Store
	as  *artifacts.Store
	dir string
	ctx context.Context
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "motherbase.db"))
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	as, err := artifacts.New(filepath.Join(dir, "data"), st)
	if err != nil {
		t.Fatalf("artifacts.New() error = %v", err)
	}
	return &testEnv{st: st, as: as, dir: dir, ctx: context.Background()}
}

func digestOf(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func TestNewValidationAndDirectory(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	if _, err := artifacts.New("", st); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("New(empty dir) error = %v, want ErrInvalid", err)
	}
	if _, err := artifacts.New(t.TempDir(), nil); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("New(nil store) error = %v, want ErrInvalid", err)
	}
	dataDir := filepath.Join(t.TempDir(), "data")
	as, err := artifacts.New(dataDir, st)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	info, err := os.Stat(filepath.Join(dataDir, "artifacts"))
	if err != nil {
		t.Fatalf("stat artifacts dir: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o750 {
		t.Errorf("artifacts dir mode = %o, want 750", got)
	}
	if as.DataDir != dataDir {
		t.Errorf("DataDir = %q, want %q", as.DataDir, dataDir)
	}
}

func TestUploadFilesDigestAndDefaults(t *testing.T) {
	// Arrange
	env := newTestEnv(t)
	content := []byte("console.log('hi');")

	// Act
	artifact, err := env.as.Upload(env.ctx, "api", "app.js", content, "")

	// Assert
	if err != nil {
		t.Fatalf("Upload() error = %v", err)
	}
	wantDigest := digestOf(string(content))
	if artifact.Workload != "api" || artifact.Digest != wantDigest || artifact.Filename != "app.js" ||
		artifact.MediaType != "text/javascript" || artifact.Generation != 1 || artifact.SizeBytes != int64(len(content)) {
		t.Errorf("artifact = %+v", artifact)
	}
	if artifact.CreatedAt.IsZero() {
		t.Error("CreatedAt must be set")
	}
	path := env.as.Path("api", wantDigest, "app.js")
	if path != filepath.Join(env.as.DataDir, "artifacts", "api", wantDigest, "app.js") {
		t.Errorf("Path() = %q", path)
	}
	if env.as.ArtifactFilePath(artifact) != path {
		t.Errorf("ArtifactFilePath() = %q, want %q", env.as.ArtifactFilePath(artifact), path)
	}
	if rel := env.as.RelativePath("api", wantDigest, "app.js"); rel != "artifacts/api/"+wantDigest+"/app.js" {
		t.Errorf("RelativePath() = %q", rel)
	}
	if err := artifacts.EnsureValidRelativePath(env.as.RelativePath("api", wantDigest, "app.js")); err != nil {
		t.Errorf("EnsureValidRelativePath(valid) error = %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read artifact: %v", err)
	}
	if !bytes.Equal(got, content) {
		t.Errorf("file content = %q, want %q", got, content)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o640 {
		t.Errorf("file mode = %o, want 640", mode)
	}
	for _, dir := range []string{
		filepath.Join(env.as.DataDir, "artifacts", "api"),
		filepath.Join(env.as.DataDir, "artifacts", "api", wantDigest),
	} {
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatalf("stat dir %s: %v", dir, err)
		}
		if mode := info.Mode().Perm(); mode != 0o750 {
			t.Errorf("dir %s mode = %o, want 750", dir, mode)
		}
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "app.js" {
		t.Errorf("unexpected directory entries: %v", entries)
	}
}

func TestUploadMediaTypesAndZeroContent(t *testing.T) {
	env := newTestEnv(t)
	cases := []struct {
		filename string
		media    string
		custom   string
		want     string
	}{
		{filename: "mod.mjs", want: "text/javascript"},
		{filename: "mod.MJS", want: "text/javascript"},
		{filename: "guest.wasm", want: "application/wasm"},
		{filename: "blob.bin", want: "application/octet-stream"},
		{filename: "custom.js", custom: "application/x-custom", want: "application/x-custom"},
	}
	for _, tc := range cases {
		artifact, err := env.as.Upload(env.ctx, "api", tc.filename, []byte(tc.filename), tc.custom)
		if err != nil {
			t.Fatalf("Upload(%s) error = %v", tc.filename, err)
		}
		if artifact.MediaType != tc.want {
			t.Errorf("Upload(%s) media type = %q, want %q", tc.filename, artifact.MediaType, tc.want)
		}
	}
	empty, err := env.as.Upload(env.ctx, "api", "empty.txt", nil, "")
	if err != nil {
		t.Fatalf("Upload(empty) error = %v", err)
	}
	if empty.SizeBytes != 0 || empty.Digest != digestOf("") {
		t.Errorf("empty artifact = %+v", empty)
	}
}

func TestUploadDedupeAndGenerations(t *testing.T) {
	// Arrange
	env := newTestEnv(t)
	firstContent := []byte("version one")
	secondContent := []byte("version two")

	// Act
	first, err := env.as.Upload(env.ctx, "api", "app.js", firstContent, "")
	if err != nil {
		t.Fatal(err)
	}
	duplicate, err := env.as.Upload(env.ctx, "api", "app.js", firstContent, "")
	if err != nil {
		t.Fatal(err)
	}
	renamedDuplicate, err := env.as.Upload(env.ctx, "api", "renamed.js", firstContent, "")
	if err != nil {
		t.Fatal(err)
	}
	second, err := env.as.Upload(env.ctx, "api", "app.js", secondContent, "")
	if err != nil {
		t.Fatal(err)
	}
	otherWorkload, err := env.as.Upload(env.ctx, "worker", "app.js", firstContent, "")
	if err != nil {
		t.Fatal(err)
	}

	// Assert
	if first.Generation != 1 || duplicate.Generation != 1 || renamedDuplicate.Generation != 1 {
		t.Errorf("dedupe generations = %d, %d, %d, want all 1", first.Generation, duplicate.Generation, renamedDuplicate.Generation)
	}
	if duplicate.Digest != first.Digest || renamedDuplicate.Digest != first.Digest {
		t.Error("dedupe must keep the same digest")
	}
	if second.Generation != 2 || second.Digest == first.Digest {
		t.Errorf("second = %+v", second)
	}
	if otherWorkload.Generation != 1 {
		t.Errorf("other workload generation = %d, want 1", otherWorkload.Generation)
	}
	firstPath := env.as.ArtifactFilePath(first)
	secondPath := env.as.ArtifactFilePath(second)
	if firstPath == secondPath {
		t.Error("different digests must not share paths")
	}
	firstBytes, err := os.ReadFile(firstPath)
	if err != nil {
		t.Fatalf("read first artifact: %v", err)
	}
	if !bytes.Equal(firstBytes, firstContent) {
		t.Errorf("first artifact was clobbered: %q", firstBytes)
	}
	secondBytes, err := os.ReadFile(secondPath)
	if err != nil {
		t.Fatalf("read second artifact: %v", err)
	}
	if !bytes.Equal(secondBytes, secondContent) {
		t.Errorf("second artifact = %q", secondBytes)
	}
	if _, err := os.Stat(env.as.Path("api", first.Digest, "renamed.js")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("renamed duplicate should not create an extra file: %v", err)
	}
	listed, err := env.st.ListArtifacts(env.ctx, "api")
	if err != nil || len(listed) != 2 || listed[0].Generation != 2 {
		t.Fatalf("ListArtifacts() = %+v, %v", listed, err)
	}
}

func TestUploadRestoresMissingFileForExistingMetadata(t *testing.T) {
	// Arrange
	env := newTestEnv(t)
	content := []byte("repair me")
	artifact, err := env.as.Upload(env.ctx, "api", "app.js", content, "")
	if err != nil {
		t.Fatal(err)
	}
	path := env.as.ArtifactFilePath(artifact)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}

	// Act
	repaired, err := env.as.Upload(env.ctx, "api", "other.js", content, "")

	// Assert
	if err != nil {
		t.Fatalf("Upload() repair error = %v", err)
	}
	if repaired.Generation != artifact.Generation || repaired.Filename != "app.js" {
		t.Errorf("repaired artifact = %+v, want original metadata", repaired)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read repaired file: %v", err)
	}
	if !bytes.Equal(data, content) {
		t.Errorf("repaired content = %q", data)
	}
}

func TestUploadRepairsCorruptedExistingArtifact(t *testing.T) {
	// Arrange
	env := newTestEnv(t)
	content := []byte("consistent-content")
	artifact, err := env.as.Upload(env.ctx, "api", "app.js", content, "")
	if err != nil {
		t.Fatal(err)
	}
	path := env.as.ArtifactFilePath(artifact)
	sameSizeCorrupt := bytes.Repeat([]byte("z"), len(content))
	if err := os.WriteFile(path, sameSizeCorrupt, 0o640); err != nil {
		t.Fatal(err)
	}

	// Act
	repaired, err := env.as.Upload(env.ctx, "api", "app.js", content, "")

	// Assert
	if err != nil {
		t.Fatalf("Upload() same-size corrupt repair error = %v", err)
	}
	if repaired.Generation != artifact.Generation || repaired.Digest != artifact.Digest {
		t.Errorf("repaired artifact = %+v, want original", repaired)
	}
	stored, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(stored, content) {
		t.Errorf("same-size corrupt content was not repaired: %q", stored)
	}

	if err := os.WriteFile(path, []byte("short"), 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := env.as.Upload(env.ctx, "api", "app.js", content, ""); err != nil {
		t.Fatalf("Upload() truncated repair error = %v", err)
	}
	stored, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(stored, content) {
		t.Errorf("truncated content was not repaired: %q", stored)
	}
}

func TestRollbackRejectsMissingOrCorruptArtifact(t *testing.T) {
	env := newTestEnv(t)
	gen1, err := env.as.Upload(env.ctx, "api", "app.js", []byte("one"), "")
	if err != nil {
		t.Fatal(err)
	}
	gen2, err := env.as.Upload(env.ctx, "api", "app.js", []byte("two"), "")
	if err != nil {
		t.Fatal(err)
	}
	if err := env.st.UpsertWorkloadState(env.ctx, store.WorkloadState{
		Name:             "api",
		ActiveDigest:     gen2.Digest,
		ActiveGeneration: gen2.Generation,
		Status:           "ready",
		UpdatedAt:        time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	path := env.as.ArtifactFilePath(gen1)

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := env.as.RollbackTarget(env.ctx, "api", 0); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("RollbackTarget(missing file) error = %v, want ErrNotFound", err)
	}
	if _, err := env.as.Rollback(env.ctx, "api", 0); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Rollback(missing file) error = %v, want ErrNotFound", err)
	}
	state, err := env.st.GetWorkloadState(env.ctx, "api")
	if err != nil || state.ActiveGeneration != gen2.Generation || state.ActiveDigest != gen2.Digest {
		t.Fatalf("state changed after missing file rollback rejection: %+v, %v", state, err)
	}

	if err := os.WriteFile(path, []byte("bad"), 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := env.as.RollbackTarget(env.ctx, "api", 0); err == nil {
		t.Error("RollbackTarget(corrupt file) error = nil, want error")
	}
	if _, err := env.as.Rollback(env.ctx, "api", 0); err == nil {
		t.Error("Rollback(corrupt file) error = nil, want error")
	}
	state, err = env.st.GetWorkloadState(env.ctx, "api")
	if err != nil || state.ActiveGeneration != gen2.Generation || state.ActiveDigest != gen2.Digest {
		t.Fatalf("state changed after corrupt file rollback rejection: %+v, %v", state, err)
	}
}

func TestUploadValidation(t *testing.T) {
	env := newTestEnv(t)
	badWorkloads := []string{"", "../evil", "API", "1api", "api_bad", strings.Repeat("a", 64), "api/service"}
	for _, workload := range badWorkloads {
		if _, err := env.as.Upload(env.ctx, workload, "app.js", []byte("x"), ""); !errors.Is(err, store.ErrInvalid) {
			t.Errorf("Upload(workload=%q) error = %v, want ErrInvalid", workload, err)
		}
	}
	badFilenames := []string{"", ".", "..", "../app.js", "dir/app.js", `dir\app.js`, "/etc/passwd", "a\x00b"}
	for _, filename := range badFilenames {
		if _, err := env.as.Upload(env.ctx, "api", filename, []byte("x"), ""); !errors.Is(err, store.ErrInvalid) {
			t.Errorf("Upload(filename=%q) error = %v, want ErrInvalid", filename, err)
		}
	}
	// Ensure no files escaped the artifacts root.
	artifactsRoot := filepath.Join(env.as.DataDir, "artifacts")
	if _, err := os.Stat(filepath.Join(env.as.DataDir, "evil")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("traversal created file outside root: %v", err)
	}
	if entries, err := os.ReadDir(artifactsRoot); err != nil || len(entries) != 0 {
		t.Errorf("artifacts root entries after invalid uploads = %v, %v", entries, err)
	}
}

func TestEnsureValidRelativePath(t *testing.T) {
	digest := digestOf("x")
	valid := "artifacts/api/" + digest + "/app.js"
	if err := artifacts.EnsureValidRelativePath(valid); err != nil {
		t.Errorf("valid path error = %v", err)
	}
	invalid := []string{
		"",
		"/artifacts/api/" + digest + "/app.js",
		"artifacts/../" + digest + "/app.js",
		"artifacts/API/" + digest + "/app.js",
		"artifacts/api/notadigest/app.js",
		"artifacts/api/" + digest + "/../app.js",
		"artifacts/api/" + digest + "/sub/app.js",
		`artifacts\api\` + digest + `\app.js`,
		"other/api/" + digest + "/app.js",
		"artifacts/api/" + digest + "/.",
		"artifacts/api/" + digest + "/",
	}
	for _, rel := range invalid {
		if err := artifacts.EnsureValidRelativePath(rel); !errors.Is(err, store.ErrInvalid) {
			t.Errorf("EnsureValidRelativePath(%q) error = %v, want ErrInvalid", rel, err)
		}
	}
}

func TestRollback(t *testing.T) {
	// Arrange
	env := newTestEnv(t)
	gen1, err := env.as.Upload(env.ctx, "api", "app.js", []byte("one"), "")
	if err != nil {
		t.Fatal(err)
	}
	gen2, err := env.as.Upload(env.ctx, "api", "app.js", []byte("two"), "")
	if err != nil {
		t.Fatal(err)
	}
	gen3, err := env.as.Upload(env.ctx, "api", "app.js", []byte("three"), "")
	if err != nil {
		t.Fatal(err)
	}
	if err := env.st.UpsertWorkloadState(env.ctx, store.WorkloadState{
		Name:             "api",
		ActiveDigest:     gen3.Digest,
		ActiveGeneration: gen3.Generation,
		Status:           "ready",
		Message:          "serving",
		Endpoint:         "https://api.example.com",
		DesiredReplicas:  2,
		ReadyReplicas:    2,
		UpdatedAt:        time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	// Act: rollback to previous
	rolled, err := env.as.Rollback(env.ctx, "api", 0)

	// Assert
	if err != nil {
		t.Fatalf("Rollback(previous) error = %v", err)
	}
	if rolled.Generation != gen2.Generation || rolled.Digest != gen2.Digest {
		t.Errorf("rollback target = %+v, want gen2", rolled)
	}
	state, err := env.st.GetWorkloadState(env.ctx, "api")
	if err != nil {
		t.Fatal(err)
	}
	if state.ActiveGeneration != gen2.Generation || state.ActiveDigest != gen2.Digest {
		t.Errorf("state active = %d/%s, want gen2", state.ActiveGeneration, state.ActiveDigest)
	}
	if state.Status != "ready" || state.Message != "serving" || state.Endpoint != "https://api.example.com" || state.DesiredReplicas != 2 || state.ReadyReplicas != 2 {
		t.Errorf("rollback must preserve status fields: %+v", state)
	}
	for _, artifact := range []store.Artifact{gen1, gen2, gen3} {
		if _, err := os.Stat(env.as.ArtifactFilePath(artifact)); err != nil {
			t.Errorf("artifact file for gen %d should be retained: %v", artifact.Generation, err)
		}
	}

	// Act: previous rollback again
	rolled, err = env.as.Rollback(env.ctx, "api", 0)
	if err != nil {
		t.Fatalf("second Rollback(previous) error = %v", err)
	}
	if rolled.Generation != gen1.Generation {
		t.Errorf("second rollback target = %d, want 1", rolled.Generation)
	}

	// Act: no previous remains
	_, err = env.as.Rollback(env.ctx, "api", 0)
	if !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Rollback(no previous) error = %v, want ErrNotFound", err)
	}

	// Act: explicit generation
	explicit, err := env.as.Rollback(env.ctx, "api", gen3.Generation)
	if err != nil {
		t.Fatalf("Rollback(explicit) error = %v", err)
	}
	if explicit.Generation != gen3.Generation || explicit.Digest != gen3.Digest {
		t.Errorf("explicit rollback = %+v", explicit)
	}
	state, err = env.st.GetWorkloadState(env.ctx, "api")
	if err != nil || state.ActiveGeneration != gen3.Generation {
		t.Fatalf("state after explicit = %+v, %v", state, err)
	}

	// Act: explicit same active is a no-op
	same, err := env.as.Rollback(env.ctx, "api", gen3.Generation)
	if err != nil || same.Generation != gen3.Generation {
		t.Errorf("Rollback(same) = %+v, %v", same, err)
	}

	// Act: missing generation, missing state, no active, invalid generation
	if _, err := env.as.Rollback(env.ctx, "api", 99); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Rollback(missing generation) error = %v, want ErrNotFound", err)
	}
	if _, err := env.as.Rollback(env.ctx, "missing", 1); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Rollback(missing workload) error = %v, want ErrNotFound", err)
	}
	if err := env.st.SetWorkloadActiveArtifact(env.ctx, "empty", "", 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := env.as.Rollback(env.ctx, "empty", 1); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Rollback(no active) error = %v, want ErrNotFound", err)
	}
	if _, err := env.as.Rollback(env.ctx, "api", -1); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("Rollback(negative) error = %v, want ErrInvalid", err)
	}
	if _, err := env.as.Rollback(env.ctx, "../bad", 1); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("Rollback(bad workload) error = %v, want ErrInvalid", err)
	}
}

func TestRollbackTargetDoesNotMutateState(t *testing.T) {
	// Arrange
	env := newTestEnv(t)
	first, err := env.as.Upload(env.ctx, "api", "app.js", []byte("one"), "")
	if err != nil {
		t.Fatal(err)
	}
	second, err := env.as.Upload(env.ctx, "api", "app.js", []byte("two"), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.as.Upload(env.ctx, "api", "app.js", []byte("three"), ""); err != nil {
		t.Fatal(err)
	}
	if err := env.st.UpsertWorkloadState(env.ctx, store.WorkloadState{
		Name:             "api",
		ActiveDigest:     second.Digest,
		ActiveGeneration: second.Generation,
		Status:           "ready",
		UpdatedAt:        time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	// Act
	target, err := env.as.RollbackTarget(env.ctx, "api", 0)

	// Assert
	if err != nil {
		t.Fatalf("RollbackTarget() error = %v", err)
	}
	if target.Generation != first.Generation || target.Digest != first.Digest {
		t.Errorf("RollbackTarget() = %+v, want generation %d", target, first.Generation)
	}
	state, err := env.st.GetWorkloadState(env.ctx, "api")
	if err != nil {
		t.Fatal(err)
	}
	if state.ActiveGeneration != second.Generation || state.ActiveDigest != second.Digest {
		t.Errorf("RollbackTarget() mutated state = %+v", state)
	}
}
