package s3_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"connectrpc.com/connect"

	v1 "github.com/tai-kun/motherbase/gen/go/motherbase/v1"
	"github.com/tai-kun/motherbase/internal/configspec"
	"github.com/tai-kun/motherbase/internal/data/s3"
	"github.com/tai-kun/motherbase/internal/principal"
)

// REQ-02 (audit 06 S3-6): removing a bucket from the spec must purge its data,
// so the store must expose a bucket purge that deletes every object file and
// metadata file of that bucket, and nothing else.
type bucketPurger interface {
	PurgeBucket(ctx context.Context, bucket string) error
}

func bucketPurgeSpec() *configspec.Spec {
	return &configspec.Spec{
		Buckets: map[string]configspec.BucketSpec{
			"assets": {},
			"backup": {},
		},
	}
}

type bucketPurgeAuthorizer struct{}

func (bucketPurgeAuthorizer) Can(p principal.Principal, _ string, action string) bool { //nolint:gocritic // Interface method signature uses value Principal.
	if p.Kind != principal.KindSession || p.Role != principal.RoleAdmin {
		return false
	}
	return action == principal.ActionRead || action == principal.ActionWrite
}

func (bucketPurgeAuthorizer) CanInvoke(string, string, string, string) bool { return false }

func newBucketPurgeService(t *testing.T, spec *configspec.Spec) (svc *s3.Service, dataDir string) {
	t.Helper()
	dataDir = t.TempDir()
	svc, err := s3.New(s3.Options{
		DataDir:   dataDir,
		Spec:      func() *configspec.Spec { return spec },
		Authz:     bucketPurgeAuthorizer{},
		BaseURL:   "http://127.0.0.1:9000",
		AccessKey: "purge-test",
		SecretKey: "purge-test-secret",
		Region:    "us-east-1",
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("s3.New() error = %v", err)
	}
	return svc, dataDir
}

func bucketPurgeAdminCtx() context.Context {
	return principal.WithContext(context.Background(), principal.Principal{
		Kind:   principal.KindSession,
		UserID: "purge-admin",
		Role:   principal.RoleAdmin,
	})
}

func bucketPurgePut(t *testing.T, svc *s3.Service, ctx context.Context, bucket, key, content string) {
	t.Helper()
	if _, err := svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{
		Bucket: bucket, Key: key, Content: []byte(content),
	})); err != nil {
		t.Fatalf("PutObject(%s/%s) error = %v", bucket, key, err)
	}
}

func bucketPurgeDirs(dataDir string) (metaRoot, objectRoot string) {
	return filepath.Join(dataDir, "s3", "meta"), filepath.Join(dataDir, "s3", "objects")
}

func bucketPurgeListing(t *testing.T, root string) []string {
	t.Helper()
	var paths []string
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == root {
			return nil
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}
		paths = append(paths, rel)
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s error = %v", root, err)
	}
	slices.Sort(paths)
	return paths
}

func bucketPurgeEntryNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%s) error = %v", dir, err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func TestPurgeBucketRemovesAllBucketData(t *testing.T) {
	// Arrange
	spec := bucketPurgeSpec()
	svc, dataDir := newBucketPurgeService(t, spec)
	ctx := bucketPurgeAdminCtx()
	bucketPurgePut(t, svc, ctx, "assets", "reports/q1", "alpha")
	bucketPurgePut(t, svc, ctx, "assets", "reports/q2", "beta")
	bucketPurgePut(t, svc, ctx, "assets", "root.dat", "gamma")
	bucketPurgePut(t, svc, ctx, "backup", "keep/seed", "seed")

	metaRoot, objectRoot := bucketPurgeDirs(dataDir)
	assetsMeta := filepath.Join(metaRoot, "assets")
	assetsObjects := filepath.Join(objectRoot, "assets")
	backupMetaBefore := bucketPurgeListing(t, filepath.Join(metaRoot, "backup"))
	backupObjectsBefore := bucketPurgeListing(t, filepath.Join(objectRoot, "backup"))
	if len(backupMetaBefore) == 0 || len(backupObjectsBefore) == 0 {
		t.Fatalf("precondition: backup data missing on disk: meta=%v objects=%v", backupMetaBefore, backupObjectsBefore)
	}
	if entries, err := os.ReadDir(assetsMeta); err != nil || len(entries) != 3 {
		t.Fatalf("precondition: assets meta entries = %v, err = %v", entries, err)
	}
	if entries, err := os.ReadDir(assetsObjects); err != nil || len(entries) != 3 {
		t.Fatalf("precondition: assets object entries = %v, err = %v", entries, err)
	}
	purger, ok := any(svc).(bucketPurger)
	if !ok {
		t.Fatal("*s3.Service must implement PurgeBucket(ctx context.Context, bucket string) error; REQ-02 (audit 06 S3-6) requires a bucket purge on the store")
	}

	// Act
	purgeErr := purger.PurgeBucket(ctx, "assets")

	// Assert
	if purgeErr != nil {
		t.Fatalf("PurgeBucket(assets) error = %v", purgeErr)
	}
	if _, err := os.Stat(assetsMeta); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("assets metadata files survived purge: stat err = %v", err)
	}
	if _, err := os.Stat(assetsObjects); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("assets object files survived purge: stat err = %v", err)
	}
	if names := bucketPurgeEntryNames(t, metaRoot); !slices.Equal(names, []string{"backup"}) {
		t.Errorf("metadata storage residue after purge: %v", names)
	}
	if names := bucketPurgeEntryNames(t, objectRoot); !slices.Equal(names, []string{"backup"}) {
		t.Errorf("object storage residue after purge: %v", names)
	}
	if got := bucketPurgeListing(t, filepath.Join(metaRoot, "backup")); !slices.Equal(got, backupMetaBefore) {
		t.Errorf("purge changed backup metadata: before = %v, after = %v", backupMetaBefore, got)
	}
	if got := bucketPurgeListing(t, filepath.Join(objectRoot, "backup")); !slices.Equal(got, backupObjectsBefore) {
		t.Errorf("purge changed backup objects: before = %v, after = %v", backupObjectsBefore, got)
	}
	getBackup, err := svc.GetObject(ctx, connect.NewRequest(&v1.GetObjectRequest{Bucket: "backup", Key: "keep/seed"}))
	if err != nil {
		t.Fatalf("GetObject(backup/keep/seed) after purge error = %v", err)
	}
	if string(getBackup.Msg.GetContent()) != "seed" {
		t.Errorf("backup object content after purge = %q, want %q", getBackup.Msg.GetContent(), "seed")
	}
}

func TestPurgeBucketLeavesNoOldObjectsOnReAddedBucket(t *testing.T) {
	// Arrange
	spec := bucketPurgeSpec()
	svc, _ := newBucketPurgeService(t, spec)
	ctx := bucketPurgeAdminCtx()
	bucketPurgePut(t, svc, ctx, "assets", "stale/report", "old-data")
	bucketPurgePut(t, svc, ctx, "backup", "keep/seed", "seed")
	purger, ok := any(svc).(bucketPurger)
	if !ok {
		t.Fatal("*s3.Service must implement PurgeBucket(ctx context.Context, bucket string) error; REQ-02 (audit 06 S3-6) requires a bucket purge on the store")
	}
	delete(spec.Buckets, "assets")

	// Act
	if err := purger.PurgeBucket(ctx, "assets"); err != nil {
		t.Fatalf("PurgeBucket(assets) error = %v", err)
	}
	spec.Buckets["assets"] = configspec.BucketSpec{}

	// Assert
	_, getErr := svc.GetObject(ctx, connect.NewRequest(&v1.GetObjectRequest{Bucket: "assets", Key: "stale/report"}))
	if connect.CodeOf(getErr) != connect.CodeNotFound {
		t.Fatalf("GetObject(re-added bucket, old key) error = %v, want NotFound", getErr)
	}
	_, listErr := svc.ListObjects(ctx, connect.NewRequest(&v1.ListObjectsRequest{Bucket: "assets"}))
	if connect.CodeOf(listErr) != connect.CodeNotFound {
		t.Fatalf("ListObjects(undeclared purged bucket) error = %v, want NotFound", listErr)
	}
	bucketPurgePut(t, svc, ctx, "assets", "fresh", "new-data")
	list, err := svc.ListObjects(ctx, connect.NewRequest(&v1.ListObjectsRequest{Bucket: "assets"}))
	if err != nil {
		t.Fatalf("ListObjects(re-added bucket) error = %v", err)
	}
	if len(list.Msg.GetObjects()) != 1 || list.Msg.GetObjects()[0].GetKey() != "fresh" {
		t.Fatalf("ListObjects(re-added bucket) = %+v, want only the fresh object", list.Msg.GetObjects())
	}
	getFresh, err := svc.GetObject(ctx, connect.NewRequest(&v1.GetObjectRequest{Bucket: "assets", Key: "fresh"}))
	if err != nil || string(getFresh.Msg.GetContent()) != "new-data" {
		t.Fatalf("GetObject(re-added bucket, fresh key) = (%q, %v), want (%q, nil)", getFresh.Msg.GetContent(), err, "new-data")
	}
}
