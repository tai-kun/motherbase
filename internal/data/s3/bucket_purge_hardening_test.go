package s3_test

import (
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect"

	v1 "github.com/tai-kun/motherbase/gen/go/motherbase/v1"
	"github.com/tai-kun/motherbase/internal/configspec"
	"github.com/tai-kun/motherbase/internal/data/s3"
)

func newHardeningPurgeService(t *testing.T, spec *configspec.Spec, bucketQuota, totalQuota int64) (svc *s3.Service, dataDir string) {
	t.Helper()
	dataDir = t.TempDir()
	svc, err := s3.New(s3.Options{
		DataDir:          dataDir,
		Spec:             func() *configspec.Spec { return spec },
		Authz:            bucketPurgeAuthorizer{},
		BaseURL:          "http://127.0.0.1:9000",
		AccessKey:        "purge-test",
		SecretKey:        "purge-test-secret",
		Region:           "us-east-1",
		BucketQuotaBytes: bucketQuota,
		TotalQuotaBytes:  totalQuota,
		Logger:           slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("s3.New() error = %v", err)
	}
	return svc, dataDir
}

func TestPurgeBucketRejectsInvalidBucketNames(t *testing.T) {
	// Arrange
	spec := bucketPurgeSpec()
	svc, dataDir := newHardeningPurgeService(t, spec, 0, 0)
	ctx := bucketPurgeAdminCtx()
	bucketPurgePut(t, svc, ctx, "assets", "keep", "data")
	bucketPurgePut(t, svc, ctx, "backup", "keep", "data")
	metaRoot, objectRoot := bucketPurgeDirs(dataDir)
	invalidNames := []string{"", ".", "..", "a/b", "/etc/passwd", "a\\b", "a/../b"}

	// Act
	for _, name := range invalidNames {
		err := svc.PurgeBucket(ctx, name)

		// Assert
		if err == nil {
			t.Errorf("PurgeBucket(%q) error = nil, want invalid bucket name rejection", name)
			continue
		}
		if !strings.Contains(err.Error(), "invalid bucket name") {
			t.Errorf("PurgeBucket(%q) error = %v, want a name validation error", name, err)
		}
	}

	if names := bucketPurgeEntryNames(t, metaRoot); !slices.Equal(names, []string{"assets", "backup"}) {
		t.Errorf("invalid bucket names changed metadata storage: %v", names)
	}
	if names := bucketPurgeEntryNames(t, objectRoot); !slices.Equal(names, []string{"assets", "backup"}) {
		t.Errorf("invalid bucket names changed object storage: %v", names)
	}
	getBackup, err := svc.GetObject(ctx, connect.NewRequest(&v1.GetObjectRequest{Bucket: "backup", Key: "keep"}))
	if err != nil || string(getBackup.Msg.GetContent()) != "data" {
		t.Errorf("GetObject(backup/keep) after invalid purge attempts = (%q, %v), want (%q, nil)", getBackup.Msg.GetContent(), err, "data")
	}
}

func TestPurgeBucketIsIdempotent(t *testing.T) {
	// Arrange
	spec := bucketPurgeSpec()
	svc, dataDir := newHardeningPurgeService(t, spec, 0, 0)
	ctx := bucketPurgeAdminCtx()
	bucketPurgePut(t, svc, ctx, "assets", "stale/report", "old")
	bucketPurgePut(t, svc, ctx, "backup", "keep/seed", "seed")
	metaRoot, objectRoot := bucketPurgeDirs(dataDir)

	// Act
	firstErr := svc.PurgeBucket(ctx, "assets")
	secondErr := svc.PurgeBucket(ctx, "assets")
	ghostErr := svc.PurgeBucket(ctx, "ghost")

	// Assert
	if firstErr != nil {
		t.Fatalf("PurgeBucket(assets) first error = %v", firstErr)
	}
	if secondErr != nil {
		t.Fatalf("PurgeBucket(assets) second error = %v", secondErr)
	}
	if ghostErr != nil {
		t.Fatalf("PurgeBucket(ghost, never existed) error = %v", ghostErr)
	}
	if names := bucketPurgeEntryNames(t, metaRoot); !slices.Equal(names, []string{"backup"}) {
		t.Errorf("repeated purges left metadata residue: %v", names)
	}
	if names := bucketPurgeEntryNames(t, objectRoot); !slices.Equal(names, []string{"backup"}) {
		t.Errorf("repeated purges left object residue: %v", names)
	}
	getBackup, err := svc.GetObject(ctx, connect.NewRequest(&v1.GetObjectRequest{Bucket: "backup", Key: "keep/seed"}))
	if err != nil || string(getBackup.Msg.GetContent()) != "seed" {
		t.Errorf("GetObject(backup/keep/seed) after repeated purges = (%q, %v), want (%q, nil)", getBackup.Msg.GetContent(), err, "seed")
	}
}

func TestPurgeBucketKeepsTotalUsageAccountingConsistent(t *testing.T) {
	// Arrange
	spec := bucketPurgeSpec()
	svc, _ := newHardeningPurgeService(t, spec, 0, 12)
	ctx := bucketPurgeAdminCtx()
	bucketPurgePut(t, svc, ctx, "assets", "a", "012345")
	bucketPurgePut(t, svc, ctx, "backup", "k", "012345")
	if _, err := svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{
		Bucket: "backup", Key: "k2", Content: []byte("xy"),
	})); connect.CodeOf(err) != connect.CodeResourceExhausted {
		t.Fatalf("precondition: PutObject(backup/k2) beyond total quota error = %v, want ResourceExhausted", err)
	}

	// Act
	if err := svc.PurgeBucket(ctx, "assets"); err != nil {
		t.Fatalf("PurgeBucket(assets) error = %v", err)
	}

	// Assert
	if _, err := svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{
		Bucket: "backup", Key: "k2", Content: []byte("xy"),
	})); err != nil {
		t.Fatalf("PutObject(backup/k2) after purging assets error = %v, want the freed total quota to accept it", err)
	}
	getK, err := svc.GetObject(ctx, connect.NewRequest(&v1.GetObjectRequest{Bucket: "backup", Key: "k"}))
	if err != nil || string(getK.Msg.GetContent()) != "012345" {
		t.Errorf("GetObject(backup/k) after quota freed = (%q, %v), want intact", getK.Msg.GetContent(), err)
	}
	getK2, err := svc.GetObject(ctx, connect.NewRequest(&v1.GetObjectRequest{Bucket: "backup", Key: "k2"}))
	if err != nil || string(getK2.Msg.GetContent()) != "xy" {
		t.Errorf("GetObject(backup/k2) after quota freed = (%q, %v), want intact", getK2.Msg.GetContent(), err)
	}
	if _, err := svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{
		Bucket: "assets", Key: "a2", Content: []byte("012345"),
	})); connect.CodeOf(err) != connect.CodeResourceExhausted {
		t.Errorf("PutObject(assets/a2) at total quota error = %v, want ResourceExhausted", err)
	}
}

func TestPurgeBucketKeepsBucketQuotaAccountingConsistent(t *testing.T) {
	// Arrange
	spec := bucketPurgeSpec()
	svc, _ := newHardeningPurgeService(t, spec, 10, 0)
	ctx := bucketPurgeAdminCtx()
	bucketPurgePut(t, svc, ctx, "assets", "a", "012345")
	if _, err := svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{
		Bucket: "assets", Key: "b", Content: []byte("012345"),
	})); connect.CodeOf(err) != connect.CodeResourceExhausted {
		t.Fatalf("precondition: PutObject(assets/b) beyond bucket quota error = %v, want ResourceExhausted", err)
	}

	// Act
	if err := svc.PurgeBucket(ctx, "assets"); err != nil {
		t.Fatalf("PurgeBucket(assets) error = %v", err)
	}

	// Assert
	if _, err := svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{
		Bucket: "assets", Key: "b", Content: []byte("012345"),
	})); err != nil {
		t.Fatalf("PutObject(assets/b) after purge error = %v, want the freed bucket quota to accept it", err)
	}
	getB, err := svc.GetObject(ctx, connect.NewRequest(&v1.GetObjectRequest{Bucket: "assets", Key: "b"}))
	if err != nil || string(getB.Msg.GetContent()) != "012345" {
		t.Errorf("GetObject(assets/b) after quota freed = (%q, %v), want intact", getB.Msg.GetContent(), err)
	}
	bucketPurgePut(t, svc, ctx, "backup", "k", "0123")
	getK, err := svc.GetObject(ctx, connect.NewRequest(&v1.GetObjectRequest{Bucket: "backup", Key: "k"}))
	if err != nil || string(getK.Msg.GetContent()) != "0123" {
		t.Errorf("GetObject(backup/k) after purging another bucket = (%q, %v), want intact", getK.Msg.GetContent(), err)
	}
}
