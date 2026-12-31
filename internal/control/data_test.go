package control

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	motherbasev1 "github.com/tai-kun/motherbase/gen/go/motherbase/v1"
	"github.com/tai-kun/motherbase/internal/runtime/protocol"
)

func writeHostProc(t *testing.T, dir string) {
	t.Helper()
	files := map[string]string{
		"stat":    "cpu  100 0 50 850 0 0 0 0 0 0\ncpu0 50 0 25 425 0 0 0 0 0 0\n",
		"meminfo": "MemTotal:       1000 kB\nMemFree:         100 kB\nMemAvailable:    400 kB\nBuffers:          50 kB\nCached:          150 kB\n",
		"loadavg": "0.50 0.25 0.10 1/100 1234\n",
		"uptime":  "3600.75 7200.00\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatalf("write proc %s: %v", name, err)
		}
	}
}

func TestDataServicesHostMetricsAndLogStreaming(t *testing.T) {
	procDir := t.TempDir()
	writeHostProc(t, procDir)
	env := newTestEnv(t, func(o *Options) {
		o.HostProcRoot = procDir
	})
	env.setupAdmin()
	ctx := context.Background()
	const servicesYAML = `project:
  name: demo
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
workloads:
  worker:
    runtime: go-pod
    artifact: dist/worker
    visibility: public
`
	env.mustPush(servicesYAML, nil)

	if _, err := env.admin.sqlite.Exec(ctx, connect.NewRequest(&motherbasev1.ExecRequest{
		Database: "main",
		Sql:      "CREATE TABLE items (id INTEGER PRIMARY KEY, title TEXT)",
	})); err != nil {
		t.Fatalf("Exec(CREATE) error = %v", err)
	}
	if _, err := env.admin.sqlite.Exec(ctx, connect.NewRequest(&motherbasev1.ExecRequest{
		Database: "main",
		Sql:      "INSERT INTO items (title) VALUES ('first')",
	})); err != nil {
		t.Fatalf("Exec(INSERT) error = %v", err)
	}
	query, err := env.admin.sqlite.Query(ctx, connect.NewRequest(&motherbasev1.QueryRequest{
		Database: "main",
		Sql:      "SELECT id, title FROM items ORDER BY id",
	}))
	if err != nil {
		t.Fatalf("Query() error = %v", err)
	}
	result := query.Msg.GetResult()
	if result.GetRowCount() != 1 || len(result.GetColumns()) != 2 ||
		len(result.GetRowsJson()) != 1 || result.GetRowsJson()[0] != `[1,"first"]` {
		t.Fatalf("Query() result = %+v", result)
	}
	tables, err := env.admin.sqlite.ListTables(ctx, connect.NewRequest(&motherbasev1.ListTablesRequest{Database: "main"}))
	if err != nil {
		t.Fatalf("ListTables() error = %v", err)
	}
	if len(tables.Msg.GetTables()) != 1 || tables.Msg.GetTables()[0].GetName() != "items" {
		t.Fatalf("ListTables() = %+v", tables.Msg.GetTables())
	}
	dbs, err := env.admin.sqlite.ListDatabases(ctx, connect.NewRequest(&motherbasev1.ListDatabasesRequest{}))
	if err != nil {
		t.Fatalf("ListDatabases() error = %v", err)
	}
	if len(dbs.Msg.GetDatabases()) != 1 || dbs.Msg.GetDatabases()[0].GetName() != "main" ||
		dbs.Msg.GetDatabases()[0].GetPath() == "" || len(dbs.Msg.GetDatabases()[0].GetExtensions()) != 2 {
		t.Fatalf("ListDatabases() = %+v", dbs.Msg.GetDatabases())
	}
	_, err = env.admin.sqlite.Query(ctx, connect.NewRequest(&motherbasev1.QueryRequest{Database: "missing", Sql: "SELECT 1"}))
	requireConnectCode(t, err, connect.CodeNotFound)
	_, err = env.admin.sqlite.Query(ctx, connect.NewRequest(&motherbasev1.QueryRequest{Database: "main", Sql: "DELETE FROM items"}))
	requireConnectCode(t, err, connect.CodeInvalidArgument)

	if _, err := env.admin.kv.Set(ctx, connect.NewRequest(&motherbasev1.KVSetRequest{
		Namespace: "cache",
		Key:       "key",
		Value:     []byte("value-one"),
	})); err != nil {
		t.Fatalf("KV Set() error = %v", err)
	}
	getKV, err := env.admin.kv.Get(ctx, connect.NewRequest(&motherbasev1.KVGetRequest{Namespace: "cache", Key: "key"}))
	if err != nil || !getKV.Msg.GetFound() || string(getKV.Msg.GetValue()) != "value-one" || getKV.Msg.GetExpiresAt() != "" {
		t.Fatalf("KV Get() = %+v err=%v", getKV, err)
	}
	ttlSet, err := env.admin.kv.Set(ctx, connect.NewRequest(&motherbasev1.KVSetRequest{
		Namespace:  "cache",
		Key:        "ttl-key",
		Value:      []byte("ttl-value"),
		TtlSeconds: 60,
	}))
	if err != nil || ttlSet.Msg.GetExpiresAt() == "" {
		t.Fatalf("KV Set(ttl) = %+v err=%v", ttlSet, err)
	}
	if _, parseErr := time.Parse(time.RFC3339Nano, ttlSet.Msg.GetExpiresAt()); parseErr != nil {
		t.Fatalf("KV expires_at = %q: %v", ttlSet.Msg.GetExpiresAt(), parseErr)
	}
	env.clock.Advance(30 * time.Second)
	getTTL, err := env.admin.kv.Get(ctx, connect.NewRequest(&motherbasev1.KVGetRequest{Namespace: "cache", Key: "ttl-key"}))
	if err != nil || !getTTL.Msg.GetFound() {
		t.Fatalf("KV Get(ttl, live) = %+v err=%v", getTTL, err)
	}
	env.clock.Advance(31 * time.Second)
	getExpired, err := env.admin.kv.Get(ctx, connect.NewRequest(&motherbasev1.KVGetRequest{Namespace: "cache", Key: "ttl-key"}))
	if err != nil || getExpired.Msg.GetFound() {
		t.Fatalf("KV Get(ttl, expired) = %+v err=%v", getExpired, err)
	}
	lease1, err := env.admin.kv.LeaseAcquire(ctx, connect.NewRequest(&motherbasev1.LeaseAcquireRequest{
		Namespace:  "cache",
		Name:       "lock",
		Holder:     "holder-a",
		TtlSeconds: 30,
	}))
	if err != nil || !lease1.Msg.GetAcquired() || lease1.Msg.GetLeaseId() == "" || lease1.Msg.GetFencingToken() != 1 {
		t.Fatalf("LeaseAcquire(first) = %+v err=%v", lease1, err)
	}
	lease2, err := env.admin.kv.LeaseAcquire(ctx, connect.NewRequest(&motherbasev1.LeaseAcquireRequest{
		Namespace:  "cache",
		Name:       "lock",
		Holder:     "holder-b",
		TtlSeconds: 30,
	}))
	if err != nil || lease2.Msg.GetAcquired() {
		t.Fatalf("LeaseAcquire(second) = %+v err=%v", lease2, err)
	}
	renewWrong, err := env.admin.kv.LeaseRenew(ctx, connect.NewRequest(&motherbasev1.LeaseRenewRequest{
		Namespace:  "cache",
		Name:       "lock",
		LeaseId:    "wrong",
		TtlSeconds: 30,
	}))
	if err != nil || renewWrong.Msg.GetRenewed() {
		t.Fatalf("LeaseRenew(wrong) = %+v err=%v", renewWrong, err)
	}
	renew, err := env.admin.kv.LeaseRenew(ctx, connect.NewRequest(&motherbasev1.LeaseRenewRequest{
		Namespace:  "cache",
		Name:       "lock",
		LeaseId:    lease1.Msg.GetLeaseId(),
		TtlSeconds: 30,
	}))
	if err != nil || !renew.Msg.GetRenewed() || renew.Msg.GetExpiresAt() == "" {
		t.Fatalf("LeaseRenew() = %+v err=%v", renew, err)
	}
	release, err := env.admin.kv.LeaseRelease(ctx, connect.NewRequest(&motherbasev1.LeaseReleaseRequest{
		Namespace: "cache",
		Name:      "lock",
		LeaseId:   lease1.Msg.GetLeaseId(),
	}))
	if err != nil || !release.Msg.GetReleased() {
		t.Fatalf("LeaseRelease() = %+v err=%v", release, err)
	}
	deleted, err := env.admin.kv.Delete(ctx, connect.NewRequest(&motherbasev1.KVDeleteRequest{Namespace: "cache", Key: "key"}))
	if err != nil || !deleted.Msg.GetDeleted() {
		t.Fatalf("KV Delete() = %+v err=%v", deleted, err)
	}
	_, err = env.admin.kv.Get(ctx, connect.NewRequest(&motherbasev1.KVGetRequest{Namespace: "missing", Key: "key"}))
	requireConnectCode(t, err, connect.CodeNotFound)

	buckets, err := env.admin.s3.ListBuckets(ctx, connect.NewRequest(&motherbasev1.ListBucketsRequest{}))
	if err != nil || len(buckets.Msg.GetBuckets()) != 1 || buckets.Msg.GetBuckets()[0].GetName() != "assets" {
		t.Fatalf("ListBuckets() = %+v err=%v", buckets, err)
	}
	put, err := env.admin.s3.PutObject(ctx, connect.NewRequest(&motherbasev1.PutObjectRequest{
		Bucket:      "assets",
		Key:         "hello.txt",
		Content:     []byte("hello s3"),
		ContentType: "text/plain",
	}))
	if err != nil || put.Msg.GetObject().GetSizeBytes() != int64(len("hello s3")) {
		t.Fatalf("PutObject() = %+v err=%v", put, err)
	}
	getObj, err := env.admin.s3.GetObject(ctx, connect.NewRequest(&motherbasev1.GetObjectRequest{Bucket: "assets", Key: "hello.txt"}))
	if err != nil || string(getObj.Msg.GetContent()) != "hello s3" || getObj.Msg.GetObject().GetContentType() != "text/plain" {
		t.Fatalf("GetObject() = %+v err=%v", getObj, err)
	}
	signed, err := env.admin.s3.CreateSignedURL(ctx, connect.NewRequest(&motherbasev1.CreateSignedURLRequest{
		Bucket:         "assets",
		Key:            "hello.txt",
		Method:         "GET",
		ExpiresSeconds: 300,
	}))
	if err != nil {
		t.Fatalf("CreateSignedURL() error = %v", err)
	}
	signedURL := signed.Msg.GetUrl()
	if !strings.HasPrefix(signedURL, env.baseURL+"/s3/assets/hello.txt?") {
		t.Fatalf("signed URL = %q, want prefix %q", signedURL, env.baseURL+"/s3/assets/hello.txt?")
	}
	status, headers, body := rawRequest(t, http.MethodGet, signedURL, nil, nil)
	if status != http.StatusOK || string(body) != "hello s3" || headers.Get("ETag") == "" {
		t.Fatalf("signed GET = %d body=%q headers=%v", status, body, headers)
	}

	viewerResp, err := env.admin.auth.CreateAPIToken(ctx, connect.NewRequest(&motherbasev1.CreateAPITokenRequest{
		Name: "viewer-token",
		Role: motherbasev1.Role_ROLE_VIEWER,
	}))
	if err != nil {
		t.Fatalf("CreateAPIToken(viewer) error = %v", err)
	}
	viewer := env.clients(viewerResp.Msg.GetSecret())
	if _, err := env.admin.kv.Set(ctx, connect.NewRequest(&motherbasev1.KVSetRequest{
		Namespace: "cache",
		Key:       "viewer-key",
		Value:     []byte("viewable"),
	})); err != nil {
		t.Fatalf("admin KV Set(viewer-key) error = %v", err)
	}
	viewerGet, err := viewer.kv.Get(ctx, connect.NewRequest(&motherbasev1.KVGetRequest{Namespace: "cache", Key: "viewer-key"}))
	if err != nil || !viewerGet.Msg.GetFound() || string(viewerGet.Msg.GetValue()) != "viewable" {
		t.Fatalf("viewer KV Get() = %+v err=%v", viewerGet, err)
	}
	_, err = viewer.kv.Set(ctx, connect.NewRequest(&motherbasev1.KVSetRequest{
		Namespace: "cache",
		Key:       "readonly",
		Value:     []byte("x"),
	}))
	requireConnectCode(t, err, connect.CodePermissionDenied)
	_, err = viewer.s3.PutObject(ctx, connect.NewRequest(&motherbasev1.PutObjectRequest{
		Bucket:  "assets",
		Key:     "denied.txt",
		Content: []byte("no"),
	}))
	requireConnectCode(t, err, connect.CodePermissionDenied)
	_, err = viewer.sqlite.Exec(ctx, connect.NewRequest(&motherbasev1.ExecRequest{
		Database: "main",
		Sql:      "INSERT INTO items (title) VALUES ('denied')",
	}))
	requireConnectCode(t, err, connect.CodePermissionDenied)

	metricsResp, err := env.admin.host.GetHostMetrics(ctx, connect.NewRequest(&motherbasev1.GetHostMetricsRequest{}))
	if err != nil {
		t.Fatalf("GetHostMetrics() error = %v", err)
	}
	metrics := metricsResp.Msg.GetMetrics()
	if metrics.GetCpuCount() < 1 || metrics.GetMemoryTotalBytes() != 1000*1024 ||
		metrics.GetMemoryUsedBytes() != 600*1024 || metrics.GetLoad1() != 0.5 ||
		metrics.GetLoad5() != 0.25 || metrics.GetLoad15() != 0.1 ||
		metrics.GetUptimeSeconds() != 3600 || metrics.GetHostname() == "" ||
		metrics.GetDiskTotalBytes() == 0 ||
		metrics.GetCollectedAt() != env.clock.Now().UTC().Format(time.RFC3339Nano) {
		t.Fatalf("host metrics = %+v", metrics)
	}
	viewerMetrics, err := viewer.host.GetHostMetrics(ctx, connect.NewRequest(&motherbasev1.GetHostMetricsRequest{}))
	if err != nil || viewerMetrics.Msg.GetMetrics().GetHostname() == "" {
		t.Fatalf("viewer GetHostMetrics() = %+v err=%v", viewerMetrics, err)
	}
	_, err = env.clients("").host.GetHostMetrics(ctx, connect.NewRequest(&motherbasev1.GetHostMetricsRequest{}))
	requireConnectCode(t, err, connect.CodeUnauthenticated)

	listResp, err := env.admin.logs.ListLogs(ctx, connect.NewRequest(&motherbasev1.ListLogsRequest{Limit: 1000}))
	if err != nil {
		t.Fatalf("ListLogs() error = %v", err)
	}
	lastID := int64(0)
	for _, entry := range listResp.Msg.GetEntries() {
		if entry.GetId() > lastID {
			lastID = entry.GetId()
		}
	}
	watchCtx, cancelWatch := context.WithCancel(ctx)
	defer cancelWatch()
	type receiveResult struct {
		entry *motherbasev1.LogEntry
		err   error
	}
	received := make(chan receiveResult, 1)
	go func() {
		stream, watchErr := env.admin.logs.WatchLogs(watchCtx, connect.NewRequest(&motherbasev1.WatchLogsRequest{
			AfterId:  lastID,
			Workload: "worker",
		}))
		if watchErr != nil {
			received <- receiveResult{err: watchErr}
			return
		}
		if stream.Receive() {
			entry := stream.Msg()
			_ = stream.Close()
			received <- receiveResult{entry: entry}
			return
		}
		watchErr = stream.Err()
		_ = stream.Close()
		received <- receiveResult{err: watchErr}
	}()
	workerToken := WorkloadBootstrapToken(env.opts.InternalSecret, "worker")
	liveBatch := protocol.LogBatch{
		Workload: "worker",
		Entries: []protocol.LogLine{
			{Message: "live stream acceptance", Stream: "stdout"},
		},
	}
	livePayload, err := json.Marshal(liveBatch)
	if err != nil {
		t.Fatalf("marshal live log batch error = %v", err)
	}
	status, _, body = rawRequest(t, http.MethodPost, env.baseURL+protocol.LogsPath, livePayload, map[string]string{
		protocol.WorkloadTokenHeader: workerToken,
	})
	if status != http.StatusNoContent || len(body) != 0 {
		t.Fatalf("live runtime logs status = %d body=%s", status, body)
	}
	select {
	case result := <-received:
		if result.err != nil {
			t.Fatalf("WatchLogs receive error = %v", result.err)
		}
		entry := result.entry
		if entry.GetId() <= lastID || entry.GetWorkload() != "worker" ||
			entry.GetLevel() != "INFO" || entry.GetSource() != "workload" ||
			entry.GetMessage() != "live stream acceptance" {
			t.Fatalf("WatchLogs live entry = %+v, want id > %d", entry, lastID)
		}
	case <-time.After(5 * time.Second):
		cancelWatch()
		select {
		case <-received:
		case <-time.After(time.Second):
			t.Fatal("WatchLogs goroutine did not exit after cancellation")
		}
		t.Fatal("WatchLogs did not receive the live log entry within timeout")
	}
	cancelWatch()
}
