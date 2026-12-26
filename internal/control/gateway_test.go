package control

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"

	motherbasev1 "github.com/tai-kun/motherbase/gen/go/motherbase/v1"
	"github.com/tai-kun/motherbase/internal/runtime/k8s"
	"github.com/tai-kun/motherbase/internal/runtime/protocol"
)

type recordedRequest struct {
	Method   string
	Path     string
	RawQuery string
	Header   http.Header
	Body     []byte
}

type upstreamRecorder struct {
	mu       sync.Mutex
	requests []recordedRequest
}

func (u *upstreamRecorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	u.mu.Lock()
	u.requests = append(u.requests, recordedRequest{
		Method:   r.Method,
		Path:     r.URL.Path,
		RawQuery: r.URL.RawQuery,
		Header:   r.Header.Clone(),
		Body:     body,
	})
	u.mu.Unlock()
	w.Header().Set("Content-Type", "text/plain")
	w.Header().Set("X-Upstream", "runner")
	_, _ = w.Write([]byte("runner:" + r.Method + ":" + r.URL.Path))
}

func (u *upstreamRecorder) count() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.requests)
}

func (u *upstreamRecorder) last(t *testing.T) recordedRequest {
	t.Helper()
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.requests) == 0 {
		t.Fatal("no upstream requests recorded")
	}
	return u.requests[len(u.requests)-1]
}

func gatewayConfigYAML(apiDBAccess string, includeMediaCall bool) string {
	callBinding := ""
	if includeMediaCall {
		callBinding = "      CALL_MEDIA:\n        service: media\n        access: invoke\n"
	}
	return `project:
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
  api:
    runtime: js-isolate
    artifact: dist/api.js
    visibility: protected
    secrets: [API_KEY]
    resources:
      memory: 128Mi
    bindings:
      DB:
        resource: databases.main
        access: ` + apiDBAccess + "\n" + callBinding + `    triggers:
      - type: http
        route: /api/*
        methods: [GET, POST]
  reader:
    runtime: js-isolate
    artifact: dist/reader.js
    visibility: protected
    bindings:
      DB_R:
        resource: databases.main
        access: r
    triggers:
      - type: http
        route: /read/*
        methods: [GET]
  media:
    runtime: js-isolate
    artifact: dist/media.js
    visibility: internal
    triggers:
      - type: http
        route: /media/*
        methods: [POST]
    allow_requests_from:
      - app: api
        methods: [POST]
        paths: ["/send/*"]
  public:
    runtime: js-isolate
    artifact: dist/public.js
    visibility: public
    triggers:
      - type: http
        route: /public/*
        methods: [GET]
  special:
    runtime: js-isolate
    artifact: dist/special.js
    visibility: public
    triggers:
      - type: http
        route: /special
        methods: [GET]
  empty:
    runtime: js-isolate
    artifact: dist/empty.js
    visibility: public
    triggers:
      - type: http
        route: /empty/*
        methods: [GET]
  worker:
    runtime: go-pod
    artifact: dist/worker.js
    visibility: protected
    triggers:
      - type: http
        route: /worker
        methods: [GET]
`
}

func fetchIsolateConfig(t *testing.T, env *testEnv, workload, digest, secret string) (status int, body []byte) {
	t.Helper()
	url := env.baseURL + protocol.IsolateConfigPath(workload)
	if digest != "" {
		url += "?digest=" + digest
	}
	headers := map[string]string{}
	if secret != "" {
		headers[protocol.InternalSecretHeader] = secret
	}
	status, _, body = rawRequest(t, http.MethodGet, url, nil, headers)
	return status, body
}

func TestCapabilityAuthorizationAndGatewayRouting(t *testing.T) {
	upstream := &upstreamRecorder{}
	upstreamServer := httptest.NewServer(upstream)
	t.Cleanup(upstreamServer.Close)

	env := newTestEnv(t, func(o *Options) {
		o.IsolateRunnerURL = upstreamServer.URL
	})
	env.setupAdmin()
	ctx := context.Background()

	if _, err := env.admin.secret.SetSecret(ctx, connect.NewRequest(&motherbasev1.SetSecretRequest{
		Name:  "API_KEY",
		Value: "value-one",
	})); err != nil {
		t.Fatalf("SetSecret() error = %v", err)
	}

	artifacts := map[string]string{}
	for _, spec := range []struct {
		workload string
		filename string
		content  string
	}{
		{"api", "api.js", "api"},
		{"reader", "reader.js", "reader"},
		{"media", "media.js", "media"},
		{"public", "public.js", "public"},
		{"special", "special.js", "special"},
		{"worker", "worker.js", "worker"},
	} {
		artifact, err := env.upload(env.admin, spec.workload, spec.filename, "text/javascript", []byte(spec.content))
		if err != nil {
			t.Fatalf("upload %s error = %v", spec.workload, err)
		}
		artifacts[spec.workload] = artifact.GetDigest()
	}
	pushResp, err := env.push(env.admin, gatewayConfigYAML("rw", true), artifacts, 0, false)
	if err != nil {
		t.Fatalf("PushConfig(gateway config) error = %v", err)
	}
	if !pushResp.GetChanged() || pushResp.GetConfig().GetRevision() != 1 {
		t.Fatalf("gateway config push = %+v", pushResp)
	}
	workloads := env.listWorkloads()
	if workloads["empty"].GetStatus() != "missing_artifact" {
		t.Fatalf("empty workload status = %+v", workloads["empty"])
	}
	if workloads["media"].GetStatus() != "deployed" || workloads["worker"].GetStatus() != "pending" {
		t.Fatalf("workload statuses = %+v", workloads)
	}

	if _, err := env.admin.secret.SetSecret(ctx, connect.NewRequest(&motherbasev1.SetSecretRequest{
		Name:  "API_KEY",
		Value: "value-two",
	})); err != nil {
		t.Fatalf("SetSecret(rotation) error = %v", err)
	}

	status, body := fetchIsolateConfig(t, env, "api", artifacts["api"], env.opts.InternalSecret)
	if status != http.StatusOK {
		t.Fatalf("isolate config status = %d body=%s", status, body)
	}
	var apiCfg protocol.IsolateRuntimeConfig
	if err := json.Unmarshal(body, &apiCfg); err != nil {
		t.Fatalf("decode isolate config: %v", err)
	}
	if apiCfg.Workload != "api" || apiCfg.Runtime != "js-isolate" || apiCfg.ArtifactDigest != artifacts["api"] ||
		apiCfg.ArtifactRelPath != "artifacts/api/"+artifacts["api"]+"/api.js" ||
		apiCfg.Secrets["API_KEY"] != "value-two" || apiCfg.Secrets["API_KEY_PREVIOUS"] != "value-one" ||
		len(apiCfg.BindingNames) != 2 || apiCfg.BindingNames[0] != "CALL_MEDIA" || apiCfg.BindingNames[1] != "DB" ||
		apiCfg.GatewayURL != env.opts.ControlPlaneURL || !strings.HasPrefix(apiCfg.CapabilityToken, "mbcap.") ||
		apiCfg.TimeoutMs != 30000 || apiCfg.MaxResponseBytes != 4<<20 || apiCfg.MemoryLimitBytes != 128<<20 ||
		apiCfg.AllowEgress || len(apiCfg.Env) != 0 {
		t.Fatalf("isolate config = %+v", apiCfg)
	}
	expires, err := time.Parse(time.RFC3339, apiCfg.CapabilityExpiresAt)
	if err != nil || !expires.After(env.clock.Now()) {
		t.Fatalf("isolate capability expires = %q err=%v", apiCfg.CapabilityExpiresAt, err)
	}
	apiCap := apiCfg.CapabilityToken

	status, body = fetchIsolateConfig(t, env, "api", "", env.opts.InternalSecret)
	if status != http.StatusOK {
		t.Fatalf("isolate config without digest status = %d body=%s", status, body)
	}
	var apiCfgNoDigest protocol.IsolateRuntimeConfig
	if err := json.Unmarshal(body, &apiCfgNoDigest); err != nil || apiCfgNoDigest.ArtifactDigest != artifacts["api"] {
		t.Fatalf("isolate config without digest = %+v err=%v", apiCfgNoDigest, err)
	}
	status, _ = fetchIsolateConfig(t, env, "api", "", "")
	if status != http.StatusUnauthorized {
		t.Fatalf("isolate config missing secret status = %d, want 401", status)
	}
	status, _ = fetchIsolateConfig(t, env, "api", "", "wrong-secret")
	if status != http.StatusUnauthorized {
		t.Fatalf("isolate config wrong secret status = %d, want 401", status)
	}
	status, _ = fetchIsolateConfig(t, env, "api", strings.Repeat("0", 64), env.opts.InternalSecret)
	if status != http.StatusConflict {
		t.Fatalf("isolate config digest mismatch status = %d, want 409", status)
	}
	status, _ = fetchIsolateConfig(t, env, "missing", "", env.opts.InternalSecret)
	if status != http.StatusNotFound {
		t.Fatalf("isolate config unknown workload status = %d, want 404", status)
	}
	status, _ = fetchIsolateConfig(t, env, "worker", "", env.opts.InternalSecret)
	if status != http.StatusNotFound {
		t.Fatalf("isolate config pod workload status = %d, want 404", status)
	}
	status, _ = fetchIsolateConfig(t, env, "empty", "", env.opts.InternalSecret)
	if status != http.StatusNotFound {
		t.Fatalf("isolate config missing artifact status = %d, want 404", status)
	}
	status, _, _ = rawRequest(t, http.MethodPost, env.baseURL+protocol.IsolateConfigPath("api"), nil, map[string]string{
		protocol.InternalSecretHeader: env.opts.InternalSecret,
	})
	if status != http.StatusMethodNotAllowed {
		t.Fatalf("isolate config POST status = %d, want 405", status)
	}

	status, body = fetchIsolateConfig(t, env, "reader", artifacts["reader"], env.opts.InternalSecret)
	if status != http.StatusOK {
		t.Fatalf("reader isolate config status = %d body=%s", status, body)
	}
	var readerCfg protocol.IsolateRuntimeConfig
	if err := json.Unmarshal(body, &readerCfg); err != nil {
		t.Fatalf("decode reader config: %v", err)
	}
	readerCap := readerCfg.CapabilityToken

	capClient := env.clients(apiCap)
	if _, err := capClient.sqlite.Exec(ctx, connect.NewRequest(&motherbasev1.ExecRequest{
		Database: "main",
		Sql:      "CREATE TABLE notes (id INTEGER PRIMARY KEY AUTOINCREMENT, body TEXT)",
	})); err != nil {
		t.Fatalf("capability Exec(CREATE) error = %v", err)
	}
	insertResp, err := capClient.sqlite.Exec(ctx, connect.NewRequest(&motherbasev1.ExecRequest{
		Database: "main",
		Sql:      "INSERT INTO notes (body) VALUES ('hello')",
	}))
	if err != nil {
		t.Fatalf("capability Exec(INSERT) error = %v", err)
	}
	if insertResp.Msg.GetRowsAffected() != 1 || insertResp.Msg.GetLastInsertId() != 1 {
		t.Fatalf("capability Exec(INSERT) = %+v", insertResp.Msg)
	}
	queryResp, err := capClient.sqlite.Query(ctx, connect.NewRequest(&motherbasev1.QueryRequest{
		Database: "main",
		Sql:      "SELECT body FROM notes",
	}))
	if err != nil {
		t.Fatalf("capability Query() error = %v", err)
	}
	if queryResp.Msg.GetResult().GetRowCount() != 1 || len(queryResp.Msg.GetResult().GetRowsJson()) != 1 ||
		queryResp.Msg.GetResult().GetRowsJson()[0] != `["hello"]` {
		t.Fatalf("capability Query() result = %+v", queryResp.Msg.GetResult())
	}
	_, err = capClient.sqlite.ListDatabases(ctx, connect.NewRequest(&motherbasev1.ListDatabasesRequest{}))
	requireConnectCode(t, err, connect.CodePermissionDenied)
	_, err = capClient.config.GetConfig(ctx, connect.NewRequest(&motherbasev1.GetConfigRequest{}))
	requireConnectCode(t, err, connect.CodePermissionDenied)
	_, err = capClient.workload.ListWorkloads(ctx, connect.NewRequest(&motherbasev1.ListWorkloadsRequest{}))
	requireConnectCode(t, err, connect.CodePermissionDenied)
	_, err = capClient.secret.ListSecrets(ctx, connect.NewRequest(&motherbasev1.ListSecretsRequest{}))
	requireConnectCode(t, err, connect.CodePermissionDenied)
	_, err = capClient.host.GetHostMetrics(ctx, connect.NewRequest(&motherbasev1.GetHostMetricsRequest{}))
	requireConnectCode(t, err, connect.CodePermissionDenied)

	readerClient := env.clients(readerCap)
	if _, err := readerClient.sqlite.Query(ctx, connect.NewRequest(&motherbasev1.QueryRequest{
		Database: "main",
		Sql:      "SELECT body FROM notes",
	})); err != nil {
		t.Fatalf("reader Query() error = %v", err)
	}
	_, err = readerClient.sqlite.Exec(ctx, connect.NewRequest(&motherbasev1.ExecRequest{
		Database: "main",
		Sql:      "INSERT INTO notes (body) VALUES ('nope')",
	}))
	requireConnectCode(t, err, connect.CodePermissionDenied)

	viewerResp, err := env.admin.auth.CreateAPIToken(ctx, connect.NewRequest(&motherbasev1.CreateAPITokenRequest{
		Name: "viewer-token",
		Role: motherbasev1.Role_ROLE_VIEWER,
	}))
	if err != nil {
		t.Fatalf("CreateAPIToken(viewer) error = %v", err)
	}
	viewerSecret := viewerResp.Msg.GetSecret()
	viewerClient := env.clients(viewerSecret)

	status, headers, body := rawRequest(t, http.MethodGet, env.baseURL+"/public/hello?x=1", nil, map[string]string{
		"Authorization":               "Bearer mb_ignored",
		"Cookie":                      "session=ignored",
		protocol.WorkloadHeader:       "spoofed",
		protocol.ArtifactDigestHeader: "spoofed",
		protocol.InternalSecretHeader: "spoofed",
		"X-MotherBase-Caller":         "spoofed-caller",
		"X-Forwarded-Proto":           "https",
	})
	if status != http.StatusOK || string(body) != "runner:GET:/public/hello" {
		t.Fatalf("public route = %d %q", status, body)
	}
	if headers.Get("X-Content-Type-Options") != "nosniff" || headers.Get("X-Frame-Options") != "DENY" ||
		headers.Get("Referrer-Policy") != "strict-origin-when-cross-origin" ||
		headers.Get("Strict-Transport-Security") != "" || headers.Get("X-Upstream") != "runner" {
		t.Fatalf("public response headers = %v", headers)
	}
	publicReq := upstream.last(t)
	if publicReq.Method != http.MethodGet || publicReq.Path != "/public/hello" || publicReq.RawQuery != "x=1" ||
		publicReq.Header.Get(protocol.WorkloadHeader) != "public" ||
		publicReq.Header.Get(protocol.ArtifactDigestHeader) != artifacts["public"] ||
		publicReq.Header.Get(protocol.InternalSecretHeader) != env.opts.InternalSecret ||
		publicReq.Header.Get("X-MotherBase-Caller") != "" ||
		publicReq.Header.Get("Authorization") != "" || publicReq.Header.Get("Cookie") != "" {
		t.Fatalf("public upstream request = %+v headers=%v", publicReq, publicReq.Header)
	}

	beforeCount := upstream.count()
	status, headers, body = rawRequest(t, http.MethodGet, env.baseURL+"/api/items", nil, nil)
	if status != http.StatusUnauthorized || headers.Get("WWW-Authenticate") != "Bearer" ||
		!strings.Contains(string(body), `"authentication required"`) || headers.Get("X-Content-Type-Options") != "nosniff" ||
		upstream.count() != beforeCount {
		t.Fatalf("protected unauth = %d %q headers=%v", status, body, headers)
	}
	status, _, body = rawRequest(t, http.MethodGet, env.baseURL+"/api/items", nil, map[string]string{
		"Authorization": "Bearer " + apiCap,
	})
	if status != http.StatusUnauthorized || upstream.count() != beforeCount {
		t.Fatalf("protected capability = %d %q upstream=%d", status, body, upstream.count())
	}
	status, _, body = rawRequest(t, http.MethodGet, env.baseURL+"/api/items?x=2", nil, map[string]string{
		"Authorization":       "Bearer " + viewerSecret,
		"Cookie":              "mb_session=ignored",
		"X-MotherBase-Caller": "spoofed-caller",
	})
	if status != http.StatusOK || string(body) != "runner:GET:/api/items" {
		t.Fatalf("protected viewer = %d %q", status, body)
	}
	apiReq := upstream.last(t)
	if apiReq.Header.Get(protocol.WorkloadHeader) != "api" ||
		apiReq.Header.Get(protocol.ArtifactDigestHeader) != artifacts["api"] ||
		apiReq.Header.Get("X-MotherBase-Caller") != "" ||
		apiReq.Header.Get("Authorization") != "" || apiReq.Header.Get("Cookie") != "" || apiReq.RawQuery != "x=2" {
		t.Fatalf("protected upstream request = %+v headers=%v", apiReq, apiReq.Header)
	}

	countBeforeInternal := upstream.count()
	for _, authHeader := range []string{"", "Bearer " + viewerSecret} {
		headers := map[string]string{}
		if authHeader != "" {
			headers["Authorization"] = authHeader
		}
		status, _, body = rawRequest(t, http.MethodGet, env.baseURL+"/media/item", nil, headers)
		if status != http.StatusNotFound || upstream.count() != countBeforeInternal {
			t.Fatalf("internal visibility = %d %q upstream=%d", status, body, upstream.count())
		}
	}
	status, _, body = rawRequest(t, http.MethodGet, env.baseURL+"/empty/item", nil, nil)
	if status != http.StatusNotFound || upstream.count() != countBeforeInternal {
		t.Fatalf("missing artifact isolate route = %d %q", status, body)
	}
	status, _, body = rawRequest(t, http.MethodGet, env.baseURL+"/worker", nil, nil)
	if status != http.StatusUnauthorized || upstream.count() != countBeforeInternal {
		t.Fatalf("protected pod unauth = %d %q", status, body)
	}

	invokeURL := env.baseURL + "/internal/invoke/media/send/hello?x=1"
	status, _, body = rawRequest(t, http.MethodPost, invokeURL, []byte("payload"), map[string]string{
		"Authorization":         "Bearer " + apiCap,
		"Cookie":                "session=ignored",
		protocol.WorkloadHeader: "spoofed",
		"X-MotherBase-Caller":   "spoofed",
	})
	if status != http.StatusOK || string(body) != "runner:POST:/send/hello" {
		t.Fatalf("internal invoke allowed = %d %q", status, body)
	}
	invokeReq := upstream.last(t)
	if invokeReq.Path != "/send/hello" || invokeReq.RawQuery != "x=1" || string(invokeReq.Body) != "payload" ||
		invokeReq.Header.Get(protocol.WorkloadHeader) != "media" ||
		invokeReq.Header.Get(protocol.ArtifactDigestHeader) != artifacts["media"] ||
		invokeReq.Header.Get("X-MotherBase-Caller") != "api" ||
		invokeReq.Header.Get("Authorization") != "" || invokeReq.Header.Get("Cookie") != "" {
		t.Fatalf("internal invoke upstream request = %+v headers=%v", invokeReq, invokeReq.Header)
	}
	status, _, body = rawRequest(t, http.MethodPost, env.baseURL+"/internal/invoke/media/other", nil, map[string]string{
		"Authorization": "Bearer " + apiCap,
	})
	if status != http.StatusForbidden || !strings.Contains(string(body), `"forbidden"`) {
		t.Fatalf("internal invoke forbidden path = %d %q", status, body)
	}
	status, _, _ = rawRequest(t, http.MethodGet, env.baseURL+"/internal/invoke/media/send/hello", nil, map[string]string{
		"Authorization": "Bearer " + apiCap,
	})
	if status != http.StatusForbidden {
		t.Fatalf("internal invoke forbidden method status = %d, want 403", status)
	}
	status, headers, _ = rawRequest(t, http.MethodPost, env.baseURL+"/internal/invoke/media/send/hello", nil, nil)
	if status != http.StatusUnauthorized || headers.Get("WWW-Authenticate") != "Bearer" {
		t.Fatalf("internal invoke missing token = %d headers=%v", status, headers)
	}
	status, _, _ = rawRequest(t, http.MethodPost, env.baseURL+"/internal/invoke/media/send/hello", nil, map[string]string{
		"Authorization": "Bearer " + readerCap,
	})
	if status != http.StatusForbidden {
		t.Fatalf("internal invoke reader token status = %d, want 403", status)
	}

	secondPush, err := env.push(env.admin, gatewayConfigYAML("r", false), nil, 0, false)
	if err != nil {
		t.Fatalf("PushConfig(gateway config 2) error = %v", err)
	}
	if !secondPush.GetChanged() || secondPush.GetConfig().GetRevision() != 2 {
		t.Fatalf("second gateway push = %+v", secondPush)
	}
	_, err = capClient.sqlite.Exec(ctx, connect.NewRequest(&motherbasev1.ExecRequest{
		Database: "main",
		Sql:      "INSERT INTO notes (body) VALUES ('after')",
	}))
	requireConnectCode(t, err, connect.CodePermissionDenied)
	status, _, _ = rawRequest(t, http.MethodPost, env.baseURL+"/internal/invoke/media/send/hello", nil, map[string]string{
		"Authorization": "Bearer " + apiCap,
	})
	if status != http.StatusForbidden {
		t.Fatalf("internal invoke after binding removal status = %d, want 403", status)
	}

	env.clock.Advance(16 * time.Minute)
	_, err = capClient.sqlite.Query(ctx, connect.NewRequest(&motherbasev1.QueryRequest{
		Database: "main",
		Sql:      "SELECT 1",
	}))
	requireConnectCode(t, err, connect.CodeUnauthenticated)
	status, _, _ = rawRequest(t, http.MethodPost, env.baseURL+"/internal/invoke/media/send/hello", nil, map[string]string{
		"Authorization": "Bearer " + apiCap,
	})
	if status != http.StatusUnauthorized {
		t.Fatalf("expired capability invoke status = %d, want 401", status)
	}
	if _, err := viewerClient.config.GetConfig(ctx, connect.NewRequest(&motherbasev1.GetConfigRequest{})); err != nil {
		t.Fatalf("viewer GetConfig after clock advance error = %v", err)
	}

	provider := &routeProvider{srv: env.srv}
	workerRoute, ok := provider.MatchRoute("ignored", http.MethodGet, "/worker")
	if !ok || workerRoute.Workload != "worker" || workerRoute.TargetURL != k8s.ServiceURL("worker", "motherbase") ||
		workerRoute.Visibility != "protected" || len(workerRoute.TargetHeaders) != 0 || workerRoute.Timeout != 0 {
		t.Fatalf("worker MatchRoute = %+v ok=%v", workerRoute, ok)
	}
	apiRoute, ok := provider.ResolveWorkload("api")
	if !ok || apiRoute.Workload != "api" || apiRoute.TargetURL != upstreamServer.URL ||
		apiRoute.Timeout != 35*time.Second ||
		apiRoute.TargetHeaders[protocol.WorkloadHeader] != "api" ||
		apiRoute.TargetHeaders[protocol.ArtifactDigestHeader] != artifacts["api"] ||
		apiRoute.TargetHeaders[protocol.InternalSecretHeader] != env.opts.InternalSecret {
		t.Fatalf("api ResolveWorkload = %+v ok=%v", apiRoute, ok)
	}
	if _, ok := provider.MatchRoute("ignored", http.MethodGet, "/empty/none"); ok {
		t.Fatal("MatchRoute matched isolate without active artifact")
	}
	if _, ok := provider.ResolveWorkload("empty"); ok {
		t.Fatal("ResolveWorkload resolved isolate without active artifact")
	}
}

func TestGatewayRateLimitAndSecurityUpdate(t *testing.T) {
	env := newTestEnv(t)
	env.setupAdmin()
	const limitYAML = `project:
  name: demo
  env: prod
gateway:
  rate_limit:
    enabled: true
    requests_per_second: 1
    burst: 1
`
	if _, err := env.push(env.admin, limitYAML, nil, 0, false); err != nil {
		t.Fatalf("PushConfig(rate limit) error = %v", err)
	}
	status, _, body := rawRequest(t, http.MethodGet, env.baseURL+"/healthz", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("healthz under rate limit status = %d body=%s", status, body)
	}
	status, _, body = rawRequest(t, http.MethodGet, env.baseURL+"/healthz", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("second healthz under rate limit status = %d body=%s", status, body)
	}
	status, _, _ = rawRequest(t, http.MethodGet, env.baseURL+"/does-not-exist", nil, nil)
	if status != http.StatusNotFound {
		t.Fatalf("first limited request status = %d, want 404", status)
	}
	status, headers, body := rawRequest(t, http.MethodGet, env.baseURL+"/does-not-exist", nil, nil)
	if status != http.StatusTooManyRequests || !strings.Contains(string(body), `"too many requests"`) {
		t.Fatalf("second limited request = %d body=%s", status, body)
	}
	retryAfter, err := strconv.Atoi(headers.Get("Retry-After"))
	if err != nil || retryAfter < 1 {
		t.Fatalf("Retry-After = %q", headers.Get("Retry-After"))
	}
	env.clock.Advance(time.Second)
	status, _, body = rawRequest(t, http.MethodGet, env.baseURL+"/does-not-exist", nil, nil)
	if status != http.StatusNotFound {
		t.Fatalf("request after refill status = %d body=%s", status, body)
	}
	env.clock.Advance(time.Second)

	const securityYAML = `project:
  name: demo
  env: prod
gateway:
  rate_limit:
    enabled: false
  cors:
    allowed_origins: [https://app.example]
    allowed_methods: [GET]
    allowed_headers: [Authorization, Content-Type]
    allow_credentials: true
    max_age_seconds: 120
  security_headers:
    frame_options: SAMEORIGIN
    referrer_policy: no-referrer
    content_security_policy: "default-src 'self'"
    permissions_policy: "geolocation=()"
    hsts: true
`
	if _, err := env.push(env.admin, securityYAML, nil, 0, false); err != nil {
		t.Fatalf("PushConfig(security) error = %v", err)
	}
	status, headers, _ = rawRequest(t, http.MethodGet, env.baseURL+"/healthz", nil, map[string]string{
		"Origin":            "https://app.example",
		"X-Forwarded-Proto": "https",
	})
	if status != http.StatusOK || headers.Get("Access-Control-Allow-Origin") != "https://app.example" ||
		headers.Get("Access-Control-Allow-Credentials") != "true" ||
		headers.Get("Access-Control-Expose-Headers") != "Grpc-Status, Grpc-Message" ||
		headers.Get("X-Frame-Options") != "SAMEORIGIN" || headers.Get("Referrer-Policy") != "no-referrer" ||
		headers.Get("Content-Security-Policy") != "default-src 'self'" ||
		headers.Get("Permissions-Policy") != "geolocation=()" || headers.Get("Strict-Transport-Security") != "" {
		t.Fatalf("updated security headers = %d %v", status, headers)
	}
	status, headers, _ = rawRequest(t, http.MethodOptions, env.baseURL+"/healthz", nil, map[string]string{
		"Origin":                         "https://app.example",
		"Access-Control-Request-Method":  "GET",
		"Access-Control-Request-Headers": "authorization",
	})
	if status != http.StatusNoContent || headers.Get("Access-Control-Allow-Origin") != "https://app.example" ||
		headers.Get("Access-Control-Allow-Credentials") != "true" ||
		headers.Get("Access-Control-Allow-Methods") != "GET" ||
		headers.Get("Access-Control-Allow-Headers") != "Authorization, Content-Type" ||
		headers.Get("Access-Control-Max-Age") != "120" {
		t.Fatalf("updated CORS preflight = %d %v", status, headers)
	}

	wildcardCredentials := strings.Replace(securityYAML, "allowed_origins: [https://app.example]", "allowed_origins: [\"*\"]", 1)
	if _, err := env.push(env.admin, wildcardCredentials, nil, 0, false); err == nil {
		t.Fatal("PushConfig accepted wildcard origin with credentials")
	}
}
