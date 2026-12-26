package control

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"connectrpc.com/connect"

	motherbasev1 "github.com/tai-kun/motherbase/gen/go/motherbase/v1"
)

// REQ-02 (audit 06 S3-6): removing a bucket from the pushed configuration must
// purge its objects and metadata from storage, must not resurrect old data when
// the bucket name is re-added, and must surface purge failures instead of
// silently dropping them.
const purgeBucketFullYAML = `project:
  name: s3-purge
  env: prod
gateway:
  rate_limit:
    enabled: false
databases:
  main:
    type: sqlite
kv:
  cache: {}
buckets:
  assets: {}
  backup: {}
`

const purgeBucketRemovedYAML = `project:
  name: s3-purge
  env: prod
gateway:
  rate_limit:
    enabled: false
databases:
  main:
    type: sqlite
kv:
  cache: {}
buckets:
  backup: {}
`

func purgeBucketPutObject(t *testing.T, ctx context.Context, clients *apiClients, bucket, key, content string) {
	t.Helper()
	if _, err := clients.s3.PutObject(ctx, connect.NewRequest(&motherbasev1.PutObjectRequest{
		Bucket: bucket, Key: key, Content: []byte(content),
	})); err != nil {
		t.Fatalf("PutObject(%s/%s) error = %v", bucket, key, err)
	}
}

func purgeBucketRequireDirEntries(t *testing.T, dir string, want int) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != want {
		t.Fatalf("precondition: ReadDir(%s) = %d entries, err = %v; want %d", dir, len(entries), err, want)
	}
}

func purgeBucketListing(t *testing.T, root string) []string {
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

func purgeBucketRequireOnlyEntry(t *testing.T, dir, want string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%s) error = %v", dir, err)
	}
	if len(entries) != 1 || entries[0].Name() != want {
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Fatalf("residue in %s: %v, want only %q", dir, names, want)
	}
}

func TestPushConfigPurgesRemovedBucketFromStorage(t *testing.T) {
	// Arrange
	env := newTestEnv(t)
	env.setupAdmin()
	ctx := context.Background()
	env.mustPush(purgeBucketFullYAML, nil)

	purgeBucketPutObject(t, ctx, env.admin, "assets", "reports/q1", "alpha")
	purgeBucketPutObject(t, ctx, env.admin, "assets", "reports/q2", "beta")
	purgeBucketPutObject(t, ctx, env.admin, "assets", "root.dat", "gamma")
	purgeBucketPutObject(t, ctx, env.admin, "backup", "keep/seed", "seed")

	metaRoot := filepath.Join(env.opts.DataDir, "s3", "meta")
	objectRoot := filepath.Join(env.opts.DataDir, "s3", "objects")
	purgeBucketRequireDirEntries(t, filepath.Join(metaRoot, "assets"), 3)
	purgeBucketRequireDirEntries(t, filepath.Join(objectRoot, "assets"), 3)
	backupMetaBefore := purgeBucketListing(t, filepath.Join(metaRoot, "backup"))
	backupObjectsBefore := purgeBucketListing(t, filepath.Join(objectRoot, "backup"))

	// Act
	if _, err := env.push(env.admin, purgeBucketRemovedYAML, nil, 0, false); err != nil {
		t.Fatalf("PushConfig(remove bucket) error = %v", err)
	}

	// Assert
	if _, err := os.Stat(filepath.Join(metaRoot, "assets")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("assets metadata files survived bucket removal: stat err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(objectRoot, "assets")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("assets object files survived bucket removal: stat err = %v", err)
	}
	purgeBucketRequireOnlyEntry(t, metaRoot, "backup")
	purgeBucketRequireOnlyEntry(t, objectRoot, "backup")
	if got := purgeBucketListing(t, filepath.Join(metaRoot, "backup")); !slices.Equal(got, backupMetaBefore) {
		t.Errorf("bucket removal changed backup metadata: before = %v, after = %v", backupMetaBefore, got)
	}
	if got := purgeBucketListing(t, filepath.Join(objectRoot, "backup")); !slices.Equal(got, backupObjectsBefore) {
		t.Errorf("bucket removal changed backup objects: before = %v, after = %v", backupObjectsBefore, got)
	}

	if _, err := env.push(env.admin, purgeBucketFullYAML, nil, 0, false); err != nil {
		t.Fatalf("PushConfig(re-add bucket) error = %v", err)
	}
	_, getErr := env.admin.s3.GetObject(ctx, connect.NewRequest(&motherbasev1.GetObjectRequest{Bucket: "assets", Key: "reports/q1"}))
	if connect.CodeOf(getErr) != connect.CodeNotFound {
		t.Errorf("GetObject(re-added bucket, old key) error = %v, want NotFound", getErr)
	}
	list, err := env.admin.s3.ListObjects(ctx, connect.NewRequest(&motherbasev1.ListObjectsRequest{Bucket: "assets"}))
	if err != nil {
		t.Fatalf("ListObjects(re-added bucket) error = %v", err)
	}
	if len(list.Msg.GetObjects()) != 0 || list.Msg.GetIsTruncated() {
		t.Errorf("ListObjects(re-added bucket) = %+v, want empty", list.Msg.GetObjects())
	}
}

func TestPushConfigBucketRemovalSparesOtherResources(t *testing.T) {
	// Arrange
	env := newTestEnv(t)
	env.setupAdmin()
	ctx := context.Background()
	env.mustPush(purgeBucketFullYAML, nil)

	purgeBucketPutObject(t, ctx, env.admin, "assets", "doomed", "purge-me")
	purgeBucketPutObject(t, ctx, env.admin, "backup", "keep/seed", "seed")
	if _, err := env.admin.kv.Set(ctx, connect.NewRequest(&motherbasev1.KVSetRequest{
		Namespace: "cache", Key: "key", Value: []byte("keep-value"),
	})); err != nil {
		t.Fatalf("KV Set() error = %v", err)
	}
	if _, err := env.admin.sqlite.Exec(ctx, connect.NewRequest(&motherbasev1.ExecRequest{
		Database: "main", Sql: "CREATE TABLE items (id INTEGER PRIMARY KEY)",
	})); err != nil {
		t.Fatalf("SQLite Exec(CREATE) error = %v", err)
	}
	if _, err := env.admin.sqlite.Exec(ctx, connect.NewRequest(&motherbasev1.ExecRequest{
		Database: "main", Sql: "INSERT INTO items (id) VALUES (1)",
	})); err != nil {
		t.Fatalf("SQLite Exec(INSERT) error = %v", err)
	}

	metaRoot := filepath.Join(env.opts.DataDir, "s3", "meta")
	objectRoot := filepath.Join(env.opts.DataDir, "s3", "objects")
	backupMetaBefore := purgeBucketListing(t, filepath.Join(metaRoot, "backup"))
	backupObjectsBefore := purgeBucketListing(t, filepath.Join(objectRoot, "backup"))

	// Act
	if _, err := env.push(env.admin, purgeBucketRemovedYAML, nil, 0, false); err != nil {
		t.Fatalf("PushConfig(remove bucket) error = %v", err)
	}

	// Assert
	if _, err := os.Stat(filepath.Join(metaRoot, "assets")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("purge did not run: assets metadata files survived: stat err = %v", err)
	}
	if got := purgeBucketListing(t, filepath.Join(metaRoot, "backup")); !slices.Equal(got, backupMetaBefore) {
		t.Errorf("purge changed backup metadata: before = %v, after = %v", backupMetaBefore, got)
	}
	if got := purgeBucketListing(t, filepath.Join(objectRoot, "backup")); !slices.Equal(got, backupObjectsBefore) {
		t.Errorf("purge changed backup objects: before = %v, after = %v", backupObjectsBefore, got)
	}
	getBackup, err := env.admin.s3.GetObject(ctx, connect.NewRequest(&motherbasev1.GetObjectRequest{Bucket: "backup", Key: "keep/seed"}))
	if err != nil || string(getBackup.Msg.GetContent()) != "seed" {
		t.Fatalf("GetObject(backup/keep/seed) after removal = (%q, %v), want (%q, nil)", getBackup.Msg.GetContent(), err, "seed")
	}
	getKV, err := env.admin.kv.Get(ctx, connect.NewRequest(&motherbasev1.KVGetRequest{Namespace: "cache", Key: "key"}))
	if err != nil || !getKV.Msg.GetFound() || string(getKV.Msg.GetValue()) != "keep-value" {
		t.Fatalf("KV Get() after removal = (found=%v value=%q, %v), want found keep-value", getKV.Msg.GetFound(), getKV.Msg.GetValue(), err)
	}
	query, err := env.admin.sqlite.Query(ctx, connect.NewRequest(&motherbasev1.QueryRequest{
		Database: "main", Sql: "SELECT COUNT(*) FROM items",
	}))
	if err != nil || query.Msg.GetResult().GetRowCount() != 1 {
		t.Fatalf("SQLite Query(COUNT) after removal = %+v, %v; want 1 row", query.Msg.GetResult(), err)
	}
}

func TestPushConfigSurfacesBucketPurgeFailure(t *testing.T) {
	// Arrange
	if os.Geteuid() == 0 {
		t.Fatal("bucket purge failure injection requires a non-root test user; permission-based injection is ineffective for root")
	}
	env := newTestEnv(t)
	env.setupAdmin()
	env.mustPush(purgeBucketFullYAML, nil)
	ctx := context.Background()
	purgeBucketPutObject(t, ctx, env.admin, "assets", "reports/q1", "alpha")
	purgeBucketPutObject(t, ctx, env.admin, "backup", "keep/seed", "seed")

	metaAssets := filepath.Join(env.opts.DataDir, "s3", "meta", "assets")
	objectAssets := filepath.Join(env.opts.DataDir, "s3", "objects", "assets")
	t.Cleanup(func() {
		if err := os.Chmod(metaAssets, 0o750); err != nil {
			t.Errorf("restore metadata directory permission error = %v", err)
		}
		if err := os.Chmod(objectAssets, 0o750); err != nil {
			t.Errorf("restore object directory permission error = %v", err)
		}
	})
	if err := os.Chmod(metaAssets, 0o500); err != nil {
		t.Fatalf("inject metadata purge failure: chmod error = %v", err)
	}
	if err := os.Chmod(objectAssets, 0o500); err != nil {
		t.Fatalf("inject object purge failure: chmod error = %v", err)
	}

	// Act
	_, pushErr := env.push(env.admin, purgeBucketRemovedYAML, nil, 0, false)

	// Assert
	if pushErr == nil {
		t.Fatal("PushConfig(bucket removal with failing purge) error = nil, want the purge failure to surface")
	}
	entries, readErr := os.ReadDir(metaAssets)
	if readErr != nil || len(entries) != 1 {
		t.Fatalf("assets metadata files after failed purge: entries = %v, err = %v; want the injected failure to keep them", entries, readErr)
	}
}
