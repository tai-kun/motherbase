package control

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	motherbasev1 "github.com/tai-kun/motherbase/gen/go/motherbase/v1"
	"github.com/tai-kun/motherbase/internal/artifacts"
	"github.com/tai-kun/motherbase/internal/configspec"
	"github.com/tai-kun/motherbase/internal/principal"
	runtimek8s "github.com/tai-kun/motherbase/internal/runtime/k8s"
	"github.com/tai-kun/motherbase/internal/runtime/protocol"
	"github.com/tai-kun/motherbase/internal/store"
)

func adminDirectContext() context.Context {
	return principal.WithContext(context.Background(), principal.Principal{
		Kind:     principal.KindAPIToken,
		Username: "admin",
		Role:     principal.RoleAdmin,
	})
}

func TestPushConfigAtomicOnContextCancelAndStoreFailure(t *testing.T) {
	t.Run("context cancel", func(t *testing.T) {
		env := newTestEnv(t)
		env.setupAdmin()
		env.mustPush(baseConfigYAML("stable"), nil)
		before := env.srv.currentState()
		beforeYAML := env.getConfig().GetYaml()

		ctx, cancel := context.WithCancel(adminDirectContext())
		cancel()
		_, err := env.srv.PushConfig(ctx, connect.NewRequest(&motherbasev1.PushConfigRequest{
			Yaml:    baseConfigYAML("cancelled"),
			Message: "cancelled",
		}))
		requireConnectCode(t, err, connect.CodeCanceled)

		after := env.srv.currentState()
		if after != before || after.revision.Revision != 1 || after.revision.YAML != beforeYAML {
			t.Fatalf("snapshot changed after cancelled push: before=%d after=%+v", before.revision.Revision, after.revision)
		}
		persisted, err := env.srv.store.CurrentConfig(context.Background())
		if err != nil {
			t.Fatalf("CurrentConfig() error = %v", err)
		}
		if persisted.Revision != 1 || persisted.YAML != beforeYAML {
			t.Fatalf("persisted config changed after cancelled push: %+v", persisted)
		}
	})

	t.Run("store failure", func(t *testing.T) {
		dir := t.TempDir()
		env := newTestEnv(t, func(o *Options) {
			o.DataDir = dir
		})
		env.setupAdmin()
		env.mustPush(baseConfigYAML("stable"), nil)
		before := env.srv.currentState()
		beforeYAML := env.getConfig().GetYaml()
		if err := env.srv.store.Close(); err != nil {
			t.Fatalf("store.Close() error = %v", err)
		}
		_, err := env.srv.PushConfig(adminDirectContext(), connect.NewRequest(&motherbasev1.PushConfigRequest{
			Yaml:    baseConfigYAML("broken"),
			Message: "broken",
		}))
		if err == nil {
			t.Fatal("PushConfig() with closed store succeeded")
		}
		if code := connect.CodeOf(err); code != connect.CodeInternal {
			t.Fatalf("PushConfig() error code = %v, want internal", code)
		}
		after := env.srv.currentState()
		if after != before || after.revision.Revision != 1 || after.revision.YAML != beforeYAML {
			t.Fatalf("snapshot changed after store failure: %+v", after.revision)
		}
		if err := env.srv.Close(context.Background()); err != nil {
			t.Fatalf("Close() error = %v", err)
		}
		reopened, err := store.Open(filepath.Join(dir, "control.db"))
		if err != nil {
			t.Fatalf("store.Open() error = %v", err)
		}
		defer func() { _ = reopened.Close() }()
		persisted, err := reopened.CurrentConfig(context.Background())
		if err != nil {
			t.Fatalf("CurrentConfig() error = %v", err)
		}
		if persisted.Revision != 1 || persisted.YAML != beforeYAML {
			t.Fatalf("persisted config changed after store failure: %+v", persisted)
		}
	})
}

func TestArtifactOnlyETagStableAcrossRestartAndRollback(t *testing.T) {
	dir := t.TempDir()
	const yaml = `project:
  name: etag
  env: prod
gateway:
  rate_limit:
    enabled: false
databases:
  main:
    type: sqlite
workloads:
  api:
    runtime: js-isolate
    artifact: dist/api.js
    visibility: public
    secrets: [API_KEY]
  worker:
    runtime: go-pod
    artifact: dist/worker.js
    visibility: internal
    secrets: [API_KEY]
`
	env := newTestEnv(t, func(o *Options) {
		o.DataDir = dir
	})
	env.setupAdmin()
	adminToken := env.adminToken
	ctx := context.Background()
	if _, err := env.admin.secret.SetSecret(ctx, connect.NewRequest(&motherbasev1.SetSecretRequest{Name: "API_KEY", Value: "value-v1"})); err != nil {
		t.Fatalf("SetSecret(v1) error = %v", err)
	}
	if _, err := env.admin.secret.SetSecret(ctx, connect.NewRequest(&motherbasev1.SetSecretRequest{Name: "API_KEY", Value: "value-v2"})); err != nil {
		t.Fatalf("SetSecret(v2) error = %v", err)
	}

	v1, err := env.upload(env.admin, "api", "api.js", "text/javascript", []byte("v1"))
	if err != nil {
		t.Fatalf("upload v1 error = %v", err)
	}
	v2, err := env.upload(env.admin, "api", "api.js", "text/javascript", []byte("v2"))
	if err != nil {
		t.Fatalf("upload v2 error = %v", err)
	}
	workerArtifact, err := env.upload(env.admin, "worker", "worker.js", "text/javascript", []byte("worker"))
	if err != nil {
		t.Fatalf("upload worker error = %v", err)
	}
	first, err := env.push(env.admin, yaml, map[string]string{"api": v1.GetDigest(), "worker": workerArtifact.GetDigest()}, 0, false)
	if err != nil {
		t.Fatalf("first push error = %v", err)
	}
	if first.GetConfig().GetRevision() != 1 || first.GetConfig().GetEtag() != wantETag(first.GetConfig().GetYaml(), 1) {
		t.Fatalf("first push = %+v", first.GetConfig())
	}
	canonicalYAML := first.GetConfig().GetYaml()
	second, err := env.push(env.admin, yaml, map[string]string{"api": v2.GetDigest(), "worker": workerArtifact.GetDigest()}, 0, false)
	if err != nil {
		t.Fatalf("artifact-only push error = %v", err)
	}
	if second.GetConfig().GetRevision() != 2 || second.GetConfig().GetEtag() != wantETag(canonicalYAML, 2) {
		t.Fatalf("artifact-only push = %+v", second.GetConfig())
	}
	if _, err := env.admin.sqlite.Exec(ctx, connect.NewRequest(&motherbasev1.ExecRequest{
		Database: "main",
		Sql:      "CREATE TABLE notes (id INTEGER PRIMARY KEY AUTOINCREMENT, body TEXT)",
	})); err != nil {
		t.Fatalf("SQLite Exec(CREATE) error = %v", err)
	}
	if _, err := env.admin.sqlite.Exec(ctx, connect.NewRequest(&motherbasev1.ExecRequest{
		Database: "main",
		Sql:      "INSERT INTO notes (body) VALUES ('persisted')",
	})); err != nil {
		t.Fatalf("SQLite Exec(INSERT) error = %v", err)
	}
	if err := env.srv.Close(ctx); err != nil {
		t.Fatalf("first Close() error = %v", err)
	}

	restarted := newTestEnv(t, func(o *Options) {
		o.DataDir = dir
	})
	restarted.admin = restarted.clients(adminToken)
	afterRestart := restarted.getConfig()
	if afterRestart.GetRevision() != 2 || afterRestart.GetEtag() != wantETag(canonicalYAML, 2) ||
		afterRestart.GetYaml() != canonicalYAML {
		t.Fatalf("config after restart = %+v", afterRestart)
	}
	secretResp, err := restarted.admin.secret.ListSecrets(ctx, connect.NewRequest(&motherbasev1.ListSecretsRequest{}))
	if err != nil {
		t.Fatalf("ListSecrets() error = %v", err)
	}
	secrets := secretResp.Msg.GetSecrets()
	if len(secrets) != 1 || secrets[0].GetName() != "API_KEY" || secrets[0].GetGeneration() != 2 ||
		secrets[0].GetActiveVersion() != 2 || secrets[0].GetPreviousVersion() != 1 {
		t.Fatalf("secrets after restart = %+v", secrets)
	}
	queryResp, err := restarted.admin.sqlite.Query(ctx, connect.NewRequest(&motherbasev1.QueryRequest{
		Database: "main",
		Sql:      "SELECT body FROM notes",
	}))
	if err != nil {
		t.Fatalf("SQLite Query after restart error = %v", err)
	}
	queryResult := queryResp.Msg.GetResult()
	if queryResult.GetRowCount() != 1 || len(queryResult.GetRowsJson()) != 1 || queryResult.GetRowsJson()[0] != `["persisted"]` {
		t.Fatalf("SQLite after restart = %+v", queryResult)
	}
	workerToken := WorkloadBootstrapToken(restarted.opts.InternalSecret, "worker")
	status, _, body := rawRequest(t, http.MethodGet, restarted.baseURL+protocol.PodBootstrapPath("worker"), nil, map[string]string{
		protocol.WorkloadTokenHeader: workerToken,
	})
	if status != http.StatusOK {
		t.Fatalf("pod bootstrap after restart status = %d body=%s", status, body)
	}
	var bootstrap protocol.PodBootstrap
	if err := json.Unmarshal(body, &bootstrap); err != nil {
		t.Fatalf("decode pod bootstrap after restart: %v", err)
	}
	if bootstrap.ArtifactDigest != workerArtifact.GetDigest() ||
		bootstrap.Secrets["API_KEY"] != "value-v2" || bootstrap.Secrets["API_KEY_PREVIOUS"] != "value-v1" {
		t.Fatalf("pod bootstrap after restart = %+v", bootstrap)
	}
	status, body = fetchIsolateConfig(t, restarted, "api", v2.GetDigest(), restarted.opts.InternalSecret)
	if status != http.StatusOK {
		t.Fatalf("isolate config after restart status = %d body=%s", status, body)
	}
	var isolateCfg protocol.IsolateRuntimeConfig
	if err := json.Unmarshal(body, &isolateCfg); err != nil {
		t.Fatalf("decode isolate config after restart: %v", err)
	}
	if isolateCfg.Secrets["API_KEY"] != "value-v2" || isolateCfg.Secrets["API_KEY_PREVIOUS"] != "value-v1" {
		t.Fatalf("isolate config secrets after restart = %+v", isolateCfg.Secrets)
	}

	rollbackResp, err := restarted.admin.workload.RollbackWorkload(ctx, connect.NewRequest(&motherbasev1.RollbackWorkloadRequest{
		Name:       "api",
		Generation: 0,
	}))
	if err != nil {
		t.Fatalf("RollbackWorkload() error = %v", err)
	}
	if rollbackResp.Msg.GetWorkload().GetActiveDigest() != v1.GetDigest() ||
		rollbackResp.Msg.GetWorkload().GetActiveGeneration() != 1 {
		t.Fatalf("rollback workload = %+v", rollbackResp.Msg.GetWorkload())
	}
	afterRollback := restarted.getConfig()
	if afterRollback.GetRevision() != 3 || afterRollback.GetEtag() != wantETag(canonicalYAML, 3) ||
		afterRollback.GetYaml() != canonicalYAML {
		t.Fatalf("config after rollback = %+v", afterRollback)
	}
	if err := restarted.srv.Close(ctx); err != nil {
		t.Fatalf("second Close() error = %v", err)
	}

	reopened := newTestEnv(t, func(o *Options) {
		o.DataDir = dir
	})
	reopened.admin = reopened.clients(adminToken)
	afterRollbackRestart := reopened.getConfig()
	if afterRollbackRestart.GetRevision() != 3 ||
		afterRollbackRestart.GetEtag() != wantETag(canonicalYAML, 3) ||
		afterRollbackRestart.GetYaml() != canonicalYAML {
		t.Fatalf("config after rollback restart = %+v", afterRollbackRestart)
	}
}

func sensitiveBaselineYAML() string {
	return `project:
  name: sensitive
  env: prod
gateway:
  rate_limit:
    enabled: false
databases:
  main:
    type: sqlite
workloads:
  api:
    runtime: js-isolate
    artifact: dist/api.js
    visibility: public
    triggers:
      - type: http
        route: /api/*
        methods: [GET]
  worker:
    runtime: go-pod
    artifact: dist/worker.js
    visibility: public
    triggers:
      - type: http
        route: /worker/*
        methods: [GET]
`
}

func withGatewayExtra(base, extra string) string {
	return strings.Replace(base, "gateway:\n  rate_limit:\n    enabled: false\n", "gateway:\n  rate_limit:\n    enabled: false\n"+extra, 1)
}

func withAPIWorkloadExtra(base, extra string) string {
	block := "  api:\n    runtime: js-isolate\n    artifact: dist/api.js\n    visibility: public\n"
	return strings.Replace(base, block, block+extra, 1)
}

func withWorkerWorkloadExtra(base, extra string) string {
	block := "  worker:\n    runtime: go-pod\n    artifact: dist/worker.js\n    visibility: public\n"
	return strings.Replace(base, block, block+extra, 1)
}

func withAPIVisibility(base, visibility string) string {
	block := "  api:\n    runtime: js-isolate\n    artifact: dist/api.js\n    visibility: public\n"
	replacement := strings.Replace(block, "visibility: public", "visibility: "+visibility, 1)
	return strings.Replace(base, block, replacement, 1)
}

func TestOperatorSensitiveConfigAdminGate(t *testing.T) {
	env := newTestEnv(t)
	env.setupAdmin()
	ctx := context.Background()
	baseline := sensitiveBaselineYAML()
	env.mustPush(baseline, nil)

	operatorResp, err := env.admin.auth.CreateAPIToken(ctx, connect.NewRequest(&motherbasev1.CreateAPITokenRequest{
		Name: "operator-token",
		Role: motherbasev1.Role_ROLE_OPERATOR,
	}))
	if err != nil {
		t.Fatalf("CreateAPIToken(operator) error = %v", err)
	}
	operator := env.clients(operatorResp.Msg.GetSecret())

	nonSensitive := withAPIWorkloadExtra(baseline, "    resources:\n      memory: 256Mi\n")
	if _, err := env.push(operator, nonSensitive, nil, 0, false); err != nil {
		t.Fatalf("operator non-sensitive push error = %v", err)
	}
	env.mustPush(baseline, nil)

	const perimeterAuth = `auth:
  mode: perimeter
  perimeter:
    tailscale:
      trusted_cidrs: ["100.64.0.0/10"]
      header_trusted_proxies: ["127.0.0.1"]
`
	cases := []struct {
		name      string
		yaml      string
		adminCode connect.Code
	}{
		{name: "auth", yaml: baseline + perimeterAuth},
		{
			name:      "gateway.tls",
			yaml:      withGatewayExtra(baseline, "  tls:\n    mode: custom\n    cert_file: /etc/motherbase/cert.pem\n    key_file: /etc/motherbase/key.pem\n"),
			adminCode: connect.CodeFailedPrecondition,
		},
		{
			name: "gateway.cors",
			yaml: withGatewayExtra(baseline, "  cors:\n    allowed_origins: [https://app.example]\n"),
		},
		{
			name: "gateway.security_headers",
			yaml: withGatewayExtra(baseline, "  security_headers:\n    frame_options: SAMEORIGIN\n"),
		},
		{
			name: "gateway.rate_limit",
			yaml: strings.Replace(baseline, "enabled: false", "enabled: true", 1),
		},
		{
			name: "workloads.secrets",
			yaml: withAPIWorkloadExtra(baseline, "    secrets: [API_KEY]\n"),
		},
		{
			name: "workloads.bindings",
			yaml: withAPIWorkloadExtra(baseline, "    bindings:\n      DB:\n        resource: databases.main\n        access: r\n"),
		},
		{
			name: "workloads.allow_requests_from",
			yaml: withAPIWorkloadExtra(baseline, "    allow_requests_from:\n      - app: worker\n        methods: [GET]\n        paths: [\"/api/*\"]\n"),
		},
		{
			name: "workloads.visibility",
			yaml: withAPIVisibility(baseline, "protected"),
		},
		{
			name: "workloads.egress",
			yaml: withWorkerWorkloadExtra(baseline, "    egress: allow\n"),
		},
		{
			name: "databases.remove",
			yaml: strings.Replace(baseline, "databases:\n  main:\n    type: sqlite\n", "", 1),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := env.getConfig().GetRevision()
			_, err := env.push(operator, tc.yaml, nil, 0, false)
			requireConnectCode(t, err, connect.CodePermissionDenied)
			if got := env.getConfig().GetRevision(); got != before {
				t.Fatalf("operator denied push changed revision from %d to %d", before, got)
			}
			_, err = env.push(env.admin, tc.yaml, nil, 0, false)
			if tc.adminCode != 0 {
				requireConnectCode(t, err, tc.adminCode)
				if got := env.getConfig().GetRevision(); got != before {
					t.Fatalf("rejected admin push of %s changed revision from %d to %d", tc.name, before, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("admin push of %s error = %v", tc.name, err)
			}
			if _, err := env.push(env.admin, baseline, nil, 0, false); err != nil {
				t.Fatalf("admin restore of %s error = %v", tc.name, err)
			}
		})
	}
}

func TestForceDeleteProtectedAdminGate(t *testing.T) {
	const protectedYAML = `project:
  name: protected
  env: prod
gateway:
  rate_limit:
    enabled: false
databases:
  main:
    type: sqlite
    deletion_protection: true
`
	withoutDB := strings.Replace(protectedYAML, "databases:\n  main:\n    type: sqlite\n    deletion_protection: true\n", "", 1)
	unprotected := strings.Replace(protectedYAML, "deletion_protection: true", "deletion_protection: false", 1)

	t.Run("operator denied", func(t *testing.T) {
		env := newTestEnv(t)
		env.setupAdmin()
		ctx := context.Background()
		env.mustPush(protectedYAML, nil)
		operatorResp, err := env.admin.auth.CreateAPIToken(ctx, connect.NewRequest(&motherbasev1.CreateAPITokenRequest{
			Name: "operator-token",
			Role: motherbasev1.Role_ROLE_OPERATOR,
		}))
		if err != nil {
			t.Fatalf("CreateAPIToken(operator) error = %v", err)
		}
		operator := env.clients(operatorResp.Msg.GetSecret())
		for _, tc := range []struct {
			name  string
			yaml  string
			force bool
		}{
			{name: "force flag on unchanged config", yaml: protectedYAML, force: true},
			{name: "delete protected database", yaml: withoutDB, force: false},
			{name: "force delete protected database", yaml: withoutDB, force: true},
			{name: "disable protection", yaml: unprotected, force: false},
			{name: "force disable protection", yaml: unprotected, force: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, err := operator.config.PushConfig(ctx, connect.NewRequest(&motherbasev1.PushConfigRequest{
					Yaml:                 tc.yaml,
					ForceDeleteProtected: tc.force,
				}))
				requireConnectCode(t, err, connect.CodePermissionDenied)
				if env.getConfig().GetRevision() != 1 {
					t.Fatalf("denied push changed revision to %d", env.getConfig().GetRevision())
				}
			})
		}
	})

	t.Run("admin allowed", func(t *testing.T) {
		env := newTestEnv(t)
		env.setupAdmin()
		ctx := context.Background()
		env.mustPush(protectedYAML, nil)
		_, err := env.push(env.admin, withoutDB, nil, 0, false)
		requireConnectCode(t, err, connect.CodeFailedPrecondition)
		_, err = env.push(env.admin, unprotected, nil, 0, false)
		requireConnectCode(t, err, connect.CodeFailedPrecondition)
		if !strings.Contains(err.Error(), "deletion protection") {
			t.Fatalf("admin disable protection without force error = %v, want deletion protection", err)
		}
		if env.getConfig().GetRevision() != 1 {
			t.Fatalf("rejected disable protection changed revision to %d", env.getConfig().GetRevision())
		}
		beforeForce := env.getConfig()
		for _, tc := range []struct {
			name string
			yaml string
		}{
			{name: "force flag does not remove protected database", yaml: withoutDB},
			{name: "force flag does not disable protection", yaml: unprotected},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, err := env.admin.config.PushConfig(ctx, connect.NewRequest(&motherbasev1.PushConfigRequest{
					Yaml:  tc.yaml,
					Force: true,
				}))
				requireConnectCode(t, err, connect.CodeFailedPrecondition)
				if !strings.Contains(err.Error(), "deletion protection") {
					t.Fatalf("admin force flag push error = %v, want deletion protection", err)
				}
				after := env.getConfig()
				if after.GetRevision() != beforeForce.GetRevision() || after.GetYaml() != beforeForce.GetYaml() {
					t.Fatalf("rejected force flag push changed config: before=%+v after=%+v", beforeForce, after)
				}
			})
		}
		disabled, err := env.admin.config.PushConfig(ctx, connect.NewRequest(&motherbasev1.PushConfigRequest{
			Yaml:                 unprotected,
			ForceDeleteProtected: true,
		}))
		if err != nil {
			t.Fatalf("admin force disable protection error = %v", err)
		}
		if !disabled.Msg.GetChanged() || disabled.Msg.GetConfig().GetRevision() != 2 {
			t.Fatalf("admin force disable protection = %+v", disabled.Msg)
		}
		if _, err := env.push(env.admin, protectedYAML, nil, 0, false); err != nil {
			t.Fatalf("restore protected DB error = %v", err)
		}
		removed, err := env.admin.config.PushConfig(ctx, connect.NewRequest(&motherbasev1.PushConfigRequest{
			Yaml:                 withoutDB,
			ForceDeleteProtected: true,
		}))
		if err != nil {
			t.Fatalf("admin force remove protected DB error = %v", err)
		}
		if !removed.Msg.GetChanged() || removed.Msg.GetConfig().GetRevision() != 4 {
			t.Fatalf("admin force remove protected DB = %+v", removed.Msg)
		}
	})
}

func TestOperatorArtifactActivationSecretGate(t *testing.T) {
	env := newTestEnv(t)
	env.setupAdmin()
	ctx := context.Background()
	operatorResp, err := env.admin.auth.CreateAPIToken(ctx, connect.NewRequest(&motherbasev1.CreateAPITokenRequest{
		Name: "operator-token",
		Role: motherbasev1.Role_ROLE_OPERATOR,
	}))
	if err != nil {
		t.Fatalf("CreateAPIToken(operator) error = %v", err)
	}
	operator := env.clients(operatorResp.Msg.GetSecret())

	apiV1, err := env.upload(env.admin, "api", "api.js", "text/javascript", []byte("api-v1"))
	if err != nil {
		t.Fatal(err)
	}
	apiV2, err := env.upload(env.admin, "api", "api.js", "text/javascript", []byte("api-v2"))
	if err != nil {
		t.Fatal(err)
	}
	workerV1, err := env.upload(env.admin, "worker", "worker.js", "text/javascript", []byte("worker-v1"))
	if err != nil {
		t.Fatal(err)
	}
	workerV2, err := env.upload(env.admin, "worker", "worker.js", "text/javascript", []byte("worker-v2"))
	if err != nil {
		t.Fatal(err)
	}
	const baseline = `project:
  name: secret-artifacts
  env: prod
gateway:
  rate_limit:
    enabled: false
workloads:
  api:
    runtime: js-isolate
    artifact: dist/api.js
    visibility: protected
    secrets: [API_KEY]
  worker:
    runtime: js-isolate
    artifact: dist/worker.js
    visibility: public
`
	if _, err := env.push(env.admin, baseline, map[string]string{
		"api":    apiV1.GetDigest(),
		"worker": workerV1.GetDigest(),
	}, 0, false); err != nil {
		t.Fatalf("baseline push error = %v", err)
	}
	if _, err := env.push(operator, baseline, map[string]string{
		"api":    apiV1.GetDigest(),
		"worker": workerV2.GetDigest(),
	}, 0, false); err != nil {
		t.Fatalf("operator non-secret artifact activation error = %v", err)
	}
	if env.getConfig().GetRevision() != 2 {
		t.Fatalf("revision after non-secret activation = %d, want 2", env.getConfig().GetRevision())
	}
	_, err = env.push(operator, baseline, map[string]string{"api": apiV2.GetDigest()}, 0, false)
	requireConnectCode(t, err, connect.CodePermissionDenied)
	if env.getConfig().GetRevision() != 2 {
		t.Fatalf("denied secret artifact activation changed revision to %d", env.getConfig().GetRevision())
	}
	if _, err := env.push(env.admin, baseline, map[string]string{"api": apiV2.GetDigest()}, 0, false); err != nil {
		t.Fatalf("admin secret artifact activation error = %v", err)
	}
	if env.getConfig().GetRevision() != 3 {
		t.Fatalf("revision after admin secret activation = %d, want 3", env.getConfig().GetRevision())
	}

	_, err = operator.workload.RollbackWorkload(ctx, connect.NewRequest(&motherbasev1.RollbackWorkloadRequest{
		Name:       "api",
		Generation: 0,
	}))
	requireConnectCode(t, err, connect.CodePermissionDenied)
	if _, err := env.admin.workload.RollbackWorkload(ctx, connect.NewRequest(&motherbasev1.RollbackWorkloadRequest{
		Name:       "api",
		Generation: 0,
	})); err != nil {
		t.Fatalf("admin secret workload rollback error = %v", err)
	}
	apiStatus := env.listWorkloads()["api"]
	if apiStatus.GetActiveDigest() != apiV1.GetDigest() || apiStatus.GetActiveGeneration() != apiV1.GetGeneration() {
		t.Fatalf("api after admin rollback = %+v", apiStatus)
	}
	if _, err := operator.workload.RollbackWorkload(ctx, connect.NewRequest(&motherbasev1.RollbackWorkloadRequest{
		Name:       "worker",
		Generation: 0,
	})); err != nil {
		t.Fatalf("operator non-secret rollback error = %v", err)
	}
	workerStatus := env.listWorkloads()["worker"]
	if workerStatus.GetActiveDigest() != workerV1.GetDigest() || workerStatus.GetActiveGeneration() != workerV1.GetGeneration() {
		t.Fatalf("worker after operator rollback = %+v", workerStatus)
	}

	pathChanged := strings.Replace(baseline, "artifact: dist/api.js", "artifact: dist/api-v2.js", 1)
	_, err = env.push(operator, pathChanged, nil, 0, false)
	requireConnectCode(t, err, connect.CodePermissionDenied)
}

func countOpenFDsForPath(t *testing.T, target string) int {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Skipf("cannot inspect /proc/self/fd: %v", err)
	}
	wanted := filepath.Clean(target)
	count := 0
	for _, entry := range entries {
		linked, readErr := os.Readlink("/proc/self/fd/" + entry.Name())
		if readErr != nil {
			continue
		}
		linked = strings.TrimSuffix(linked, " (deleted)")
		if filepath.Clean(linked) == wanted {
			count++
		}
	}
	return count
}

func TestPushConfigPurgesRemovedKVNamespaceAndEvictsSQLitePools(t *testing.T) {
	env := newTestEnv(t)
	env.setupAdmin()
	ctx := context.Background()
	const withResources = `project:
  name: cleanup
  env: prod
gateway:
  rate_limit:
    enabled: false
databases:
  main:
    type: sqlite
kv:
  cache: {}
`
	const kvOnly = `project:
  name: cleanup
  env: prod
gateway:
  rate_limit:
    enabled: false
kv:
  cache: {}
`
	const withoutResources = `project:
  name: cleanup
  env: prod
gateway:
  rate_limit:
    enabled: false
`
	env.mustPush(withResources, nil)

	if _, err := env.admin.kv.Set(ctx, connect.NewRequest(&motherbasev1.KVSetRequest{
		Namespace: "cache",
		Key:       "key",
		Value:     []byte("old-value"),
	})); err != nil {
		t.Fatalf("KV Set() error = %v", err)
	}
	leaseResp, err := env.admin.kv.LeaseAcquire(ctx, connect.NewRequest(&motherbasev1.LeaseAcquireRequest{
		Namespace:  "cache",
		Name:       "lock",
		Holder:     "holder-a",
		TtlSeconds: 30,
	}))
	if err != nil || !leaseResp.Msg.GetAcquired() || leaseResp.Msg.GetFencingToken() != 1 {
		t.Fatalf("LeaseAcquire() = %+v, %v", leaseResp, err)
	}
	if _, err := env.admin.kv.LeaseRelease(ctx, connect.NewRequest(&motherbasev1.LeaseReleaseRequest{
		Namespace: "cache",
		Name:      "lock",
		LeaseId:   leaseResp.Msg.GetLeaseId(),
	})); err != nil {
		t.Fatalf("LeaseRelease() error = %v", err)
	}
	if _, err := env.admin.sqlite.Exec(ctx, connect.NewRequest(&motherbasev1.ExecRequest{
		Database: "main",
		Sql:      "CREATE TABLE items (id INTEGER PRIMARY KEY)",
	})); err != nil {
		t.Fatalf("SQLite Exec() error = %v", err)
	}
	if _, err := env.admin.sqlite.Query(ctx, connect.NewRequest(&motherbasev1.QueryRequest{
		Database: "main",
		Sql:      "SELECT COUNT(*) FROM items",
	})); err != nil {
		t.Fatalf("SQLite Query() error = %v", err)
	}
	dbPath := filepath.Join(env.srv.opts.DataDir, "databases", "main.db")
	if open := countOpenFDsForPath(t, dbPath); open == 0 {
		t.Fatalf("expected open SQLite pool file descriptors for %s", dbPath)
	}

	if _, err := env.push(env.admin, withoutResources, nil, 0, false); err != nil {
		t.Fatalf("PushConfig(remove resources) error = %v", err)
	}
	if open := countOpenFDsForPath(t, dbPath); open != 0 {
		t.Fatalf("SQLite pool still holds %d file descriptors after removal", open)
	}

	if _, err := env.push(env.admin, kvOnly, nil, 0, false); err != nil {
		t.Fatalf("PushConfig(re-add kv) error = %v", err)
	}
	getResp, err := env.admin.kv.Get(ctx, connect.NewRequest(&motherbasev1.KVGetRequest{
		Namespace: "cache",
		Key:       "key",
	}))
	if err != nil || getResp.Msg.GetFound() {
		t.Fatalf("KV Get() after remove/re-add = %+v, %v; want not found", getResp, err)
	}
	freshLease, err := env.admin.kv.LeaseAcquire(ctx, connect.NewRequest(&motherbasev1.LeaseAcquireRequest{
		Namespace:  "cache",
		Name:       "lock",
		Holder:     "holder-b",
		TtlSeconds: 30,
	}))
	if err != nil || !freshLease.Msg.GetAcquired() || freshLease.Msg.GetFencingToken() != 1 {
		t.Fatalf("LeaseAcquire() after namespace purge = %+v, %v; want fencing token 1", freshLease, err)
	}
}

func TestGatewayTrustedProxiesFromSpec(t *testing.T) {
	env := newTestEnv(t)
	env.setupAdmin()
	initial := `project:
  name: proxies
  env: prod
gateway:
  rate_limit:
    enabled: true
    requests_per_second: 1
    burst: 1
auth:
  perimeter:
    trusted_proxies: ["10.0.0.1"]
`
	if _, err := env.push(env.admin, initial, nil, 0, false); err != nil {
		t.Fatalf("initial proxy config push error = %v", err)
	}
	status, _, _ := rawRequest(t, http.MethodGet, env.baseURL+"/does-not-exist", nil, map[string]string{
		"X-Forwarded-For": "198.51.100.1",
	})
	if status != http.StatusNotFound {
		t.Fatalf("first untrusted proxy request status = %d, want 404", status)
	}
	status, _, _ = rawRequest(t, http.MethodGet, env.baseURL+"/does-not-exist", nil, map[string]string{
		"X-Forwarded-For": "198.51.100.2",
	})
	if status != http.StatusTooManyRequests {
		t.Fatalf("second untrusted proxy request status = %d, want 429", status)
	}

	env.clock.Advance(time.Second)
	updated := strings.Replace(initial, `trusted_proxies: ["10.0.0.1"]`, `trusted_proxies: ["127.0.0.1"]`, 1)
	if _, err := env.push(env.admin, updated, nil, 0, false); err != nil {
		t.Fatalf("updated proxy config push error = %v", err)
	}
	status, _, _ = rawRequest(t, http.MethodGet, env.baseURL+"/does-not-exist", nil, map[string]string{
		"X-Forwarded-For": "203.0.113.1",
	})
	if status != http.StatusNotFound {
		t.Fatalf("first trusted proxy client status = %d, want 404", status)
	}
	status, _, _ = rawRequest(t, http.MethodGet, env.baseURL+"/does-not-exist", nil, map[string]string{
		"X-Forwarded-For": "203.0.113.1",
	})
	if status != http.StatusTooManyRequests {
		t.Fatalf("same trusted proxy client status = %d, want 429", status)
	}
	status, _, _ = rawRequest(t, http.MethodGet, env.baseURL+"/does-not-exist", nil, map[string]string{
		"X-Forwarded-For": "203.0.113.2",
	})
	if status != http.StatusNotFound {
		t.Fatalf("different trusted proxy client status = %d, want 404", status)
	}
}

func TestPushConfigAuthModeSwitchPurgesSessions(t *testing.T) {
	env := newTestEnv(t)
	env.setupAdmin()
	ctx := context.Background()
	if _, err := env.cookies.config.GetConfig(ctx, connect.NewRequest(&motherbasev1.GetConfigRequest{})); err != nil {
		t.Fatalf("cookie GetConfig() before mode switch error = %v", err)
	}
	perimeterYAML := baseConfigYAML("demo") + `auth:
  mode: perimeter
  perimeter:
    tailscale:
      trusted_cidrs: ["100.64.0.0/10"]
      header_trusted_proxies: ["127.0.0.1"]
`
	if _, err := env.push(env.admin, perimeterYAML, nil, 0, false); err != nil {
		t.Fatalf("PushConfig(perimeter) error = %v", err)
	}
	_, err := env.cookies.config.GetConfig(ctx, connect.NewRequest(&motherbasev1.GetConfigRequest{}))
	requireConnectCode(t, err, connect.CodeUnauthenticated)
	if _, err := env.push(env.admin, baseConfigYAML("demo"), nil, 0, false); err != nil {
		t.Fatalf("PushConfig(builtin) error = %v", err)
	}
	if cfg := env.getConfig(); cfg.GetRevision() != 2 {
		t.Fatalf("config revision after switching back to builtin = %d, want 2", cfg.GetRevision())
	}
	_, err = env.cookies.config.GetConfig(ctx, connect.NewRequest(&motherbasev1.GetConfigRequest{}))
	requireConnectCode(t, err, connect.CodeUnauthenticated)
}

func TestUploadArtifactSemaphoreLimit(t *testing.T) {
	env := newTestEnv(t)
	env.setupAdmin()
	ctx := context.Background()
	release1, err := env.srv.acquireUploadSlot(ctx)
	if err != nil {
		t.Fatalf("acquireUploadSlot(first) error = %v", err)
	}
	release2, err := env.srv.acquireUploadSlot(ctx)
	if err != nil {
		t.Fatalf("acquireUploadSlot(second) error = %v", err)
	}
	_, err = env.srv.acquireUploadSlot(ctx)
	requireConnectCode(t, err, connect.CodeResourceExhausted)
	deadlineCtx, cancelDeadline := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer cancelDeadline()
	_, err = env.admin.artifact.UploadArtifact(deadlineCtx, connect.NewRequest(&motherbasev1.UploadArtifactRequest{
		Workload: "api",
		Filename: "api.js",
		Content:  []byte("x"),
	}))
	requireConnectCode(t, err, connect.CodeDeadlineExceeded)
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	_, err = env.admin.artifact.UploadArtifact(cancelCtx, connect.NewRequest(&motherbasev1.UploadArtifactRequest{
		Workload: "api",
		Filename: "api.js",
		Content:  []byte("x"),
	}))
	requireConnectCode(t, err, connect.CodeCanceled)
	release1()
	release2()
	if _, err := env.upload(env.admin, "api", "api.js", "text/javascript", []byte("content")); err != nil {
		t.Fatalf("UploadArtifact() after releases error = %v", err)
	}
}

func TestJanitorStopsOnClose(t *testing.T) {
	env := newTestEnv(t)
	done := make(chan error, 1)
	go func() {
		done <- env.srv.Close(context.Background())
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Close() error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Close() did not stop janitor within 2s")
	}
}

func TestJanitorStartupSweep(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	seed, err := store.Open(filepath.Join(dir, "control.db"))
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	user, err := seed.CreateUser(ctx, "janitor-user", "", "hash", principal.RoleAdmin)
	if err != nil {
		t.Fatalf("CreateUser() error = %v", err)
	}
	const sessionHash = "seed-session-hash"
	expiredAt := time.Date(2026, 1, 2, 2, 0, 0, 0, time.UTC)
	if err := seed.CreateSession(ctx, sessionHash, user.ID, expiredAt); err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}
	if _, err := seed.AppendLog(ctx, store.LogEntry{
		Timestamp: "2020-01-01T00:00:00Z",
		Level:     "INFO",
		Source:    "test",
		Message:   "old-marker",
	}); err != nil {
		t.Fatalf("AppendLog(old) error = %v", err)
	}
	if _, err := seed.AppendLog(ctx, store.LogEntry{
		Timestamp: "2026-01-02T03:00:00Z",
		Level:     "INFO",
		Source:    "test",
		Message:   "new-marker",
	}); err != nil {
		t.Fatalf("AppendLog(new) error = %v", err)
	}
	if err := seed.Close(); err != nil {
		t.Fatalf("seed store Close() error = %v", err)
	}

	env := newTestEnv(t, func(o *Options) {
		o.DataDir = dir
	})
	deadline := time.Now().Add(3 * time.Second)
	for {
		oldLogs, oldErr := env.srv.store.QueryLogs(ctx, store.LogFilter{Query: "old-marker"})
		_, _, sessionErr := env.srv.store.UserBySessionTokenHash(ctx, sessionHash, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC))
		if oldErr == nil && len(oldLogs) == 0 && errors.Is(sessionErr, store.ErrNotFound) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("janitor startup sweep did not complete: oldLogs=%d oldErr=%v sessionErr=%v", len(oldLogs), oldErr, sessionErr)
		}
		time.Sleep(10 * time.Millisecond)
	}
	newLogs, err := env.srv.store.QueryLogs(ctx, store.LogFilter{Query: "new-marker"})
	if err != nil || len(newLogs) != 1 {
		t.Fatalf("recent log after janitor sweep = %+v, %v", newLogs, err)
	}
}

func TestPushConfigRejectsTLSModeChanges(t *testing.T) {
	env := newTestEnv(t)
	env.setupAdmin()
	baseline := baseConfigYAML("demo")
	env.mustPush(baseline, nil)
	insertGateway := func(extra string) string {
		return strings.Replace(baseline, "gateway:\n  rate_limit:\n    enabled: false\n", "gateway:\n  rate_limit:\n    enabled: false\n"+extra, 1)
	}
	cases := []struct {
		name string
		yaml string
	}{
		{name: "off to custom", yaml: insertGateway("  tls:\n    mode: custom\n    cert_file: /etc/motherbase/cert.pem\n    key_file: /etc/motherbase/key.pem\n")},
		{name: "off to acme", yaml: insertGateway("  tls:\n    mode: acme\n    email: ops@example.com\n    domains: [app.example.com]\n")},
	}
	before := env.getConfig()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			_, err := env.push(env.admin, tc.yaml, nil, 0, false)

			// Assert
			requireConnectCode(t, err, connect.CodeFailedPrecondition)
			if !strings.Contains(err.Error(), "gateway.tls.mode") || !strings.Contains(err.Error(), "restart") {
				t.Fatalf("PushConfig(%s) error = %v, want TLS mode restart error", tc.name, err)
			}
			after := env.getConfig()
			if after.GetRevision() != before.GetRevision() || after.GetYaml() != before.GetYaml() {
				t.Fatalf("rejected TLS mode push changed config: before=%+v after=%+v", before, after)
			}
			if tls := env.srv.TLSConfig(); tls.Mode != "off" {
				t.Fatalf("TLSConfig() after rejected %s push = %+v", tc.name, tls)
			}
		})
	}

	// Arrange ACME-seeded env for same-mode field rejection rows
	acmeDir := t.TempDir()
	const acmeYAML = `project:
  name: demo
  env: prod
gateway:
  rate_limit:
    enabled: false
  tls:
    mode: acme
    email: ops@example.com
    domains: [example.com, www.example.com]
`
	parsedACME, err := configspec.Parse([]byte(acmeYAML))
	if err != nil {
		t.Fatalf("Parse(acme) error = %v", err)
	}
	encodedACME, err := configspec.EncodeYAML(parsedACME)
	if err != nil {
		t.Fatalf("EncodeYAML(acme) error = %v", err)
	}
	acmeStore, err := store.Open(filepath.Join(acmeDir, "control.db"))
	if err != nil {
		t.Fatalf("store.Open(acme) error = %v", err)
	}
	if _, err := acmeStore.SaveConfig(context.Background(), string(encodedACME), "seed", wantETag(string(encodedACME), 1)); err != nil {
		t.Fatalf("SaveConfig(acme) error = %v", err)
	}
	if err := acmeStore.Close(); err != nil {
		t.Fatalf("Close(acme store) error = %v", err)
	}
	acmeEnv := newTestEnv(t, func(o *Options) { o.DataDir = acmeDir })
	acmeEnv.setupAdmin()
	initialTLS := acmeEnv.srv.TLSConfig()
	if initialTLS.Mode != "acme" || initialTLS.Email != "ops@example.com" ||
		len(initialTLS.Domains) != 2 || initialTLS.Domains[0] != "example.com" || initialTLS.Domains[1] != "www.example.com" ||
		initialTLS.StorageDir != filepath.Join(acmeDir, "acme") {
		t.Fatalf("initial ACME TLSConfig() = %+v", initialTLS)
	}
	acmeCases := []struct {
		name      string
		yaml      string
		wantField string
	}{
		{
			name:      "acme email and domains change",
			yaml:      strings.Replace(strings.Replace(acmeYAML, "email: ops@example.com", "email: sec@example.com", 1), "domains: [example.com, www.example.com]", "domains: [ops.example.com]", 1),
			wantField: "gateway.tls.email",
		},
		{
			name:      "acme storage_dir add",
			yaml:      strings.Replace(acmeYAML, "domains: [example.com, www.example.com]", "domains: [example.com, www.example.com]\n    storage_dir: /custom/acme", 1),
			wantField: "gateway.tls.storage_dir",
		},
	}
	beforeACME := acmeEnv.getConfig()
	for _, tc := range acmeCases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			_, err := acmeEnv.push(acmeEnv.admin, tc.yaml, nil, 0, false)

			// Assert
			requireConnectCode(t, err, connect.CodeFailedPrecondition)
			if !strings.Contains(err.Error(), tc.wantField) || !strings.Contains(err.Error(), "restart") {
				t.Fatalf("PushConfig(%s) error = %v, want %s restart error", tc.name, err, tc.wantField)
			}
			after := acmeEnv.getConfig()
			if after.GetRevision() != beforeACME.GetRevision() || after.GetYaml() != beforeACME.GetYaml() {
				t.Fatalf("rejected ACME push %s changed config: before=%+v after=%+v", tc.name, beforeACME, after)
			}
			if got := acmeEnv.srv.TLSConfig(); !reflect.DeepEqual(got, initialTLS) {
				t.Fatalf("TLSConfig() after rejected %s = %+v, want %+v", tc.name, got, initialTLS)
			}
		})
	}
}

func TestPushConfigCustomCertRotationLive(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	const customYAML = `project:
  name: demo
  env: prod
gateway:
  rate_limit:
    enabled: false
  tls:
    mode: custom
    cert_file: /etc/motherbase/cert.pem
    key_file: /etc/motherbase/key.pem
`
	parsed, err := configspec.Parse([]byte(customYAML))
	if err != nil {
		t.Fatalf("Parse(custom) error = %v", err)
	}
	encoded, err := configspec.EncodeYAML(parsed)
	if err != nil {
		t.Fatalf("EncodeYAML() error = %v", err)
	}
	seeded, err := store.Open(filepath.Join(dir, "control.db"))
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	if _, err := seeded.SaveConfig(context.Background(), string(encoded), "seed", sha256Hex(encoded)); err != nil {
		t.Fatalf("SaveConfig() error = %v", err)
	}
	if err := seeded.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	env := newTestEnv(t, func(o *Options) { o.DataDir = dir })
	env.setupAdmin()
	tls := env.srv.TLSConfig()
	if tls.Mode != "custom" || tls.CertFile != "/etc/motherbase/cert.pem" {
		t.Fatalf("initial TLSConfig() = %+v", tls)
	}

	// Act: same-mode cert file/name change is accepted
	updated := strings.Replace(customYAML, "/etc/motherbase/cert.pem", "/etc/motherbase/cert-v2.pem", 1)
	pushResp, err := env.push(env.admin, updated, nil, 0, false)
	if err != nil {
		t.Fatalf("PushConfig(cert rotation) error = %v", err)
	}
	if pushResp.GetConfig().GetRevision() != 2 {
		t.Fatalf("cert rotation revision = %d, want 2", pushResp.GetConfig().GetRevision())
	}
	tls = env.srv.TLSConfig()
	if tls.Mode != "custom" || tls.CertFile != "/etc/motherbase/cert-v2.pem" || tls.KeyFile != "/etc/motherbase/key.pem" {
		t.Fatalf("TLSConfig() after cert rotation = %+v", tls)
	}

	// Act: switching mode away from custom is rejected without a new revision
	off := strings.Replace(updated, "  tls:\n    mode: custom\n    cert_file: /etc/motherbase/cert-v2.pem\n    key_file: /etc/motherbase/key.pem\n", "", 1)
	_, err = env.push(env.admin, off, nil, 0, false)
	requireConnectCode(t, err, connect.CodeFailedPrecondition)
	if got := env.getConfig().GetRevision(); got != 2 {
		t.Fatalf("rejected TLS mode change revision = %d, want 2", got)
	}
	if tls = env.srv.TLSConfig(); tls.Mode != "custom" || tls.CertFile != "/etc/motherbase/cert-v2.pem" {
		t.Fatalf("TLSConfig() after rejected mode change = %+v", tls)
	}
}

func TestKVFencingPersistsAcrossControlRestart(t *testing.T) {
	dir := t.TempDir()
	const kvYAML = `project:
  name: kv-fence
  env: prod
gateway:
  rate_limit:
    enabled: false
kv:
  cache: {}
`
	env := newTestEnv(t, func(o *Options) {
		o.DataDir = dir
	})
	env.setupAdmin()
	adminToken := env.adminToken
	ctx := context.Background()
	if _, err := env.push(env.admin, kvYAML, nil, 0, false); err != nil {
		t.Fatalf("PushConfig(kv) error = %v", err)
	}
	first, err := env.admin.kv.LeaseAcquire(ctx, connect.NewRequest(&motherbasev1.LeaseAcquireRequest{
		Namespace:  "cache",
		Name:       "lock",
		Holder:     "holder-a",
		TtlSeconds: 30,
	}))
	if err != nil || !first.Msg.GetAcquired() || first.Msg.GetFencingToken() != 1 {
		t.Fatalf("first LeaseAcquire() = %+v, %v", first, err)
	}
	if err := env.srv.Close(ctx); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	restarted := newTestEnv(t, func(o *Options) {
		o.DataDir = dir
	})
	restarted.admin = restarted.clients(adminToken)
	second, err := restarted.admin.kv.LeaseAcquire(ctx, connect.NewRequest(&motherbasev1.LeaseAcquireRequest{
		Namespace:  "cache",
		Name:       "lock",
		Holder:     "holder-b",
		TtlSeconds: 30,
	}))
	if err != nil || !second.Msg.GetAcquired() || second.Msg.GetFencingToken() != 2 {
		t.Fatalf("LeaseAcquire() after restart = %+v, %v", second, err)
	}
}

func TestPushConfigArtifactPathChangeClearsStaleActive(t *testing.T) {
	env := newTestEnv(t)
	env.setupAdmin()
	const oldYAML = `project:
  name: artifact-path
  env: prod
gateway:
  rate_limit:
    enabled: false
workloads:
  api:
    runtime: js-isolate
    artifact: dist/old.js
    visibility: public
`
	const newYAML = `project:
  name: artifact-path
  env: prod
gateway:
  rate_limit:
    enabled: false
workloads:
  api:
    runtime: js-isolate
    artifact: dist/new.js
    visibility: public
`
	artifact, err := env.upload(env.admin, "api", "old.js", "text/javascript", []byte("old"))
	if err != nil {
		t.Fatalf("upload error = %v", err)
	}
	if _, err := env.push(env.admin, oldYAML, map[string]string{"api": artifact.GetDigest()}, 0, false); err != nil {
		t.Fatalf("old artifact push error = %v", err)
	}
	if _, err := env.push(env.admin, newYAML, nil, 0, false); err != nil {
		t.Fatalf("artifact path change push error = %v", err)
	}
	status := env.listWorkloads()["api"]
	if status.GetStatus() != "missing_artifact" || status.GetActiveDigest() != "" || status.GetActiveGeneration() != 0 {
		t.Fatalf("workload status after artifact path change = %+v", status)
	}
}

type controlledReconciler struct {
	started chan struct{}
	release chan struct{}
	err     error
}

func (r *controlledReconciler) Reconcile(ctx context.Context, _ *configspec.Spec, _ map[string]runtimek8s.ActiveArtifact) ([]runtimek8s.WorkloadStatus, error) {
	if r.started != nil {
		r.started <- struct{}{}
	}
	if r.release == nil {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	select {
	case <-r.release:
		return nil, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestPushConfigReconcileTimeout(t *testing.T) {
	env := newTestEnv(t, func(o *Options) {
		o.ReconcileTimeout = 40 * time.Millisecond
	})
	env.setupAdmin()
	env.srv.reconciler = &controlledReconciler{}
	start := time.Now()
	_, err := env.push(env.admin, baseConfigYAML("timeout"), nil, 0, false)
	elapsed := time.Since(start)
	requireConnectCode(t, err, connect.CodeInternal)
	if elapsed > 2*time.Second {
		t.Fatalf("PushConfig reconcile timeout took %v", elapsed)
	}
	if !strings.Contains(err.Error(), "was saved and activated") ||
		!strings.Contains(err.Error(), "reconciliation failed") ||
		!strings.Contains(err.Error(), "context deadline exceeded") {
		t.Fatalf("PushConfig timeout error = %v", err)
	}
	if cfg := env.getConfig(); cfg.GetRevision() != 1 {
		t.Fatalf("config revision after reconcile timeout = %d, want 1", cfg.GetRevision())
	}
	env.srv.reconciler = &noopReconciler{namespace: "motherbase"}
	retryResp, err := env.push(env.admin, baseConfigYAML("timeout"), nil, 0, false)
	if err != nil {
		t.Fatalf("no-change retry after timeout error = %v", err)
	}
	if retryResp.GetChanged() || retryResp.GetConfig().GetRevision() != 1 {
		t.Fatalf("no-change retry after timeout = %+v", retryResp)
	}
}

func TestReconcileReleasesConfigLock(t *testing.T) {
	env := newTestEnv(t, func(o *Options) {
		o.ReconcileTimeout = 2 * time.Second
	})
	env.setupAdmin()
	blocker := &controlledReconciler{started: make(chan struct{}, 2), release: make(chan struct{})}
	env.srv.reconciler = blocker
	firstDone := make(chan error, 1)
	go func() {
		_, err := env.push(env.admin, baseConfigYAML("lock"), nil, 0, false)
		firstDone <- err
	}()
	select {
	case <-blocker.started:
	case <-time.After(2 * time.Second):
		t.Fatal("reconciler was not invoked")
	}

	readCtx, cancelRead := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancelRead()
	readStart := time.Now()
	if _, err := env.admin.config.DiffConfig(readCtx, connect.NewRequest(&motherbasev1.DiffConfigRequest{Yaml: baseConfigYAML("lock-2")})); err != nil {
		t.Fatalf("DiffConfig during reconcile error = %v", err)
	}
	if _, err := env.admin.config.GetConfig(readCtx, connect.NewRequest(&motherbasev1.GetConfigRequest{})); err != nil {
		t.Fatalf("GetConfig during reconcile error = %v", err)
	}
	if elapsed := time.Since(readStart); elapsed > 2*time.Second {
		t.Fatalf("read RPCs during reconcile took %v, want <2s", elapsed)
	}

	secondDone := make(chan error, 1)
	go func() {
		_, err := env.push(env.admin, baseConfigYAML("lock-2"), nil, 0, false)
		secondDone <- err
	}()
	deadline := time.Now().Add(2 * time.Second)
	for env.srv.currentState().revision.Revision != 2 {
		if time.Now().After(deadline) {
			t.Fatal("second push did not commit while first reconcile was blocked")
		}
		time.Sleep(5 * time.Millisecond)
	}
	select {
	case <-blocker.started:
		t.Fatal("second push entered reconciler while first reconcile was blocked")
	default:
	}

	close(blocker.release)
	select {
	case err := <-firstDone:
		if err != nil {
			t.Fatalf("first PushConfig with blocked reconcile error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("first PushConfig did not complete after reconcile released")
	}
	select {
	case err := <-secondDone:
		if err != nil {
			t.Fatalf("second PushConfig error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("second PushConfig did not complete after first reconcile released")
	}
	select {
	case <-blocker.started:
	case <-time.After(2 * time.Second):
		t.Fatal("second reconcile did not run after first released")
	}
}

func TestPushConfigReconcileFailureStillAppliesLiveState(t *testing.T) {
	env := newTestEnv(t)
	env.setupAdmin()
	workerArt, err := env.upload(env.admin, "worker", "worker.js", "text/javascript", []byte("worker"))
	if err != nil {
		t.Fatalf("upload worker error = %v", err)
	}
	const baseline = `project:
  name: demo
  env: prod
gateway:
  rate_limit:
    enabled: false
workloads:
  worker:
    runtime: go-pod
    artifact: dist/worker.js
    visibility: public
  missing:
    runtime: go-pod
    artifact: dist/missing.js
    visibility: public
`
	if _, err := env.push(env.admin, baseline, map[string]string{"worker": workerArt.GetDigest()}, 0, false); err != nil {
		t.Fatalf("baseline push error = %v", err)
	}
	env.srv.reconciler = &failingReconciler{err: errors.New(strings.Repeat("live state reconcile exploded ", 30))}
	liveYAML := strings.Replace(baseline, "enabled: false", "enabled: true", 1)
	_, err = env.push(env.admin, liveYAML, nil, 0, false)
	requireConnectCode(t, err, connect.CodeInternal)
	if !strings.Contains(err.Error(), "was saved and activated") || !strings.Contains(err.Error(), "reconciliation failed") {
		t.Fatalf("PushConfig live update error = %v", err)
	}
	if cfg := env.getConfig(); cfg.GetRevision() != 2 {
		t.Fatalf("revision after reconcile failure = %d, want 2", cfg.GetRevision())
	}
	spec := env.srv.currentSpec()
	if !spec.Gateway.RateLimit.Enabled || spec.Gateway.TLS.Mode != "off" {
		t.Fatalf("live spec not updated after commit: gateway = %+v", spec.Gateway)
	}
	if tls := env.srv.TLSConfig(); tls.Mode != "off" {
		t.Fatalf("TLSConfig not updated after commit: %+v", tls)
	}
	workloads := env.listWorkloads()
	workerStatus := workloads["worker"]
	if workerStatus.GetStatus() != "error" || len(workerStatus.GetMessage()) != 500 {
		t.Fatalf("worker error status = %+v len=%d", workerStatus, len(workerStatus.GetMessage()))
	}
	if workloads["missing"].GetStatus() != "missing_artifact" {
		t.Fatalf("missing status changed on reconcile error: %+v", workloads["missing"])
	}
	env.srv.reconciler = &noopReconciler{namespace: "motherbase"}
	retryResp, err := env.push(env.admin, liveYAML, nil, 0, false)
	if err != nil {
		t.Fatalf("no-change retry error = %v", err)
	}
	if retryResp.GetChanged() || retryResp.GetConfig().GetRevision() != 2 {
		t.Fatalf("no-change retry = %+v", retryResp)
	}
	workloads = env.listWorkloads()
	if workloads["worker"].GetStatus() != "pending" ||
		workloads["worker"].GetMessage() != "kubernetes reconciler is not configured" {
		t.Fatalf("worker status after recovery retry = %+v", workloads["worker"])
	}
	if workloads["missing"].GetStatus() != "missing_artifact" {
		t.Fatalf("missing status after recovery retry = %+v", workloads["missing"])
	}
}

func TestRollbackReconcileFailureReturnsErrorAfterPersisting(t *testing.T) {
	env := newTestEnv(t)
	env.setupAdmin()
	const yaml = `project:
  name: rollback-reconcile
  env: prod
gateway:
  rate_limit:
    enabled: false
workloads:
  api:
    runtime: js-isolate
    artifact: dist/api.js
    visibility: public
`
	v1, err := env.upload(env.admin, "api", "api.js", "text/javascript", []byte("v1"))
	if err != nil {
		t.Fatalf("upload v1 error = %v", err)
	}
	v2, err := env.upload(env.admin, "api", "api.js", "text/javascript", []byte("v2"))
	if err != nil {
		t.Fatalf("upload v2 error = %v", err)
	}
	if _, err := env.push(env.admin, yaml, map[string]string{"api": v2.GetDigest()}, 0, false); err != nil {
		t.Fatalf("push v2 error = %v", err)
	}
	originalReconciler := env.srv.reconciler
	env.srv.reconciler = &failingReconciler{err: errors.New("rollback reconcile exploded")}
	_, err = env.admin.workload.RollbackWorkload(context.Background(), connect.NewRequest(&motherbasev1.RollbackWorkloadRequest{
		Name:       "api",
		Generation: 0,
	}))
	requireConnectCode(t, err, connect.CodeInternal)
	if !strings.Contains(err.Error(), "was saved") || !strings.Contains(err.Error(), "reconciliation failed") {
		t.Fatalf("RollbackWorkload reconcile error = %v", err)
	}
	if cfg := env.getConfig(); cfg.GetRevision() != 2 {
		t.Fatalf("revision after failed rollback reconcile = %d, want 2", cfg.GetRevision())
	}
	active := env.srv.currentState().active["api"]
	if active.Digest != v1.GetDigest() || active.Generation != v1.GetGeneration() {
		t.Fatalf("active artifact after failed rollback reconcile = %+v, want v1", active)
	}
	env.srv.reconciler = originalReconciler
	retryResp, err := env.push(env.admin, yaml, nil, 0, false)
	if err != nil {
		t.Fatalf("no-change retry after rollback error = %v", err)
	}
	if retryResp.GetChanged() || retryResp.GetConfig().GetRevision() != 2 {
		t.Fatalf("no-change retry after rollback error = %+v", retryResp)
	}
}

func TestStartupReconcileUsesTimeout(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	st, err := store.Open(filepath.Join(dir, "control.db"))
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	artifactStore, err := artifacts.New(dir, st)
	if err != nil {
		t.Fatalf("artifacts.New() error = %v", err)
	}
	artifact, err := artifactStore.Upload(ctx, "worker", "worker.js", []byte("worker"), "text/javascript")
	if err != nil {
		t.Fatalf("artifact Upload() error = %v", err)
	}
	const yaml = `project:
  name: startup-timeout
  env: prod
gateway:
  rate_limit:
    enabled: false
workloads:
  worker:
    runtime: go-pod
    artifact: dist/worker.js
    visibility: public
`
	spec, err := configspec.Parse([]byte(yaml))
	if err != nil {
		t.Fatalf("configspec.Parse() error = %v", err)
	}
	encoded, err := configspec.EncodeYAML(spec)
	if err != nil {
		t.Fatalf("configspec.EncodeYAML() error = %v", err)
	}
	if _, err := st.SaveConfigAndActivate(ctx, string(encoded), "seed", map[string]store.ActiveRef{
		"worker": {Digest: artifact.Digest, Generation: artifact.Generation},
	}, true); err != nil {
		t.Fatalf("SaveConfigAndActivate() error = %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("seed store Close() error = %v", err)
	}

	requestSeen := make(chan struct{}, 1)
	release := make(chan struct{})
	kubeServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case requestSeen <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(func() {
		close(release)
		kubeServer.Close()
	})
	kubeClient, err := kubernetes.NewForConfig(&rest.Config{Host: kubeServer.URL})
	if err != nil {
		t.Fatalf("kubernetes.NewForConfig() error = %v", err)
	}

	type newResult struct {
		srv *Server
		err error
	}
	done := make(chan newResult, 1)
	start := time.Now()
	go func() {
		srv, newErr := New(Options{
			DataDir:          dir,
			InternalSecret:   "startup-timeout-internal-secret-0123456789",
			BootstrapToken:   "mbadmin_startup-timeout-token",
			ControlPlaneURL:  "http://127.0.0.1:8080",
			KubeClient:       kubeClient,
			ReconcileTimeout: 50 * time.Millisecond,
		})
		done <- newResult{srv: srv, err: newErr}
	}()
	var result newResult
	select {
	case result = <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("New() blocked on hung startup reconciliation")
	}
	if result.err != nil {
		t.Fatalf("New() error = %v", result.err)
	}
	t.Cleanup(func() {
		if closeErr := result.srv.Close(context.Background()); closeErr != nil {
			t.Errorf("Close() error = %v", closeErr)
		}
	})
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("New() startup reconcile took %v, want bounded timeout", elapsed)
	}
	select {
	case <-requestSeen:
	default:
		t.Fatal("startup reconcile did not contact Kubernetes API")
	}
}
