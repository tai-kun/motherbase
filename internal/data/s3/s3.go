// Package s3 provides a filesystem-backed S3-compatible object store with
// Connect handlers, presigned URLs, and an S3 path-style HTTP handler.
package s3

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"connectrpc.com/connect"

	v1 "github.com/tai-kun/motherbase/gen/go/motherbase/v1"
	"github.com/tai-kun/motherbase/gen/go/motherbase/v1/motherbasev1connect"
	"github.com/tai-kun/motherbase/internal/configspec"
	"github.com/tai-kun/motherbase/internal/principal"
)

const (
	defaultBucketQuotaBytes = int64(2 << 30)
	defaultTotalQuotaBytes  = int64(2 << 30)
	defaultMaxSpoolBytes    = int64(512 << 20)
	defaultMinFreeDiskBytes = int64(512 << 20)
	maxConnectGetBytes      = int64(32 << 20)
	maxKeyBytes             = 1024
	maxListKeys             = 1000
)

var _ motherbasev1connect.S3ServiceHandler = (*Service)(nil)

// Options configures an S3 Service.
type Options struct {
	DataDir string
	Spec    func() *configspec.Spec
	Authz   principal.Authorizer
	// BaseURL is the public workload-plane origin used to sign presigned URLs
	// and to authenticate path-style /s3/ requests.
	BaseURL          string
	AccessKey        string
	SecretKey        string
	Region           string
	Now              func() time.Time
	Logger           *slog.Logger
	BucketQuotaBytes int64
	TotalQuotaBytes  int64
	MaxObjectBytes   int64
	MaxSpoolBytes    int64
	MinFreeDiskBytes int64
}

// Service implements bucket/object management and S3 HTTP access.
type Service struct {
	objectDir        string
	metaDir          string
	specFn           func() *configspec.Spec
	authz            principal.Authorizer
	baseURL          string
	baseHost         string
	accessKey        string
	secretKey        string
	region           string
	now              func() time.Time
	logger           *slog.Logger
	bucketQuotaBytes int64
	totalQuotaBytes  int64
	maxObjectBytes   int64
	maxSpoolBytes    int64
	minFreeDiskBytes int64
	freeSpace        func(string) (int64, error)
	spoolMu          sync.Mutex
	spoolBytes       int64
	usageInitialized bool
	bucketUsage      map[string]int64
	totalUsage       int64
	purgeMu          sync.Mutex
	purgedBuckets    map[string]*configspec.Spec
	mu               sync.RWMutex
}

// New validates Options and creates the object storage directories.
func New(opts Options) (*Service, error) { //nolint:gocritic // Public API takes Options by value.
	if strings.TrimSpace(opts.DataDir) == "" {
		return nil, errors.New("s3: data dir is required")
	}
	if opts.SecretKey == "" {
		return nil, errors.New("s3: secret key is required")
	}
	parsed, err := url.Parse(opts.BaseURL)
	if err != nil || opts.BaseURL == "" || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return nil, errors.New("s3: base URL must be an absolute http(s) URL")
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" || (parsed.Path != "" && parsed.Path != "/") {
		return nil, errors.New("s3: base URL must not include a path, query, or fragment")
	}
	absDir, err := filepath.Abs(opts.DataDir)
	if err != nil {
		return nil, fmt.Errorf("s3: resolve data dir: %w", err)
	}
	root := filepath.Join(absDir, "s3")
	objectDir := filepath.Join(root, "objects")
	metaDir := filepath.Join(root, "meta")
	if err := os.MkdirAll(objectDir, 0o750); err != nil {
		return nil, fmt.Errorf("s3: create objects directory: %w", err)
	}
	if err := os.MkdirAll(metaDir, 0o750); err != nil {
		return nil, fmt.Errorf("s3: create metadata directory: %w", err)
	}
	accessKey := opts.AccessKey
	if accessKey == "" {
		accessKey = "motherbase"
	}
	region := opts.Region
	if region == "" {
		region = "us-east-1"
	}
	specFn := opts.Spec
	if specFn == nil {
		specFn = func() *configspec.Spec { return &configspec.Spec{} }
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	bucketQuota := opts.BucketQuotaBytes
	if bucketQuota <= 0 {
		bucketQuota = defaultBucketQuotaBytes
	}
	totalQuota := opts.TotalQuotaBytes
	if totalQuota <= 0 {
		totalQuota = defaultTotalQuotaBytes
	}
	maxObject := opts.MaxObjectBytes
	if maxObject <= 0 {
		maxObject = maxObjectBytes
	}
	maxSpool := opts.MaxSpoolBytes
	if maxSpool <= 0 {
		maxSpool = defaultMaxSpoolBytes
	}
	minFree := opts.MinFreeDiskBytes
	if minFree <= 0 {
		minFree = defaultMinFreeDiskBytes
	}
	return &Service{
		objectDir:        objectDir,
		metaDir:          metaDir,
		specFn:           specFn,
		authz:            opts.Authz,
		baseURL:          parsed.Scheme + "://" + parsed.Host,
		baseHost:         parsed.Host,
		accessKey:        accessKey,
		secretKey:        opts.SecretKey,
		region:           region,
		now:              now,
		logger:           logger,
		bucketQuotaBytes: bucketQuota,
		totalQuotaBytes:  totalQuota,
		maxObjectBytes:   maxObject,
		maxSpoolBytes:    maxSpool,
		minFreeDiskBytes: minFree,
		freeSpace:        freeDiskBytes,
		bucketUsage:      make(map[string]int64),
	}, nil
}

func safeBucketName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	return !strings.ContainsAny(name, "/\\\x00") && !strings.Contains(name, "..")
}

func validateObjectKey(key string) error {
	if key == "" {
		return errors.New("key is required")
	}
	if len(key) > maxKeyBytes {
		return fmt.Errorf("key exceeds %d bytes", maxKeyBytes)
	}
	if !utf8.ValidString(key) {
		return errors.New("key must be valid UTF-8")
	}
	for i := 0; i < len(key); i++ {
		if key[i] < 0x20 || key[i] == 0x7f {
			return errors.New("key contains control characters")
		}
	}
	return nil
}

func (s *Service) currentSpec() *configspec.Spec {
	spec := s.specFn()
	if spec == nil {
		return &configspec.Spec{}
	}
	return spec
}

func (s *Service) bucketDeclared(name string) bool {
	if !safeBucketName(name) {
		return false
	}
	spec := s.currentSpec()
	if spec.Buckets == nil {
		return false
	}
	_, ok := spec.Buckets[name]
	return ok
}

func (s *Service) bucketPurged(name string) bool {
	spec := s.currentSpec()
	s.purgeMu.Lock()
	defer s.purgeMu.Unlock()
	purgedSpec, ok := s.purgedBuckets[name]
	if !ok {
		return false
	}
	if purgedSpec != spec {
		delete(s.purgedBuckets, name)
		return false
	}
	return true
}

func (s *Service) markBucketPurged(name string) {
	spec := s.currentSpec()
	s.purgeMu.Lock()
	defer s.purgeMu.Unlock()
	if s.purgedBuckets == nil {
		s.purgedBuckets = make(map[string]*configspec.Spec)
	}
	s.purgedBuckets[name] = spec
}

func (s *Service) clearPurgedBucket(name string) {
	s.purgeMu.Lock()
	defer s.purgeMu.Unlock()
	delete(s.purgedBuckets, name)
}

func (s *Service) bucketExists(name string) bool {
	if !s.bucketDeclared(name) {
		return false
	}
	return !s.bucketPurged(name)
}

func (s *Service) authorize(ctx context.Context, bucket, action string) error {
	p, _ := principal.FromContext(ctx)
	resource := principal.ResourceS3(bucket)
	if err := principal.Authorize(p, s.authz, resource, action); err != nil {
		if errors.Is(err, principal.ErrUnauthenticated) {
			return connect.NewError(connect.CodeUnauthenticated, principal.ErrUnauthenticated)
		}
		return connect.NewError(connect.CodePermissionDenied, fmt.Errorf("%w: %s on %s", principal.ErrForbidden, action, resource))
	}
	return nil
}

func requireHuman(ctx context.Context) error {
	p, _ := principal.FromContext(ctx)
	if !p.IsAuthenticated() {
		return connect.NewError(connect.CodeUnauthenticated, principal.ErrUnauthenticated)
	}
	if !p.IsHuman() {
		return connect.NewError(connect.CodePermissionDenied, fmt.Errorf("%w: human principal required", principal.ErrForbidden))
	}
	return nil
}

func bucketNotFound(bucket string) error {
	return connect.NewError(connect.CodeNotFound, fmt.Errorf("s3: bucket %q not found", bucket))
}

func objectNotFound(bucket, key string) error {
	return connect.NewError(connect.CodeNotFound, fmt.Errorf("s3: object %q not found in bucket %q", key, bucket))
}

func invalidS3Argument(message string) error {
	return connect.NewError(connect.CodeInvalidArgument, errors.New(message))
}

func internalS3Error(err error) error {
	return connect.NewError(connect.CodeInternal, fmt.Errorf("s3: %w", err))
}

func mapS3WriteError(err error) error {
	switch {
	case errors.Is(err, errObjectTooLarge), errors.Is(err, errBucketQuotaExceeded),
		errors.Is(err, errTotalQuotaExceeded), errors.Is(err, errInsufficientStorage):
		return connect.NewError(connect.CodeResourceExhausted, err)
	case errors.Is(err, errInvalidContentType):
		return invalidS3Argument(err.Error())
	default:
		return internalS3Error(err)
	}
}

func encodeContinuationToken(key string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(key))
}

func decodeContinuationToken(token string) (string, error) {
	if token == "" {
		return "", nil
	}
	decoded, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return "", errors.New("invalid continuation_token")
	}
	return string(decoded), nil
}

func normalizeMaxKeys(raw int) (int, error) {
	if raw < 0 {
		return 0, errors.New("max_keys must not be negative")
	}
	if raw == 0 || raw > maxListKeys {
		return maxListKeys, nil
	}
	return raw, nil
}

// ListBuckets returns declared buckets with object counts and sizes.
func (s *Service) ListBuckets(ctx context.Context, _ *connect.Request[v1.ListBucketsRequest]) (*connect.Response[v1.ListBucketsResponse], error) {
	if err := requireHuman(ctx); err != nil {
		return nil, err
	}
	spec := s.currentSpec()
	names := make([]string, 0, len(spec.Buckets))
	for name := range spec.Buckets {
		if s.bucketExists(name) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	buckets := make([]*v1.BucketInfo, 0, len(names))
	for _, name := range names {
		metas, err := s.storeList(name, "")
		if err != nil {
			return nil, internalS3Error(err)
		}
		var size int64
		for _, meta := range metas {
			size += meta.Size
		}
		buckets = append(buckets, &v1.BucketInfo{
			Name:        name,
			ObjectCount: int64(len(metas)),
			SizeBytes:   size,
		})
	}
	return connect.NewResponse(&v1.ListBucketsResponse{Buckets: buckets}), nil
}

// ListObjects lists objects in a declared bucket filtered by prefix.
func (s *Service) ListObjects(ctx context.Context, req *connect.Request[v1.ListObjectsRequest]) (*connect.Response[v1.ListObjectsResponse], error) {
	bucket := req.Msg.GetBucket()
	if err := s.authorize(ctx, bucket, principal.ActionRead); err != nil {
		return nil, err
	}
	if !s.bucketExists(bucket) {
		return nil, bucketNotFound(bucket)
	}
	maxKeys, err := normalizeMaxKeys(int(req.Msg.GetMaxKeys()))
	if err != nil {
		return nil, invalidS3Argument(err.Error())
	}
	afterKey, err := decodeContinuationToken(req.Msg.GetContinuationToken())
	if err != nil {
		return nil, invalidS3Argument(err.Error())
	}
	metas, hasMore, err := s.storeListPage(bucket, req.Msg.GetPrefix(), afterKey, maxKeys)
	if err != nil {
		return nil, internalS3Error(err)
	}
	objects := make([]*v1.ObjectInfo, 0, len(metas))
	for i := range metas {
		objects = append(objects, objectInfo(bucket, &metas[i]))
	}
	resp := &v1.ListObjectsResponse{
		Objects:     objects,
		IsTruncated: hasMore,
	}
	if hasMore && len(metas) > 0 {
		resp.NextContinuationToken = encodeContinuationToken(metas[len(metas)-1].Key)
	}
	return connect.NewResponse(resp), nil
}

// PutObject stores or overwrites an object in a declared bucket.
func (s *Service) PutObject(ctx context.Context, req *connect.Request[v1.PutObjectRequest]) (*connect.Response[v1.PutObjectResponse], error) {
	bucket := req.Msg.GetBucket()
	if err := s.authorize(ctx, bucket, principal.ActionWrite); err != nil {
		return nil, err
	}
	if s.bucketPurged(bucket) && s.bucketDeclared(bucket) {
		s.clearPurgedBucket(bucket)
	}
	if !s.bucketExists(bucket) {
		return nil, bucketNotFound(bucket)
	}
	key := req.Msg.GetKey()
	if err := validateObjectKey(key); err != nil {
		return nil, invalidS3Argument(err.Error())
	}
	if int64(len(req.Msg.GetContent())) > s.maxObjectBytes {
		return nil, mapS3WriteError(errObjectTooLarge)
	}
	meta, err := s.storePut(bucket, key, req.Msg.GetContent(), req.Msg.GetContentType(), s.now())
	if err != nil {
		return nil, mapS3WriteError(err)
	}
	return connect.NewResponse(&v1.PutObjectResponse{Object: objectInfo(bucket, &meta)}), nil
}

// GetObject returns an object's metadata and content.
func (s *Service) GetObject(ctx context.Context, req *connect.Request[v1.GetObjectRequest]) (*connect.Response[v1.GetObjectResponse], error) {
	bucket := req.Msg.GetBucket()
	if err := s.authorize(ctx, bucket, principal.ActionRead); err != nil {
		return nil, err
	}
	if !s.bucketExists(bucket) {
		return nil, bucketNotFound(bucket)
	}
	key := req.Msg.GetKey()
	if err := validateObjectKey(key); err != nil {
		return nil, invalidS3Argument(err.Error())
	}
	meta, file, err := s.storeOpen(bucket, key)
	if errors.Is(err, errObjectNotFound) {
		return nil, objectNotFound(bucket, key)
	}
	if err != nil {
		return nil, internalS3Error(err)
	}
	defer func() { _ = file.Close() }()
	if meta.Size > maxConnectGetBytes {
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("s3: object %q is %d bytes; use HTTP GET for objects larger than %d bytes", key, meta.Size, maxConnectGetBytes))
	}
	content, err := io.ReadAll(io.LimitReader(file, maxConnectGetBytes+1))
	if err != nil {
		return nil, internalS3Error(err)
	}
	if int64(len(content)) > maxConnectGetBytes {
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("s3: object %q exceeds the Connect GET size limit; use HTTP GET", key))
	}
	return connect.NewResponse(&v1.GetObjectResponse{
		Object:  objectInfo(bucket, &meta),
		Content: content,
	}), nil
}

// DeleteObject removes an object; deleting a missing object succeeds.
func (s *Service) DeleteObject(ctx context.Context, req *connect.Request[v1.DeleteObjectRequest]) (*connect.Response[v1.DeleteObjectResponse], error) {
	bucket := req.Msg.GetBucket()
	if err := s.authorize(ctx, bucket, principal.ActionWrite); err != nil {
		return nil, err
	}
	if !s.bucketExists(bucket) {
		return nil, bucketNotFound(bucket)
	}
	key := req.Msg.GetKey()
	if err := validateObjectKey(key); err != nil {
		return nil, invalidS3Argument(err.Error())
	}
	if err := s.storeDelete(bucket, key); err != nil {
		return nil, internalS3Error(err)
	}
	return connect.NewResponse(&v1.DeleteObjectResponse{}), nil
}

// Close releases Service resources; the filesystem store keeps no open handles.
func (s *Service) Close() error {
	return nil
}

// CreateSignedURL creates an AWS SigV4 presigned URL for GET, HEAD, or PUT.
func (s *Service) CreateSignedURL(ctx context.Context, req *connect.Request[v1.CreateSignedURLRequest]) (*connect.Response[v1.CreateSignedURLResponse], error) {
	method := strings.ToUpper(strings.TrimSpace(req.Msg.GetMethod()))
	if method == "" {
		method = http.MethodGet
	}
	var action string
	switch method {
	case http.MethodGet, http.MethodHead:
		action = principal.ActionRead
	case http.MethodPut:
		action = principal.ActionWrite
	default:
		return nil, invalidS3Argument("method must be GET, HEAD, or PUT")
	}
	bucket := req.Msg.GetBucket()
	if err := s.authorize(ctx, bucket, action); err != nil {
		return nil, err
	}
	if !s.bucketExists(bucket) {
		return nil, bucketNotFound(bucket)
	}
	key := req.Msg.GetKey()
	if err := validateObjectKey(key); err != nil {
		return nil, invalidS3Argument(err.Error())
	}
	contentLength := req.Msg.GetContentLength()
	if contentLength < 0 {
		return nil, invalidS3Argument("content_length must not be negative")
	}
	if contentLength > s.maxObjectBytes {
		return nil, invalidS3Argument("content_length exceeds maximum object size")
	}
	expires := req.Msg.GetExpiresSeconds()
	if expires == 0 {
		expires = defaultPresignExpires
	}
	if expires < 1 || expires > maxPresignExpires {
		return nil, invalidS3Argument("expires_seconds must be between 1 and 604800")
	}
	now := s.now().UTC()
	urlStr, expiresAt := s.presignURL(method, bucket, key, expires, req.Msg.GetContentType(), contentLength, now)
	return connect.NewResponse(&v1.CreateSignedURLResponse{
		Url:       urlStr,
		ExpiresAt: expiresAt.UTC().Format(time.RFC3339Nano),
	}), nil
}
