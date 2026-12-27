package isolate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/tai-kun/motherbase/internal/runtime/protocol"
)

var (
	errArtifactDigestMismatch = errors.New("artifact digest mismatch")
	errArtifactSizeMismatch   = errors.New("artifact size mismatch")
	errArtifactTooLarge       = errors.New("artifact exceeds maximum size")
)

type artifactFlight struct {
	done   chan struct{}
	path   string
	status int
	err    error
}

type artifactCacheFile struct {
	path    string
	size    int64
	modTime time.Time
}

func safeCacheSegment(value string) bool {
	if value == "" || value == "." || value == ".." || strings.ContainsRune(value, 0) {
		return false
	}
	if strings.ContainsAny(value, `/\`) {
		return false
	}
	return true
}

func (s *Server) resolveArtifactForConfig(ctx context.Context, cfg *protocol.IsolateRuntimeConfig) (string, error) {
	if cfg.ArtifactFetchPath == "" {
		return resolveArtifact(s.dataDir, cfg.ArtifactRelPath)
	}
	if !safeCacheSegment(cfg.Workload) || !safeCacheSegment(cfg.ArtifactDigest) {
		return "", errInvalidArtifactPath
	}
	if !strings.HasPrefix(cfg.ArtifactFetchPath, "/") || strings.HasPrefix(cfg.ArtifactFetchPath, "//") {
		return "", errInvalidArtifactPath
	}
	cacheDir := filepath.Join(s.runtimeDir, "artifacts", cfg.Workload, cfg.ArtifactDigest)
	cachePath := filepath.Join(cacheDir, "artifact")
	if path, ok := s.cachedArtifactPath(cachePath, cfg.ArtifactSizeBytes); ok {
		return path, nil
	}

	key := cfg.Workload + "\x00" + cfg.ArtifactDigest + "\x00" + cfg.ArtifactFetchPath
	s.artifactMu.Lock()
	if flight := s.artifactFlights[key]; flight != nil {
		s.artifactMu.Unlock()
		select {
		case <-flight.done:
			return flight.path, flight.err
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	flight := &artifactFlight{done: make(chan struct{})}
	s.artifactFlights[key] = flight
	s.artifactMu.Unlock()

	path, err := s.fetchArtifact(ctx, cfg, cacheDir, cachePath)
	s.artifactMu.Lock()
	flight.path = path
	flight.err = err
	switch {
	case errors.Is(err, errArtifactNotFound):
		flight.status = http.StatusNotFound
	case err != nil:
		flight.status = http.StatusBadGateway
	default:
		flight.status = http.StatusOK
	}
	delete(s.artifactFlights, key)
	close(flight.done)
	s.artifactMu.Unlock()
	return path, err
}

func (s *Server) cachedArtifactPath(cachePath string, expectedSize int64) (string, bool) {
	info, err := os.Stat(cachePath) //nolint:gosec // cachePath is built from validated workload and digest segments under RuntimeDir.
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	if expectedSize > 0 && info.Size() != expectedSize {
		_ = os.Remove(cachePath) //nolint:gosec // cachePath is built from validated workload and digest segments under RuntimeDir.
		return "", false
	}
	now := time.Now()
	_ = os.Chtimes(cachePath, now, now)
	return cachePath, true
}

func (s *Server) fetchArtifact(ctx context.Context, cfg *protocol.IsolateRuntimeConfig, cacheDir, cachePath string) (string, error) {
	fetchURL, err := url.Parse(strings.TrimRight(s.opts.ControlURL, "/") + cfg.ArtifactFetchPath)
	if err != nil || (fetchURL.Scheme != "http" && fetchURL.Scheme != "https") || fetchURL.Host == "" {
		return "", errInvalidArtifactPath
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fetchURL.String(), http.NoBody) //nolint:gosec // URL is the configured control URL plus trusted control-provided path.
	if err != nil {
		return "", err
	}
	req.Header.Set(protocol.InternalSecretHeader, s.opts.InternalSecret)
	resp, err := s.client.Do(req) //nolint:gosec // Requests go only to the configured control URL.
	if err != nil {
		return "", err
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		if resp.StatusCode == http.StatusNotFound {
			return "", errArtifactNotFound
		}
		return "", fmt.Errorf("artifact fetch returned %d", resp.StatusCode)
	}
	if expected := cfg.ArtifactSizeBytes; expected > 0 && expected > s.opts.MaxArtifactBytes {
		return "", errArtifactTooLarge
	}
	if err := os.MkdirAll(cacheDir, 0o700); err != nil { //nolint:gosec // cacheDir is built from validated workload and digest segments under RuntimeDir.
		return "", err
	}
	tmp, err := os.CreateTemp(cacheDir, ".download-*")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmp.Close()
			_ = os.Remove(tmpName) //nolint:gosec // tmpName comes from CreateTemp inside validated cacheDir.
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		return "", err
	}

	limit := s.opts.MaxArtifactBytes
	if cfg.ArtifactSizeBytes > 0 && cfg.ArtifactSizeBytes < limit {
		limit = cfg.ArtifactSizeBytes
	}
	hash := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(tmp, hash), io.LimitReader(resp.Body, limit+1))
	if copyErr != nil {
		return "", fmt.Errorf("stream artifact: %w", copyErr)
	}
	if written > limit {
		if cfg.ArtifactSizeBytes > 0 && cfg.ArtifactSizeBytes <= limit {
			return "", errArtifactSizeMismatch
		}
		return "", errArtifactTooLarge
	}
	if cfg.ArtifactSizeBytes > 0 && written != cfg.ArtifactSizeBytes {
		return "", fmt.Errorf("%w: got %d, want %d", errArtifactSizeMismatch, written, cfg.ArtifactSizeBytes)
	}
	actual := hex.EncodeToString(hash.Sum(nil))
	want := normalizeDigest(cfg.ArtifactDigest)
	if want == "" || actual != want {
		return "", fmt.Errorf("%w: got %s", errArtifactDigestMismatch, actual)
	}
	if err := tmp.Sync(); err != nil {
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmpName, cachePath); err != nil { //nolint:gosec // Both paths are inside validated cacheDir under RuntimeDir.
		return "", err
	}
	cleanup = false
	if err := s.enforceArtifactCacheLimit(cachePath); err != nil {
		return "", err
	}
	return cachePath, nil
}

func normalizeDigest(expected string) string {
	want := strings.ToLower(strings.TrimSpace(expected))
	want = strings.TrimPrefix(want, "sha256:")
	return want
}

func (s *Server) enforceArtifactCacheLimit(keepPath string) error {
	root := filepath.Join(s.runtimeDir, "artifacts")
	var files []artifactCacheFile
	var total int64
	walkErr := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil //nolint:nilerr // Missing artifact cache root is an empty cache.
			}
			return err
		}
		if entry.IsDir() {
			return nil
		}
		if strings.HasPrefix(entry.Name(), ".download-") {
			return nil
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			return nil //nolint:nilerr // Skip entries that disappear during cache walk.
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		files = append(files, artifactCacheFile{path: path, size: info.Size(), modTime: info.ModTime()})
		total += info.Size()
		return nil
	})
	if walkErr != nil {
		return walkErr
	}
	limit := s.opts.ArtifactCacheMaxBytes
	if total <= limit {
		return nil
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].modTime.Equal(files[j].modTime) {
			return files[i].path < files[j].path
		}
		return files[i].modTime.Before(files[j].modTime)
	})
	for _, file := range files {
		if total <= limit {
			break
		}
		if file.path == keepPath {
			continue
		}
		if err := os.Remove(file.path); err == nil || errors.Is(err, fs.ErrNotExist) {
			total -= file.size
		}
	}
	if total > limit {
		if err := os.Remove(keepPath); err != nil && !errors.Is(err, fs.ErrNotExist) { //nolint:gosec // keepPath is inside the validated artifact cache root.
			return err
		}
		return errArtifactTooLarge
	}
	return nil
}
