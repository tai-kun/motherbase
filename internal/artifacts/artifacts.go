// Package artifacts stores and rolls back workload artifact generations on
// disk while tracking metadata in the control-plane store.
package artifacts

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/tai-kun/motherbase/internal/store"
)

var digestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Store manages artifact files beneath <DataDir>/artifacts and their metadata.
type Store struct {
	DataDir  string
	metadata *store.Store
	fileSync func(*os.File) error
	dirSync  func(string) error
	rename   func(string, string) error
	register func(ctx context.Context, st *store.Store, workload, digest, filename, mediaType string, size int64, now time.Time) (store.Artifact, error)
}

// New creates an artifact store rooted at dataDir and ensures the artifacts
// directory exists with 0750 permissions.
func New(dataDir string, st *store.Store) (*Store, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, fmt.Errorf("%w: data directory is required", store.ErrInvalid)
	}
	if st == nil {
		return nil, fmt.Errorf("%w: metadata store is required", store.ErrInvalid)
	}
	root := filepath.Join(dataDir, "artifacts")
	if err := os.MkdirAll(root, 0o750); err != nil {
		return nil, fmt.Errorf("artifacts: create artifacts directory: %w", err)
	}
	info, err := os.Stat(root)
	if err != nil {
		return nil, fmt.Errorf("artifacts: stat artifacts directory: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%w: artifacts path is not a directory", store.ErrInvalid)
	}
	return &Store{
		DataDir:  dataDir,
		metadata: st,
		fileSync: func(file *os.File) error { return file.Sync() },
		dirSync:  syncDirectoryPath,
		rename:   os.Rename,
		register: func(ctx context.Context, st *store.Store, workload, digest, filename, mediaType string, size int64, now time.Time) (store.Artifact, error) {
			return st.RegisterArtifact(ctx, workload, digest, filename, mediaType, size, now)
		},
	}, nil
}

func validateFilename(filename string) error {
	if filename == "" || filename == "." || filename == ".." {
		return fmt.Errorf("%w: invalid filename %q", store.ErrInvalid, filename)
	}
	if strings.ContainsAny(filename, `/\`) || strings.ContainsRune(filename, 0) {
		return fmt.Errorf("%w: invalid filename %q", store.ErrInvalid, filename)
	}
	if filepath.Base(filename) != filename {
		return fmt.Errorf("%w: invalid filename %q", store.ErrInvalid, filename)
	}
	return nil
}

func defaultMediaType(filename string) string {
	switch strings.ToLower(filepath.Ext(filename)) {
	case ".js", ".mjs":
		return "text/javascript"
	case ".wasm":
		return "application/wasm"
	default:
		return "application/octet-stream"
	}
}

// Upload validates content, writes it atomically under
// artifacts/<workload>/<digest>/<filename>, and registers artifact metadata.
// Re-uploading identical content (same workload and digest) is idempotent.
func (s *Store) Upload(ctx context.Context, workload, filename string, content []byte, mediaType string) (store.Artifact, error) {
	if err := store.ValidateWorkloadName(workload); err != nil {
		return store.Artifact{}, err
	}
	if err := validateFilename(filename); err != nil {
		return store.Artifact{}, err
	}
	if mediaType == "" {
		mediaType = defaultMediaType(filename)
	}
	sum := sha256.Sum256(content)
	digest := hex.EncodeToString(sum[:])

	existing, err := s.metadata.ArtifactByDigest(ctx, workload, digest)
	if err == nil {
		target := s.ArtifactFilePath(existing)
		valid, checkErr := artifactFileMatches(target, &existing)
		if checkErr != nil {
			return store.Artifact{}, checkErr
		}
		if !valid {
			if writeErr := s.writeFileAtomic(target, content); writeErr != nil {
				return store.Artifact{}, writeErr
			}
		}
		return existing, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return store.Artifact{}, err
	}

	target := s.Path(workload, digest, filename)
	existedBefore, err := pathExists(target)
	if err != nil {
		return store.Artifact{}, err
	}
	if err := s.writeFileAtomic(target, content); err != nil {
		if !existedBefore {
			_ = os.Remove(target)
			_ = s.dirSync(filepath.Dir(target))
		}
		return store.Artifact{}, err
	}
	artifact, err := s.register(ctx, s.metadata, workload, digest, filename, mediaType, int64(len(content)), time.Now().UTC())
	if err != nil {
		if !existedBefore {
			_ = os.Remove(target)
			_ = s.dirSync(filepath.Dir(target))
		}
		return store.Artifact{}, err
	}
	if artifact.Filename != filename {
		existingPath := s.ArtifactFilePath(artifact)
		valid, checkErr := artifactFileMatches(existingPath, &artifact)
		if checkErr != nil {
			if !existedBefore {
				_ = os.Remove(target)
				_ = s.dirSync(filepath.Dir(target))
			}
			return store.Artifact{}, checkErr
		}
		if !valid {
			if writeErr := s.writeFileAtomic(existingPath, content); writeErr != nil {
				if !existedBefore {
					_ = os.Remove(target)
					_ = s.dirSync(filepath.Dir(target))
				}
				return store.Artifact{}, writeErr
			}
		}
		if !existedBefore {
			_ = os.Remove(target)
			_ = s.dirSync(filepath.Dir(target))
		}
	}
	return artifact, nil
}

func syncDirectoryPath(dir string) error {
	handle, err := os.Open(dir) //nolint:gosec // directory is an internal artifact directory derived from validated paths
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

func pathExists(filePath string) (bool, error) {
	if _, err := os.Lstat(filePath); err == nil {
		return true, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("artifacts: stat artifact path %s: %w", filePath, err)
	}
	return false, nil
}

//nolint:gocritic // artifact metadata is passed by value consistently with the store API
func artifactFileMatches(path string, artifact *store.Artifact) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("artifacts: stat artifact %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("%w: artifact path %s is not a regular file", store.ErrInvalid, path)
	}
	if info.Size() != artifact.SizeBytes {
		return false, nil
	}
	file, err := os.Open(path) //nolint:gosec // path is a validated artifact path under the configured data directory
	if err != nil {
		return false, fmt.Errorf("artifacts: open artifact %s: %w", path, err)
	}
	hash := sha256.New()
	_, copyErr := io.Copy(hash, file)
	closeErr := file.Close()
	if copyErr != nil {
		return false, fmt.Errorf("artifacts: hash artifact %s: %w", path, copyErr)
	}
	if closeErr != nil {
		return false, fmt.Errorf("artifacts: close artifact %s: %w", path, closeErr)
	}
	return hex.EncodeToString(hash.Sum(nil)) == artifact.Digest, nil
}

// VerifyArtifact checks that an artifact's file exists, is a regular file, and
// matches its recorded size and digest.
//
//nolint:gocritic // public API accepts store.Artifact by value
func (s *Store) VerifyArtifact(artifact store.Artifact) error {
	filePath := s.ArtifactFilePath(artifact)
	info, err := os.Lstat(filePath)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: artifact %s/%s file is missing", store.ErrNotFound, artifact.Workload, artifact.Digest)
	}
	if err != nil {
		return fmt.Errorf("artifacts: stat artifact %s: %w", filePath, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: artifact %s/%s is not a regular file", store.ErrInvalid, artifact.Workload, artifact.Digest)
	}
	if info.Size() != artifact.SizeBytes {
		return fmt.Errorf("%w: artifact %s/%s size mismatch", store.ErrInvalid, artifact.Workload, artifact.Digest)
	}
	valid, err := artifactFileMatches(filePath, &artifact)
	if err != nil {
		return err
	}
	if !valid {
		return fmt.Errorf("%w: artifact %s/%s digest mismatch", store.ErrInvalid, artifact.Workload, artifact.Digest)
	}
	return nil
}

func (s *Store) writeFileAtomic(target string, content []byte) error {
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("artifacts: create artifact directory: %w", err)
	}
	temp, err := os.CreateTemp(dir, ".upload-*")
	if err != nil {
		return fmt.Errorf("artifacts: create temporary file: %w", err)
	}
	tempName := temp.Name()
	closed := false
	defer func() {
		if !closed {
			_ = temp.Close()
		}
		_ = os.Remove(tempName)
	}()
	if _, err := temp.Write(content); err != nil {
		return fmt.Errorf("artifacts: write temporary file: %w", err)
	}
	if err := temp.Chmod(0o640); err != nil {
		return fmt.Errorf("artifacts: chmod temporary file: %w", err)
	}
	if err := s.fileSync(temp); err != nil {
		return fmt.Errorf("artifacts: sync temporary file: %w", err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("artifacts: close temporary file: %w", err)
	}
	closed = true
	if err := s.rename(tempName, target); err != nil {
		return fmt.Errorf("artifacts: move artifact into place: %w", err)
	}
	if err := s.dirSync(dir); err != nil {
		return fmt.Errorf("artifacts: sync artifact directory: %w", err)
	}
	return nil
}

// Path returns the filesystem path for an artifact file.
func (s *Store) Path(workload, digest, filename string) string {
	return filepath.Join(s.DataDir, "artifacts", workload, digest, filename)
}

// RelativePath returns the slash-separated path relative to DataDir.
func (s *Store) RelativePath(workload, digest, filename string) string {
	return path.Join("artifacts", workload, digest, filename)
}

// ArtifactFilePath returns the filesystem path of a registered artifact.
//
//nolint:gocritic // public API accepts store.Artifact by value
func (s *Store) ArtifactFilePath(a store.Artifact) string {
	return s.Path(a.Workload, a.Digest, a.Filename)
}

// EnsureValidRelativePath validates an artifacts/<workload>/<digest>/<filename>
// relative path and rejects traversal and unsafe segments.
func EnsureValidRelativePath(rel string) error {
	if rel == "" || strings.HasPrefix(rel, "/") || strings.ContainsAny(rel, `\`) || strings.ContainsRune(rel, 0) {
		return fmt.Errorf("%w: invalid relative artifact path %q", store.ErrInvalid, rel)
	}
	segments := strings.Split(rel, "/")
	if len(segments) != 4 || segments[0] != "artifacts" {
		return fmt.Errorf("%w: invalid relative artifact path %q", store.ErrInvalid, rel)
	}
	if err := store.ValidateWorkloadName(segments[1]); err != nil {
		return fmt.Errorf("%w: invalid relative artifact path %q", store.ErrInvalid, rel)
	}
	if !digestPattern.MatchString(segments[2]) {
		return fmt.Errorf("%w: invalid relative artifact path %q", store.ErrInvalid, rel)
	}
	if err := validateFilename(segments[3]); err != nil {
		return fmt.Errorf("%w: invalid relative artifact path %q", store.ErrInvalid, rel)
	}
	if path.Clean(rel) != rel {
		return fmt.Errorf("%w: invalid relative artifact path %q", store.ErrInvalid, rel)
	}
	return nil
}

// RollbackTarget resolves the artifact generation that a rollback would
// activate without changing stored workload state.
func (s *Store) RollbackTarget(ctx context.Context, workload string, generation int64) (store.Artifact, error) {
	target, _, err := s.resolveRollback(ctx, workload, generation)
	if err != nil {
		return store.Artifact{}, err
	}
	return target, nil
}

// Rollback switches a workload's active artifact to a previous or explicit
// generation. Generation 0 selects the newest artifact generation below the
// currently active one. Rolling back to the already active generation is a
// no-op returning that artifact.
func (s *Store) Rollback(ctx context.Context, workload string, generation int64) (store.Artifact, error) {
	target, state, err := s.resolveRollback(ctx, workload, generation)
	if err != nil {
		return store.Artifact{}, err
	}
	if target.Generation == state.ActiveGeneration && target.Digest == state.ActiveDigest {
		return target, nil
	}
	if err := s.metadata.SetWorkloadActiveArtifact(ctx, workload, target.Digest, target.Generation, time.Now().UTC()); err != nil {
		return store.Artifact{}, err
	}
	return target, nil
}

func (s *Store) resolveRollback(ctx context.Context, workload string, generation int64) (store.Artifact, store.WorkloadState, error) {
	if err := store.ValidateWorkloadName(workload); err != nil {
		return store.Artifact{}, store.WorkloadState{}, err
	}
	if generation < 0 {
		return store.Artifact{}, store.WorkloadState{}, fmt.Errorf("%w: generation must be non-negative", store.ErrInvalid)
	}
	state, err := s.metadata.GetWorkloadState(ctx, workload)
	if err != nil {
		return store.Artifact{}, store.WorkloadState{}, err
	}
	if state.ActiveDigest == "" || state.ActiveGeneration <= 0 {
		return store.Artifact{}, store.WorkloadState{}, fmt.Errorf("%w: workload has no active artifact", store.ErrNotFound)
	}
	var target store.Artifact
	if generation == 0 {
		artifacts, listErr := s.metadata.ListArtifacts(ctx, workload)
		if listErr != nil {
			return store.Artifact{}, store.WorkloadState{}, listErr
		}
		found := false
		for _, artifact := range artifacts {
			if artifact.Generation < state.ActiveGeneration {
				target = artifact
				found = true
				break
			}
		}
		if !found {
			return store.Artifact{}, store.WorkloadState{}, fmt.Errorf("%w: no previous artifact generation", store.ErrNotFound)
		}
	} else {
		target, err = s.metadata.ArtifactByGeneration(ctx, workload, generation)
		if err != nil {
			return store.Artifact{}, store.WorkloadState{}, err
		}
	}
	if err := s.VerifyArtifact(target); err != nil {
		return store.Artifact{}, store.WorkloadState{}, err
	}
	return target, state, nil
}
