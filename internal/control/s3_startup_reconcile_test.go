package control

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect"

	motherbasev1 "github.com/tai-kun/motherbase/gen/go/motherbase/v1"
)

// REQ-02 (supplementary audit): a crash between the configuration commit and
// the debt Record can leave bucket storage behind with no active spec entry.
// Control startup must reconcile storage against the active spec: data of
// buckets absent from the spec is purged, data of declared buckets is spared,
// the reconcile is idempotent across consecutive startups, and a failing
// startup purge must not be silent.
const startupReconcileYAML = `project:
  name: s3-startup-reconcile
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

const startupReconcileExtraYAML = `project:
  name: s3-startup-reconcile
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

type startupReconcileFixture struct {
	dataDir    string
	adminToken string
	metaRoot   string
	objectRoot string
	spared     map[string][]string
}

func startupReconcilePutObject(t *testing.T, ctx context.Context, clients *apiClients, bucket, key, content string) {
	t.Helper()
	if _, err := clients.s3.PutObject(ctx, connect.NewRequest(&motherbasev1.PutObjectRequest{
		Bucket: bucket, Key: key, Content: []byte(content),
	})); err != nil {
		t.Fatalf("PutObject(%s/%s) error = %v", bucket, key, err)
	}
}

func startupReconcileListing(t *testing.T, root string) []string {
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
	return paths
}

func startupReconcileRequireMissing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected %s to be gone, stat err = %v", path, err)
	}
}

func startupReconcileRequireOnlyBuckets(t *testing.T, root string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("ReadDir(%s) error = %v", root, err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	slices.Sort(names)
	slices.Sort(want)
	if !slices.Equal(names, want) {
		t.Errorf("buckets under %s = %v, want %v", root, names, want)
	}
}

// startupReconcileSeedOrphan stores real bucket data through the push and S3
// APIs, stops the control, and clones a declared bucket's storage under an
// undeclared bucket name. The clone stands in for crash-window residue:
// storage data with no active spec entry and no recorded purge debt.
func startupReconcileSeedOrphan(t *testing.T) *startupReconcileFixture {
	t.Helper()
	env := newTestEnv(t)
	env.setupAdmin()
	ctx := context.Background()
	env.mustPush(startupReconcileYAML, nil)
	startupReconcilePutObject(t, ctx, env.admin, "assets", "stale/report", "alpha")
	startupReconcilePutObject(t, ctx, env.admin, "backup", "keep/seed", "seed")

	metaRoot := filepath.Join(env.opts.DataDir, "s3", "meta")
	objectRoot := filepath.Join(env.opts.DataDir, "s3", "objects")
	for _, dir := range []string{filepath.Join(metaRoot, "assets"), filepath.Join(objectRoot, "assets")} {
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 1 {
			t.Fatalf("precondition: ReadDir(%s) = %d entries, err = %v; want 1", dir, len(entries), err)
		}
	}
	if err := env.srv.Close(ctx); err != nil {
		t.Fatalf("first Close() error = %v", err)
	}

	orphanMeta := filepath.Join(metaRoot, "orphan")
	orphanObjects := filepath.Join(objectRoot, "orphan")
	if err := os.CopyFS(orphanMeta, os.DirFS(filepath.Join(metaRoot, "assets"))); err != nil {
		t.Fatalf("clone assets metadata as orphan error = %v", err)
	}
	if err := os.CopyFS(orphanObjects, os.DirFS(filepath.Join(objectRoot, "assets"))); err != nil {
		t.Fatalf("clone assets objects as orphan error = %v", err)
	}

	spared := make(map[string][]string, 4)
	for _, dir := range []string{
		filepath.Join(metaRoot, "assets"),
		filepath.Join(objectRoot, "assets"),
		filepath.Join(metaRoot, "backup"),
		filepath.Join(objectRoot, "backup"),
	} {
		spared[dir] = startupReconcileListing(t, dir)
	}
	return &startupReconcileFixture{
		dataDir:    env.opts.DataDir,
		adminToken: env.adminToken,
		metaRoot:   metaRoot,
		objectRoot: objectRoot,
		spared:     spared,
	}
}

func startupReconcileRestart(t *testing.T, fixture *startupReconcileFixture) *testEnv {
	t.Helper()
	env := newTestEnv(t, func(o *Options) {
		o.DataDir = fixture.dataDir
	})
	env.admin = env.clients(fixture.adminToken)
	return env
}

func TestStartupReconcilesOrphanBucketStorage(t *testing.T) {
	// Arrange
	fixture := startupReconcileSeedOrphan(t)

	// Act
	env := startupReconcileRestart(t, fixture)

	// Assert
	startupReconcileRequireMissing(t, filepath.Join(fixture.metaRoot, "orphan"))
	startupReconcileRequireMissing(t, filepath.Join(fixture.objectRoot, "orphan"))
	startupReconcileRequireOnlyBuckets(t, fixture.metaRoot, "assets", "backup")
	startupReconcileRequireOnlyBuckets(t, fixture.objectRoot, "assets", "backup")
	for dir, before := range fixture.spared {
		if got := startupReconcileListing(t, dir); !slices.Equal(got, before) {
			t.Errorf("startup reconcile changed %s: before = %v, after = %v", dir, before, got)
		}
	}
	ctx := context.Background()
	getBackup, backupErr := env.admin.s3.GetObject(ctx, connect.NewRequest(&motherbasev1.GetObjectRequest{Bucket: "backup", Key: "keep/seed"}))
	if backupErr != nil || string(getBackup.Msg.GetContent()) != "seed" {
		t.Errorf("GetObject(backup/keep/seed) after startup reconcile = (%q, %v), want intact", getBackup.Msg.GetContent(), backupErr)
	}
	list, listErr := env.admin.s3.ListObjects(ctx, connect.NewRequest(&motherbasev1.ListObjectsRequest{Bucket: "assets"}))
	if listErr != nil {
		t.Fatalf("ListObjects(assets) after startup reconcile error = %v", listErr)
	}
	if len(list.Msg.GetObjects()) != 1 || list.Msg.GetObjects()[0].GetKey() != "stale/report" {
		t.Errorf("ListObjects(assets) after startup reconcile = %+v, want the declared bucket's data untouched", list.Msg.GetObjects())
	}
}

func TestStartupReconcileIsIdempotentAcrossConsecutiveRestarts(t *testing.T) {
	// Arrange
	fixture := startupReconcileSeedOrphan(t)
	startupReconcileRestart(t, fixture)
	afterFirst := map[string][]string{
		fixture.metaRoot:   startupReconcileListing(t, fixture.metaRoot),
		fixture.objectRoot: startupReconcileListing(t, fixture.objectRoot),
	}
	for dir := range fixture.spared {
		afterFirst[dir] = startupReconcileListing(t, dir)
	}

	// Act
	env := startupReconcileRestart(t, fixture)

	// Assert
	for dir, before := range afterFirst {
		if got := startupReconcileListing(t, dir); !slices.Equal(got, before) {
			t.Errorf("second startup changed %s: before = %v, after = %v", dir, before, got)
		}
	}
	ctx := context.Background()
	getBackup, backupErr := env.admin.s3.GetObject(ctx, connect.NewRequest(&motherbasev1.GetObjectRequest{Bucket: "backup", Key: "keep/seed"}))
	if backupErr != nil || string(getBackup.Msg.GetContent()) != "seed" {
		t.Errorf("GetObject(backup/keep/seed) after second startup = (%q, %v), want intact", getBackup.Msg.GetContent(), backupErr)
	}
	list, listErr := env.admin.s3.ListObjects(ctx, connect.NewRequest(&motherbasev1.ListObjectsRequest{Bucket: "assets"}))
	if listErr != nil {
		t.Fatalf("ListObjects(assets) after second startup error = %v", listErr)
	}
	if len(list.Msg.GetObjects()) != 1 || list.Msg.GetObjects()[0].GetKey() != "stale/report" {
		t.Errorf("ListObjects(assets) after second startup = %+v, want intact", list.Msg.GetObjects())
	}
}

func startupReconcileRequireErrorLog(t *testing.T, env *testEnv, needle string) {
	t.Helper()
	resp, err := env.admin.logs.ListLogs(context.Background(), connect.NewRequest(&motherbasev1.ListLogsRequest{
		Level: "ERROR",
		Limit: 200,
	}))
	if err != nil {
		t.Fatalf("ListLogs(ERROR) error = %v", err)
	}
	messages := make([]string, 0, len(resp.Msg.GetEntries()))
	for _, entry := range resp.Msg.GetEntries() {
		if strings.Contains(entry.GetMessage(), needle) || strings.Contains(entry.GetAttrsJson(), needle) {
			return
		}
		messages = append(messages, entry.GetMessage())
	}
	t.Errorf("ListLogs(ERROR) = %v, want an entry mentioning %q", messages, needle)
}

func TestStartupReconcileFailureKeepsStartupAndSurfaces(t *testing.T) {
	// Arrange
	if os.Geteuid() == 0 {
		t.Fatal("startup reconcile failure injection requires a non-root test user; permission-based injection is ineffective for root")
	}
	fixture := startupReconcileSeedOrphan(t)
	objectOrphan := filepath.Join(fixture.objectRoot, "orphan")
	t.Cleanup(func() {
		if err := os.Chmod(objectOrphan, 0o750); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Errorf("restore orphan object directory permission error = %v", err)
		}
	})
	if err := os.Chmod(objectOrphan, 0o500); err != nil {
		t.Fatalf("inject startup purge failure: chmod error = %v", err)
	}

	// Act: the control must survive a failing startup purge
	env := startupReconcileRestart(t, fixture)

	// Assert: startup continued
	if cfg := env.getConfig(); cfg.GetRevision() != 1 {
		t.Errorf("GetConfig() after failed startup reconcile = revision %d, want the control to keep serving", cfg.GetRevision())
	}
	startupReconcileRequireErrorLog(t, env, "purge")

	entries, readErr := os.ReadDir(objectOrphan)
	if readErr != nil || len(entries) != 1 {
		t.Fatalf("injected failure did not keep orphan residue: entries = %v, err = %v", entries, readErr)
	}

	if _, pushErr := env.push(env.admin, startupReconcileExtraYAML, nil, 0, false); pushErr == nil {
		t.Fatal("PushConfig(unrelated change) error = nil, want the unresolved startup purge to surface on the next push")
	}
	if err := os.Chmod(objectOrphan, 0o750); err != nil {
		t.Fatalf("restore orphan object directory permission: chmod error = %v", err)
	}
	if _, err := env.push(env.admin, startupReconcileExtraYAML, nil, 0, false); err != nil {
		t.Fatalf("PushConfig(unrelated change) after storage recovered error = %v", err)
	}
	startupReconcileRequireMissing(t, filepath.Join(fixture.metaRoot, "orphan"))
	startupReconcileRequireMissing(t, objectOrphan)
}
