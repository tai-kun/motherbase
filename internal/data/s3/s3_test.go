package s3

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/tai-kun/motherbase/gen/go/motherbase/v1"
	"github.com/tai-kun/motherbase/internal/configspec"
	"github.com/tai-kun/motherbase/internal/principal"
)

func s3Spec() *configspec.Spec {
	return &configspec.Spec{
		Buckets: map[string]configspec.BucketSpec{
			"assets": {},
			"backup": {},
		},
	}
}

type s3Clock struct {
	mu  sync.Mutex
	now time.Time
}

func newS3Clock() *s3Clock {
	return &s3Clock{now: time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)}
}

func (c *s3Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *s3Clock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

type s3Authorizer struct{}

func (s3Authorizer) Can(p principal.Principal, _ string, action string) bool { //nolint:gocritic // Interface method signature uses value Principal.
	switch p.Kind {
	case principal.KindSession, principal.KindAPIToken, principal.KindPerimeter:
		switch p.Role {
		case principal.RoleAdmin, principal.RoleOperator:
			return true
		case principal.RoleViewer:
			return action == principal.ActionRead
		}
	case principal.KindCapability:
		switch p.Workload {
		case "reader":
			return action == principal.ActionRead
		case "writer":
			return true
		}
	}
	return false
}

func (s3Authorizer) CanInvoke(string, string, string, string) bool { return false }

func s3Admin() principal.Principal {
	return principal.Principal{Kind: principal.KindSession, UserID: "u-admin", Role: principal.RoleAdmin}
}

func s3Ctx(p principal.Principal) context.Context { //nolint:gocritic // Test helper matches value Principal API.
	return principal.WithContext(context.Background(), p)
}

func newS3Service(t *testing.T, spec *configspec.Spec, authz principal.Authorizer, clock *s3Clock) (svc *Service, dataDir string) {
	t.Helper()
	dataDir = t.TempDir()
	var specFn func() *configspec.Spec
	if spec != nil {
		specFn = func() *configspec.Spec { return spec }
	}
	now := time.Now
	if clock != nil {
		now = clock.Now
	}
	var err error
	svc, err = New(Options{
		DataDir:   dataDir,
		Spec:      specFn,
		Authz:     authz,
		BaseURL:   "http://example.test:9000",
		AccessKey: "mbkey",
		SecretKey: "mbsecret",
		Region:    "us-east-1",
		Now:       now,
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return svc, dataDir
}

func TestNewValidationAndDefaults(t *testing.T) {
	base := Options{DataDir: t.TempDir(), BaseURL: "http://localhost:9000", SecretKey: "secret"}
	invalid := []struct {
		name string
		opts func() Options
	}{
		{name: "empty data dir", opts: func() Options { o := base; o.DataDir = " "; return o }},
		{name: "missing secret", opts: func() Options { o := base; o.SecretKey = ""; return o }},
		{name: "empty base url", opts: func() Options { o := base; o.BaseURL = ""; return o }},
		{name: "relative base url", opts: func() Options { o := base; o.BaseURL = "/s3"; return o }},
		{name: "non-http scheme", opts: func() Options { o := base; o.BaseURL = "ftp://example.test"; return o }},
		{name: "base url path", opts: func() Options { o := base; o.BaseURL = "http://example.test/prefix"; return o }},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := New(tc.opts()); err == nil {
				t.Fatal("New() error = nil, want error")
			}
		})
	}
	svc, err := New(base)
	if err != nil {
		t.Fatalf("New(defaults) error = %v", err)
	}
	if svc.accessKey != "motherbase" || svc.region != "us-east-1" {
		t.Fatalf("defaults access=%q region=%q", svc.accessKey, svc.region)
	}
	if svc.baseURL != "http://localhost:9000" {
		t.Fatalf("baseURL = %q", svc.baseURL)
	}
	svcWithSlash, err := New(Options{DataDir: t.TempDir(), BaseURL: "https://example.com/", SecretKey: "secret"})
	if err != nil {
		t.Fatalf("New(trailing slash) error = %v", err)
	}
	if svcWithSlash.baseURL != "https://example.com" {
		t.Fatalf("baseURL trailing slash = %q", svcWithSlash.baseURL)
	}
}

func TestServiceCRUDAndListing(t *testing.T) {
	// Arrange
	svc, dataDir := newS3Service(t, s3Spec(), s3Authorizer{}, nil)
	ctx := s3Ctx(s3Admin())

	// Act: ListBuckets initially empty stats sorted
	listBuckets, err := svc.ListBuckets(ctx, connect.NewRequest(&v1.ListBucketsRequest{}))
	if err != nil {
		t.Fatalf("ListBuckets() error = %v", err)
	}
	if len(listBuckets.Msg.GetBuckets()) != 2 || listBuckets.Msg.GetBuckets()[0].GetName() != "assets" || listBuckets.Msg.GetBuckets()[1].GetName() != "backup" {
		t.Fatalf("ListBuckets() = %+v", listBuckets.Msg.GetBuckets())
	}
	if listBuckets.Msg.GetBuckets()[0].GetObjectCount() != 0 || listBuckets.Msg.GetBuckets()[0].GetSizeBytes() != 0 {
		t.Fatalf("initial bucket stats = %+v", listBuckets.Msg.GetBuckets()[0])
	}

	// Act: Put/Get binary object with explicit content type
	content := []byte("hello\x00world")
	put, err := svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{
		Bucket: "assets", Key: "dir/hello.txt", Content: content, ContentType: "text/plain",
	}))
	if err != nil {
		t.Fatalf("PutObject() error = %v", err)
	}
	wantETag := `"` + fmt.Sprintf("%x", md5.Sum(content)) + `"`
	if put.Msg.GetObject().GetBucket() != "assets" || put.Msg.GetObject().GetKey() != "dir/hello.txt" ||
		put.Msg.GetObject().GetSizeBytes() != int64(len(content)) || put.Msg.GetObject().GetContentType() != "text/plain" ||
		put.Msg.GetObject().GetEtag() != wantETag {
		t.Fatalf("PutObject() = %+v", put.Msg.GetObject())
	}
	if _, err := time.Parse(time.RFC3339, put.Msg.GetObject().GetLastModified()); err != nil {
		t.Fatalf("LastModified = %q is not RFC3339: %v", put.Msg.GetObject().GetLastModified(), err)
	}

	get, err := svc.GetObject(ctx, connect.NewRequest(&v1.GetObjectRequest{Bucket: "assets", Key: "dir/hello.txt"}))
	if err != nil {
		t.Fatalf("GetObject() error = %v", err)
	}
	if !bytes.Equal(get.Msg.GetContent(), content) || !reflect.DeepEqual(get.Msg.GetObject(), put.Msg.GetObject()) {
		t.Fatalf("GetObject() = %+v content=%q, want %+v content=%q", get.Msg.GetObject(), get.Msg.GetContent(), put.Msg.GetObject(), content)
	}
	get.Msg.GetContent()[0] = 'X'
	again, err := svc.GetObject(ctx, connect.NewRequest(&v1.GetObjectRequest{Bucket: "assets", Key: "dir/hello.txt"}))
	if err != nil || !bytes.Equal(again.Msg.GetContent(), content) {
		t.Fatalf("GetObject() after mutating result = (%+v, %v)", again, err)
	}

	// Act: Default content type and overwrite
	putDefault, err := svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{Bucket: "assets", Key: "raw.bin", Content: []byte{1, 2, 3}}))
	if err != nil {
		t.Fatalf("PutObject(default content type) error = %v", err)
	}
	if putDefault.Msg.GetObject().GetContentType() != "application/octet-stream" {
		t.Fatalf("default content type = %q", putDefault.Msg.GetObject().GetContentType())
	}
	overwritten, err := svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{
		Bucket: "assets", Key: "dir/hello.txt", Content: []byte("replaced"), ContentType: "application/json",
	}))
	if err != nil {
		t.Fatalf("overwrite PutObject() error = %v", err)
	}
	if overwritten.Msg.GetObject().GetSizeBytes() != int64(len("replaced")) ||
		overwritten.Msg.GetObject().GetEtag() == put.Msg.GetObject().GetEtag() ||
		overwritten.Msg.GetObject().GetContentType() != "application/json" {
		t.Fatalf("overwritten info = %+v", overwritten.Msg.GetObject())
	}

	// Act: multiple keys including spaces, unicode, slashes, and traversal-like key
	keys := []string{
		"a.txt",
		"dir/a.txt",
		"dir/b.bin",
		"z.txt",
		"space key+plus.txt",
		"unicode/日本語 ファイル.txt",
		"../escape.txt",
	}
	for _, key := range keys {
		if _, err := svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{
			Bucket: "assets", Key: key, Content: []byte("data:" + key),
		})); err != nil {
			t.Fatalf("PutObject(%q) error = %v", key, err)
		}
	}

	// Act: ListObjects all sorted
	listed, err := svc.ListObjects(ctx, connect.NewRequest(&v1.ListObjectsRequest{Bucket: "assets"}))
	if err != nil {
		t.Fatalf("ListObjects() error = %v", err)
	}
	gotKeys := make([]string, 0, len(listed.Msg.GetObjects()))
	for _, obj := range listed.Msg.GetObjects() {
		gotKeys = append(gotKeys, obj.GetKey())
	}
	wantKeys := append([]string{"dir/hello.txt", "raw.bin"}, keys...)
	sort.Strings(wantKeys)
	if !reflect.DeepEqual(gotKeys, wantKeys) {
		t.Fatalf("ListObjects keys = %v, want %v", gotKeys, wantKeys)
	}

	// Act: prefix filter
	prefix, err := svc.ListObjects(ctx, connect.NewRequest(&v1.ListObjectsRequest{Bucket: "assets", Prefix: "dir/"}))
	if err != nil {
		t.Fatalf("ListObjects(prefix) error = %v", err)
	}
	prefixKeys := make([]string, 0, len(prefix.Msg.GetObjects()))
	for _, obj := range prefix.Msg.GetObjects() {
		prefixKeys = append(prefixKeys, obj.GetKey())
	}
	wantPrefix := []string{"dir/a.txt", "dir/b.bin", "dir/hello.txt"}
	if !reflect.DeepEqual(prefixKeys, wantPrefix) {
		t.Fatalf("prefix keys = %v, want %v", prefixKeys, wantPrefix)
	}

	// Act: ListBuckets reflects counts/sizes
	listBuckets, err = svc.ListBuckets(ctx, connect.NewRequest(&v1.ListBucketsRequest{}))
	if err != nil {
		t.Fatalf("ListBuckets() after put error = %v", err)
	}
	var assetsCount, assetsSize int64
	for _, key := range wantKeys {
		assetsCount++
		switch key {
		case "dir/hello.txt":
			assetsSize += int64(len("replaced"))
		case "raw.bin":
			assetsSize += 3
		default:
			assetsSize += int64(len("data:" + key))
		}
	}
	if got := listBuckets.Msg.GetBuckets()[0]; got.GetName() != "assets" || got.GetObjectCount() != assetsCount || got.GetSizeBytes() != assetsSize {
		t.Fatalf("assets stats = %+v, want count %d size %d", got, assetsCount, assetsSize)
	}
	if got := listBuckets.Msg.GetBuckets()[1]; got.GetObjectCount() != 0 || got.GetSizeBytes() != 0 {
		t.Fatalf("backup stats = %+v, want 0/0", got)
	}

	// Act: traversal-like key stays inside the data directory
	escapeName := "escape.txt"
	err = filepath.WalkDir(dataDir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.Name() == escapeName && filepath.Dir(path) == dataDir {
			return fmt.Errorf("escaped file found at %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk data dir: %v", err)
	}

	// Act: Delete object and idempotent delete missing
	if _, err := svc.DeleteObject(ctx, connect.NewRequest(&v1.DeleteObjectRequest{Bucket: "assets", Key: "dir/a.txt"})); err != nil {
		t.Fatalf("DeleteObject() error = %v", err)
	}
	if _, err := svc.DeleteObject(ctx, connect.NewRequest(&v1.DeleteObjectRequest{Bucket: "assets", Key: "dir/a.txt"})); err != nil {
		t.Fatalf("DeleteObject(missing) error = %v", err)
	}
	if _, err := svc.GetObject(ctx, connect.NewRequest(&v1.GetObjectRequest{Bucket: "assets", Key: "dir/a.txt"})); connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("GetObject(deleted) error = %v, want NotFound", err)
	}
	if _, err := svc.GetObject(ctx, connect.NewRequest(&v1.GetObjectRequest{Bucket: "assets", Key: "missing"})); connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("GetObject(missing) error = %v, want NotFound", err)
	}

	// Act: invalid inputs and unknown bucket
	for _, callErr := range []error{
		func() error {
			_, err := svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{Bucket: "assets", Key: ""}))
			return err
		}(),
		func() error {
			_, err := svc.GetObject(ctx, connect.NewRequest(&v1.GetObjectRequest{Bucket: "assets", Key: ""}))
			return err
		}(),
		func() error {
			_, err := svc.DeleteObject(ctx, connect.NewRequest(&v1.DeleteObjectRequest{Bucket: "assets", Key: ""}))
			return err
		}(),
	} {
		if connect.CodeOf(callErr) != connect.CodeInvalidArgument {
			t.Fatalf("empty key error = %v, want InvalidArgument", callErr)
		}
	}
	if _, err := svc.ListObjects(ctx, connect.NewRequest(&v1.ListObjectsRequest{Bucket: "missing"})); connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("ListObjects(unknown bucket) error = %v, want NotFound", err)
	}
	if _, err := svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{Bucket: "missing", Key: "k", Content: []byte("x")})); connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("PutObject(unknown bucket) error = %v, want NotFound", err)
	}
	if _, err := svc.CreateSignedURL(ctx, connect.NewRequest(&v1.CreateSignedURLRequest{Bucket: "missing", Key: "k"})); connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("CreateSignedURL(unknown bucket) error = %v, want NotFound", err)
	}

	// Act: data persists in a fresh Service instance over the same DataDir
	reopened, err := New(Options{
		DataDir: dataDir, Spec: s3Spec, Authz: s3Authorizer{}, BaseURL: "http://example.test:9000",
		AccessKey: "mbkey", SecretKey: "mbsecret",
	})
	if err != nil {
		t.Fatalf("reopen New() error = %v", err)
	}
	persisted, err := reopened.GetObject(ctx, connect.NewRequest(&v1.GetObjectRequest{Bucket: "assets", Key: "dir/hello.txt"}))
	if err != nil || string(persisted.Msg.GetContent()) != "replaced" {
		t.Fatalf("reopened GetObject() = (%+v, %v)", persisted, err)
	}
}

func TestAuthMatrixAndSignedURLValidation(t *testing.T) {
	clock := newS3Clock()
	svc, _ := newS3Service(t, s3Spec(), s3Authorizer{}, clock)
	adminCtx := s3Ctx(s3Admin())
	if _, err := svc.PutObject(adminCtx, connect.NewRequest(&v1.PutObjectRequest{Bucket: "assets", Key: "seed", Content: []byte("v")})); err != nil {
		t.Fatalf("seed PutObject() error = %v", err)
	}

	viewer := principal.Principal{Kind: principal.KindSession, UserID: "v", Role: principal.RoleViewer}
	operator := principal.Principal{Kind: principal.KindSession, UserID: "o", Role: principal.RoleOperator}
	reader := principal.Principal{Kind: principal.KindCapability, Workload: "reader"}
	writer := principal.Principal{Kind: principal.KindCapability, Workload: "writer"}
	denied := principal.Principal{Kind: principal.KindCapability, Workload: "denied"}
	okCode := connect.Code(0)

	type check struct {
		name string
		fn   func() error
		want connect.Code
	}
	listBuckets := func(ctx context.Context) error {
		_, err := svc.ListBuckets(ctx, connect.NewRequest(&v1.ListBucketsRequest{}))
		return err
	}
	listObjects := func(ctx context.Context) error {
		_, err := svc.ListObjects(ctx, connect.NewRequest(&v1.ListObjectsRequest{Bucket: "assets"}))
		return err
	}
	getObject := func(ctx context.Context) error {
		_, err := svc.GetObject(ctx, connect.NewRequest(&v1.GetObjectRequest{Bucket: "assets", Key: "seed"}))
		return err
	}
	putObject := func(ctx context.Context) error {
		_, err := svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{Bucket: "assets", Key: "k", Content: []byte("x")}))
		return err
	}
	deleteObject := func(ctx context.Context) error {
		_, err := svc.DeleteObject(ctx, connect.NewRequest(&v1.DeleteObjectRequest{Bucket: "assets", Key: "k"}))
		return err
	}
	signGet := func(ctx context.Context) error {
		_, err := svc.CreateSignedURL(ctx, connect.NewRequest(&v1.CreateSignedURLRequest{Bucket: "assets", Key: "seed"}))
		return err
	}
	signPut := func(ctx context.Context) error {
		_, err := svc.CreateSignedURL(ctx, connect.NewRequest(&v1.CreateSignedURLRequest{Bucket: "assets", Key: "seed", Method: "PUT"}))
		return err
	}

	checks := []check{
		{name: "anonymous list buckets", fn: func() error { return listBuckets(context.Background()) }, want: connect.CodeUnauthenticated},
		{name: "anonymous list objects", fn: func() error { return listObjects(context.Background()) }, want: connect.CodeUnauthenticated},
		{name: "anonymous get", fn: func() error { return getObject(context.Background()) }, want: connect.CodeUnauthenticated},
		{name: "anonymous put", fn: func() error { return putObject(context.Background()) }, want: connect.CodeUnauthenticated},
		{name: "anonymous delete", fn: func() error { return deleteObject(context.Background()) }, want: connect.CodeUnauthenticated},
		{name: "anonymous sign", fn: func() error { return signGet(context.Background()) }, want: connect.CodeUnauthenticated},
		{name: "viewer list buckets", fn: func() error { return listBuckets(s3Ctx(viewer)) }, want: okCode},
		{name: "viewer list objects", fn: func() error { return listObjects(s3Ctx(viewer)) }, want: okCode},
		{name: "viewer get", fn: func() error { return getObject(s3Ctx(viewer)) }, want: okCode},
		{name: "viewer put denied", fn: func() error { return putObject(s3Ctx(viewer)) }, want: connect.CodePermissionDenied},
		{name: "viewer delete denied", fn: func() error { return deleteObject(s3Ctx(viewer)) }, want: connect.CodePermissionDenied},
		{name: "viewer sign get", fn: func() error { return signGet(s3Ctx(viewer)) }, want: okCode},
		{name: "viewer sign put denied", fn: func() error { return signPut(s3Ctx(viewer)) }, want: connect.CodePermissionDenied},
		{name: "operator put", fn: func() error { return putObject(s3Ctx(operator)) }, want: okCode},
		{name: "operator delete", fn: func() error { return deleteObject(s3Ctx(operator)) }, want: okCode},
		{name: "operator sign put", fn: func() error { return signPut(s3Ctx(operator)) }, want: okCode},
		{name: "capability reader list buckets denied", fn: func() error { return listBuckets(s3Ctx(reader)) }, want: connect.CodePermissionDenied},
		{name: "capability reader list objects", fn: func() error { return listObjects(s3Ctx(reader)) }, want: okCode},
		{name: "capability reader get", fn: func() error { return getObject(s3Ctx(reader)) }, want: okCode},
		{name: "capability reader put denied", fn: func() error { return putObject(s3Ctx(reader)) }, want: connect.CodePermissionDenied},
		{name: "capability reader delete denied", fn: func() error { return deleteObject(s3Ctx(reader)) }, want: connect.CodePermissionDenied},
		{name: "capability reader sign get", fn: func() error { return signGet(s3Ctx(reader)) }, want: okCode},
		{name: "capability reader sign put denied", fn: func() error { return signPut(s3Ctx(reader)) }, want: connect.CodePermissionDenied},
		{name: "capability writer list buckets denied", fn: func() error { return listBuckets(s3Ctx(writer)) }, want: connect.CodePermissionDenied},
		{name: "capability writer put", fn: func() error { return putObject(s3Ctx(writer)) }, want: okCode},
		{name: "capability writer sign put", fn: func() error { return signPut(s3Ctx(writer)) }, want: okCode},
		{name: "capability denied get", fn: func() error { return getObject(s3Ctx(denied)) }, want: connect.CodePermissionDenied},
		{name: "capability denied put", fn: func() error { return putObject(s3Ctx(denied)) }, want: connect.CodePermissionDenied},
		{name: "capability denied sign", fn: func() error { return signGet(s3Ctx(denied)) }, want: connect.CodePermissionDenied},
	}
	for _, tc := range checks {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.fn()
			if tc.want == okCode {
				if err != nil {
					t.Fatalf("error = %v, want nil", err)
				}
				return
			}
			if connect.CodeOf(err) != tc.want {
				t.Fatalf("code = %v (err %v), want %v", connect.CodeOf(err), err, tc.want)
			}
		})
	}

	// Act: nil authorizer denies resource operations but allows human ListBuckets
	noAuth, _ := newS3Service(t, s3Spec(), nil, clock)
	if err := listBuckets(adminCtx); err != nil {
		t.Fatalf("original service listBuckets error = %v", err)
	}
	if _, err := noAuth.ListBuckets(adminCtx, connect.NewRequest(&v1.ListBucketsRequest{})); err != nil {
		t.Fatalf("nil authz ListBuckets error = %v", err)
	}
	if _, err := noAuth.GetObject(adminCtx, connect.NewRequest(&v1.GetObjectRequest{Bucket: "assets", Key: "seed"})); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("nil authz GetObject error = %v, want PermissionDenied", err)
	}

	// Act: CreateSignedURL method/expiry validation and defaults
	for _, method := range []string{"POST", "DELETE", "PATCH"} {
		if _, err := svc.CreateSignedURL(adminCtx, connect.NewRequest(&v1.CreateSignedURLRequest{
			Bucket: "assets", Key: "seed", Method: method,
		})); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("CreateSignedURL(method %s) error = %v, want InvalidArgument", method, err)
		}
	}
	for _, expires := range []int64{-1, 604801} {
		if _, err := svc.CreateSignedURL(adminCtx, connect.NewRequest(&v1.CreateSignedURLRequest{
			Bucket: "assets", Key: "seed", ExpiresSeconds: expires,
		})); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("CreateSignedURL(expires %d) error = %v, want InvalidArgument", expires, err)
		}
	}
	defaultURL, err := svc.CreateSignedURL(adminCtx, connect.NewRequest(&v1.CreateSignedURLRequest{Bucket: "assets", Key: "seed"}))
	if err != nil {
		t.Fatalf("CreateSignedURL(default) error = %v", err)
	}
	parsed, err := url.Parse(defaultURL.Msg.GetUrl())
	if err != nil {
		t.Fatalf("parse signed URL: %v", err)
	}
	if parsed.Query().Get("X-Amz-Expires") != "900" || parsed.Query().Get("X-Amz-Algorithm") != "AWS4-HMAC-SHA256" {
		t.Fatalf("default signed URL query = %v", parsed.Query())
	}
	if !strings.HasPrefix(parsed.Query().Get("X-Amz-Credential"), "mbkey/20260506/us-east-1/s3/aws4_request") {
		t.Fatalf("signed URL credential = %q", parsed.Query().Get("X-Amz-Credential"))
	}
	wantExpires := clock.Now().Add(900 * time.Second).Format(time.RFC3339)
	if defaultURL.Msg.GetExpiresAt() != wantExpires {
		t.Fatalf("ExpiresAt = %q, want %q", defaultURL.Msg.GetExpiresAt(), wantExpires)
	}
	if _, err := svc.CreateSignedURL(adminCtx, connect.NewRequest(&v1.CreateSignedURLRequest{
		Bucket: "assets", Key: "seed", ExpiresSeconds: 604800,
	})); err != nil {
		t.Fatalf("CreateSignedURL(max expires) error = %v", err)
	}
}

func newSignedTestServer(t *testing.T, clock *s3Clock) (*Service, *httptest.Server) {
	t.Helper()
	var svc *Service
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		svc.HTTPHandler().ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	var err error
	svc, err = New(Options{
		DataDir:   t.TempDir(),
		Spec:      s3Spec,
		Authz:     s3Authorizer{},
		BaseURL:   server.URL,
		AccessKey: "mbkey",
		SecretKey: "mbsecret",
		Region:    "ap-northeast-1",
		Now:       clock.Now,
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("New(server) error = %v", err)
	}
	return svc, server
}

func readXMLCode(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	var parsed s3ErrorXML
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read error response: %v", err)
	}
	if err := xml.Unmarshal(body, &parsed); err != nil {
		t.Fatalf("parse XML error %q: %v", body, err)
	}
	return parsed.Code
}

func TestSignedURLRoundTripTamperingAndExpiry(t *testing.T) {
	// Arrange
	clock := newS3Clock()
	svc, server := newSignedTestServer(t, clock)
	ctx := s3Ctx(s3Admin())
	client := server.Client()

	// Act: presigned PUT with content type
	key := "folder/hello world.txt"
	putURLResp, err := svc.CreateSignedURL(ctx, connect.NewRequest(&v1.CreateSignedURLRequest{
		Bucket: "assets", Key: key, Method: "PUT", ExpiresSeconds: 120, ContentType: "text/plain; charset=utf-8",
	}))
	if err != nil {
		t.Fatalf("CreateSignedURL(PUT) error = %v", err)
	}
	putURL, err := url.Parse(putURLResp.Msg.GetUrl())
	if err != nil {
		t.Fatalf("parse PUT URL: %v", err)
	}
	if got := putURL.EscapedPath(); got != "/s3/assets/folder/hello%20world.txt" {
		t.Fatalf("PUT escaped path = %q", got)
	}
	if got := putURL.Query().Get("X-Amz-SignedHeaders"); got != "content-type;host" {
		t.Fatalf("PUT signed headers = %q", got)
	}
	putReq, err := http.NewRequest(http.MethodPut, putURL.String(), strings.NewReader("hello signed"))
	if err != nil {
		t.Fatalf("NewRequest PUT: %v", err)
	}
	putReq.Header.Set("Content-Type", "text/plain; charset=utf-8")
	putResp, err := client.Do(putReq)
	if err != nil {
		t.Fatalf("presigned PUT request error = %v", err)
	}
	if putResp.StatusCode != http.StatusOK {
		t.Fatalf("presigned PUT status = %d, body code %s", putResp.StatusCode, readXMLCode(t, putResp))
	}
	putETag := putResp.Header.Get("ETag")
	putResp.Body.Close()
	if putETag != `"`+fmt.Sprintf("%x", md5.Sum([]byte("hello signed")))+`"` {
		t.Fatalf("PUT ETag = %q", putETag)
	}

	// Act: wrong content type fails signature verification
	wrongCTReq, _ := http.NewRequest(http.MethodPut, putURL.String(), strings.NewReader("evil"))
	wrongCTReq.Header.Set("Content-Type", "application/octet-stream")
	wrongCTResp, err := client.Do(wrongCTReq)
	if err != nil {
		t.Fatalf("wrong CT PUT error = %v", err)
	}
	if wrongCTResp.StatusCode != http.StatusForbidden || readXMLCode(t, wrongCTResp) != "SignatureDoesNotMatch" {
		t.Fatalf("wrong content type response = %d", wrongCTResp.StatusCode)
	}

	// Act: presigned GET downloads content and metadata
	getURLResp, err := svc.CreateSignedURL(ctx, connect.NewRequest(&v1.CreateSignedURLRequest{
		Bucket: "assets", Key: key, ExpiresSeconds: 60,
	}))
	if err != nil {
		t.Fatalf("CreateSignedURL(GET) error = %v", err)
	}
	getURLParsed, _ := url.Parse(getURLResp.Msg.GetUrl())
	if got := getURLParsed.Query().Get("X-Amz-SignedHeaders"); got != "host" {
		t.Fatalf("GET signed headers = %q", got)
	}
	getResp, err := client.Get(getURLResp.Msg.GetUrl())
	if err != nil {
		t.Fatalf("presigned GET error = %v", err)
	}
	body, _ := io.ReadAll(getResp.Body)
	getResp.Body.Close()
	if getResp.StatusCode != http.StatusOK || string(body) != "hello signed" {
		t.Fatalf("presigned GET status=%d body=%q", getResp.StatusCode, body)
	}
	if getResp.Header.Get("Content-Type") != "text/plain; charset=utf-8" || getResp.Header.Get("ETag") != putETag || getResp.Header.Get("Last-Modified") == "" {
		t.Fatalf("presigned GET headers = %v", getResp.Header)
	}

	// Act: presigned HEAD returns headers without body
	headURLResp, err := svc.CreateSignedURL(ctx, connect.NewRequest(&v1.CreateSignedURLRequest{
		Bucket: "assets", Key: key, Method: "HEAD",
	}))
	if err != nil {
		t.Fatalf("CreateSignedURL(HEAD) error = %v", err)
	}
	headReq, _ := http.NewRequest(http.MethodHead, headURLResp.Msg.GetUrl(), http.NoBody)
	headResp, err := client.Do(headReq)
	if err != nil {
		t.Fatalf("presigned HEAD error = %v", err)
	}
	headBody, _ := io.ReadAll(headResp.Body)
	headResp.Body.Close()
	if headResp.StatusCode != http.StatusOK || len(headBody) != 0 || headResp.Header.Get("ETag") != putETag || headResp.Header.Get("Content-Length") != "12" {
		t.Fatalf("presigned HEAD status=%d body=%q headers=%v", headResp.StatusCode, headBody, headResp.Header)
	}

	// Act: missing object and unknown bucket errors
	missingURLResp, _ := svc.CreateSignedURL(ctx, connect.NewRequest(&v1.CreateSignedURLRequest{Bucket: "assets", Key: "missing"}))
	missingResp, err := client.Get(missingURLResp.Msg.GetUrl())
	if err != nil {
		t.Fatalf("missing GET error = %v", err)
	}
	if missingResp.StatusCode != http.StatusNotFound || readXMLCode(t, missingResp) != "NoSuchKey" {
		t.Fatalf("missing object status = %d", missingResp.StatusCode)
	}

	// Act: tampered signature, path, method, and expires
	baseGET := getURLResp.Msg.GetUrl()
	parsedGET, _ := url.Parse(baseGET)
	q := parsedGET.Query()
	q.Set("X-Amz-Signature", strings.Repeat("0", 64))
	tamperedSigURL := *parsedGET
	tamperedSigURL.RawQuery = q.Encode()
	sigResp, err := client.Get(tamperedSigURL.String())
	if err != nil {
		t.Fatalf("tampered signature request error = %v", err)
	}
	if sigResp.StatusCode != http.StatusForbidden || readXMLCode(t, sigResp) != "SignatureDoesNotMatch" {
		t.Fatalf("tampered signature status = %d", sigResp.StatusCode)
	}

	parsedPath, _ := url.Parse(baseGET)
	parsedPath.Path = "/s3/assets/folder/other.txt"
	parsedPath.RawPath = ""
	pathResp, err := client.Get(parsedPath.String())
	if err != nil {
		t.Fatalf("tampered path request error = %v", err)
	}
	if pathResp.StatusCode != http.StatusForbidden || readXMLCode(t, pathResp) != "SignatureDoesNotMatch" {
		t.Fatalf("tampered path status = %d", pathResp.StatusCode)
	}

	methodReq, _ := http.NewRequest(http.MethodPut, baseGET, strings.NewReader("x"))
	methodResp, err := client.Do(methodReq)
	if err != nil {
		t.Fatalf("tampered method request error = %v", err)
	}
	if methodResp.StatusCode != http.StatusForbidden || readXMLCode(t, methodResp) != "SignatureDoesNotMatch" {
		t.Fatalf("tampered method status = %d", methodResp.StatusCode)
	}

	parsedExp, _ := url.Parse(baseGET)
	q = parsedExp.Query()
	q.Set("X-Amz-Expires", "999")
	parsedExp.RawQuery = q.Encode()
	expResp, err := client.Get(parsedExp.String())
	if err != nil {
		t.Fatalf("tampered expires request error = %v", err)
	}
	if expResp.StatusCode != http.StatusForbidden || readXMLCode(t, expResp) != "SignatureDoesNotMatch" {
		t.Fatalf("tampered expires status = %d", expResp.StatusCode)
	}

	// Act: missing auth
	noAuthResp, err := client.Get(server.URL + "/s3/assets/folder/hello%20world.txt")
	if err != nil {
		t.Fatalf("no-auth request error = %v", err)
	}
	if noAuthResp.StatusCode != http.StatusForbidden || readXMLCode(t, noAuthResp) != "AccessDenied" {
		t.Fatalf("no-auth status = %d", noAuthResp.StatusCode)
	}

	// Act: unicode, space, and plus key via signed URL
	specialKey := "フォルダ/日本語 ファイル+テスト~.txt"
	if _, err := svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{
		Bucket: "assets", Key: specialKey, Content: []byte("unicode-content"),
	})); err != nil {
		t.Fatalf("PutObject(special) error = %v", err)
	}
	specialURL, err := svc.CreateSignedURL(ctx, connect.NewRequest(&v1.CreateSignedURLRequest{Bucket: "assets", Key: specialKey}))
	if err != nil {
		t.Fatalf("CreateSignedURL(special) error = %v", err)
	}
	specialParsed, _ := url.Parse(specialURL.Msg.GetUrl())
	if !strings.Contains(specialParsed.EscapedPath(), "%2B") || !strings.Contains(specialParsed.EscapedPath(), "%20") || strings.Contains(specialParsed.EscapedPath(), "%7E") {
		t.Fatalf("special escaped path = %q", specialParsed.EscapedPath())
	}
	specialResp, err := client.Get(specialURL.Msg.GetUrl())
	if err != nil {
		t.Fatalf("special GET error = %v", err)
	}
	specialBody, _ := io.ReadAll(specialResp.Body)
	specialResp.Body.Close()
	if specialResp.StatusCode != http.StatusOK || string(specialBody) != "unicode-content" {
		t.Fatalf("special GET status=%d body=%q", specialResp.StatusCode, specialBody)
	}

	// Act: expired presigned URL rejected using injected clock
	shortURL, err := svc.CreateSignedURL(ctx, connect.NewRequest(&v1.CreateSignedURLRequest{
		Bucket: "assets", Key: key, ExpiresSeconds: 1,
	}))
	if err != nil {
		t.Fatalf("CreateSignedURL(1s) error = %v", err)
	}
	beforeResp, err := client.Get(shortURL.Msg.GetUrl())
	if err != nil {
		t.Fatalf("short URL before expiry error = %v", err)
	}
	beforeResp.Body.Close()
	if beforeResp.StatusCode != http.StatusOK {
		t.Fatalf("short URL before expiry status = %d", beforeResp.StatusCode)
	}
	clock.Advance(2 * time.Second)
	expiredResp, err := client.Get(shortURL.Msg.GetUrl())
	if err != nil {
		t.Fatalf("expired URL request error = %v", err)
	}
	if expiredResp.StatusCode != http.StatusForbidden || readXMLCode(t, expiredResp) != "AccessDenied" {
		t.Fatalf("expired URL status = %d", expiredResp.StatusCode)
	}

	// Act: presigned DELETE/other method is not generated and unsupported path errors XML
	resp, err := client.Get(server.URL + "/not-s3/assets/x")
	if err != nil {
		t.Fatalf("non-s3 path request error = %v", err)
	}
	if resp.StatusCode != http.StatusNotFound || readXMLCode(t, resp) != "NoSuchBucket" {
		t.Fatalf("non-s3 path status = %d", resp.StatusCode)
	}
}

func testAWSEncode(value string) string {
	const upperHex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(upperHex[c>>4])
			b.WriteByte(upperHex[c&0x0f])
		}
	}
	return b.String()
}

func testCanonicalQuery(values url.Values) string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var parts []string
	for _, key := range keys {
		vals := append([]string(nil), values[key]...)
		sort.Strings(vals)
		for _, val := range vals {
			parts = append(parts, testAWSEncode(key)+"="+testAWSEncode(val))
		}
	}
	return strings.Join(parts, "&")
}

func testHMACSHA256(key []byte, data string) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(data))
	return mac.Sum(nil)
}

func testSHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func testSignRequest(req *http.Request, now time.Time, payloadHash string) {
	amzDate := now.UTC().Format("20060102T150405Z")
	date := now.UTC().Format("20060102")
	if payloadHash == "" {
		payloadHash = testSHA256Hex(nil)
	}
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	signedHeaders := "host;x-amz-content-sha256;x-amz-date"
	host := req.Host
	if host == "" {
		host = req.URL.Host
	}
	canonicalHeaders := "host:" + host + "\n" +
		"x-amz-content-sha256:" + payloadHash + "\n" +
		"x-amz-date:" + amzDate + "\n"
	canonicalURI := req.URL.EscapedPath()
	canonicalQuery := testCanonicalQuery(req.URL.Query())
	canonicalRequest := strings.Join([]string{
		req.Method,
		canonicalURI,
		canonicalQuery,
		canonicalHeaders,
		signedHeaders,
		payloadHash,
	}, "\n")
	scope := date + "/ap-northeast-1/s3/aws4_request"
	stringToSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + testSHA256Hex([]byte(canonicalRequest))
	kDate := testHMACSHA256([]byte("AWS4mbsecret"), date)
	kRegion := testHMACSHA256(kDate, "ap-northeast-1")
	kService := testHMACSHA256(kRegion, "s3")
	kSigning := testHMACSHA256(kService, "aws4_request")
	signature := hex.EncodeToString(testHMACSHA256(kSigning, stringToSign))
	req.Header.Set("Authorization", fmt.Sprintf("AWS4-HMAC-SHA256 Credential=mbkey/%s, SignedHeaders=%s, Signature=%s", scope, signedHeaders, signature))
}

func TestHTTPHandlerHeaderAuthAndListXML(t *testing.T) {
	// Arrange
	clock := newS3Clock()
	svc, server := newSignedTestServer(t, clock)
	ctx := s3Ctx(s3Admin())
	client := server.Client()
	if _, err := svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{
		Bucket: "assets", Key: "dir/one.txt", Content: []byte("one"), ContentType: "text/plain",
	})); err != nil {
		t.Fatalf("seed one error = %v", err)
	}
	if _, err := svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{
		Bucket: "assets", Key: "dir/two.txt", Content: []byte("two-two"), ContentType: "text/plain",
	})); err != nil {
		t.Fatalf("seed two error = %v", err)
	}
	if _, err := svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{
		Bucket: "assets", Key: "other/three.txt", Content: []byte("three"),
	})); err != nil {
		t.Fatalf("seed three error = %v", err)
	}

	// Act: header-signed GET object
	getReq, _ := http.NewRequest(http.MethodGet, server.URL+"/s3/assets/dir/one.txt", http.NoBody)
	testSignRequest(getReq, clock.Now(), "")
	getResp, err := client.Do(getReq)
	if err != nil {
		t.Fatalf("header-signed GET error = %v", err)
	}
	body, _ := io.ReadAll(getResp.Body)
	getResp.Body.Close()
	if getResp.StatusCode != http.StatusOK || string(body) != "one" {
		t.Fatalf("header-signed GET status=%d body=%q", getResp.StatusCode, body)
	}

	// Act: header-signed GET with multi-value query params in unsorted order
	queryReq, _ := http.NewRequest(http.MethodGet, server.URL+"/s3/assets/dir/one.txt?b=space%20value&a=slash%2Fvalue%2Bplus&a=z", http.NoBody)
	testSignRequest(queryReq, clock.Now(), "")
	queryResp, err := client.Do(queryReq)
	if err != nil {
		t.Fatalf("header-signed query GET error = %v", err)
	}
	queryBody, _ := io.ReadAll(queryResp.Body)
	queryResp.Body.Close()
	if queryResp.StatusCode != http.StatusOK || string(queryBody) != "one" {
		t.Fatalf("header-signed query GET status=%d body=%q", queryResp.StatusCode, queryBody)
	}

	// Act: header-signed PUT with payload hash
	putBody := []byte("uploaded via header auth")
	putReq, _ := http.NewRequest(http.MethodPut, server.URL+"/s3/assets/dir/uploaded.txt", bytes.NewReader(putBody))
	putReq.Header.Set("Content-Type", "text/plain")
	testSignRequest(putReq, clock.Now(), testSHA256Hex(putBody))
	putResp, err := client.Do(putReq)
	if err != nil {
		t.Fatalf("header-signed PUT error = %v", err)
	}
	putResp.Body.Close()
	if putResp.StatusCode != http.StatusOK {
		t.Fatalf("header-signed PUT status = %d", putResp.StatusCode)
	}
	stored, err := svc.GetObject(ctx, connect.NewRequest(&v1.GetObjectRequest{Bucket: "assets", Key: "dir/uploaded.txt"}))
	if err != nil || !bytes.Equal(stored.Msg.GetContent(), putBody) {
		t.Fatalf("header-signed PUT stored = (%+v, %v)", stored, err)
	}

	// Act: body mismatch against signed content hash fails
	badBody := []byte("tampered body")
	badReq, _ := http.NewRequest(http.MethodPut, server.URL+"/s3/assets/dir/bad.txt", bytes.NewReader(badBody))
	testSignRequest(badReq, clock.Now(), testSHA256Hex([]byte("original body")))
	badResp, err := client.Do(badReq)
	if err != nil {
		t.Fatalf("bad body PUT error = %v", err)
	}
	if badResp.StatusCode != http.StatusBadRequest || readXMLCode(t, badResp) != "XAmzContentSHA256Mismatch" {
		t.Fatalf("bad body PUT status = %d", badResp.StatusCode)
	}

	// Act: UNSIGNED-PAYLOAD header auth PUT accepted
	unsignedBody := []byte("unsigned payload")
	unsignedReq, _ := http.NewRequest(http.MethodPut, server.URL+"/s3/assets/dir/unsigned.txt", bytes.NewReader(unsignedBody))
	testSignRequest(unsignedReq, clock.Now(), "UNSIGNED-PAYLOAD")
	unsignedResp, err := client.Do(unsignedReq)
	if err != nil {
		t.Fatalf("unsigned PUT error = %v", err)
	}
	unsignedResp.Body.Close()
	if unsignedResp.StatusCode != http.StatusOK {
		t.Fatalf("unsigned payload PUT status = %d", unsignedResp.StatusCode)
	}

	// Act: header-signed bucket list XML with prefix
	listReq, _ := http.NewRequest(http.MethodGet, server.URL+"/s3/assets?list-type=2&prefix=dir%2F", http.NoBody)
	testSignRequest(listReq, clock.Now(), "")
	listResp, err := client.Do(listReq)
	if err != nil {
		t.Fatalf("list XML request error = %v", err)
	}
	if listResp.StatusCode != http.StatusOK || listResp.Header.Get("Content-Type") != "application/xml" {
		bodyBytes, _ := io.ReadAll(listResp.Body)
		listResp.Body.Close()
		t.Fatalf("list XML status=%d headers=%v body=%s", listResp.StatusCode, listResp.Header, bodyBytes)
	}
	var parsed struct {
		XMLName     xml.Name `xml:"ListBucketResult"`
		Name        string   `xml:"Name"`
		Prefix      string   `xml:"Prefix"`
		KeyCount    int      `xml:"KeyCount"`
		MaxKeys     int      `xml:"MaxKeys"`
		IsTruncated bool     `xml:"IsTruncated"`
		Contents    []struct {
			Key          string `xml:"Key"`
			LastModified string `xml:"LastModified"`
			ETag         string `xml:"ETag"`
			Size         int64  `xml:"Size"`
		} `xml:"Contents"`
	}
	if err := xml.NewDecoder(listResp.Body).Decode(&parsed); err != nil {
		listResp.Body.Close()
		t.Fatalf("decode list XML: %v", err)
	}
	listResp.Body.Close()
	if parsed.Name != "assets" || parsed.Prefix != "dir/" || parsed.IsTruncated || parsed.KeyCount != 4 || len(parsed.Contents) != 4 {
		t.Fatalf("list XML = %+v", parsed)
	}
	if parsed.Contents[0].Key != "dir/one.txt" || parsed.Contents[1].Key != "dir/two.txt" ||
		parsed.Contents[2].Key != "dir/unsigned.txt" || parsed.Contents[3].Key != "dir/uploaded.txt" ||
		parsed.Contents[0].Size != 3 || parsed.Contents[1].Size != 7 ||
		parsed.Contents[0].ETag == "" || parsed.Contents[0].LastModified == "" {
		t.Fatalf("list XML contents = %+v", parsed.Contents)
	}

	// Act: header-signed DELETE
	delReq, _ := http.NewRequest(http.MethodDelete, server.URL+"/s3/assets/dir/two.txt", http.NoBody)
	testSignRequest(delReq, clock.Now(), "")
	delResp, err := client.Do(delReq)
	if err != nil {
		t.Fatalf("header-signed DELETE error = %v", err)
	}
	delResp.Body.Close()
	if delResp.StatusCode != http.StatusNoContent {
		t.Fatalf("header-signed DELETE status = %d", delResp.StatusCode)
	}
	if _, err := svc.GetObject(ctx, connect.NewRequest(&v1.GetObjectRequest{Bucket: "assets", Key: "dir/two.txt"})); connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("deleted object Get error = %v, want NotFound", err)
	}

	// Act: skewed date rejected
	oldReq, _ := http.NewRequest(http.MethodGet, server.URL+"/s3/assets/dir/one.txt", http.NoBody)
	testSignRequest(oldReq, clock.Now().Add(-20*time.Minute), "")
	oldResp, err := client.Do(oldReq)
	if err != nil {
		t.Fatalf("skewed request error = %v", err)
	}
	if oldResp.StatusCode != http.StatusForbidden || readXMLCode(t, oldResp) != "RequestTimeTooSkewed" {
		t.Fatalf("skewed request status = %d", oldResp.StatusCode)
	}

	// Act: bad signature and wrong access key
	badSigReq, _ := http.NewRequest(http.MethodGet, server.URL+"/s3/assets/dir/one.txt", http.NoBody)
	testSignRequest(badSigReq, clock.Now(), "")
	authHeader := badSigReq.Header.Get("Authorization")
	if idx := strings.Index(authHeader, "Signature="); idx >= 0 {
		authHeader = authHeader[:idx] + "Signature=" + strings.Repeat("a", 64)
	}
	badSigReq.Header.Set("Authorization", authHeader)
	badSigResp, err := client.Do(badSigReq)
	if err != nil {
		t.Fatalf("bad signature request error = %v", err)
	}
	if badSigResp.StatusCode != http.StatusForbidden || readXMLCode(t, badSigResp) != "SignatureDoesNotMatch" {
		t.Fatalf("bad signature status = %d", badSigResp.StatusCode)
	}

	wrongKeyReq, _ := http.NewRequest(http.MethodGet, server.URL+"/s3/assets/dir/one.txt", http.NoBody)
	testSignRequest(wrongKeyReq, clock.Now(), "")
	auth := wrongKeyReq.Header.Get("Authorization")
	wrongKeyReq.Header.Set("Authorization", strings.Replace(auth, "Credential=mbkey/", "Credential=other/", 1))
	wrongKeyResp, err := client.Do(wrongKeyReq)
	if err != nil {
		t.Fatalf("wrong access key request error = %v", err)
	}
	if wrongKeyResp.StatusCode != http.StatusForbidden || readXMLCode(t, wrongKeyResp) != "InvalidAccessKeyId" {
		t.Fatalf("wrong access key status = %d", wrongKeyResp.StatusCode)
	}

	// Act: unknown bucket with valid signature
	noBucketReq, _ := http.NewRequest(http.MethodGet, server.URL+"/s3/missing/obj", http.NoBody)
	testSignRequest(noBucketReq, clock.Now(), "")
	noBucketResp, err := client.Do(noBucketReq)
	if err != nil {
		t.Fatalf("unknown bucket request error = %v", err)
	}
	if noBucketResp.StatusCode != http.StatusNotFound || readXMLCode(t, noBucketResp) != "NoSuchBucket" {
		t.Fatalf("unknown bucket status = %d", noBucketResp.StatusCode)
	}

	// Act: unsupported method returns 405 XML
	patchReq, _ := http.NewRequest(http.MethodPatch, server.URL+"/s3/assets/dir/one.txt", http.NoBody)
	testSignRequest(patchReq, clock.Now(), "")
	patchResp, err := client.Do(patchReq)
	if err != nil {
		t.Fatalf("PATCH request error = %v", err)
	}
	if patchResp.StatusCode != http.StatusMethodNotAllowed || readXMLCode(t, patchResp) != "MethodNotAllowed" {
		t.Fatalf("PATCH status = %d", patchResp.StatusCode)
	}
}

func TestStorageConcurrentPutGetList(t *testing.T) {
	// Arrange
	svc, _ := newS3Service(t, s3Spec(), s3Authorizer{}, nil)
	ctx := s3Ctx(s3Admin())

	// Act: concurrent writers and readers
	const workers = 8
	var wg sync.WaitGroup
	errCh := make(chan error, workers*2)
	for i := range workers {
		wg.Add(2)
		go func(id int) {
			defer wg.Done()
			for j := range 10 {
				key := fmt.Sprintf("concurrent/%d-%d", id, j)
				content := []byte(strconv.Itoa(id*100 + j))
				if _, err := svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{
					Bucket: "assets", Key: key, Content: content,
				})); err != nil {
					errCh <- err
					return
				}
			}
		}(i)
		go func(id int) {
			defer wg.Done()
			for j := range 10 {
				if _, err := svc.ListObjects(ctx, connect.NewRequest(&v1.ListObjectsRequest{
					Bucket: "assets", Prefix: "concurrent/",
				})); err != nil {
					errCh <- err
					return
				}
				if _, err := svc.GetObject(ctx, connect.NewRequest(&v1.GetObjectRequest{
					Bucket: "assets", Key: fmt.Sprintf("concurrent/%d-%d", id%workers, j),
				})); err != nil && connect.CodeOf(err) != connect.CodeNotFound {
					errCh <- err
					return
				}
			}
		}(i)
	}
	wg.Wait()
	close(errCh)

	// Assert
	for err := range errCh {
		t.Errorf("concurrent storage error = %v", err)
	}
	listed, err := svc.ListObjects(ctx, connect.NewRequest(&v1.ListObjectsRequest{Bucket: "assets", Prefix: "concurrent/"}))
	if err != nil {
		t.Fatalf("ListObjects() error = %v", err)
	}
	if len(listed.Msg.GetObjects()) != workers*10 {
		t.Fatalf("concurrent object count = %d, want %d", len(listed.Msg.GetObjects()), workers*10)
	}
	for i := 1; i < len(listed.Msg.GetObjects()); i++ {
		if listed.Msg.GetObjects()[i-1].GetKey() >= listed.Msg.GetObjects()[i].GetKey() {
			t.Fatalf("concurrent list not sorted: %q >= %q", listed.Msg.GetObjects()[i-1].GetKey(), listed.Msg.GetObjects()[i].GetKey())
		}
	}
}

func TestBucketRemovedFromSpec(t *testing.T) {
	// Arrange
	spec := s3Spec()
	svc, _ := newS3Service(t, spec, s3Authorizer{}, nil)
	ctx := s3Ctx(s3Admin())
	if _, err := svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{
		Bucket: "assets", Key: "k", Content: []byte("v"),
	})); err != nil {
		t.Fatalf("PutObject() error = %v", err)
	}
	delete(spec.Buckets, "assets")

	// Act
	_, err := svc.GetObject(ctx, connect.NewRequest(&v1.GetObjectRequest{Bucket: "assets", Key: "k"}))
	if connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("GetObject(removed bucket) error = %v, want NotFound", err)
	}
	list, err := svc.ListBuckets(ctx, connect.NewRequest(&v1.ListBucketsRequest{}))
	if err != nil {
		t.Fatalf("ListBuckets() error = %v", err)
	}
	if len(list.Msg.GetBuckets()) != 1 || list.Msg.GetBuckets()[0].GetName() != "backup" {
		t.Fatalf("ListBuckets after removal = %+v", list.Msg.GetBuckets())
	}
	if _, err := svc.CreateSignedURL(ctx, connect.NewRequest(&v1.CreateSignedURLRequest{Bucket: "assets", Key: "k"})); connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("CreateSignedURL(removed bucket) error = %v, want NotFound", err)
	}
}

func TestRawJSONMetaStored(t *testing.T) {
	// Arrange
	svc, dataDir := newS3Service(t, s3Spec(), s3Authorizer{}, nil)
	ctx := s3Ctx(s3Admin())
	if _, err := svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{
		Bucket: "assets", Key: "k", Content: []byte("abc"), ContentType: "text/plain",
	})); err != nil {
		t.Fatalf("PutObject() error = %v", err)
	}

	// Act: read metadata files on disk and check JSON shape/content
	metaDir := filepath.Join(dataDir, "s3", "meta", "assets")
	entries, err := os.ReadDir(metaDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("meta entries = %v, err %v", entries, err)
	}
	raw, err := os.ReadFile(filepath.Join(metaDir, entries[0].Name()))
	if err != nil {
		t.Fatalf("read meta: %v", err)
	}
	var meta map[string]any
	if err := json.Unmarshal(raw, &meta); err != nil {
		t.Fatalf("meta JSON invalid: %v", err)
	}
	if meta["key"] != "k" || meta["content_type"] != "text/plain" || meta["etag"] != `"900150983cd24fb0d6963f7d28e17f72"` || meta["size"] != float64(3) {
		t.Fatalf("meta JSON = %v", meta)
	}
	if file, ok := meta["file"].(string); !ok || file == "" {
		t.Fatalf("meta file = %v, want non-empty string", meta["file"])
	}
	if entries[0].Name() != "8254c329a92850f6d539dd376f4816ee2764517da5e0235514af433164480d7a.json" {
		t.Fatalf("meta entry name = %q", entries[0].Name())
	}
}

func TestHandlePutObjectSucceedsOnReDeclaredPurgedBucket(t *testing.T) {
	// Arrange
	spec := s3Spec()
	clock := newS3Clock()
	svc, err := New(Options{
		DataDir:   t.TempDir(),
		Spec:      func() *configspec.Spec { return spec },
		Authz:     s3Authorizer{},
		BaseURL:   "http://127.0.0.1:9000",
		AccessKey: "mbkey",
		SecretKey: "mbsecret",
		Region:    "ap-northeast-1",
		Now:       clock.Now,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	ctx := s3Ctx(s3Admin())
	if _, err := svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{
		Bucket: "assets", Key: "old.txt", Content: []byte("stale"),
	})); err != nil {
		t.Fatalf("seed PutObject() error = %v", err)
	}
	delete(spec.Buckets, "assets")
	if err := svc.PurgeBucket(ctx, "assets"); err != nil {
		t.Fatalf("PurgeBucket(assets) error = %v", err)
	}
	spec.Buckets["assets"] = configspec.BucketSpec{}

	payload := "redeclared-via-http"
	req := httptest.NewRequest(http.MethodPut, "/s3/assets/new.txt", strings.NewReader(payload))
	req.Host = "127.0.0.1:9000"
	testSignRequest(req, clock.Now().Add(time.Second), testSHA256Hex([]byte(payload)))
	rec := httptest.NewRecorder()

	// Act
	svc.HTTPHandler().ServeHTTP(rec, req)

	// Assert
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP PUT status = %d, want 200; body = %s", rec.Code, rec.Body.String())
	}
	got, err := svc.GetObject(ctx, connect.NewRequest(&v1.GetObjectRequest{Bucket: "assets", Key: "new.txt"}))
	if err != nil {
		t.Fatalf("GetObject(assets/new.txt) error = %v", err)
	}
	if string(got.Msg.GetContent()) != payload {
		t.Fatalf("GetObject(assets/new.txt) = %q, want %q", got.Msg.GetContent(), payload)
	}
}
