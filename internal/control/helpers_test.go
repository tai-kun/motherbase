package control

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"
	"k8s.io/client-go/kubernetes/fake"

	motherbasev1 "github.com/tai-kun/motherbase/gen/go/motherbase/v1"
	"github.com/tai-kun/motherbase/gen/go/motherbase/v1/motherbasev1connect"
)

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func newTestClock() *testClock {
	return &testClock{now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

type apiClients struct {
	auth     motherbasev1connect.AuthServiceClient
	config   motherbasev1connect.ConfigServiceClient
	workload motherbasev1connect.WorkloadServiceClient
	artifact motherbasev1connect.ArtifactServiceClient
	secret   motherbasev1connect.SecretServiceClient
	host     motherbasev1connect.HostServiceClient
	logs     motherbasev1connect.LogServiceClient
	sqlite   motherbasev1connect.SQLiteServiceClient
	kv       motherbasev1connect.KVServiceClient
	s3       motherbasev1connect.S3ServiceClient
}

type testEnv struct {
	t          *testing.T
	srv        *Server
	opts       Options
	server     *httptest.Server
	baseURL    string
	clock      *testClock
	kube       *fake.Clientset
	admin      *apiClients
	adminToken string
	cookies    *apiClients
}

func portOf(t *testing.T, rawURL string) string {
	t.Helper()
	parsed, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("url.Parse(%q) error = %v", rawURL, err)
	}
	if parsed.Port() == "" {
		t.Fatalf("url %q has no port", rawURL)
	}
	return parsed.Port()
}

type handlerHolder struct {
	handler http.Handler
}

func newTestEnv(t *testing.T, configure ...func(*Options)) *testEnv {
	t.Helper()
	holder := &atomic.Pointer[handlerHolder]{}
	holder.Store(&handlerHolder{handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "starting", http.StatusServiceUnavailable)
	})})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		holder.Load().handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)

	clock := newTestClock()
	kube := fake.NewSimpleClientset()
	// Pin the admin-host resolution (contract path 2: MOTHERBASE_PUBLIC_URL) to
	// localhost so management-plane test clients (Host: localhost) reach the API.
	t.Setenv("MOTHERBASE_PUBLIC_URL", "http://localhost:"+portOf(t, server.URL))
	opts := Options{
		DataDir:         t.TempDir(),
		InternalSecret:  "test-internal-secret-0123456789abcdef", //gitleaks:allow test-only fake secret
		BootstrapToken:  "mbadmin_test-bootstrap-token",
		ControlPlaneURL: server.URL,
		PublicBaseURL:   server.URL,
		KubeClient:      kube,
		Now:             clock.Now,
	}
	for _, fn := range configure {
		fn(&opts)
	}
	srv, err := New(opts)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	holder.Store(&handlerHolder{handler: srv.Handler()})
	t.Cleanup(func() {
		if closeErr := srv.Close(context.Background()); closeErr != nil {
			t.Errorf("Close() error = %v", closeErr)
		}
	})
	return &testEnv{
		t:       t,
		srv:     srv,
		opts:    opts,
		server:  server,
		baseURL: server.URL,
		clock:   clock,
		kube:    kube,
	}
}

type originTransport struct {
	base   http.RoundTripper
	origin string
}

func (t originTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	if clone.Header.Get("Origin") == "" {
		clone.Header.Set("Origin", t.origin)
	}
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(clone)
}

// adminHostTestHost is the default admin host (contract: gateway.admin_host
// unset resolves to localhost) used by management-plane test clients.
const adminHostTestHost = "localhost"

type adminHostTransport struct {
	base http.RoundTripper
}

func (t adminHostTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Host = adminHostTestHost
	if clone.Header.Get("Origin") == "" {
		clone.Header.Set("Origin", "http://"+adminHostTestHost)
	}
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(clone)
}

func newAPIHTTPClient() *http.Client {
	return &http.Client{Timeout: 20 * time.Second}
}

type bearerTransport struct {
	base  http.RoundTripper
	token string
}

func (t bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Header.Set("Authorization", "Bearer "+t.token)
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(clone)
}

func newClients(baseURL, token string, httpClient *http.Client) *apiClients {
	if httpClient == nil {
		httpClient = newAPIHTTPClient()
	}
	httpClient = &http.Client{
		Timeout:   httpClient.Timeout,
		Jar:       httpClient.Jar,
		Transport: adminHostTransport{base: httpClient.Transport},
	}
	if token != "" {
		httpClient = &http.Client{
			Timeout:   httpClient.Timeout,
			Transport: bearerTransport{base: httpClient.Transport, token: token},
		}
	}
	var options []connect.ClientOption
	return &apiClients{
		auth:     motherbasev1connect.NewAuthServiceClient(httpClient, baseURL, options...),
		config:   motherbasev1connect.NewConfigServiceClient(httpClient, baseURL, options...),
		workload: motherbasev1connect.NewWorkloadServiceClient(httpClient, baseURL, options...),
		artifact: motherbasev1connect.NewArtifactServiceClient(httpClient, baseURL, options...),
		secret:   motherbasev1connect.NewSecretServiceClient(httpClient, baseURL, options...),
		host:     motherbasev1connect.NewHostServiceClient(httpClient, baseURL, options...),
		logs:     motherbasev1connect.NewLogServiceClient(httpClient, baseURL, options...),
		sqlite:   motherbasev1connect.NewSQLiteServiceClient(httpClient, baseURL, options...),
		kv:       motherbasev1connect.NewKVServiceClient(httpClient, baseURL, options...),
		s3:       motherbasev1connect.NewS3ServiceClient(httpClient, baseURL, options...),
	}
}

func (e *testEnv) clients(token string) *apiClients {
	return newClients(e.baseURL, token, nil)
}

func (e *testEnv) setupAdmin() {
	e.t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		e.t.Fatalf("cookiejar.New() error = %v", err)
	}
	cookieHTTP := &http.Client{
		Jar:       jar,
		Timeout:   20 * time.Second,
		Transport: adminHostTransport{base: originTransport{base: http.DefaultTransport, origin: e.baseURL}},
	}
	e.cookies = newClients(e.baseURL, "", cookieHTTP)

	status, err := e.cookies.auth.GetAuthStatus(context.Background(), connect.NewRequest(&motherbasev1.GetAuthStatusRequest{}))
	if err != nil {
		e.t.Fatalf("GetAuthStatus() error = %v", err)
	}
	if !status.Msg.GetSetupRequired() {
		e.t.Fatalf("GetAuthStatus().SetupRequired = false, want true")
	}
	setupResp, err := e.cookies.auth.SetupAdmin(context.Background(), connect.NewRequest(&motherbasev1.SetupAdminRequest{
		BootstrapToken: e.opts.BootstrapToken,
		Username:       "admin",
		Password:       "admin-password-123",
	}))
	if err != nil {
		e.t.Fatalf("SetupAdmin() error = %v", err)
	}
	if setupResp.Msg.GetUser().GetRole() != motherbasev1.Role_ROLE_ADMIN {
		e.t.Fatalf("SetupAdmin() role = %v, want admin", setupResp.Msg.GetUser().GetRole())
	}
	tokenResp, err := e.cookies.auth.CreateAPIToken(context.Background(), connect.NewRequest(&motherbasev1.CreateAPITokenRequest{
		Name: "admin-token",
		Role: motherbasev1.Role_ROLE_ADMIN,
	}))
	if err != nil {
		e.t.Fatalf("CreateAPIToken() error = %v", err)
	}
	e.adminToken = tokenResp.Msg.GetSecret()
	if e.adminToken == "" {
		e.t.Fatal("CreateAPIToken() returned empty secret")
	}
	e.admin = e.clients(e.adminToken)
}

func (e *testEnv) upload(clients *apiClients, workload, filename, mediaType string, content []byte) (*motherbasev1.Artifact, error) {
	resp, err := clients.artifact.UploadArtifact(context.Background(), connect.NewRequest(&motherbasev1.UploadArtifactRequest{
		Workload:  workload,
		Filename:  filename,
		Content:   content,
		MediaType: mediaType,
	}))
	if err != nil {
		return nil, err
	}
	return resp.Msg.GetArtifact(), nil
}

func (e *testEnv) push(clients *apiClients, yaml string, artifacts map[string]string, baseRevision int64, force bool) (*motherbasev1.PushConfigResponse, error) {
	resp, err := clients.config.PushConfig(context.Background(), connect.NewRequest(&motherbasev1.PushConfigRequest{
		Yaml:            yaml,
		Message:         "test push",
		ArtifactDigests: artifacts,
		BaseRevision:    baseRevision,
		Force:           force,
	}))
	if err != nil {
		return nil, err
	}
	return resp.Msg, nil
}

func (e *testEnv) mustPush(yaml string, artifacts map[string]string) *motherbasev1.PushConfigResponse {
	e.t.Helper()
	resp, err := e.push(e.admin, yaml, artifacts, 0, false)
	if err != nil {
		e.t.Fatalf("PushConfig() error = %v", err)
	}
	return resp
}

func (e *testEnv) getConfig() *motherbasev1.ConfigRevision {
	e.t.Helper()
	resp, err := e.admin.config.GetConfig(context.Background(), connect.NewRequest(&motherbasev1.GetConfigRequest{}))
	if err != nil {
		e.t.Fatalf("GetConfig() error = %v", err)
	}
	return resp.Msg.GetConfig()
}

func (e *testEnv) listWorkloads() map[string]*motherbasev1.WorkloadStatus {
	e.t.Helper()
	resp, err := e.admin.workload.ListWorkloads(context.Background(), connect.NewRequest(&motherbasev1.ListWorkloadsRequest{}))
	if err != nil {
		e.t.Fatalf("ListWorkloads() error = %v", err)
	}
	out := make(map[string]*motherbasev1.WorkloadStatus, len(resp.Msg.GetWorkloads()))
	for _, workload := range resp.Msg.GetWorkloads() {
		out[workload.GetName()] = workload
	}
	return out
}

func baseConfigYAML(name string) string {
	return "project:\n  name: " + name + "\n  env: prod\ngateway:\n  rate_limit:\n    enabled: false\n"
}

func wantETag(yaml string, revision int64) string {
	sum := sha256.Sum256([]byte(yaml + strconv.FormatInt(revision, 10)))
	return hex.EncodeToString(sum[:])
}
