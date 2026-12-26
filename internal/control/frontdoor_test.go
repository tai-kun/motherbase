package control

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	motherbasev1 "github.com/tai-kun/motherbase/gen/go/motherbase/v1"
	"github.com/tai-kun/motherbase/internal/runtime/protocol"
)

func TestControlFrontdoorArtifactFetchAndRuntimeFields(t *testing.T) {
	// Arrange
	env := newTestEnv(t)
	env.setupAdmin()
	workerContent := []byte("console.log('worker-artifact')")
	podContent := []byte("console.log('pod-artifact')")
	workerArtifact, err := env.upload(env.admin, "worker", "worker.js", "text/javascript", workerContent)
	if err != nil {
		t.Fatalf("upload worker error = %v", err)
	}
	podArtifact, err := env.upload(env.admin, "podworker", "podworker.js", "text/javascript", podContent)
	if err != nil {
		t.Fatalf("upload podworker error = %v", err)
	}
	if _, err := env.push(env.admin, `project:
  name: frontdoor
  env: prod
gateway:
  rate_limit:
    enabled: false
workloads:
  worker:
    runtime: js-isolate
    artifact: dist/worker.js
    visibility: public
  podworker:
    runtime: go-pod
    artifact: dist/podworker.js
    visibility: public
`, map[string]string{
		"worker":    workerArtifact.GetDigest(),
		"podworker": podArtifact.GetDigest(),
	}, 0, false); err != nil {
		t.Fatalf("PushConfig() error = %v", err)
	}

	// Act isolate config
	status, headers, body := rawRequest(t, http.MethodGet, env.baseURL+protocol.IsolateConfigPath("worker"), nil, map[string]string{
		protocol.InternalSecretHeader: env.opts.InternalSecret,
	})
	if status != http.StatusOK {
		t.Fatalf("isolate config status = %d body=%s", status, body)
	}
	if headers.Get("Cache-Control") != "no-store" {
		t.Fatalf("isolate config Cache-Control = %q, want no-store", headers.Get("Cache-Control"))
	}
	var isolateCfg protocol.IsolateRuntimeConfig
	if err := json.Unmarshal(body, &isolateCfg); err != nil {
		t.Fatalf("decode isolate config: %v", err)
	}
	wantWorkerFetch := "/internal/runtime/artifact/worker?digest=" + workerArtifact.GetDigest()
	if isolateCfg.ArtifactFetchPath != wantWorkerFetch || isolateCfg.ArtifactSizeBytes != int64(len(workerContent)) {
		t.Fatalf("isolate artifact fetch fields = path %q size %d", isolateCfg.ArtifactFetchPath, isolateCfg.ArtifactSizeBytes)
	}

	// Act pod bootstrap and refresh
	workerPodToken := WorkloadBootstrapToken(env.opts.InternalSecret, "podworker")
	status, headers, body = rawRequest(t, http.MethodGet, env.baseURL+protocol.PodBootstrapPath("podworker"), nil, map[string]string{
		protocol.WorkloadTokenHeader: workerPodToken,
	})
	if status != http.StatusOK {
		t.Fatalf("pod bootstrap status = %d body=%s", status, body)
	}
	if headers.Get("Cache-Control") != "no-store" {
		t.Fatalf("pod bootstrap Cache-Control = %q, want no-store", headers.Get("Cache-Control"))
	}
	var bootstrap protocol.PodBootstrap
	if err := json.Unmarshal(body, &bootstrap); err != nil {
		t.Fatalf("decode pod bootstrap: %v", err)
	}
	wantPodFetch := "/internal/runtime/artifact/podworker?digest=" + podArtifact.GetDigest()
	if bootstrap.ArtifactFetchPath != wantPodFetch || bootstrap.ArtifactSizeBytes != int64(len(podContent)) {
		t.Fatalf("pod bootstrap artifact fetch fields = path %q size %d", bootstrap.ArtifactFetchPath, bootstrap.ArtifactSizeBytes)
	}
	status, headers, body = rawRequest(t, http.MethodPost, env.baseURL+protocol.PodRefreshPath("podworker"), nil, map[string]string{
		protocol.WorkloadTokenHeader: workerPodToken,
	})
	if status != http.StatusOK {
		t.Fatalf("pod refresh status = %d body=%s", status, body)
	}
	if headers.Get("Cache-Control") != "no-store" {
		t.Fatalf("pod refresh Cache-Control = %q, want no-store", headers.Get("Cache-Control"))
	}

	// Act artifact fetch with internal secret
	status, headers, body = rawRequest(t, http.MethodGet, env.baseURL+wantWorkerFetch, nil, map[string]string{
		protocol.InternalSecretHeader: env.opts.InternalSecret,
	})
	if status != http.StatusOK || !bytes.Equal(body, workerContent) {
		t.Fatalf("artifact fetch secret = %d %q", status, body)
	}
	if headers.Get("Content-Length") != strconv.Itoa(len(workerContent)) ||
		headers.Get(protocol.ArtifactDigestHeader) != workerArtifact.GetDigest() ||
		headers.Get("Cache-Control") != "no-store" {
		t.Fatalf("artifact fetch headers = %v", headers)
	}

	// Act artifact fetch with workload token
	workerToken := WorkloadBootstrapToken(env.opts.InternalSecret, "worker")
	status, _, body = rawRequest(t, http.MethodGet, env.baseURL+wantWorkerFetch, nil, map[string]string{
		protocol.WorkloadTokenHeader: workerToken,
	})
	if status != http.StatusOK || !bytes.Equal(body, workerContent) {
		t.Fatalf("artifact fetch workload token = %d %q", status, body)
	}
	status, _, body = rawRequest(t, http.MethodGet, env.baseURL+wantPodFetch, nil, map[string]string{
		protocol.WorkloadTokenHeader: workerPodToken,
	})
	if status != http.StatusOK || !bytes.Equal(body, podContent) {
		t.Fatalf("pod artifact fetch workload token = %d %q", status, body)
	}

	// Assert authentication and validation failures
	status, _, _ = rawRequest(t, http.MethodGet, env.baseURL+wantWorkerFetch, nil, nil)
	if status != http.StatusUnauthorized {
		t.Fatalf("artifact fetch missing auth status = %d, want 401", status)
	}
	status, _, _ = rawRequest(t, http.MethodGet, env.baseURL+wantWorkerFetch, nil, map[string]string{
		protocol.InternalSecretHeader: "wrong-secret",
	})
	if status != http.StatusUnauthorized {
		t.Fatalf("artifact fetch wrong secret status = %d, want 401", status)
	}
	status, _, _ = rawRequest(t, http.MethodGet, env.baseURL+wantWorkerFetch, nil, map[string]string{
		protocol.WorkloadTokenHeader: "wrong-workload-token",
	})
	if status != http.StatusUnauthorized {
		t.Fatalf("artifact fetch wrong workload token status = %d, want 401", status)
	}
	status, _, _ = rawRequest(t, http.MethodGet, env.baseURL+"/internal/runtime/artifact/worker?digest="+strings.Repeat("0", 64), nil, map[string]string{
		protocol.InternalSecretHeader: env.opts.InternalSecret,
	})
	if status != http.StatusConflict {
		t.Fatalf("artifact fetch digest mismatch status = %d, want 409", status)
	}
	status, _, _ = rawRequest(t, http.MethodGet, env.baseURL+"/internal/runtime/artifact/worker", nil, map[string]string{
		protocol.InternalSecretHeader: env.opts.InternalSecret,
	})
	if status != http.StatusConflict {
		t.Fatalf("artifact fetch missing digest status = %d, want 409", status)
	}
	status, _, _ = rawRequest(t, http.MethodGet, env.baseURL+"/internal/runtime/artifact/missing?digest=abc", nil, map[string]string{
		protocol.InternalSecretHeader: env.opts.InternalSecret,
	})
	if status != http.StatusNotFound {
		t.Fatalf("artifact fetch unknown workload status = %d, want 404", status)
	}
	status, _, _ = rawRequest(t, http.MethodPost, env.baseURL+wantWorkerFetch, nil, map[string]string{
		protocol.InternalSecretHeader: env.opts.InternalSecret,
	})
	if status != http.StatusMethodNotAllowed {
		t.Fatalf("artifact fetch POST status = %d, want 405", status)
	}

	// Act runtime logs no-store and timestamp validation
	logBody, err := json.Marshal(protocol.LogBatch{
		Workload: "worker",
		Entries: []protocol.LogLine{
			{Timestamp: "not-a-timestamp", Stream: "stdout", Message: "first"},
			{Timestamp: "2026-01-02T03:04:06.123456789Z", Stream: "stderr", Message: "second"},
		},
	})
	if err != nil {
		t.Fatalf("marshal log batch: %v", err)
	}
	status, headers, body = rawRequest(t, http.MethodPost, env.baseURL+protocol.LogsPath, logBody, map[string]string{
		protocol.WorkloadTokenHeader: workerToken,
	})
	if status != http.StatusNoContent || len(body) != 0 {
		t.Fatalf("runtime logs status = %d body=%s", status, body)
	}
	if headers.Get("Cache-Control") != "no-store" {
		t.Fatalf("runtime logs Cache-Control = %q, want no-store", headers.Get("Cache-Control"))
	}
	logsResp, err := env.admin.logs.ListLogs(context.Background(), connect.NewRequest(&motherbasev1.ListLogsRequest{
		Workload: "worker",
		Limit:    10,
	}))
	if err != nil {
		t.Fatalf("ListLogs() error = %v", err)
	}
	if len(logsResp.Msg.GetEntries()) != 2 {
		t.Fatalf("log entries = %d, want 2", len(logsResp.Msg.GetEntries()))
	}
	invalidTimestamp := logsResp.Msg.GetEntries()[0].GetTimestamp()
	if _, err := time.Parse(time.RFC3339Nano, invalidTimestamp); err != nil {
		t.Fatalf("invalid timestamp was not replaced: %q", invalidTimestamp)
	}
}

func TestControlConnectReadMaxBytes(t *testing.T) {
	// Arrange
	env := newTestEnv(t)
	env.setupAdmin()
	if _, err := env.push(env.admin, `project:
  name: limits
  env: prod
gateway:
  rate_limit:
    enabled: false
`, nil, 0, false); err != nil {
		t.Fatalf("PushConfig() error = %v", err)
	}

	// Act secret service over 256KiB
	_, err := env.admin.secret.SetSecret(context.Background(), connect.NewRequest(&motherbasev1.SetSecretRequest{
		Name:  "BIG",
		Value: strings.Repeat("x", 300<<10),
	}))
	requireConnectResourceExhausted(t, err)

	// Act config service over 4MiB
	_, err = env.admin.config.PushConfig(context.Background(), connect.NewRequest(&motherbasev1.PushConfigRequest{
		Yaml:    strings.Repeat("a", 4<<20+1024),
		Message: "too big",
	}))
	requireConnectResourceExhausted(t, err)

	// Act compressed secret request is rejected by gateway before Connect decode/expansion.
	var compressed bytes.Buffer
	gz := gzip.NewWriter(&compressed)
	_, _ = gz.Write([]byte(`{"name":"GZIP","value":"` + strings.Repeat("y", 2<<20) + `"}`))
	_ = gz.Close()
	status, _, respBody := rawRequest(t, http.MethodPost, env.baseURL+"/motherbase.v1.SecretService/SetSecret", compressed.Bytes(), map[string]string{
		"Host":                     adminHostTestHost,
		"Authorization":            "Bearer " + env.adminToken,
		"Content-Type":             "application/json",
		"Content-Encoding":         "gzip",
		"Connect-Protocol-Version": "1",
	})
	if status != http.StatusBadRequest || !strings.Contains(string(respBody), "unsupported content encoding") {
		t.Fatalf("gzip secret status = %d body=%s, want 400 unsupported content encoding", status, respBody)
	}
}

func rawTCPRequest(t *testing.T, addr, method, request string) (status int, header http.Header, responseBody []byte) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	defer func() {
		_ = conn.Close()
	}()
	if _, err := io.WriteString(conn, request); err != nil {
		t.Fatalf("write raw request: %v", err)
	}
	if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatalf("set deadline: %v", err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: method})
	if err != nil {
		t.Fatalf("read raw response: %v", err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read raw response body: %v", err)
	}
	return resp.StatusCode, resp.Header, data
}

func TestControlArtifactUploadEarlyAuthorization(t *testing.T) {
	// Arrange
	env := newTestEnv(t)
	env.setupAdmin()
	if _, err := env.push(env.admin, `project:
  name: frontdoor
  env: prod
gateway:
  rate_limit:
    enabled: false
workloads:
  frontdoor:
    runtime: js-isolate
    artifact: dist/app.js
    visibility: public
`, nil, 0, false); err != nil {
		t.Fatalf("PushConfig() error = %v", err)
	}
	viewerResp, err := env.admin.auth.CreateAPIToken(context.Background(), connect.NewRequest(&motherbasev1.CreateAPITokenRequest{
		Name: "viewer",
		Role: motherbasev1.Role_ROLE_VIEWER,
	}))
	if err != nil {
		t.Fatalf("CreateAPIToken(viewer) error = %v", err)
	}
	operatorResp, err := env.admin.auth.CreateAPIToken(context.Background(), connect.NewRequest(&motherbasev1.CreateAPITokenRequest{
		Name: "operator",
		Role: motherbasev1.Role_ROLE_OPERATOR,
	}))
	if err != nil {
		t.Fatalf("CreateAPIToken(operator) error = %v", err)
	}
	viewerToken := viewerResp.Msg.GetSecret()
	operatorToken := operatorResp.Msg.GetSecret()
	addr := strings.TrimPrefix(env.baseURL, "http://")
	const uploadPath = "/motherbase.v1.ArtifactService/UploadArtifact"
	const oversizedContentLength = 256 << 20

	tests := []struct {
		name       string
		authHeader string
		chunked    bool
		wantStatus int
		wantCode   string
	}{
		{name: "anonymous fixed length", wantStatus: http.StatusUnauthorized, wantCode: "unauthenticated"},
		{name: "anonymous chunked", chunked: true, wantStatus: http.StatusUnauthorized, wantCode: "unauthenticated"},
		{name: "viewer fixed length", authHeader: "Bearer " + viewerToken, wantStatus: http.StatusForbidden, wantCode: "permission_denied"},
		{name: "viewer chunked", authHeader: "Bearer " + viewerToken, chunked: true, wantStatus: http.StatusForbidden, wantCode: "permission_denied"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			authLine := ""
			if tt.authHeader != "" {
				authLine = "Authorization: " + tt.authHeader + "\r\n"
			}
			bodyHeaders := fmt.Sprintf("Content-Length: %d\r\n", oversizedContentLength)
			if tt.chunked {
				bodyHeaders = "Transfer-Encoding: chunked\r\n"
			}
			req := "POST " + uploadPath + " HTTP/1.1\r\nHost: " + adminHostTestHost + "\r\nContent-Type: application/proto\r\n" +
				authLine + bodyHeaders + "Connection: close\r\n\r\n"

			// Act: send only headers, no body bytes. Early authorization must reply without decoding/waiting.
			status, headers, body := rawTCPRequest(t, addr, http.MethodPost, req)

			// Assert
			if status != tt.wantStatus {
				t.Fatalf("status = %d body=%s, want %d", status, body, tt.wantStatus)
			}
			if headers.Get("Content-Type") != "application/json" {
				t.Fatalf("Content-Type = %q, want application/json", headers.Get("Content-Type"))
			}
			if !strings.Contains(string(body), tt.wantCode) {
				t.Fatalf("error body = %s, want code %q", body, tt.wantCode)
			}
		})
	}

	// Act: anonymous ListArtifacts with oversized body also rejected before decode
	req := "POST /motherbase.v1.ArtifactService/ListArtifacts HTTP/1.1\r\nHost: " + adminHostTestHost + "\r\nContent-Type: application/proto\r\nContent-Length: " +
		strconv.Itoa(oversizedContentLength) + "\r\nConnection: close\r\n\r\n"
	status, _, body := rawTCPRequest(t, addr, http.MethodPost, req)
	if status != http.StatusUnauthorized || !strings.Contains(string(body), "unauthenticated") {
		t.Fatalf("anonymous ListArtifacts status = %d body=%s, want 401 unauthenticated", status, body)
	}

	// Act: operator and admin proceed to exact authorization and upload successfully
	for _, tc := range []struct {
		name  string
		token string
	}{
		{name: "operator", token: operatorToken},
		{name: "admin", token: env.adminToken},
	} {
		artifact, uploadErr := env.upload(env.clients(tc.token), "frontdoor", "app.js", "text/javascript", []byte("console.log('ok')"))
		if uploadErr != nil {
			t.Fatalf("%s UploadArtifact() error = %v", tc.name, uploadErr)
		}
		if artifact.GetWorkload() != "frontdoor" || artifact.GetSizeBytes() != int64(len("console.log('ok')")) {
			t.Fatalf("%s UploadArtifact() = %+v", tc.name, artifact)
		}
	}
}

func TestControlS3RawPathBypassesServeMux(t *testing.T) {
	// Arrange
	env := newTestEnv(t)
	env.setupAdmin()
	if _, err := env.push(env.admin, `project:
  name: s3-paths
  env: prod
gateway:
  rate_limit:
    enabled: false
buckets:
  assets: {}
`, nil, 0, false); err != nil {
		t.Fatalf("PushConfig() error = %v", err)
	}
	addr := strings.TrimPrefix(env.baseURL, "http://")

	for _, path := range []string{
		"/s3/assets/dir/../escape.txt",
		"/s3/assets//slash.txt",
	} {
		t.Run(path, func(t *testing.T) {
			req := "GET " + path + " HTTP/1.1\r\nHost: example.test\r\nConnection: close\r\n\r\n"

			// Act
			status, headers, body := rawTCPRequest(t, addr, http.MethodGet, req)

			// Assert: S3 handler handles raw path directly (unsigned -> 403 AccessDenied), never ServeMux redirect.
			if status == http.StatusMovedPermanently || status == http.StatusTemporaryRedirect || status == http.StatusPermanentRedirect {
				t.Fatalf("raw path got redirect status %d location=%q", status, headers.Get("Location"))
			}
			if headers.Get("Location") != "" {
				t.Fatalf("raw path Location = %q, want empty", headers.Get("Location"))
			}
			if status != http.StatusForbidden || !strings.Contains(string(body), "AccessDenied") {
				t.Fatalf("raw path status = %d body=%s, want 403 AccessDenied XML", status, body)
			}
		})
	}
}

func requireConnectResourceExhausted(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("expected ResourceExhausted error, got nil")
	}
	if code := connect.CodeOf(err); code != connect.CodeResourceExhausted {
		t.Fatalf("error code = %v, want ResourceExhausted; err=%v", code, err)
	}
}
