package control

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	motherbasev1 "github.com/tai-kun/motherbase/gen/go/motherbase/v1"
	"github.com/tai-kun/motherbase/internal/artifacts"
	"github.com/tai-kun/motherbase/internal/configspec"
	"github.com/tai-kun/motherbase/internal/store"
)

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func requireConnectCode(t *testing.T, err error, want connect.Code) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error with code %v, got nil", want)
	}
	if got := connect.CodeOf(err); got != want {
		t.Fatalf("error code = %v, want %v; error = %v", got, want, err)
	}
}

func getRaw(t *testing.T, url string, headers map[string]string) (status int, header http.Header, body []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, http.NoBody)
	if err != nil {
		t.Fatalf("NewRequest() error = %v", err)
	}
	for key, value := range headers {
		if key == "Host" {
			req.Host = value
			continue
		}
		req.Header.Set(key, value)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s error = %v", url, err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	return resp.StatusCode, resp.Header, data
}

func TestAuthConfigLifecycleAndProtectedTransition(t *testing.T) {
	env := newTestEnv(t)
	anon := env.clients("")

	status, err := anon.auth.GetAuthStatus(context.Background(), connect.NewRequest(&motherbasev1.GetAuthStatusRequest{}))
	if err != nil {
		t.Fatalf("GetAuthStatus() error = %v", err)
	}
	if !status.Msg.GetSetupRequired() || status.Msg.GetMode() != "builtin" || !status.Msg.GetPasswordEnabled() {
		t.Fatalf("GetAuthStatus() = %+v", status.Msg)
	}
	_, err = anon.auth.SetupAdmin(context.Background(), connect.NewRequest(&motherbasev1.SetupAdminRequest{
		BootstrapToken: "wrong-token",
		Username:       "admin",
		Password:       "admin-password-123",
	}))
	requireConnectCode(t, err, connect.CodePermissionDenied)

	env.setupAdmin()
	cookieStatus, err := env.cookies.auth.GetAuthStatus(context.Background(), connect.NewRequest(&motherbasev1.GetAuthStatusRequest{}))
	if err != nil {
		t.Fatalf("cookie GetAuthStatus() error = %v", err)
	}
	if !cookieStatus.Msg.GetAuthenticated() || cookieStatus.Msg.GetUser().GetUsername() != "admin" ||
		cookieStatus.Msg.GetUser().GetRole() != motherbasev1.Role_ROLE_ADMIN {
		t.Fatalf("cookie status = %+v", cookieStatus.Msg)
	}
	who, err := env.admin.auth.WhoAmI(context.Background(), connect.NewRequest(&motherbasev1.WhoAmIRequest{}))
	if err != nil {
		t.Fatalf("WhoAmI() error = %v", err)
	}
	if !who.Msg.GetAuthenticated() || who.Msg.GetAuthKind() != "api_token" {
		t.Fatalf("WhoAmI() = %+v", who.Msg)
	}

	viewerResp, err := env.admin.auth.CreateAPIToken(context.Background(), connect.NewRequest(&motherbasev1.CreateAPITokenRequest{
		Name: "viewer-token",
		Role: motherbasev1.Role_ROLE_VIEWER,
	}))
	if err != nil {
		t.Fatalf("CreateAPIToken(viewer) error = %v", err)
	}
	viewer := env.clients(viewerResp.Msg.GetSecret())

	_, err = anon.config.GetConfig(context.Background(), connect.NewRequest(&motherbasev1.GetConfigRequest{}))
	requireConnectCode(t, err, connect.CodeUnauthenticated)
	_, err = env.clients("mb_invalid").config.GetConfig(context.Background(), connect.NewRequest(&motherbasev1.GetConfigRequest{}))
	requireConnectCode(t, err, connect.CodeUnauthenticated)

	cfgResp, err := viewer.config.GetConfig(context.Background(), connect.NewRequest(&motherbasev1.GetConfigRequest{}))
	if err != nil {
		t.Fatalf("viewer GetConfig() error = %v", err)
	}
	initial := cfgResp.Msg.GetConfig()
	if initial.GetRevision() != 0 || initial.GetUpdatedAt() != "" || initial.GetMessage() != "" {
		t.Fatalf("initial config = %+v", initial)
	}
	if !strings.Contains(initial.GetYaml(), "name: motherbase") {
		t.Fatalf("initial YAML = %q", initial.GetYaml())
	}
	if initial.GetEtag() != sha256Hex([]byte(initial.GetYaml())) {
		t.Fatalf("initial etag = %q, want sha256 of YAML", initial.GetEtag())
	}
	_, err = viewer.config.PushConfig(context.Background(), connect.NewRequest(&motherbasev1.PushConfigRequest{Yaml: baseConfigYAML("demo")}))
	requireConnectCode(t, err, connect.CodePermissionDenied)

	schemaResp, err := viewer.config.GetSchema(context.Background(), connect.NewRequest(&motherbasev1.GetSchemaRequest{}))
	if err != nil {
		t.Fatalf("GetSchema() error = %v", err)
	}
	if !json.Valid([]byte(schemaResp.Msg.GetSchemaJson())) || !strings.Contains(schemaResp.Msg.GetSchemaJson(), `"project"`) {
		t.Fatalf("schema invalid or missing project: %q", schemaResp.Msg.GetSchemaJson()[:min(120, len(schemaResp.Msg.GetSchemaJson()))])
	}

	invalidDiff, err := viewer.config.DiffConfig(context.Background(), connect.NewRequest(&motherbasev1.DiffConfigRequest{
		Yaml: "project:\n  name: demo\n  unknown_field: true\n",
	}))
	if err != nil {
		t.Fatalf("DiffConfig(invalid) error = %v", err)
	}
	if invalidDiff.Msg.GetValid() || len(invalidDiff.Msg.GetErrors()) == 0 {
		t.Fatalf("invalid diff = %+v", invalidDiff.Msg)
	}
	validDiff, err := viewer.config.DiffConfig(context.Background(), connect.NewRequest(&motherbasev1.DiffConfigRequest{
		Yaml: baseConfigYAML("demo"),
	}))
	if err != nil {
		t.Fatalf("DiffConfig(valid) error = %v", err)
	}
	if !validDiff.Msg.GetValid() || len(validDiff.Msg.GetChanges()) == 0 || validDiff.Msg.GetDiff() == "" {
		t.Fatalf("valid diff = %+v", validDiff.Msg)
	}
	var sawNameChange bool
	for _, change := range validDiff.Msg.GetChanges() {
		if change.GetPath() == "project.name" && change.GetKind() == "change" && change.GetBefore() == "motherbase" && change.GetAfter() == "demo" {
			sawNameChange = true
		}
	}
	if !sawNameChange || !strings.Contains(validDiff.Msg.GetDiff(), "project.name") {
		t.Fatalf("valid diff missing project.name change: %+v", validDiff.Msg)
	}

	_, err = env.admin.config.PushConfig(context.Background(), connect.NewRequest(&motherbasev1.PushConfigRequest{Yaml: "project: ["}))
	requireConnectCode(t, err, connect.CodeInvalidArgument)

	pushResp, err := env.admin.config.PushConfig(context.Background(), connect.NewRequest(&motherbasev1.PushConfigRequest{
		Yaml:    baseConfigYAML("demo"),
		Message: "initial",
	}))
	if err != nil {
		t.Fatalf("PushConfig(demo) error = %v", err)
	}
	if !pushResp.Msg.GetChanged() || pushResp.Msg.GetConfig().GetRevision() != 1 ||
		pushResp.Msg.GetConfig().GetMessage() != "initial" ||
		len(pushResp.Msg.GetChanges()) == 0 || pushResp.Msg.GetDiff() == "" {
		t.Fatalf("push demo = %+v", pushResp.Msg)
	}
	if pushResp.Msg.GetConfig().GetEtag() != wantETag(pushResp.Msg.GetConfig().GetYaml(), 1) {
		t.Fatalf("push etag = %q, want revision-derived etag %q", pushResp.Msg.GetConfig().GetEtag(), wantETag(pushResp.Msg.GetConfig().GetYaml(), 1))
	}
	if _, parseErr := time.Parse(time.RFC3339, pushResp.Msg.GetConfig().GetUpdatedAt()); parseErr != nil {
		t.Fatalf("push updated_at = %q: %v", pushResp.Msg.GetConfig().GetUpdatedAt(), parseErr)
	}
	current := env.getConfig()
	if current.GetRevision() != 1 || current.GetYaml() != pushResp.Msg.GetConfig().GetYaml() || current.GetEtag() != pushResp.Msg.GetConfig().GetEtag() {
		t.Fatalf("GetConfig() = %+v, want push config", current)
	}

	noopResp, err := env.admin.config.PushConfig(context.Background(), connect.NewRequest(&motherbasev1.PushConfigRequest{
		Yaml:    baseConfigYAML("demo"),
		Message: "noop",
	}))
	if err != nil {
		t.Fatalf("PushConfig(noop) error = %v", err)
	}
	if noopResp.Msg.GetChanged() || noopResp.Msg.GetConfig().GetRevision() != 1 ||
		len(noopResp.Msg.GetChanges()) != 0 || noopResp.Msg.GetDiff() != "" {
		t.Fatalf("noop push = %+v", noopResp.Msg)
	}

	_, err = env.push(env.admin, baseConfigYAML("other"), nil, 99, false)
	requireConnectCode(t, err, connect.CodeAborted)
	if env.getConfig().GetRevision() != 1 {
		t.Fatalf("failed push changed config revision")
	}
	forced, err := env.push(env.admin, baseConfigYAML("other"), nil, 99, true)
	if err != nil {
		t.Fatalf("forced push error = %v", err)
	}
	if !forced.GetChanged() || forced.GetConfig().GetRevision() != 2 {
		t.Fatalf("forced push = %+v", forced)
	}
	based, err := env.push(env.admin, baseConfigYAML("third"), nil, 2, false)
	if err != nil {
		t.Fatalf("base-revision push error = %v", err)
	}
	if based.GetConfig().GetRevision() != 3 {
		t.Fatalf("base-revision push revision = %d, want 3", based.GetConfig().GetRevision())
	}

	code, headers, body := getRaw(t, env.baseURL+"/healthz", nil)
	if code != http.StatusOK || headers.Get("Content-Type") != "application/json" || !strings.Contains(string(body), `"status":"ok"`) {
		t.Fatalf("healthz = %d %q %q", code, headers.Get("Content-Type"), body)
	}
	headReq, err := http.NewRequestWithContext(context.Background(), http.MethodHead, env.baseURL+"/healthz", http.NoBody)
	if err != nil {
		t.Fatalf("HEAD request error = %v", err)
	}
	headResp, err := http.DefaultClient.Do(headReq)
	if err != nil {
		t.Fatalf("HEAD healthz error = %v", err)
	}
	headBody, _ := io.ReadAll(headResp.Body)
	_ = headResp.Body.Close()
	if headResp.StatusCode != http.StatusOK || len(headBody) != 0 {
		t.Fatalf("HEAD healthz = %d body=%q", headResp.StatusCode, headBody)
	}
	code, _, body = getRaw(t, env.baseURL+"/readyz", nil)
	if code != http.StatusOK || !strings.Contains(string(body), `"status":"ok"`) {
		t.Fatalf("readyz = %d %q", code, body)
	}
	code, headers, body = getRaw(t, env.baseURL+"/does-not-exist", nil)
	if code != http.StatusNotFound || headers.Get("Content-Type") != "application/json" || !strings.Contains(string(body), `"error":"not found"`) {
		t.Fatalf("unknown path = %d %q %q", code, headers.Get("Content-Type"), body)
	}
	code, _, _ = getRaw(t, env.baseURL+"/", map[string]string{"Host": adminHostTestHost})
	if code != http.StatusOK {
		t.Fatalf("UI root status = %d, want 200", code)
	}
	// Assert: UI root is withheld off the admin host (contract 2)
	code, _, _ = getRaw(t, env.baseURL+"/", nil)
	if code != http.StatusNotFound {
		t.Fatalf("UI root off admin host status = %d, want 404", code)
	}
}

func TestNewValidationDefaultsAndClose(t *testing.T) {
	validBase := func(dir string) Options {
		return Options{
			DataDir:         dir,
			InternalSecret:  "0123456789abcdef-test-secret", //gitleaks:allow test-only fake secret
			ControlPlaneURL: "http://localhost:8080/",
		}
	}
	if _, err := New(Options{ControlPlaneURL: "http://localhost:8080"}); err == nil ||
		!strings.Contains(err.Error(), "data dir is required") {
		t.Fatalf("New() with missing DataDir error = %v, want data dir required", err)
	}
	if _, err := New(Options{DataDir: t.TempDir(), ControlPlaneURL: "http://localhost:8080"}); err == nil ||
		!strings.Contains(err.Error(), "internal secret is required") {
		t.Fatalf("New() with missing internal secret error = %v, want internal secret required", err)
	}
	if _, err := New(Options{DataDir: t.TempDir(), InternalSecret: "short", ControlPlaneURL: "http://localhost:8080"}); err == nil ||
		!strings.Contains(err.Error(), "capability secret must be at least 16 bytes") {
		t.Fatalf("New() with short internal secret error = %v, want capability secret minimum", err)
	}
	badControl := validBase(t.TempDir())
	badControl.ControlPlaneURL = "ftp://localhost:8080"
	if _, err := New(badControl); err == nil ||
		!strings.Contains(err.Error(), "control plane URL must be an absolute http(s) URL") {
		t.Fatalf("New() with ftp control URL error = %v, want URL scheme guard", err)
	}
	badRunner := validBase(t.TempDir())
	badRunner.IsolateRunnerURL = "not-a-url"
	if _, err := New(badRunner); err == nil ||
		!strings.Contains(err.Error(), "isolate runner URL must be an absolute http(s) URL") {
		t.Fatalf("New() with invalid isolate runner URL error = %v, want runner URL guard", err)
	}
	badPort := validBase(t.TempDir())
	badPort.ControlPlanePort = 70000
	if _, err := New(badPort); err == nil ||
		!strings.Contains(err.Error(), "control plane port 70000 is out of range") {
		t.Fatalf("New() with invalid port error = %v, want port range guard", err)
	}
	badKey := validBase(t.TempDir())
	badKey.MasterKey = []byte{1, 2, 3}
	if _, err := New(badKey); err == nil ||
		!strings.Contains(err.Error(), "invalid master key") {
		t.Fatalf("New() with invalid master key error = %v, want master key guard", err)
	}
	badPublic := validBase(t.TempDir())
	badPublic.PublicBaseURL = "http://example.com/path"
	if _, err := New(badPublic); err == nil ||
		!strings.Contains(err.Error(), "base URL must not include a path") {
		t.Fatalf("New() with path in public base URL error = %v, want s3 base URL path guard", err)
	}

	dir := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatalf("Mkdir() error = %v", err)
	}
	opts := validBase(dir)
	srv, err := New(opts)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("Stat() error = %v", err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Fatalf("data dir permissions = %o, want 700", info.Mode().Perm())
	}
	if srv.opts.ControlPlaneURL != "http://localhost:8080" || srv.opts.PublicBaseURL != "http://localhost:8080" ||
		srv.opts.IsolateRunnerURL != defaultIsolateRunnerURL || srv.opts.Namespace != defaultNamespace ||
		srv.opts.Image != defaultImage || srv.opts.ControlPlanePort != defaultControlPort {
		t.Fatalf("normalized opts = %+v", srv.opts)
	}
	tls := srv.TLSConfig()
	if tls.Mode != "off" || tls.StorageDir != "" {
		t.Fatalf("TLSConfig() = %+v", tls)
	}
	if err := srv.Close(context.Background()); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if err := srv.Close(context.Background()); err != nil {
		t.Fatalf("second Close() error = %v", err)
	}
}

func TestStoredConfigHydrationAndACMETLSConfig(t *testing.T) {
	seedDir := t.TempDir()
	const seededYAML = `project:
  name: seeded
  env: prod
gateway:
  tls:
    mode: acme
    email: ops@example.com
    domains: [example.com, www.example.com]
  rate_limit:
    enabled: false
workloads:
  api:
    runtime: js-isolate
    artifact: dist/api.js
    visibility: public
`
	ctx := context.Background()
	parsed, err := configspec.Parse([]byte(seededYAML))
	if err != nil {
		t.Fatalf("Parse(seeded) error = %v", err)
	}
	encoded, err := configspec.EncodeYAML(parsed)
	if err != nil {
		t.Fatalf("EncodeYAML() error = %v", err)
	}
	seededStore, err := store.Open(filepath.Join(seedDir, "control.db"))
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	if _, err := seededStore.SaveConfig(ctx, string(encoded), "seeded", sha256Hex(encoded)); err != nil {
		t.Fatalf("SaveConfig() error = %v", err)
	}
	artifactStore, err := artifacts.New(seedDir, seededStore)
	if err != nil {
		t.Fatalf("artifacts.New() error = %v", err)
	}
	artifact, err := artifactStore.Upload(ctx, "api", "api.js", []byte("console.log('seeded')"), "text/javascript")
	if err != nil {
		t.Fatalf("Upload() error = %v", err)
	}
	if err := seededStore.SetWorkloadActiveArtifact(ctx, "api", artifact.Digest, artifact.Generation, time.Now()); err != nil {
		t.Fatalf("SetWorkloadActiveArtifact() error = %v", err)
	}
	if err := seededStore.Close(); err != nil {
		t.Fatalf("Close seeded store error = %v", err)
	}

	env := newTestEnv(t, func(o *Options) {
		o.DataDir = seedDir
	})
	env.setupAdmin()
	tls := env.srv.TLSConfig()
	if tls.Mode != "acme" || tls.Email != "ops@example.com" || len(tls.Domains) != 2 ||
		tls.Domains[0] != "example.com" || tls.Domains[1] != "www.example.com" ||
		tls.StorageDir != filepath.Join(seedDir, "acme") {
		t.Fatalf("TLSConfig() = %+v", tls)
	}
	tls.Domains[0] = "mutated.example"
	if got := env.srv.TLSConfig(); got.Domains[0] != "example.com" {
		t.Fatalf("TLSConfig() was mutated through returned slice: %+v", got)
	}
	configResp, err := env.admin.config.GetConfig(context.Background(), connect.NewRequest(&motherbasev1.GetConfigRequest{}))
	if err != nil {
		t.Fatalf("GetConfig() error = %v", err)
	}
	if configResp.Msg.GetConfig().GetRevision() != 1 || !strings.Contains(configResp.Msg.GetConfig().GetYaml(), "name: seeded") {
		t.Fatalf("stored config = %+v", configResp.Msg.GetConfig())
	}
	expectedETag := wantETag(configResp.Msg.GetConfig().GetYaml(), 1)
	if configResp.Msg.GetConfig().GetEtag() != expectedETag {
		t.Fatalf("stored legacy etag = %q, want corrected %q", configResp.Msg.GetConfig().GetEtag(), expectedETag)
	}
	storedRevision, err := env.srv.store.CurrentConfig(context.Background())
	if err != nil || storedRevision.ETag != expectedETag {
		t.Fatalf("persisted corrected etag = %+v, %v", storedRevision, err)
	}
	workloads := env.listWorkloads()
	api := workloads["api"]
	if api == nil || api.GetStatus() != "deployed" || api.GetActiveDigest() != artifact.Digest || api.GetActiveGeneration() != artifact.Generation {
		t.Fatalf("hydrated workload status = %+v", api)
	}

	customDir := t.TempDir()
	const customStorageYAML = `project:
  name: custom-storage
  env: prod
gateway:
  tls:
    mode: acme
    email: ops@example.com
    domains: [example.com]
    storage_dir: /custom/acme
  rate_limit:
    enabled: false
`
	customSpec, err := configspec.Parse([]byte(customStorageYAML))
	if err != nil {
		t.Fatalf("Parse(custom storage) error = %v", err)
	}
	customEncoded, err := configspec.EncodeYAML(customSpec)
	if err != nil {
		t.Fatalf("EncodeYAML(custom storage) error = %v", err)
	}
	customStore, err := store.Open(filepath.Join(customDir, "control.db"))
	if err != nil {
		t.Fatalf("store.Open(custom storage) error = %v", err)
	}
	if _, err := customStore.SaveConfig(ctx, string(customEncoded), "custom-storage", wantETag(string(customEncoded), 1)); err != nil {
		t.Fatalf("SaveConfig(custom storage) error = %v", err)
	}
	if err := customStore.Close(); err != nil {
		t.Fatalf("Close(custom storage store) error = %v", err)
	}
	customEnv := newTestEnv(t, func(o *Options) {
		o.DataDir = customDir
	})
	if got := customEnv.srv.TLSConfig(); got.Mode != "acme" || got.StorageDir != "/custom/acme" {
		t.Fatalf("TLSConfig(custom storage) = %+v", got)
	}
}

func TestLoggerTeesConsoleAndStore(t *testing.T) {
	var console bytes.Buffer
	env := newTestEnv(t, func(o *Options) {
		o.Logger = slog.New(slog.NewTextHandler(&console, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	env.setupAdmin()
	env.mustPush(baseConfigYAML("demo"), nil)
	if !strings.Contains(console.String(), "configuration pushed") || !strings.Contains(console.String(), "revision=1") {
		t.Fatalf("console log = %q", console.String())
	}
	logsResp, err := env.admin.logs.ListLogs(context.Background(), connect.NewRequest(&motherbasev1.ListLogsRequest{Limit: 50}))
	if err != nil {
		t.Fatalf("ListLogs() error = %v", err)
	}
	found := false
	for _, entry := range logsResp.Msg.GetEntries() {
		if entry.GetSource() == "control" && entry.GetMessage() == "configuration pushed" {
			found = true
			if !strings.Contains(entry.GetAttrsJson(), `"revision":1`) {
				t.Fatalf("control log attrs = %q", entry.GetAttrsJson())
			}
		}
		if strings.Contains(entry.GetMessage(), "admin-password-123") || strings.Contains(entry.GetAttrsJson(), "admin-password-123") {
			t.Fatalf("password leaked into logs: %+v", entry)
		}
	}
	if !found {
		t.Fatalf("persisted control log not found in %+v", logsResp.Msg.GetEntries())
	}
}
