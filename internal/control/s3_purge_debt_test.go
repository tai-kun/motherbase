package control

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"connectrpc.com/connect"

	motherbasev1 "github.com/tai-kun/motherbase/gen/go/motherbase/v1"
)

// REQ-02 purge debt ledger: a partially failed bucket purge must leave a
// persistent debt that is retried on the next push, and a bucket whose purge
// debt is unresolved must not be re-added until the debt is cleared.
const purgeDebtExtraYAML = `project:
  name: s3-purge-debt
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
  extra: {}
`

const purgeDebtReAddExtraYAML = `project:
  name: s3-purge-debt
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
  extra: {}
`

func purgeDebtSetupPartialFailure(t *testing.T) (env *testEnv, metaAssets, objectAssets string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Fatal("purge debt injection requires a non-root test user; permission-based injection is ineffective for root")
	}
	env = newTestEnv(t)
	env.setupAdmin()
	ctx := context.Background()
	env.mustPush(purgeBucketFullYAML, nil)
	purgeBucketPutObject(t, ctx, env.admin, "assets", "stale/report", "alpha")
	purgeBucketPutObject(t, ctx, env.admin, "assets", "root.dat", "beta")
	purgeBucketPutObject(t, ctx, env.admin, "backup", "keep/seed", "seed")

	metaRoot := filepath.Join(env.opts.DataDir, "s3", "meta")
	objectRoot := filepath.Join(env.opts.DataDir, "s3", "objects")
	metaAssets = filepath.Join(metaRoot, "assets")
	objectAssets = filepath.Join(objectRoot, "assets")
	purgeBucketRequireDirEntries(t, metaAssets, 2)
	purgeBucketRequireDirEntries(t, objectAssets, 2)

	t.Cleanup(func() {
		if err := os.Chmod(objectAssets, 0o750); err != nil {
			t.Errorf("restore object directory permission error = %v", err)
		}
	})
	if err := os.Chmod(objectAssets, 0o500); err != nil {
		t.Fatalf("inject object purge failure: chmod error = %v", err)
	}
	// Objects dir is locked while metadata stays writable, so the removal push
	// fails partway (meta purged, objects kept); distinct from
	// TestPushConfigSurfacesBucketPurgeFailure, which locks both directories.
	if _, err := env.push(env.admin, purgeBucketRemovedYAML, nil, 0, false); err == nil {
		t.Fatal("PushConfig(remove bucket with failing object purge) error = nil, want the partial purge failure to surface")
	}
	entries, readErr := os.ReadDir(objectAssets)
	if readErr != nil || len(entries) != 2 {
		t.Fatalf("injected failure did not keep object residue: entries = %v, err = %v", entries, readErr)
	}
	return env, metaAssets, objectAssets
}

func purgeDebtRequireMissing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected %s to be gone, stat err = %v", path, err)
	}
}

func TestPushConfigS3PurgeDebtPartialFailureSurfaces(t *testing.T) {
	// Arrange
	_, metaAssets, _ := purgeDebtSetupPartialFailure(t)

	// Assert
	purgeDebtRequireMissing(t, metaAssets)
}

func TestPushConfigS3PurgeDebtRetriedOnNextPush(t *testing.T) {
	// Arrange
	env, metaAssets, objectAssets := purgeDebtSetupPartialFailure(t)
	ctx := context.Background()
	if err := os.Chmod(objectAssets, 0o750); err != nil {
		t.Fatalf("restore object directory permission: chmod error = %v", err)
	}

	// Act: an unrelated configuration change retries the recorded purge debt
	if _, err := env.push(env.admin, purgeDebtExtraYAML, nil, 0, false); err != nil {
		t.Fatalf("PushConfig(unrelated change) error = %v", err)
	}

	// Assert
	purgeDebtRequireMissing(t, objectAssets)
	purgeDebtRequireMissing(t, metaAssets)

	if _, err := env.push(env.admin, purgeDebtReAddExtraYAML, nil, 0, false); err != nil {
		t.Fatalf("PushConfig(re-add bucket after debt cleared) error = %v", err)
	}
	purgeDebtRequireMissing(t, objectAssets)
	purgeDebtRequireMissing(t, metaAssets)
	_, getErr := env.admin.s3.GetObject(ctx, connect.NewRequest(&motherbasev1.GetObjectRequest{Bucket: "assets", Key: "stale/report"}))
	if connect.CodeOf(getErr) != connect.CodeNotFound {
		t.Errorf("GetObject(re-added bucket, old key) error = %v, want NotFound", getErr)
	}
	if _, err := env.admin.s3.PutObject(ctx, connect.NewRequest(&motherbasev1.PutObjectRequest{
		Bucket: "assets", Key: "fresh", Content: []byte("new-data"),
	})); err != nil {
		t.Fatalf("PutObject(assets/fresh) after debt-cleared re-add error = %v", err)
	}
	list, listErr := env.admin.s3.ListObjects(ctx, connect.NewRequest(&motherbasev1.ListObjectsRequest{Bucket: "assets"}))
	if listErr != nil {
		t.Fatalf("ListObjects(assets) after debt-cleared re-add error = %v", listErr)
	}
	if len(list.Msg.GetObjects()) != 1 || list.Msg.GetObjects()[0].GetKey() != "fresh" {
		t.Errorf("ListObjects(assets) after debt-cleared re-add = %+v, want only the fresh object", list.Msg.GetObjects())
	}
	getBackup, backupErr := env.admin.s3.GetObject(ctx, connect.NewRequest(&motherbasev1.GetObjectRequest{Bucket: "backup", Key: "keep/seed"}))
	if backupErr != nil || string(getBackup.Msg.GetContent()) != "seed" {
		t.Errorf("GetObject(backup/keep/seed) after debt lifecycle = (%q, %v), want intact", getBackup.Msg.GetContent(), backupErr)
	}
}

func TestPushConfigS3PurgeDebtBlocksBucketReAdd(t *testing.T) {
	// Arrange
	env, _, _ := purgeDebtSetupPartialFailure(t)

	// Act
	_, readdErr := env.push(env.admin, purgeBucketFullYAML, nil, 0, false)

	// Assert
	if readdErr == nil {
		t.Fatal("PushConfig(re-add bucket while purge debt unresolved) error = nil, want rejection")
	}
}
