package s3

import (
	"bytes"
	"context"
	"crypto/md5" //nolint:gosec // S3 ETags use MD5 by the S3 protocol convention.
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	v1 "github.com/tai-kun/motherbase/gen/go/motherbase/v1"
)

var (
	errObjectNotFound      = errors.New("s3: object not found")
	errObjectTooLarge      = errors.New("s3: object exceeds maximum size")
	errBucketQuotaExceeded = errors.New("s3: bucket quota exceeded")
	errTotalQuotaExceeded  = errors.New("s3: total storage quota exceeded")
	errInsufficientStorage = errors.New("s3: insufficient storage capacity")
	errSpoolCapacity       = errors.New("s3: upload spool capacity exceeded")
	errReadBody            = errors.New("s3: failed to read request body")
	errWriteBody           = errors.New("s3: failed to write request body")
	errInvalidContentType  = errors.New("s3: invalid content type")
)

type objectMeta struct {
	Key          string    `json:"key"`
	ContentType  string    `json:"content_type"`
	ETag         string    `json:"etag"`
	Size         int64     `json:"size"`
	LastModified time.Time `json:"last_modified"`
	File         string    `json:"file,omitempty"`
}

func keyHash(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

func (s *Service) legacyObjectPath(bucket, key string) string {
	return filepath.Join(s.objectDir, bucket, keyHash(key))
}

func (s *Service) metaPath(bucket, key string) string {
	return filepath.Join(s.metaDir, bucket, keyHash(key)+".json")
}

func objectFileNameForMeta(key string, meta *objectMeta) (string, error) {
	if meta.File == "" {
		return keyHash(key), nil
	}
	if filepath.Base(meta.File) != meta.File || meta.File == "." || meta.File == ".." || strings.ContainsAny(meta.File, "/\\") {
		return "", fmt.Errorf("s3: invalid object file reference")
	}
	return meta.File, nil
}

func (s *Service) objectPathForMeta(bucket, key string, meta *objectMeta) (string, error) {
	name, err := objectFileNameForMeta(key, meta)
	if err != nil {
		return "", err
	}
	return filepath.Join(s.objectDir, bucket, name), nil
}

func validContentType(value string) bool {
	for i := 0; i < len(value); i++ {
		switch value[i] {
		case 0, '\r', '\n':
			return false
		}
	}
	return true
}

func syncRoot(root *os.Root) error {
	f, err := root.Open(".")
	if err != nil {
		return err
	}
	syncErr := f.Sync()
	closeErr := f.Close()
	return errors.Join(syncErr, closeErr)
}

func syncDir(dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	return syncRoot(root)
}

func createTempInRoot(root *os.Root, prefix string) (*os.File, string, error) {
	for i := 0; i < 100; i++ {
		var buf [8]byte
		if _, err := rand.Read(buf[:]); err != nil {
			return nil, "", err
		}
		name := prefix + hex.EncodeToString(buf[:])
		file, err := root.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return nil, "", err
		}
		return file, name, nil
	}
	return nil, "", errors.New("s3: could not create temporary file")
}

func writeFileAtomic(path string, data []byte) (retErr error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() {
		if retErr != nil {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o640); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	return syncDir(dir)
}

func newGenerationName(base string) string {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err == nil {
		return base + "." + hex.EncodeToString(buf[:])
	}
	return fmt.Sprintf("%s.%d", base, time.Now().UnixNano())
}

func (s *Service) readMetaLocked(bucket, key string) (objectMeta, bool, error) {
	data, err := os.ReadFile(s.metaPath(bucket, key))
	if errors.Is(err, os.ErrNotExist) {
		return objectMeta{}, false, nil
	}
	if err != nil {
		return objectMeta{}, false, err
	}
	var meta objectMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		return objectMeta{}, false, err
	}
	if meta.Key != key {
		return objectMeta{}, false, fmt.Errorf("s3: metadata key mismatch")
	}
	return meta, true, nil
}

func (s *Service) storePut(bucket, key string, content []byte, contentType string, now time.Time) (objectMeta, error) {
	return s.storePutStream(bucket, key, bytes.NewReader(content), contentType, now)
}

func (s *Service) storePutStream(bucket, key string, reader io.Reader, contentType string, now time.Time) (objectMeta, error) {
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	if !validContentType(contentType) {
		return objectMeta{}, errInvalidContentType
	}
	if !safeBucketName(bucket) {
		return objectMeta{}, fmt.Errorf("s3: invalid bucket name")
	}
	if err := s.checkDiskSpace(0); err != nil {
		return objectMeta{}, err
	}
	objectRoot, err := os.OpenRoot(s.objectDir)
	if err != nil {
		return objectMeta{}, err
	}
	defer func() { _ = objectRoot.Close() }()
	if err := objectRoot.MkdirAll(bucket, 0o750); err != nil {
		return objectMeta{}, err
	}
	bucketRoot, err := objectRoot.OpenRoot(bucket)
	if err != nil {
		return objectMeta{}, err
	}
	defer func() { _ = bucketRoot.Close() }()
	tmp, tmpName, err := createTempInRoot(bucketRoot, ".upload-")
	if err != nil {
		return objectMeta{}, err
	}
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = bucketRoot.Remove(tmpName)
		}
	}()
	if reader == nil {
		reader = strings.NewReader("")
	}
	hasher := md5.New() //nolint:gosec // S3 ETags use MD5 by the S3 protocol convention.
	written, err := s.copyLimitedBody(io.MultiWriter(tmp, hasher), reader, s.maxObjectBytes, nil)
	if err != nil {
		_ = tmp.Close()
		return objectMeta{}, err
	}
	if err := tmp.Chmod(0o640); err != nil {
		_ = tmp.Close()
		return objectMeta{}, err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return objectMeta{}, err
	}
	if err := tmp.Close(); err != nil {
		return objectMeta{}, err
	}

	genName := newGenerationName(keyHash(key))
	meta := objectMeta{
		Key:          key,
		ContentType:  contentType,
		ETag:         `"` + hex.EncodeToString(hasher.Sum(nil)) + `"`,
		Size:         written,
		LastModified: now.UTC(),
		File:         genName,
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	existingMeta, existingFound, err := s.readMetaLocked(bucket, key)
	if err != nil {
		return objectMeta{}, err
	}
	if err := s.ensureUsageLocked(); err != nil {
		return objectMeta{}, err
	}
	var oldSize int64
	if existingFound {
		oldSize = existingMeta.Size
	}
	bucketUsage := s.bucketUsage[bucket] - oldSize + written
	totalUsage := s.totalUsage - oldSize + written
	if s.bucketQuotaBytes > 0 && bucketUsage > s.bucketQuotaBytes {
		return objectMeta{}, errBucketQuotaExceeded
	}
	if s.totalQuotaBytes > 0 && totalUsage > s.totalQuotaBytes {
		return objectMeta{}, errTotalQuotaExceeded
	}
	if err := bucketRoot.Rename(tmpName, genName); err != nil {
		return objectMeta{}, err
	}
	cleanupTmp = false
	if err := syncRoot(bucketRoot); err != nil {
		_ = bucketRoot.Remove(genName)
		return objectMeta{}, err
	}
	metaBytes, err := json.Marshal(meta)
	if err != nil {
		_ = bucketRoot.Remove(genName)
		_ = syncRoot(bucketRoot)
		return objectMeta{}, err
	}
	if err := writeFileAtomic(s.metaPath(bucket, key), metaBytes); err != nil {
		_ = bucketRoot.Remove(genName)
		_ = syncRoot(bucketRoot)
		return objectMeta{}, err
	}
	if existingFound {
		oldName, pathErr := objectFileNameForMeta(key, &existingMeta)
		if pathErr == nil && oldName != genName {
			if removeErr := bucketRoot.Remove(oldName); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
				s.logger.Debug("s3 old object cleanup failed", "bucket", bucket, "key", key, "error", removeErr)
			}
		}
	}
	s.bucketUsage[bucket] = bucketUsage
	s.totalUsage = totalUsage
	return meta, nil
}

func (s *Service) ensureUsageLocked() error {
	if s.usageInitialized {
		return nil
	}
	usage := make(map[string]int64)
	var total int64
	metaBuckets, err := os.ReadDir(s.metaDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, bucketEntry := range metaBuckets {
		if !bucketEntry.IsDir() || strings.HasPrefix(bucketEntry.Name(), ".") {
			continue
		}
		bucket := bucketEntry.Name()
		metas, err := s.storeListLocked(bucket, "")
		if err != nil {
			return err
		}
		var bucketTotal int64
		for i := range metas {
			bucketTotal += metas[i].Size
		}
		usage[bucket] = bucketTotal
		total += bucketTotal
	}
	s.bucketUsage = usage
	s.totalUsage = total
	s.usageInitialized = true
	return nil
}

func (s *Service) storeOpen(bucket, key string) (objectMeta, *os.File, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	meta, found, err := s.readMetaLocked(bucket, key)
	if err != nil {
		return objectMeta{}, nil, err
	}
	if !found {
		return objectMeta{}, nil, errObjectNotFound
	}
	fileName, err := objectFileNameForMeta(key, &meta)
	if err != nil {
		return objectMeta{}, nil, err
	}
	if !safeBucketName(bucket) {
		return objectMeta{}, nil, errObjectNotFound
	}
	objectRoot, err := os.OpenRoot(s.objectDir)
	if err != nil {
		return objectMeta{}, nil, err
	}
	defer func() { _ = objectRoot.Close() }()
	bucketRoot, err := objectRoot.OpenRoot(bucket)
	if errors.Is(err, os.ErrNotExist) {
		return objectMeta{}, nil, errObjectNotFound
	}
	if err != nil {
		return objectMeta{}, nil, err
	}
	defer func() { _ = bucketRoot.Close() }()
	file, err := bucketRoot.Open(fileName)
	if errors.Is(err, os.ErrNotExist) {
		return objectMeta{}, nil, errObjectNotFound
	}
	if err != nil {
		return objectMeta{}, nil, err
	}
	return meta, file, nil
}

func (s *Service) storeDelete(bucket, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	meta, found, err := s.readMetaLocked(bucket, key)
	if err != nil {
		return err
	}
	paths := []string{s.metaPath(bucket, key)}
	if found {
		objectPath, pathErr := s.objectPathForMeta(bucket, key, &meta)
		if pathErr != nil {
			return pathErr
		}
		paths = append(paths, objectPath)
	} else {
		paths = append(paths, s.legacyObjectPath(bucket, key))
	}
	var errs []error
	metaRemoved := false
	for i, path := range paths {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		} else if i == 0 && found {
			metaRemoved = true
		}
	}
	if metaRemoved && s.usageInitialized {
		bucketUsage := s.bucketUsage[bucket] - meta.Size
		if bucketUsage < 0 {
			bucketUsage = 0
		}
		s.bucketUsage[bucket] = bucketUsage
		s.totalUsage -= meta.Size
		if s.totalUsage < 0 {
			s.totalUsage = 0
		}
	}
	return errors.Join(errs...)
}

func (s *Service) storeList(bucket, prefix string) ([]objectMeta, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.storeListLocked(bucket, prefix)
}

func (s *Service) storeListPage(bucket, prefix, afterKey string, maxKeys int) ([]objectMeta, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	metas, err := s.storeListLocked(bucket, prefix)
	if err != nil {
		return nil, false, err
	}
	if afterKey != "" {
		idx := sort.Search(len(metas), func(i int) bool { return metas[i].Key > afterKey })
		metas = metas[idx:]
	}
	if maxKeys == 0 {
		return nil, false, nil
	}
	if maxKeys < 0 {
		return metas, false, nil
	}
	if len(metas) > maxKeys {
		return metas[:maxKeys], true, nil
	}
	return metas, false, nil
}

func (s *Service) storeListLocked(bucket, prefix string) ([]objectMeta, error) {
	dir := filepath.Join(s.metaDir, bucket)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	metas := make([]objectMeta, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || strings.HasPrefix(entry.Name(), ".") || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name())) //nolint:gosec // Metadata paths are confined to hashed files in the bucket metadata directory.
		if err != nil {
			return nil, err
		}
		var meta objectMeta
		if err := json.Unmarshal(data, &meta); err != nil {
			s.logger.Warn("s3 skipping corrupt object metadata", "bucket", bucket, "file", entry.Name(), "error", err)
			continue
		}
		if !strings.HasPrefix(meta.Key, prefix) {
			continue
		}
		metas = append(metas, meta)
	}
	sort.Slice(metas, func(i, j int) bool { return metas[i].Key < metas[j].Key })
	return metas, nil
}

func readDirRoot(root *os.Root) ([]os.DirEntry, error) {
	dir, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	entries, readErr := dir.ReadDir(-1)
	closeErr := dir.Close()
	if readErr != nil {
		return nil, readErr
	}
	return entries, closeErr
}

func purgeBucketDir(ctx context.Context, rootDir, bucket string) error {
	parent, err := os.OpenRoot(rootDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = parent.Close() }()
	bucketRoot, err := parent.OpenRoot(bucket)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	entries, readErr := readDirRoot(bucketRoot)
	if readErr != nil {
		_ = bucketRoot.Close()
		return readErr
	}
	var errs []error
	for _, entry := range entries {
		if ctxErr := ctx.Err(); ctxErr != nil {
			errs = append(errs, ctxErr)
			break
		}
		name := entry.Name()
		var removeErr error
		if entry.IsDir() {
			removeErr = bucketRoot.RemoveAll(name)
		} else {
			removeErr = bucketRoot.Remove(name)
		}
		if removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			errs = append(errs, removeErr)
		}
	}
	if syncErr := syncRoot(bucketRoot); syncErr != nil {
		errs = append(errs, syncErr)
	}
	if closeErr := bucketRoot.Close(); closeErr != nil {
		errs = append(errs, closeErr)
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	if err := parent.Remove(bucket); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncRoot(parent)
}

// PurgeBucket removes all object files and metadata for bucket. It is
// idempotent and leaves other buckets and service state untouched.
func (s *Service) PurgeBucket(ctx context.Context, bucket string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if !safeBucketName(bucket) {
		return fmt.Errorf("s3: invalid bucket name")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := purgeBucketDir(ctx, s.metaDir, bucket); err != nil {
		s.usageInitialized = false
		return fmt.Errorf("purge s3 metadata for bucket %q: %w", bucket, err)
	}
	if err := purgeBucketDir(ctx, s.objectDir, bucket); err != nil {
		s.usageInitialized = false
		return fmt.Errorf("purge s3 objects for bucket %q: %w", bucket, err)
	}
	if s.usageInitialized {
		used := s.bucketUsage[bucket]
		delete(s.bucketUsage, bucket)
		s.totalUsage -= used
		if s.totalUsage < 0 {
			s.totalUsage = 0
		}
	} else {
		delete(s.bucketUsage, bucket)
	}
	s.markBucketPurged(bucket)
	return nil
}

// StoredBuckets returns the bucket names that have directories under metadata
// or object storage, sorted by name.
func (s *Service) StoredBuckets(ctx context.Context) ([]string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	found := make(map[string]struct{})
	var errs []error
	for _, dir := range []string{s.metaDir, s.objectDir} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				errs = append(errs, err)
			}
			continue
		}
		for _, entry := range entries {
			name := entry.Name()
			if !entry.IsDir() || strings.HasPrefix(name, ".") || !safeBucketName(name) {
				continue
			}
			found[name] = struct{}{}
		}
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	buckets := make([]string, 0, len(found))
	for name := range found {
		buckets = append(buckets, name)
	}
	sort.Strings(buckets)
	return buckets, nil
}

// GCOrphans removes unreferenced object generation files left behind by
// interrupted writes. It snapshots per-bucket file lists under a read lock and
// performs removals without holding the service lock.
func (s *Service) GCOrphans(ctx context.Context) error {
	staleBefore := time.Now().Add(-time.Hour)
	bucketSet := make(map[string]struct{})
	s.mu.RLock()
	if entries, err := os.ReadDir(s.metaDir); err == nil {
		for _, entry := range entries {
			if entry.IsDir() && !strings.HasPrefix(entry.Name(), ".") {
				bucketSet[entry.Name()] = struct{}{}
			}
		}
	}
	if entries, err := os.ReadDir(s.objectDir); err == nil {
		for _, entry := range entries {
			if entry.IsDir() && !strings.HasPrefix(entry.Name(), ".") {
				bucketSet[entry.Name()] = struct{}{}
			}
		}
	}
	s.mu.RUnlock()
	buckets := make([]string, 0, len(bucketSet))
	for bucket := range bucketSet {
		buckets = append(buckets, bucket)
	}
	sort.Strings(buckets)

	metaRoot, metaErr := os.OpenRoot(s.metaDir)
	if metaErr != nil && !errors.Is(metaErr, os.ErrNotExist) {
		return metaErr
	}
	if metaRoot != nil {
		defer func() { _ = metaRoot.Close() }()
	}
	objectRoot, objErr := os.OpenRoot(s.objectDir)
	if objErr != nil && !errors.Is(objErr, os.ErrNotExist) {
		return objErr
	}
	if objectRoot != nil {
		defer func() { _ = objectRoot.Close() }()
	}
	var errs []error
	if objectRoot != nil {
		var stale []string
		s.mu.RLock()
		if entries, err := readDirRoot(objectRoot); err == nil {
			for _, entry := range entries {
				if entry.IsDir() || !strings.HasPrefix(entry.Name(), ".") {
					continue
				}
				if info, infoErr := entry.Info(); infoErr == nil && info.ModTime().Before(staleBefore) {
					stale = append(stale, entry.Name())
				}
			}
		}
		s.mu.RUnlock()
		for _, name := range stale {
			if err := objectRoot.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
				errs = append(errs, err)
			}
		}
	}

	for _, bucket := range buckets {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var (
			candidates []string
			corrupt    bool
			bucketErr  error
		)
		s.mu.RLock()
		refs := make(map[string]struct{})
		if metaRoot != nil {
			if bucketRoot, err := metaRoot.OpenRoot(bucket); err == nil {
				metaEntries, readErr := readDirRoot(bucketRoot)
				if readErr == nil {
					for _, entry := range metaEntries {
						if entry.IsDir() || strings.HasPrefix(entry.Name(), ".") || !strings.HasSuffix(entry.Name(), ".json") {
							continue
						}
						data, fileErr := bucketRoot.ReadFile(entry.Name())
						if fileErr != nil {
							s.logger.Warn("s3 gc meta read failed", "bucket", bucket, "file", entry.Name(), "error", fileErr)
							corrupt = true
							continue
						}
						var meta objectMeta
						if unmarshalErr := json.Unmarshal(data, &meta); unmarshalErr != nil {
							s.logger.Warn("s3 gc skipping bucket with corrupt metadata", "bucket", bucket, "file", entry.Name(), "error", unmarshalErr)
							corrupt = true
							continue
						}
						if meta.File != "" {
							if name, nameErr := objectFileNameForMeta(meta.Key, &meta); nameErr == nil {
								refs[name] = struct{}{}
							}
						} else if meta.Key != "" {
							refs[keyHash(meta.Key)] = struct{}{}
						}
					}
				} else if !errors.Is(readErr, os.ErrNotExist) {
					bucketErr = readErr
				}
				_ = bucketRoot.Close()
			} else if !errors.Is(err, os.ErrNotExist) {
				bucketErr = err
			}
		}
		if objectRoot != nil && !corrupt && bucketErr == nil {
			if bucketRoot, err := objectRoot.OpenRoot(bucket); err == nil {
				objectEntries, readErr := readDirRoot(bucketRoot)
				if readErr == nil {
					for _, entry := range objectEntries {
						if entry.IsDir() {
							continue
						}
						name := entry.Name()
						if strings.HasPrefix(name, ".") {
							if info, infoErr := entry.Info(); infoErr == nil && info.ModTime().Before(staleBefore) {
								candidates = append(candidates, name)
							}
							continue
						}
						if _, ok := refs[name]; !ok {
							candidates = append(candidates, name)
						}
					}
				} else if !errors.Is(readErr, os.ErrNotExist) {
					bucketErr = readErr
				}
				_ = bucketRoot.Close()
			} else if !errors.Is(err, os.ErrNotExist) {
				bucketErr = err
			}
		}
		s.mu.RUnlock()
		if bucketErr != nil {
			errs = append(errs, bucketErr)
			continue
		}
		if corrupt || len(candidates) == 0 {
			continue
		}
		if objectRoot == nil {
			continue
		}
		bucketRoot, err := objectRoot.OpenRoot(bucket)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				errs = append(errs, err)
			}
			continue
		}
		removed := false
		for _, name := range candidates {
			if ctx.Err() != nil {
				_ = bucketRoot.Close()
				return ctx.Err()
			}
			if removeErr := bucketRoot.Remove(name); removeErr != nil {
				if !errors.Is(removeErr, os.ErrNotExist) {
					errs = append(errs, removeErr)
				}
			} else {
				removed = true
			}
		}
		if removed {
			if syncErr := syncRoot(bucketRoot); syncErr != nil {
				errs = append(errs, syncErr)
			}
		}
		_ = bucketRoot.Close()
	}
	return errors.Join(errs...)
}

func objectInfo(bucket string, meta *objectMeta) *v1.ObjectInfo {
	return &v1.ObjectInfo{
		Bucket:       bucket,
		Key:          meta.Key,
		SizeBytes:    meta.Size,
		ContentType:  meta.ContentType,
		Etag:         meta.ETag,
		LastModified: meta.LastModified.UTC().Format(time.RFC3339Nano),
	}
}
