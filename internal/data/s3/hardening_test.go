package s3

import (
	"bytes"
	"crypto/md5"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/tai-kun/motherbase/gen/go/motherbase/v1"
)

func newHardenedService(t *testing.T, opts *Options) *Service {
	t.Helper()
	var options Options
	if opts != nil {
		options = *opts
	}
	opts = &options
	if opts.DataDir == "" {
		opts.DataDir = t.TempDir()
	}
	if opts.Spec == nil {
		opts.Spec = s3Spec
	}
	if opts.Authz == nil {
		opts.Authz = s3Authorizer{}
	}
	if opts.BaseURL == "" {
		opts.BaseURL = "http://example.test:9000"
	}
	if opts.AccessKey == "" {
		opts.AccessKey = "mbkey"
	}
	if opts.SecretKey == "" {
		opts.SecretKey = "mbsecret"
	}
	if opts.Region == "" {
		opts.Region = "us-east-1"
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	svc, err := New(options)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return svc
}

func seedStoredObject(t *testing.T, svc *Service, bucket, key string) {
	t.Helper()
	content := []byte("x")
	sum := md5.Sum(content) //nolint:gosec // Test reproduces S3 MD5 ETag convention.
	gen := keyHash(key) + ".seed"
	objectDir := filepath.Join(svc.objectDir, bucket)
	metaDir := filepath.Join(svc.metaDir, bucket)
	if err := os.MkdirAll(objectDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(metaDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(objectDir, gen), content, 0o640); err != nil {
		t.Fatal(err)
	}
	metaBytes, err := json.Marshal(objectMeta{
		Key:          key,
		ContentType:  "text/plain",
		ETag:         `"` + fmt.Sprintf("%x", sum) + `"`,
		Size:         1,
		LastModified: time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC),
		File:         gen,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(metaDir, keyHash(key)+".json"), metaBytes, 0o640); err != nil {
		t.Fatal(err)
	}
}

type failingReader struct {
	reads atomic.Int64
	err   error
}

func (r *failingReader) Read([]byte) (int, error) {
	r.reads.Add(1)
	return 0, r.err
}

func TestPagingConnectAndHTTPExactOnce(t *testing.T) {
	// Arrange
	clock := newS3Clock()
	svc, server := newSignedTestServer(t, clock)
	const total = 1001
	keys := make([]string, 0, total)
	for i := 0; i < total; i++ {
		key := fmt.Sprintf("objects/%04d", i)
		keys = append(keys, key)
		seedStoredObject(t, svc, "assets", key)
	}
	ctx := s3Ctx(s3Admin())

	// Act: Connect paging with a non-divisor page size visits every object once.
	seen := make(map[string]int, total)
	var collected []string
	token := ""
	pages := 0
	for {
		resp, err := svc.ListObjects(ctx, connect.NewRequest(&v1.ListObjectsRequest{Bucket: "assets", MaxKeys: 137, ContinuationToken: token}))
		if err != nil {
			t.Fatalf("ListObjects() error = %v", err)
		}
		pages++
		for _, obj := range resp.Msg.GetObjects() {
			seen[obj.GetKey()]++
			collected = append(collected, obj.GetKey())
		}
		if !resp.Msg.GetIsTruncated() {
			if resp.Msg.GetNextContinuationToken() != "" {
				t.Fatalf("last page next token = %q, want empty", resp.Msg.GetNextContinuationToken())
			}
			break
		}
		if resp.Msg.GetNextContinuationToken() == "" {
			t.Fatal("truncated page missing next continuation token")
		}
		token = resp.Msg.GetNextContinuationToken()
		if pages > 20 {
			t.Fatal("too many pages")
		}
	}
	if len(collected) != total || !reflect.DeepEqual(collected, keys) {
		t.Fatalf("Connect paging visited %d keys (first mismatch or order), want %d sorted keys", len(collected), total)
	}
	for key, count := range seen {
		if count != 1 {
			t.Errorf("key %q seen %d times, want once", key, count)
		}
	}

	// Act: default page size is capped at 1000.
	firstPage, err := svc.ListObjects(ctx, connect.NewRequest(&v1.ListObjectsRequest{Bucket: "assets"}))
	if err != nil {
		t.Fatalf("ListObjects(default) error = %v", err)
	}
	if len(firstPage.Msg.GetObjects()) != 1000 || !firstPage.Msg.GetIsTruncated() {
		t.Fatalf("default page len=%d truncated=%v, want 1000/true", len(firstPage.Msg.GetObjects()), firstPage.Msg.GetIsTruncated())
	}
	secondPage, err := svc.ListObjects(ctx, connect.NewRequest(&v1.ListObjectsRequest{
		Bucket: "assets", ContinuationToken: firstPage.Msg.GetNextContinuationToken(),
	}))
	if err != nil {
		t.Fatalf("ListObjects(second) error = %v", err)
	}
	if len(secondPage.Msg.GetObjects()) != 1 || secondPage.Msg.GetIsTruncated() {
		t.Fatalf("second page len=%d truncated=%v, want 1/false", len(secondPage.Msg.GetObjects()), secondPage.Msg.GetIsTruncated())
	}
	if firstPage.Msg.GetObjects()[0].GetKey() != keys[0] || secondPage.Msg.GetObjects()[0].GetKey() != keys[1000] {
		t.Fatalf("default paging boundaries mismatch")
	}

	// Act: invalid paging inputs are rejected.
	for _, req := range []*v1.ListObjectsRequest{
		{Bucket: "assets", MaxKeys: -1},
		{Bucket: "assets", ContinuationToken: "!!!"},
	} {
		if _, err := svc.ListObjects(ctx, connect.NewRequest(req)); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("ListObjects(%+v) error = %v, want InvalidArgument", req, err)
		}
	}

	// Act: HTTP ListObjectsV2 pages with max-keys and continuation-token.
	client := server.Client()
	seenHTTP := make(map[string]int, total)
	var collectedHTTP []string
	nextToken := ""
	pageCount := 0
	for {
		u := server.URL + "/s3/assets?list-type=2&max-keys=250"
		if nextToken != "" {
			u += "&continuation-token=" + url.QueryEscape(nextToken)
		}
		req, _ := http.NewRequest(http.MethodGet, u, http.NoBody)
		testSignRequest(req, clock.Now(), "")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("HTTP list error = %v", err)
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			t.Fatalf("HTTP list status = %d", resp.StatusCode)
		}
		var parsed struct {
			KeyCount              int    `xml:"KeyCount"`
			MaxKeys               int    `xml:"MaxKeys"`
			IsTruncated           bool   `xml:"IsTruncated"`
			NextContinuationToken string `xml:"NextContinuationToken"`
			Contents              []struct {
				Key string `xml:"Key"`
			} `xml:"Contents"`
		}
		if err := xml.NewDecoder(resp.Body).Decode(&parsed); err != nil {
			resp.Body.Close()
			t.Fatalf("decode HTTP list: %v", err)
		}
		resp.Body.Close()
		pageCount++
		if parsed.KeyCount != len(parsed.Contents) || parsed.MaxKeys != 250 {
			t.Fatalf("HTTP list metadata key_count=%d contents=%d max_keys=%d", parsed.KeyCount, len(parsed.Contents), parsed.MaxKeys)
		}
		for _, content := range parsed.Contents {
			seenHTTP[content.Key]++
			collectedHTTP = append(collectedHTTP, content.Key)
		}
		if !parsed.IsTruncated {
			if parsed.NextContinuationToken != "" {
				t.Fatalf("HTTP last page token = %q, want empty", parsed.NextContinuationToken)
			}
			break
		}
		nextToken = parsed.NextContinuationToken
		if pageCount > 10 {
			t.Fatal("too many HTTP pages")
		}
	}
	if len(collectedHTTP) != total || !reflect.DeepEqual(collectedHTTP, keys) {
		t.Fatalf("HTTP paging visited %d keys, want %d sorted keys", len(collectedHTTP), total)
	}
	for key, count := range seenHTTP {
		if count != 1 {
			t.Errorf("HTTP key %q seen %d times, want once", key, count)
		}
	}

	// Act: HTTP start-after and validation behavior.
	afterReq, _ := http.NewRequest(http.MethodGet, server.URL+"/s3/assets?list-type=2&max-keys=2&start-after="+url.QueryEscape(keys[500]), http.NoBody)
	testSignRequest(afterReq, clock.Now(), "")
	afterResp, err := client.Do(afterReq)
	if err != nil {
		t.Fatalf("HTTP start-after error = %v", err)
	}
	var afterParsed struct {
		Contents []struct {
			Key string `xml:"Key"`
		} `xml:"Contents"`
		IsTruncated bool `xml:"IsTruncated"`
	}
	if err := xml.NewDecoder(afterResp.Body).Decode(&afterParsed); err != nil {
		t.Fatalf("decode start-after: %v", err)
	}
	afterResp.Body.Close()
	if len(afterParsed.Contents) != 2 || afterParsed.Contents[0].Key != keys[501] || afterParsed.Contents[1].Key != keys[502] || !afterParsed.IsTruncated {
		t.Fatalf("start-after page = %+v", afterParsed)
	}
	for _, rawQuery := range []string{"max-keys=-1", "continuation-token=!!!"} {
		badReq, _ := http.NewRequest(http.MethodGet, server.URL+"/s3/assets?list-type=2&"+rawQuery, http.NoBody)
		testSignRequest(badReq, clock.Now(), "")
		badResp, err := client.Do(badReq)
		if err != nil {
			t.Fatalf("HTTP bad list query error = %v", err)
		}
		if badResp.StatusCode != http.StatusBadRequest {
			badResp.Body.Close()
			t.Fatalf("HTTP bad list query %q status = %d, want 400", rawQuery, badResp.StatusCode)
		}
		badResp.Body.Close()
	}
}

func TestPreAuthBodyBoundedAndEarly413(t *testing.T) {
	// Arrange
	clock := newS3Clock()
	svc := newHardenedService(t, &Options{
		Now:            clock.Now,
		MaxObjectBytes: 1024,
		AccessKey:      "mbkey",
		SecretKey:      "mbsecret",
		Region:         "ap-northeast-1",
		BaseURL:        "http://example.test:9000",
	})
	ctx := s3Ctx(s3Admin())
	bodyErr := errors.New("body must not be read")

	// Act/Assert: missing hash on header-auth PUT is rejected with 400 before reading/spooling.
	huge := &failingReader{err: bodyErr}
	req := httptest.NewRequest(http.MethodPut, "/s3/assets/huge", huge)
	req.ContentLength = 1025
	testSignRequest(req, clock.Now(), testSHA256Hex(nil))
	req.Header.Del("X-Amz-Content-Sha256")
	rec := httptest.NewRecorder()
	svc.HTTPHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "<Code>InvalidRequest</Code>") {
		t.Fatalf("missing-hash status=%d body=%s, want 400 InvalidRequest", rec.Code, rec.Body.String())
	}
	if huge.reads.Load() != 0 {
		t.Fatalf("missing-hash body was read %d times, want 0", huge.reads.Load())
	}
	if leaked := s3TempUploads(t, svc.objectDir); len(leaked) != 0 {
		t.Fatalf("missing-hash request created spool files: %v", leaked)
	}

	// Act/Assert: missing hash with chunked body also rejected before reading.
	chunkedBody := bytes.NewReader(bytes.Repeat([]byte("a"), 4096))
	counter := &countingReader{r: chunkedBody}
	req3 := httptest.NewRequest(http.MethodPut, "/s3/assets/chunked", counter)
	req3.ContentLength = -1
	testSignRequest(req3, clock.Now(), testSHA256Hex(nil))
	req3.Header.Del("X-Amz-Content-Sha256")
	rec3 := httptest.NewRecorder()
	svc.HTTPHandler().ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusBadRequest {
		t.Fatalf("missing-hash chunked status = %d, want 400", rec3.Code)
	}
	if counter.read != 0 {
		t.Fatalf("missing-hash chunked body read %d bytes, want 0", counter.read)
	}
	if leaked := s3TempUploads(t, svc.objectDir); len(leaked) != 0 {
		t.Fatalf("missing-hash chunked request created spool files: %v", leaked)
	}

	// Act/Assert: missing hash on a normal PUT does not store or read the body.
	smallBody := []byte("hello spooled")
	smallCounter := &countingReader{r: bytes.NewReader(smallBody)}
	req4 := httptest.NewRequest(http.MethodPut, "/s3/assets/spooled", smallCounter)
	req4.ContentLength = int64(len(smallBody))
	req4.Header.Set("Content-Type", "text/plain")
	testSignRequest(req4, clock.Now(), testSHA256Hex(smallBody))
	req4.Header.Del("X-Amz-Content-Sha256")
	rec4 := httptest.NewRecorder()
	svc.HTTPHandler().ServeHTTP(rec4, req4)
	if rec4.Code != http.StatusBadRequest {
		t.Fatalf("missing-hash normal PUT status = %d, want 400", rec4.Code)
	}
	if smallCounter.read != 0 {
		t.Fatalf("missing-hash normal PUT read %d bytes, want 0", smallCounter.read)
	}
	if _, err := svc.GetObject(ctx, connect.NewRequest(&v1.GetObjectRequest{Bucket: "assets", Key: "spooled"})); connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("missing-hash GetObject error = %v, want NotFound", err)
	}

	// Act: valid header auth with hash still spools and stores.
	reqOK := httptest.NewRequest(http.MethodPut, "/s3/assets/spooled", bytes.NewReader(smallBody))
	reqOK.Header.Set("Content-Type", "text/plain")
	testSignRequest(reqOK, clock.Now(), testSHA256Hex(smallBody))
	recOK := httptest.NewRecorder()
	svc.HTTPHandler().ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusOK {
		t.Fatalf("valid header-auth PUT status = %d body=%s", recOK.Code, recOK.Body.String())
	}
	stored, err := svc.GetObject(ctx, connect.NewRequest(&v1.GetObjectRequest{Bucket: "assets", Key: "spooled"}))
	if err != nil {
		t.Fatalf("spooled GetObject error = %v", err)
	}
	if !bytes.Equal(stored.Msg.GetContent(), smallBody) {
		t.Fatalf("spooled GetObject = %q, want %q", stored.Msg.GetContent(), smallBody)
	}
	if got := recOK.Header().Get("ETag"); got != `"`+fmt.Sprintf("%x", md5.Sum(smallBody))+`"` {
		t.Fatalf("spooled ETag = %q", got)
	}

	// Act: signed hash with bad signature rejects before reading any body.
	huge2 := &failingReader{err: bodyErr}
	req2 := httptest.NewRequest(http.MethodPut, "/s3/assets/huge2", huge2)
	req2.ContentLength = 1025
	testSignRequest(req2, clock.Now(), testSHA256Hex([]byte("something")))
	authPrefix, _, found := strings.Cut(req2.Header.Get("Authorization"), "Signature=")
	if !found {
		t.Fatal("signed request missing Signature field")
	}
	req2.Header.Set("Authorization", authPrefix+"Signature="+strings.Repeat("0", 64))
	rec2 := httptest.NewRecorder()
	svc.HTTPHandler().ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusForbidden {
		t.Fatalf("bad signature oversized status = %d, want 403", rec2.Code)
	}
	if huge2.reads.Load() != 0 {
		t.Fatalf("bad signature body was read %d times", huge2.reads.Load())
	}
	if leaked := s3TempUploads(t, svc.objectDir); len(leaked) != 0 {
		t.Fatalf("bad signature created spool files: %v", leaked)
	}

	// Act: valid signature with body not matching signed hash spools, compares, and cleans up.
	tamperedBody := []byte("different body")
	req5 := httptest.NewRequest(http.MethodPut, "/s3/assets/tampered", bytes.NewReader(tamperedBody))
	testSignRequest(req5, clock.Now(), testSHA256Hex(smallBody))
	rec5 := httptest.NewRecorder()
	svc.HTTPHandler().ServeHTTP(rec5, req5)
	if rec5.Code != http.StatusBadRequest {
		t.Fatalf("body hash mismatch PUT status = %d, want 400", rec5.Code)
	}
	if _, err := svc.GetObject(ctx, connect.NewRequest(&v1.GetObjectRequest{Bucket: "assets", Key: "tampered"})); connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("tampered GetObject error = %v, want NotFound", err)
	}
	if leaked := s3TempUploads(t, svc.objectDir); len(leaked) != 0 {
		t.Fatalf("body hash mismatch leaked spool temps: %v", leaked)
	}

	// Act: valid UNSIGNED-PAYLOAD signature still spools after signature verification with bounded reads.
	unsignedCounter := &countingReader{r: bytes.NewReader(bytes.Repeat([]byte("u"), 4096))}
	reqU := httptest.NewRequest(http.MethodPut, "/s3/assets/unsigned", unsignedCounter)
	reqU.ContentLength = -1
	testSignRequest(reqU, clock.Now(), "UNSIGNED-PAYLOAD")
	recU := httptest.NewRecorder()
	svc.HTTPHandler().ServeHTTP(recU, reqU)
	if recU.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("unsigned oversized spool status = %d, want 413", recU.Code)
	}
	if unsignedCounter.read > 1025 {
		t.Fatalf("unsigned oversized body read %d bytes, want at most max+1=1025", unsignedCounter.read)
	}
	if leaked := s3TempUploads(t, svc.objectDir); len(leaked) != 0 {
		t.Fatalf("unsigned oversized request leaked spool temps: %v", leaked)
	}
}

func TestPresignedPutSignatureBeforeSpool(t *testing.T) {
	// Arrange
	clock := newS3Clock()
	svc, server := newSignedTestServer(t, clock)
	ctx := s3Ctx(s3Admin())
	putURLResp, err := svc.CreateSignedURL(ctx, connect.NewRequest(&v1.CreateSignedURLRequest{
		Bucket: "assets", Key: "presigned.txt", Method: "PUT", ContentType: "text/plain",
	}))
	if err != nil {
		t.Fatalf("CreateSignedURL(PUT) error = %v", err)
	}
	parsed, err := url.Parse(putURLResp.Msg.GetUrl())
	if err != nil {
		t.Fatal(err)
	}

	// Act: wrong content type fails signature before any spool file is created.
	body := bytes.Repeat([]byte("x"), 2048)
	wrongCTReq, _ := http.NewRequest(http.MethodPut, parsed.String(), bytes.NewReader(body))
	wrongCTReq.Header.Set("Content-Type", "application/octet-stream")
	resp, err := server.Client().Do(wrongCTReq)
	if err != nil {
		t.Fatalf("wrong CT presigned PUT error = %v", err)
	}
	if resp.StatusCode != http.StatusForbidden {
		resp.Body.Close()
		t.Fatalf("wrong CT presigned PUT status = %d, want 403", resp.StatusCode)
	}
	resp.Body.Close()
	if leaked := s3TempUploads(t, svc.objectDir); len(leaked) != 0 {
		t.Fatalf("rejected presigned PUT created spool files: %v", leaked)
	}
	if got := s3SpoolUsage(svc); got != 0 {
		t.Fatalf("rejected presigned PUT spool usage = %d, want 0", got)
	}

	// Act: tampered signature also fails before spool.
	q := parsed.Query()
	q.Set("X-Amz-Signature", strings.Repeat("0", 64))
	parsed.RawQuery = q.Encode()
	badSigReq, _ := http.NewRequest(http.MethodPut, parsed.String(), bytes.NewReader(body))
	badSigReq.Header.Set("Content-Type", "text/plain")
	resp2, err := server.Client().Do(badSigReq)
	if err != nil {
		t.Fatalf("bad signature presigned PUT error = %v", err)
	}
	if resp2.StatusCode != http.StatusForbidden {
		resp2.Body.Close()
		t.Fatalf("bad signature presigned PUT status = %d, want 403", resp2.StatusCode)
	}
	resp2.Body.Close()
	if leaked := s3TempUploads(t, svc.objectDir); len(leaked) != 0 {
		t.Fatalf("bad signature presigned PUT created spool files: %v", leaked)
	}
	if got := s3SpoolUsage(svc); got != 0 {
		t.Fatalf("bad signature presigned PUT spool usage = %d, want 0", got)
	}
}

type countingReader struct {
	r    io.Reader
	read int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.read += n
	return n, err
}

func TestHEADDoesNotReadObjectBytes(t *testing.T) {
	// Arrange
	clock := newS3Clock()
	svc, server := newSignedTestServer(t, clock)
	ctx := s3Ctx(s3Admin())
	content := []byte("original-content")
	if _, err := svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{
		Bucket: "assets", Key: "k", Content: content, ContentType: "text/plain",
	})); err != nil {
		t.Fatalf("PutObject() error = %v", err)
	}
	metaPath := filepath.Join(svc.metaDir, "assets", keyHash("k")+".json")
	metaBytes, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatal(err)
	}
	var meta objectMeta
	if err := json.Unmarshal(metaBytes, &meta); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(filepath.Join(svc.objectDir, "assets", meta.File), 0); err != nil {
		t.Fatal(err)
	}
	headURL, err := svc.CreateSignedURL(ctx, connect.NewRequest(&v1.CreateSignedURLRequest{
		Bucket: "assets", Key: "k", Method: "HEAD",
	}))
	if err != nil {
		t.Fatalf("CreateSignedURL(HEAD) error = %v", err)
	}

	// Act
	headReq, _ := http.NewRequest(http.MethodHead, headURL.Msg.GetUrl(), http.NoBody)
	resp, err := server.Client().Do(headReq)
	if err != nil {
		t.Fatalf("HEAD error = %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	// Assert: headers come from metadata, not from reading the (truncated) file.
	if resp.StatusCode != http.StatusOK || len(body) != 0 {
		t.Fatalf("HEAD status=%d body=%q", resp.StatusCode, body)
	}
	if resp.Header.Get("Content-Length") != fmt.Sprint(len(content)) {
		t.Fatalf("HEAD Content-Length = %q, want %d", resp.Header.Get("Content-Length"), len(content))
	}
}

func TestKeyValidationUTF8AndControl(t *testing.T) {
	// Arrange
	svc := newHardenedService(t, &Options{})
	ctx := s3Ctx(s3Admin())
	badKeys := []string{
		"bad\xffkey",
		"bad\x00key",
		"bad\x1fkey",
		"bad\x7fkey",
		strings.Repeat("a", maxKeyBytes+1),
	}

	// Act/Assert: Connect APIs reject invalid keys.
	for _, key := range badKeys {
		if _, err := svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{Bucket: "assets", Key: key, Content: []byte("x")})); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("PutObject(key %q) error = %v, want InvalidArgument", key, err)
		}
		if _, err := svc.GetObject(ctx, connect.NewRequest(&v1.GetObjectRequest{Bucket: "assets", Key: key})); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("GetObject(key %q) error = %v, want InvalidArgument", key, err)
		}
		if _, err := svc.DeleteObject(ctx, connect.NewRequest(&v1.DeleteObjectRequest{Bucket: "assets", Key: key})); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("DeleteObject(key %q) error = %v, want InvalidArgument", key, err)
		}
		if _, err := svc.CreateSignedURL(ctx, connect.NewRequest(&v1.CreateSignedURLRequest{Bucket: "assets", Key: key})); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("CreateSignedURL(key %q) error = %v, want InvalidArgument", key, err)
		}
	}

	// Arrange HTTP signed requests with percent-encoded control/invalid bytes.
	clock := newS3Clock()
	_, server := newSignedTestServer(t, clock)
	client := server.Client()

	// Act/Assert: HTTP rejects invalid keys after unescape.
	for _, rawPath := range []string{"/s3/assets/bad%00key", "/s3/assets/bad%1Fkey", "/s3/assets/bad%FFkey"} {
		req, err := http.NewRequest(http.MethodGet, server.URL+rawPath, http.NoBody)
		if err != nil {
			t.Fatalf("NewRequest(%s): %v", rawPath, err)
		}
		testSignRequest(req, clock.Now(), "")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("HTTP GET %s error = %v", rawPath, err)
		}
		if resp.StatusCode != http.StatusBadRequest || readXMLCode(t, resp) != "InvalidArgument" {
			t.Fatalf("HTTP GET %s status = %d, want 400 InvalidArgument", rawPath, resp.StatusCode)
		}
	}
}

func TestQuotaRejectionAndOverwrite(t *testing.T) {
	// Arrange
	clock := newS3Clock()
	svc := newHardenedService(t, &Options{
		Now:              clock.Now,
		BucketQuotaBytes: 10,
	})
	ctx := s3Ctx(s3Admin())

	// Act: fill within quota.
	if _, err := svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{Bucket: "assets", Key: "a", Content: []byte("123456")})); err != nil {
		t.Fatalf("PutObject(a) error = %v", err)
	}
	if _, err := svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{Bucket: "assets", Key: "b", Content: []byte("12345")})); connect.CodeOf(err) != connect.CodeResourceExhausted {
		t.Fatalf("PutObject(b) over quota error = %v, want ResourceExhausted", err)
	}
	if _, err := svc.GetObject(ctx, connect.NewRequest(&v1.GetObjectRequest{Bucket: "assets", Key: "b"})); connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("rejected PutObject(b) became visible: %v", err)
	}

	// Act: overwrite replacement size counts against quota.
	if _, err := svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{Bucket: "assets", Key: "a", Content: []byte("abcdefgh")})); err != nil {
		t.Fatalf("overwrite a 8 bytes error = %v", err)
	}
	if _, err := svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{Bucket: "assets", Key: "b", Content: []byte("123")})); connect.CodeOf(err) != connect.CodeResourceExhausted {
		t.Fatalf("PutObject(b) 3 bytes after 8-byte overwrite error = %v, want ResourceExhausted", err)
	}
	if _, err := svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{Bucket: "assets", Key: "b", Content: []byte("12")})); err != nil {
		t.Fatalf("PutObject(b) within quota error = %v", err)
	}
	got, err := svc.GetObject(ctx, connect.NewRequest(&v1.GetObjectRequest{Bucket: "assets", Key: "a"}))
	if err != nil {
		t.Fatalf("GetObject(a) after quota ops error = %v", err)
	}
	if string(got.Msg.GetContent()) != "abcdefgh" {
		t.Fatalf("GetObject(a) after quota ops = %q, want %q", got.Msg.GetContent(), "abcdefgh")
	}

	// Act: HTTP PUT quota rejection returns 507.
	httpSvc := newHardenedService(t, &Options{
		Now:              clock.Now,
		BucketQuotaBytes: 4,
		Region:           "ap-northeast-1",
		BaseURL:          "http://example.test:9000",
	})
	req := httptest.NewRequest(http.MethodPut, "/s3/assets/http-too-big", strings.NewReader("12345"))
	testSignRequest(req, clock.Now(), testSHA256Hex([]byte("12345")))
	rec := httptest.NewRecorder()
	httpSvc.HTTPHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusInsufficientStorage {
		t.Fatalf("HTTP quota PUT status = %d, want 507", rec.Code)
	}
}

func TestContentLengthPresign(t *testing.T) {
	// Arrange
	clock := newS3Clock()
	svc, server := newSignedTestServer(t, clock)
	ctx := s3Ctx(s3Admin())
	client := server.Client()

	// Act: content_length negative is invalid and GET ignores content_length signing.
	if _, err := svc.CreateSignedURL(ctx, connect.NewRequest(&v1.CreateSignedURLRequest{
		Bucket: "assets", Key: "k", Method: "PUT", ContentLength: -1,
	})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("negative content_length error = %v, want InvalidArgument", err)
	}
	getURL, err := svc.CreateSignedURL(ctx, connect.NewRequest(&v1.CreateSignedURLRequest{
		Bucket: "assets", Key: "k", ContentLength: 5,
	}))
	if err != nil {
		t.Fatalf("CreateSignedURL(GET content_length) error = %v", err)
	}
	parsedGet, _ := url.Parse(getURL.Msg.GetUrl())
	if got := parsedGet.Query().Get("X-Amz-SignedHeaders"); got != "host" {
		t.Fatalf("GET signed headers = %q, want host", got)
	}

	// Act: PUT with content_length signs header and accepts exact length.
	putURLResp, err := svc.CreateSignedURL(ctx, connect.NewRequest(&v1.CreateSignedURLRequest{
		Bucket: "assets", Key: "fixed.txt", Method: "PUT", ContentType: "text/plain", ContentLength: 5,
	}))
	if err != nil {
		t.Fatalf("CreateSignedURL(PUT content_length) error = %v", err)
	}
	parsedPut, _ := url.Parse(putURLResp.Msg.GetUrl())
	if got := parsedPut.Query().Get("X-Amz-SignedHeaders"); got != "content-length;content-type;host" {
		t.Fatalf("PUT signed headers = %q, want content-length;content-type;host", got)
	}
	okReq, _ := http.NewRequest(http.MethodPut, putURLResp.Msg.GetUrl(), strings.NewReader("hello"))
	okReq.Header.Set("Content-Type", "text/plain")
	okResp, err := client.Do(okReq)
	if err != nil {
		t.Fatalf("exact content-length PUT error = %v", err)
	}
	okResp.Body.Close()
	if okResp.StatusCode != http.StatusOK {
		t.Fatalf("exact content-length PUT status = %d", okResp.StatusCode)
	}

	// Act: wrong Content-Length fails signature verification.
	wrongLenReq, _ := http.NewRequest(http.MethodPut, putURLResp.Msg.GetUrl(), strings.NewReader("hello!"))
	wrongLenReq.Header.Set("Content-Type", "text/plain")
	wrongLenResp, err := client.Do(wrongLenReq)
	if err != nil {
		t.Fatalf("wrong content-length PUT error = %v", err)
	}
	if wrongLenResp.StatusCode != http.StatusForbidden || readXMLCode(t, wrongLenResp) != "SignatureDoesNotMatch" {
		t.Fatalf("wrong content-length PUT status = %d, want 403 SignatureDoesNotMatch", wrongLenResp.StatusCode)
	}

	// Act: missing Content-Length (chunked) also fails signature verification.
	chunkedReq, _ := http.NewRequest(http.MethodPut, putURLResp.Msg.GetUrl(), io.NopCloser(strings.NewReader("hello")))
	chunkedReq.ContentLength = -1
	chunkedReq.Header.Set("Content-Type", "text/plain")
	chunkedResp, err := client.Do(chunkedReq)
	if err != nil {
		t.Fatalf("chunked content-length PUT error = %v", err)
	}
	if chunkedResp.StatusCode != http.StatusForbidden || readXMLCode(t, chunkedResp) != "SignatureDoesNotMatch" {
		t.Fatalf("chunked content-length PUT status = %d, want 403 SignatureDoesNotMatch", chunkedResp.StatusCode)
	}

	// Assert: stored content matches and signed content_length=0 only signs content-type.
	zeroLenURL, err := svc.CreateSignedURL(ctx, connect.NewRequest(&v1.CreateSignedURLRequest{
		Bucket: "assets", Key: "zero.txt", Method: "PUT", ContentType: "text/plain",
	}))
	if err != nil {
		t.Fatalf("CreateSignedURL(zero length) error = %v", err)
	}
	parsedZero, _ := url.Parse(zeroLenURL.Msg.GetUrl())
	if got := parsedZero.Query().Get("X-Amz-SignedHeaders"); got != "content-type;host" {
		t.Fatalf("zero content-length signed headers = %q, want content-type;host", got)
	}
	stored, err := svc.GetObject(ctx, connect.NewRequest(&v1.GetObjectRequest{Bucket: "assets", Key: "fixed.txt"}))
	if err != nil {
		t.Fatalf("stored fixed GetObject error = %v", err)
	}
	if string(stored.Msg.GetContent()) != "hello" {
		t.Fatalf("stored fixed content = %q, want %q", stored.Msg.GetContent(), "hello")
	}
}

func TestPresignedHTMLHardening(t *testing.T) {
	// Arrange
	clock := newS3Clock()
	svc, server := newSignedTestServer(t, clock)
	ctx := s3Ctx(s3Admin())
	client := server.Client()
	cases := []struct {
		key         string
		contentType string
	}{
		{key: "xss.html", contentType: "text/html"},
		{key: "xss.svg", contentType: "image/svg+xml"},
		{key: "xss.js", contentType: "application/javascript"},
		{key: "safe.txt", contentType: "text/plain"},
	}
	for _, tc := range cases {
		if _, err := svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{
			Bucket: "assets", Key: tc.key, Content: []byte("<script>alert(1)</script>"), ContentType: tc.contentType,
		})); err != nil {
			t.Fatalf("PutObject(%s) error = %v", tc.key, err)
		}
	}

	// Act/Assert: presigned GET serves dangerous types as octet-stream with attachment.
	for _, tc := range cases {
		signed, err := svc.CreateSignedURL(ctx, connect.NewRequest(&v1.CreateSignedURLRequest{Bucket: "assets", Key: tc.key}))
		if err != nil {
			t.Fatalf("CreateSignedURL(%s) error = %v", tc.key, err)
		}
		resp, err := client.Get(signed.Msg.GetUrl())
		if err != nil {
			t.Fatalf("presigned GET(%s) error = %v", tc.key, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || string(body) != "<script>alert(1)</script>" {
			t.Fatalf("presigned GET(%s) status=%d body=%q", tc.key, resp.StatusCode, body)
		}
		wantType := tc.contentType
		if tc.contentType != "text/plain" {
			wantType = "application/octet-stream"
		}
		if resp.Header.Get("Content-Type") != wantType {
			t.Errorf("%s Content-Type = %q, want %q", tc.key, resp.Header.Get("Content-Type"), wantType)
		}
		if resp.Header.Get("Content-Disposition") != "attachment" {
			t.Errorf("%s Content-Disposition = %q, want attachment", tc.key, resp.Header.Get("Content-Disposition"))
		}
		if resp.Header.Get("Content-Security-Policy") != "sandbox; default-src 'none'" {
			t.Errorf("%s CSP = %q", tc.key, resp.Header.Get("Content-Security-Policy"))
		}
		if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s nosniff = %q", tc.key, resp.Header.Get("X-Content-Type-Options"))
		}
		if resp.Header.Get("Cache-Control") != "private, no-store" {
			t.Errorf("%s Cache-Control = %q", tc.key, resp.Header.Get("Cache-Control"))
		}
	}

	// Act/Assert: header-auth GET of HTML is also downgraded and attached.
	htmlReq, _ := http.NewRequest(http.MethodGet, server.URL+"/s3/assets/xss.html", http.NoBody)
	testSignRequest(htmlReq, clock.Now(), "")
	htmlResp, err := client.Do(htmlReq)
	if err != nil {
		t.Fatalf("header-auth HTML GET error = %v", err)
	}
	htmlResp.Body.Close()
	if htmlResp.Header.Get("Content-Type") != "application/octet-stream" || htmlResp.Header.Get("Content-Disposition") != "attachment" {
		t.Fatalf("header-auth HTML headers = %v", htmlResp.Header)
	}
}

func TestGCOrphansAndCrashConsistency(t *testing.T) {
	// Arrange
	clock := newS3Clock()
	svc := newHardenedService(t, &Options{Now: clock.Now})
	ctx := s3Ctx(s3Admin())
	if _, err := svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{
		Bucket: "assets", Key: "k", Content: []byte("old-content"), ContentType: "text/plain",
	})); err != nil {
		t.Fatalf("PutObject() error = %v", err)
	}
	metaBytes, err := os.ReadFile(filepath.Join(svc.metaDir, "assets", keyHash("k")+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var oldMeta objectMeta
	if err := json.Unmarshal(metaBytes, &oldMeta); err != nil {
		t.Fatal(err)
	}
	if oldMeta.File == "" {
		t.Fatal("new metadata missing file reference")
	}
	oldPath := filepath.Join(svc.objectDir, "assets", oldMeta.File)
	if _, err := os.Stat(oldPath); err != nil {
		t.Fatalf("old generation file missing: %v", err)
	}

	// Act: simulate crash between object rename and meta commit by leaving an unreferenced generation.
	strayPath := filepath.Join(svc.objectDir, "assets", keyHash("k")+".orphan-generation")
	if err := os.WriteFile(strayPath, []byte("new-uncommitted"), 0o640); err != nil {
		t.Fatal(err)
	}
	got, err := svc.GetObject(ctx, connect.NewRequest(&v1.GetObjectRequest{Bucket: "assets", Key: "k"}))
	if err != nil {
		t.Fatalf("GetObject after simulated partial write error = %v", err)
	}
	if string(got.Msg.GetContent()) != "old-content" {
		t.Fatalf("GetObject after simulated partial write = %q, want %q", got.Msg.GetContent(), "old-content")
	}
	if err := svc.GCOrphans(ctx); err != nil {
		t.Fatalf("GCOrphans() error = %v", err)
	}
	if _, err := os.Stat(strayPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("GCOrphans did not remove unreferenced generation (stat err %v)", err)
	}
	if _, err := os.Stat(oldPath); err != nil {
		t.Fatalf("GCOrphans removed referenced generation: %v", err)
	}

	// Act: failed meta commit after object rename leaves old meta/content intact.
	metaBucketDir := filepath.Join(svc.metaDir, "assets")
	if err := os.Chmod(metaBucketDir, 0o555); err != nil {
		t.Fatal(err)
	}
	metaDirRestored := false
	restoreMetaDir := func() {
		if metaDirRestored {
			return
		}
		metaDirRestored = true
		if err := os.Chmod(metaBucketDir, 0o750); err != nil {
			t.Errorf("restore meta dir mode: %v", err)
		}
	}
	defer restoreMetaDir()
	_, err = svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{
		Bucket: "assets", Key: "k", Content: []byte("new-content-longer"), ContentType: "text/plain",
	}))
	restoreMetaDir()
	if err == nil {
		t.Fatal("PutObject with read-only meta dir succeeded, want error")
	}
	got, err = svc.GetObject(ctx, connect.NewRequest(&v1.GetObjectRequest{Bucket: "assets", Key: "k"}))
	if err != nil {
		t.Fatalf("GetObject after failed commit error = %v", err)
	}
	if string(got.Msg.GetContent()) != "old-content" || got.Msg.GetObject().GetSizeBytes() != int64(len("old-content")) {
		t.Fatalf("GetObject after failed commit = (%+v), want old content and size", got)
	}
	if entries, err := os.ReadDir(filepath.Join(svc.objectDir, "assets")); err == nil {
		if len(entries) != 1 || entries[0].Name() != oldMeta.File {
			var names []string
			for _, entry := range entries {
				names = append(names, entry.Name())
			}
			t.Errorf("leftover artifacts after failed commit: %v, want only %s", names, oldMeta.File)
		}
	} else {
		t.Fatalf("ReadDir(object bucket) error = %v", err)
	}
	if entries, err := os.ReadDir(metaBucketDir); err == nil {
		if len(entries) != 1 || entries[0].Name() != keyHash("k")+".json" {
			var names []string
			for _, entry := range entries {
				names = append(names, entry.Name())
			}
			t.Errorf("meta entries after failed commit: %v, want only %s.json", names, keyHash("k"))
		}
	} else {
		t.Fatalf("ReadDir(meta bucket) error = %v", err)
	}

	// Act: legacy metadata without File remains readable and GC-protected.
	if err := os.WriteFile(filepath.Join(svc.objectDir, "assets", keyHash("legacy.txt")), []byte("legacy"), 0o640); err != nil {
		t.Fatal(err)
	}
	legacyMeta, err := json.Marshal(objectMeta{
		Key: "legacy.txt", ContentType: "text/plain", ETag: `"legacy"`, Size: int64(len("legacy")),
		LastModified: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(svc.metaDir, "assets", keyHash("legacy.txt")+".json"), legacyMeta, 0o640); err != nil {
		t.Fatal(err)
	}
	legacy, err := svc.GetObject(ctx, connect.NewRequest(&v1.GetObjectRequest{Bucket: "assets", Key: "legacy.txt"}))
	if err != nil {
		t.Fatalf("legacy GetObject error = %v", err)
	}
	if string(legacy.Msg.GetContent()) != "legacy" {
		t.Fatalf("legacy GetObject = %q, want %q", legacy.Msg.GetContent(), "legacy")
	}
	if err := svc.GCOrphans(ctx); err != nil {
		t.Fatalf("GCOrphans(legacy) error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(svc.objectDir, "assets", keyHash("legacy.txt"))); err != nil {
		t.Fatalf("GCOrphans removed legacy object file: %v", err)
	}

	// Act: successful overwrite updates meta reference and removes old generation.
	if _, err := svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{
		Bucket: "assets", Key: "k", Content: []byte("replaced"), ContentType: "text/plain",
	})); err != nil {
		t.Fatalf("overwrite PutObject error = %v", err)
	}
	newMetaBytes, err := os.ReadFile(filepath.Join(svc.metaDir, "assets", keyHash("k")+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var newMeta objectMeta
	if err := json.Unmarshal(newMetaBytes, &newMeta); err != nil {
		t.Fatal(err)
	}
	if newMeta.File == "" || newMeta.File == oldMeta.File {
		t.Fatalf("overwrite meta file = %q, old = %q", newMeta.File, oldMeta.File)
	}
	if _, err := os.Stat(filepath.Join(svc.objectDir, "assets", newMeta.File)); err != nil {
		t.Fatalf("new generation file missing: %v", err)
	}
	if _, err := os.Stat(oldPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old generation file still exists after overwrite: %v", err)
	}
}

func TestQuotaDefaultValidationUpdated(t *testing.T) {
	// Arrange/Act
	svc := newHardenedService(t, &Options{DataDir: t.TempDir()})
	// Assert defaults are populated.
	if svc.bucketQuotaBytes != 2<<30 {
		t.Fatalf("default bucket quota = %d, want 2GiB", svc.bucketQuotaBytes)
	}
	if svc.totalQuotaBytes != 2<<30 {
		t.Fatalf("default total quota = %d, want 2GiB", svc.totalQuotaBytes)
	}
	if svc.maxObjectBytes != 512<<20 {
		t.Fatalf("default max object bytes = %d, want 512MiB", svc.maxObjectBytes)
	}
	if svc.maxSpoolBytes != 512<<20 {
		t.Fatalf("default max spool bytes = %d, want 512MiB", svc.maxSpoolBytes)
	}
	if svc.minFreeDiskBytes != 512<<20 {
		t.Fatalf("default min free disk bytes = %d, want 512MiB", svc.minFreeDiskBytes)
	}
}

func s3SpoolUsage(svc *Service) int64 {
	svc.spoolMu.Lock()
	defer svc.spoolMu.Unlock()
	return svc.spoolBytes
}

func s3TempUploads(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%s) error = %v", dir, err)
	}
	var leaked []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".upload-") {
			leaked = append(leaked, entry.Name())
		}
	}
	return leaked
}

type blockingUploadReader struct {
	first   []byte
	rest    []byte
	entered chan struct{}
	release chan struct{}
	state   int
}

func (r *blockingUploadReader) Read(p []byte) (int, error) {
	switch r.state {
	case 0:
		r.state = 1
		return copy(p, r.first), nil
	case 1:
		close(r.entered)
		<-r.release
		n := copy(p, r.rest)
		r.state = 2
		return n, nil
	default:
		return 0, io.EOF
	}
}

type partialErrReader struct {
	sent bool
}

func (r *partialErrReader) Read(p []byte) (int, error) {
	if !r.sent {
		r.sent = true
		return copy(p, "partial"), nil
	}
	return 0, errors.New("boom")
}

func TestSpoolCapacityDiskReserveAndCleanup(t *testing.T) {
	// Arrange
	clock := newS3Clock()
	svc := newHardenedService(t, &Options{
		Now: clock.Now, MaxObjectBytes: 1 << 20, MaxSpoolBytes: 100,
		Region: "ap-northeast-1", BaseURL: "http://example.test:9000",
	})
	ctx := s3Ctx(s3Admin())
	firstBody := append(bytes.Repeat([]byte("a"), 80), []byte("tail")...)

	// Act: first reservation is held; a concurrent spool over the global cap is rejected.
	entered := make(chan struct{})
	release := make(chan struct{})
	firstReq := httptest.NewRequest(http.MethodPut, "/s3/assets/held", &blockingUploadReader{
		first: bytes.Repeat([]byte("a"), 80), rest: []byte("tail"), entered: entered, release: release,
	})
	firstReq.ContentLength = int64(len(firstBody))
	testSignRequest(firstReq, clock.Now(), testSHA256Hex(firstBody))
	firstRec := httptest.NewRecorder()
	firstDone := make(chan struct{})
	go func() {
		svc.HTTPHandler().ServeHTTP(firstRec, firstReq)
		close(firstDone)
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("first PUT did not block in spool")
	}
	if got := s3SpoolUsage(svc); got != 80 {
		t.Fatalf("spool usage while blocked = %d, want 80", got)
	}
	if temp := s3TempUploads(t, svc.objectDir); len(temp) != 1 {
		t.Fatalf("spool temps while blocked = %v, want 1", temp)
	}
	overBody := bytes.Repeat([]byte("b"), 30)
	overReq := httptest.NewRequest(http.MethodPut, "/s3/assets/over", bytes.NewReader(overBody))
	overReq.ContentLength = int64(len(overBody))
	testSignRequest(overReq, clock.Now(), testSHA256Hex(overBody))
	overRec := httptest.NewRecorder()
	svc.HTTPHandler().ServeHTTP(overRec, overReq)
	if overRec.Code != http.StatusInsufficientStorage {
		t.Fatalf("over-cap PUT status = %d, want 507", overRec.Code)
	}
	if got := s3SpoolUsage(svc); got != 80 {
		t.Fatalf("spool usage after rejection = %d, want 80", got)
	}
	close(release)
	select {
	case <-firstDone:
	case <-time.After(2 * time.Second):
		t.Fatal("first PUT did not finish after release")
	}
	if firstRec.Code != http.StatusOK {
		t.Fatalf("first PUT status = %d body=%s, want 200", firstRec.Code, firstRec.Body.String())
	}
	if got := s3SpoolUsage(svc); got != 0 {
		t.Fatalf("spool usage after first PUT = %d, want 0", got)
	}
	if leaked := s3TempUploads(t, svc.objectDir); len(leaked) != 0 {
		t.Fatalf("spool temps after first PUT = %v, want none", leaked)
	}
	stored, err := svc.GetObject(ctx, connect.NewRequest(&v1.GetObjectRequest{Bucket: "assets", Key: "held"}))
	if err != nil {
		t.Fatalf("GetObject(held) error = %v", err)
	}
	if !bytes.Equal(stored.Msg.GetContent(), firstBody) {
		t.Fatalf("GetObject(held) = %q, want full body", stored.Msg.GetContent())
	}

	// Act: valid header-auth spool over the global cap returns 507 and cleans up.
	httpSvc := newHardenedService(t, &Options{
		Now: clock.Now, MaxObjectBytes: 100, MaxSpoolBytes: 8,
		Region: "ap-northeast-1", BaseURL: "http://example.test:9000",
	})
	capBody := []byte("123456789")
	req := httptest.NewRequest(http.MethodPut, "/s3/assets/cap", bytes.NewReader(capBody))
	req.ContentLength = int64(len(capBody))
	testSignRequest(req, clock.Now(), testSHA256Hex(capBody))
	rec := httptest.NewRecorder()
	httpSvc.HTTPHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusInsufficientStorage {
		t.Fatalf("HTTP spool cap status = %d, want 507", rec.Code)
	}
	if got := s3SpoolUsage(httpSvc); got != 0 {
		t.Fatalf("HTTP spool usage after failure = %d, want 0", got)
	}
	if leaked := s3TempUploads(t, httpSvc.objectDir); len(leaked) != 0 {
		t.Fatalf("HTTP leaked spool temps: %v", leaked)
	}

	// Act: free-space reserve rejects before creating a temp file.
	diskSvc := newHardenedService(t, &Options{
		Now: clock.Now, MinFreeDiskBytes: 1000, MaxObjectBytes: 1 << 20,
		Region: "ap-northeast-1", BaseURL: "http://example.test:9000",
	})
	diskSvc.freeSpace = func(string) (int64, error) { return 999, nil }
	lowBody := bytes.Repeat([]byte("x"), 10)
	lowReq := httptest.NewRequest(http.MethodPut, "/s3/assets/low", bytes.NewReader(lowBody))
	lowReq.ContentLength = int64(len(lowBody))
	testSignRequest(lowReq, clock.Now(), testSHA256Hex(lowBody))
	lowRec := httptest.NewRecorder()
	diskSvc.HTTPHandler().ServeHTTP(lowRec, lowReq)
	if lowRec.Code != http.StatusInsufficientStorage {
		t.Fatalf("low free space PUT status = %d, want 507", lowRec.Code)
	}
	if got := s3SpoolUsage(diskSvc); got != 0 {
		t.Fatalf("spool usage after low free space = %d, want 0", got)
	}
	if leaked := s3TempUploads(t, diskSvc.objectDir); len(leaked) != 0 {
		t.Fatalf("low free space leaked temps: %v", leaked)
	}
	if _, err := diskSvc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{Bucket: "assets", Key: "k", Content: []byte("v")})); connect.CodeOf(err) != connect.CodeResourceExhausted {
		t.Fatalf("PutObject with low free space error = %v, want ResourceExhausted", err)
	}

	// Act: free space falling below reserve mid-spool rejects and removes partial temp.
	var calls atomic.Int64
	diskSvc.freeSpace = func(string) (int64, error) {
		if calls.Add(1) <= 2 {
			return 1000 + 100000, nil
		}
		return 1000 + 10, nil
	}
	midBody := bytes.Repeat([]byte("y"), 70<<10)
	midReq := httptest.NewRequest(http.MethodPut, "/s3/assets/mid", bytes.NewReader(midBody))
	midReq.ContentLength = int64(len(midBody))
	testSignRequest(midReq, clock.Now(), testSHA256Hex(midBody))
	midRec := httptest.NewRecorder()
	diskSvc.HTTPHandler().ServeHTTP(midRec, midReq)
	if midRec.Code != http.StatusInsufficientStorage {
		t.Fatalf("mid-spool low free space status = %d, want 507", midRec.Code)
	}
	if got := s3SpoolUsage(diskSvc); got != 0 {
		t.Fatalf("spool usage after mid-spool failure = %d, want 0", got)
	}
	if leaked := s3TempUploads(t, diskSvc.objectDir); len(leaked) != 0 {
		t.Fatalf("mid-spool failure leaked temps: %v", leaked)
	}

	// Act: reader error mid-spool removes partial temp and releases reservation.
	diskSvc.freeSpace = func(string) (int64, error) { return 1 << 40, nil }
	errReq := httptest.NewRequest(http.MethodPut, "/s3/assets/err", &partialErrReader{})
	errReq.ContentLength = -1
	testSignRequest(errReq, clock.Now(), "UNSIGNED-PAYLOAD")
	errRec := httptest.NewRecorder()
	diskSvc.HTTPHandler().ServeHTTP(errRec, errReq)
	if errRec.Code != http.StatusBadRequest {
		t.Fatalf("partial reader error status = %d, want 400", errRec.Code)
	}
	if got := s3SpoolUsage(diskSvc); got != 0 {
		t.Fatalf("spool usage after reader error = %d, want 0", got)
	}
	if leaked := s3TempUploads(t, diskSvc.objectDir); len(leaked) != 0 {
		t.Fatalf("reader error leaked temps: %v", leaked)
	}
}

func TestTotalQuotaAcrossBuckets(t *testing.T) {
	// Arrange
	clock := newS3Clock()
	svc := newHardenedService(t, &Options{
		Now: clock.Now, BucketQuotaBytes: 100, TotalQuotaBytes: 10,
	})
	ctx := s3Ctx(s3Admin())

	// Act/Assert: total quota accounts across buckets and overwrites replace correctly.
	if _, err := svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{Bucket: "assets", Key: "a", Content: []byte("123456")})); err != nil {
		t.Fatalf("PutObject(assets/a) error = %v", err)
	}
	if _, err := svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{Bucket: "backup", Key: "b", Content: []byte("12345")})); connect.CodeOf(err) != connect.CodeResourceExhausted {
		t.Fatalf("PutObject(backup/b over total) error = %v, want ResourceExhausted", err)
	}
	if _, err := svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{Bucket: "backup", Key: "b", Content: []byte("1234")})); err != nil {
		t.Fatalf("PutObject(backup/b) error = %v", err)
	}
	if _, err := svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{Bucket: "assets", Key: "a", Content: []byte("1234567")})); connect.CodeOf(err) != connect.CodeResourceExhausted {
		t.Fatalf("overwrite assets/a over total error = %v, want ResourceExhausted", err)
	}
	if _, err := svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{Bucket: "assets", Key: "a", Content: []byte("12345")})); err != nil {
		t.Fatalf("overwrite assets/a smaller error = %v", err)
	}
	if _, err := svc.DeleteObject(ctx, connect.NewRequest(&v1.DeleteObjectRequest{Bucket: "backup", Key: "b"})); err != nil {
		t.Fatalf("DeleteObject(backup/b) error = %v", err)
	}
	if _, err := svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{Bucket: "backup", Key: "c", Content: []byte("12345")})); err != nil {
		t.Fatalf("PutObject(backup/c after delete) error = %v", err)
	}
}

func TestHTTPListMaxKeysZero(t *testing.T) {
	// Arrange
	clock := newS3Clock()
	svc, server := newSignedTestServer(t, clock)
	ctx := s3Ctx(s3Admin())
	for _, key := range []string{"a", "b"} {
		if _, err := svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{Bucket: "assets", Key: key, Content: []byte("x")})); err != nil {
			t.Fatalf("PutObject(%s) error = %v", key, err)
		}
	}

	// Act: HTTP explicit max-keys=0 returns an empty non-truncated page.
	req, _ := http.NewRequest(http.MethodGet, server.URL+"/s3/assets?list-type=2&max-keys=0", http.NoBody)
	testSignRequest(req, clock.Now(), "")
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatalf("HTTP max-keys=0 error = %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Fatalf("HTTP max-keys=0 status = %d, want 200", resp.StatusCode)
	}
	var parsed struct {
		KeyCount              int    `xml:"KeyCount"`
		MaxKeys               int    `xml:"MaxKeys"`
		IsTruncated           bool   `xml:"IsTruncated"`
		NextContinuationToken string `xml:"NextContinuationToken"`
		Contents              []struct {
			Key string `xml:"Key"`
		} `xml:"Contents"`
	}
	if err := xml.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		resp.Body.Close()
		t.Fatalf("decode max-keys=0 XML: %v", err)
	}
	resp.Body.Close()
	if parsed.KeyCount != 0 || parsed.MaxKeys != 0 || parsed.IsTruncated || parsed.NextContinuationToken != "" || len(parsed.Contents) != 0 {
		t.Fatalf("max-keys=0 result = %+v, want empty non-truncated page", parsed)
	}

	// Act: Connect max_keys=0 keeps proto default behavior of 1000.
	connectResp, err := svc.ListObjects(ctx, connect.NewRequest(&v1.ListObjectsRequest{Bucket: "assets", MaxKeys: 0}))
	if err != nil {
		t.Fatalf("Connect ListObjects(max_keys=0) error = %v", err)
	}
	if len(connectResp.Msg.GetObjects()) != 2 || connectResp.Msg.GetIsTruncated() {
		t.Fatalf("Connect max_keys=0 result = %+v, want both objects", connectResp.Msg)
	}
}

func TestGCOrphansReleasesLockAndSkipsCorruptBuckets(t *testing.T) {
	// Arrange: GCOrphans should not hold the write lock while removing files.
	clock := newS3Clock()
	svc := newHardenedService(t, &Options{Now: clock.Now})
	ctx := s3Ctx(s3Admin())
	if _, err := svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{Bucket: "assets", Key: "keep", Content: []byte("old")})); err != nil {
		t.Fatalf("PutObject(keep) error = %v", err)
	}
	const orphanCount = 16000
	for i := range orphanCount {
		orphanPath := filepath.Join(svc.objectDir, "assets", fmt.Sprintf("orphan-%05d", i))
		if err := os.WriteFile(orphanPath, []byte("orphan"), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	objectBucketDir := filepath.Join(svc.objectDir, "assets")
	gcDone := make(chan error, 1)
	go func() { gcDone <- svc.GCOrphans(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		entries, err := os.ReadDir(objectBucketDir)
		if err != nil {
			t.Fatalf("ReadDir during GCOrphans error = %v", err)
		}
		if len(entries) <= orphanCount/2 {
			break
		}
		select {
		case err := <-gcDone:
			t.Fatalf("GCOrphans finished before concurrent PutObject could start (err %v)", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for GCOrphans to start removing orphans")
		}
		runtime.Gosched()
	}
	putDone := make(chan error, 1)
	go func() {
		_, err := svc.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{Bucket: "assets", Key: "new", Content: []byte("new")}))
		putDone <- err
	}()
	select {
	case err := <-putDone:
		if err != nil {
			t.Fatalf("concurrent PutObject during GC error = %v", err)
		}
	case err := <-gcDone:
		t.Fatalf("GCOrphans finished before concurrent PutObject (gc err %v)", err)
	case <-time.After(5 * time.Second):
		t.Fatal("PutObject blocked while GCOrphans was removing files")
	}
	select {
	case err := <-gcDone:
		if err != nil {
			t.Fatalf("GCOrphans() error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for GCOrphans to finish")
	}
	entries, err := os.ReadDir(filepath.Join(svc.objectDir, "assets"))
	if err != nil {
		t.Fatalf("ReadDir(object bucket) error = %v", err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "orphan-") {
			t.Fatalf("orphan file still exists after GC: %s", entry.Name())
		}
	}
	keepObj, err := svc.GetObject(ctx, connect.NewRequest(&v1.GetObjectRequest{Bucket: "assets", Key: "keep"}))
	if err != nil {
		t.Fatalf("GetObject(keep) after GC error = %v", err)
	}
	if string(keepObj.Msg.GetContent()) != "old" {
		t.Fatalf("GetObject(keep) after GC = %q, want old", keepObj.Msg.GetContent())
	}
	newObj, err := svc.GetObject(ctx, connect.NewRequest(&v1.GetObjectRequest{Bucket: "assets", Key: "new"}))
	if err != nil {
		t.Fatalf("GetObject(new) after GC error = %v", err)
	}
	if string(newObj.Msg.GetContent()) != "new" {
		t.Fatalf("GetObject(new) after GC = %q, want new", newObj.Msg.GetContent())
	}

	// Arrange/Act: corrupt metadata must not break listing or cause GC data loss.
	svc2 := newHardenedService(t, &Options{Now: clock.Now})
	if _, err := svc2.PutObject(ctx, connect.NewRequest(&v1.PutObjectRequest{Bucket: "assets", Key: "valid", Content: []byte("valid")})); err != nil {
		t.Fatalf("PutObject(valid) error = %v", err)
	}
	corruptPath := filepath.Join(svc2.metaDir, "assets", "corrupt.json")
	if err := os.WriteFile(corruptPath, []byte("{not-json"), 0o640); err != nil {
		t.Fatal(err)
	}
	listed, err := svc2.ListObjects(ctx, connect.NewRequest(&v1.ListObjectsRequest{Bucket: "assets"}))
	if err != nil {
		t.Fatalf("ListObjects with corrupt meta error = %v", err)
	}
	if len(listed.Msg.GetObjects()) != 1 || listed.Msg.GetObjects()[0].GetKey() != "valid" {
		t.Fatalf("ListObjects with corrupt meta = %+v, want only valid", listed.Msg.GetObjects())
	}
	if _, err := svc2.ListBuckets(ctx, connect.NewRequest(&v1.ListBucketsRequest{})); err != nil {
		t.Fatalf("ListBuckets with corrupt meta error = %v", err)
	}
	if err := svc2.GCOrphans(ctx); err != nil {
		t.Fatalf("GCOrphans with corrupt meta error = %v", err)
	}
	validMetaBytes, err := os.ReadFile(filepath.Join(svc2.metaDir, "assets", keyHash("valid")+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var validMeta objectMeta
	if err := json.Unmarshal(validMetaBytes, &validMeta); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(svc2.objectDir, "assets", validMeta.File)); err != nil {
		t.Fatalf("GCOrphans deleted valid object while bucket had corrupt meta: %v", err)
	}
}
