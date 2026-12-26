package control

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"connectrpc.com/connect"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	motherbasev1 "github.com/tai-kun/motherbase/gen/go/motherbase/v1"
	"github.com/tai-kun/motherbase/internal/configspec"
	"github.com/tai-kun/motherbase/internal/principal"
	"github.com/tai-kun/motherbase/internal/runtime/k8s"
	"github.com/tai-kun/motherbase/internal/runtime/protocol"
)

const workloadConfigYAML = `project:
  name: demo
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
    visibility: protected
    secrets: [API_KEY]
    resources:
      memory: 128Mi
    triggers:
      - type: http
        route: /api/*
        methods: [POST, GET]
  worker:
    runtime: go-pod
    artifact: dist/worker.js
    visibility: public
    replicas: 2
    secrets: [API_KEY]
    bindings:
      DB:
        resource: databases.main
        access: rw
    resources:
      memory: 128Mi
    triggers:
      - type: http
        route: /worker
        methods: [GET]
`

func workloadConfigWithWorkerSecrets(secrets string) string {
	return strings.Replace(workloadConfigYAML, "  worker:\n    runtime: go-pod\n    artifact: dist/worker.js\n    visibility: public\n    replicas: 2\n    secrets: [API_KEY]", "  worker:\n    runtime: go-pod\n    artifact: dist/worker.js\n    visibility: public\n    replicas: 2\n    secrets: ["+secrets+"]", 1)
}

func TestRenderOptionOverrides(t *testing.T) {
	env := newTestEnv(t, func(o *Options) {
		o.Namespace = "apps"
		o.Image = "custom/mb:1"
		o.StandardStorageClass = "std-class"
		o.FastStorageClass = "fast-class"
		o.GPUResourceName = "gpu.example/x"
		o.ControlPlanePort = 9090
	})
	env.setupAdmin()
	ctx := context.Background()
	artifact, err := env.upload(env.admin, "worker", "worker.js", "text/javascript", []byte("worker"))
	if err != nil {
		t.Fatalf("upload worker error = %v", err)
	}
	const overrideYAML = `project:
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
    resources:
      cpu: 500m
      memory: 256Mi
    volumes:
      fastvol:
        type: pvc
        tier: fast
        lifecycle: persistent
        size: 2Gi
      standardvol:
        type: pvc
        tier: standard
        lifecycle: ephemeral
        size: 1Gi
`
	if _, err := env.push(env.admin, overrideYAML, map[string]string{"worker": artifact.GetDigest()}, 0, false); err != nil {
		t.Fatalf("PushConfig(override) error = %v", err)
	}
	deployment, err := env.kube.AppsV1().Deployments("apps").Get(ctx, k8s.DeploymentName("worker"), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Get deployment in apps namespace error = %v", err)
	}
	container := deployment.Spec.Template.Spec.Containers[0]
	if container.Image != "custom/mb:1" {
		t.Fatalf("container image = %q", container.Image)
	}
	if got := container.Resources.Limits.Cpu().String(); got != "500m" {
		t.Fatalf("cpu limit = %q", got)
	}
	if got := container.Resources.Limits.Memory().String(); got != "256Mi" {
		t.Fatalf("memory limit = %q", got)
	}
	for _, volume := range deployment.Spec.Template.Spec.Volumes {
		if volume.PersistentVolumeClaim != nil &&
			(volume.PersistentVolumeClaim.ClaimName == "custom-data" || volume.PersistentVolumeClaim.ClaimName == "motherbase-data") {
			t.Fatalf("pod mounts shared control data PVC: %+v", volume)
		}
	}
	pvc, err := env.kube.CoreV1().PersistentVolumeClaims("apps").Get(ctx, k8s.PVCName("worker", "fastvol"), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("fast PVC missing: %v", err)
	}
	if pvc.Spec.StorageClassName == nil || *pvc.Spec.StorageClassName != "fast-class" ||
		pvc.Spec.Resources.Requests.Storage().Cmp(resource.MustParse("2Gi")) != 0 ||
		pvc.Annotations["motherbase.dev/deletion-protected"] != "true" {
		t.Fatalf("fast PVC = %+v", pvc)
	}
	if _, err := env.kube.CoreV1().PersistentVolumeClaims("apps").Get(ctx, k8s.PVCName("worker", "standardvol"), metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("ephemeral volume PVC lookup error = %v, want not found", err)
	}
	if _, err := env.kube.CoreV1().Services("apps").Get(ctx, k8s.ServiceName("worker"), metav1.GetOptions{}); err != nil {
		t.Fatalf("service in apps namespace missing: %v", err)
	}
	policy, err := env.kube.NetworkingV1().NetworkPolicies("apps").Get(ctx, k8s.NetworkPolicyName("worker"), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("network policy missing: %v", err)
	}
	foundControlPort := false
	for _, rule := range policy.Spec.Egress {
		for _, peer := range rule.To {
			if peer.NamespaceSelector != nil && peer.NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"] == "apps" {
				for _, port := range rule.Ports {
					if port.Port != nil && port.Port.IntValue() == 9090 {
						foundControlPort = true
					}
				}
			}
		}
	}
	if !foundControlPort {
		t.Fatalf("network policy missing control port 9090: %+v", policy.Spec.Egress)
	}
	workloads := env.listWorkloads()
	if workloads["worker"].GetStatus() != "pending" || workloads["worker"].GetEndpoint() != k8s.ServiceURL("worker", "apps") {
		t.Fatalf("worker status = %+v", workloads["worker"])
	}

	gpuSpec, err := configspec.Parse([]byte(overrideYAML))
	if err != nil {
		t.Fatalf("Parse(override) error = %v", err)
	}
	workerSpec := gpuSpec.Workloads["worker"]
	workerSpec.GPU = true
	gpuSpec.Workloads["worker"] = workerSpec
	gpuKube := fake.NewSimpleClientset()
	renderOpts := renderOptionsFrom(&env.opts)
	renderOpts.WorkloadTokens = map[string]string{"worker": "token"}
	gpuReconciler := k8s.NewReconciler(gpuKube, k8s.ReconcilerOptions{
		RenderOptions: renderOpts,
	})
	if _, err := gpuReconciler.Reconcile(ctx, gpuSpec, map[string]k8s.ActiveArtifact{
		"worker": {Digest: artifact.GetDigest(), Generation: artifact.GetGeneration()},
	}); err != nil {
		t.Fatalf("Reconcile(gpu) error = %v", err)
	}
	gpuDeployment, err := gpuKube.AppsV1().Deployments("apps").Get(ctx, k8s.DeploymentName("worker"), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Get gpu deployment error = %v", err)
	}
	gpuContainer := gpuDeployment.Spec.Template.Spec.Containers[0]
	gpuLimit, ok := gpuContainer.Resources.Limits[corev1.ResourceName("gpu.example/x")]
	if !ok || gpuLimit.Value() != 1 {
		t.Fatalf("gpu resource limit = %v ok=%v, want gpu.example/x=1", gpuLimit, ok)
	}
}

func TestWorkloadsArtifactsReconcileSecretsAndRuntimeLogs(t *testing.T) {
	env := newTestEnv(t)
	env.setupAdmin()
	ctx := context.Background()

	apiV1, err := env.upload(env.admin, "api", "api.js", "text/javascript", []byte("console.log('api v1')"))
	if err != nil {
		t.Fatalf("upload api v1 error = %v", err)
	}
	if apiV1.GetWorkload() != "api" || len(apiV1.GetDigest()) != 64 || apiV1.GetGeneration() != 1 ||
		apiV1.GetFilename() != "api.js" || apiV1.GetMediaType() != "text/javascript" ||
		apiV1.GetSizeBytes() != int64(len("console.log('api v1')")) || apiV1.GetActive() ||
		apiV1.GetCreatedAt() == "" {
		t.Fatalf("api v1 artifact = %+v", apiV1)
	}
	if _, parseErr := time.Parse(time.RFC3339, apiV1.GetCreatedAt()); parseErr != nil {
		t.Fatalf("artifact created_at = %q: %v", apiV1.GetCreatedAt(), parseErr)
	}
	apiV1Again, err := env.upload(env.admin, "api", "api.js", "text/javascript", []byte("console.log('api v1')"))
	if err != nil {
		t.Fatalf("re-upload api v1 error = %v", err)
	}
	if apiV1Again.GetDigest() != apiV1.GetDigest() || apiV1Again.GetGeneration() != 1 {
		t.Fatalf("idempotent upload = %+v, want %+v", apiV1Again, apiV1)
	}
	apiV2, err := env.upload(env.admin, "api", "api.js", "text/javascript", []byte("console.log('api v2')"))
	if err != nil {
		t.Fatalf("upload api v2 error = %v", err)
	}
	if apiV2.GetGeneration() != 2 || apiV2.GetDigest() == apiV1.GetDigest() {
		t.Fatalf("api v2 artifact = %+v", apiV2)
	}
	workerV1, err := env.upload(env.admin, "worker", "worker.js", "text/javascript", []byte("console.log('worker v1')"))
	if err != nil {
		t.Fatalf("upload worker v1 error = %v", err)
	}
	listed, err := env.admin.artifact.ListArtifacts(ctx, connect.NewRequest(&motherbasev1.ListArtifactsRequest{Workload: "api"}))
	if err != nil {
		t.Fatalf("ListArtifacts(api) error = %v", err)
	}
	if len(listed.Msg.GetArtifacts()) != 2 || listed.Msg.GetArtifacts()[0].GetGeneration() != 2 ||
		listed.Msg.GetArtifacts()[0].GetActive() || listed.Msg.GetArtifacts()[1].GetActive() {
		t.Fatalf("listed artifacts before push = %+v", listed.Msg.GetArtifacts())
	}
	_, err = env.upload(env.admin, "Bad_Name", "x.js", "text/javascript", []byte("x"))
	requireConnectCode(t, err, connect.CodeInvalidArgument)
	_, err = env.upload(env.admin, "api", "", "text/javascript", []byte("x"))
	requireConnectCode(t, err, connect.CodeInvalidArgument)
	_, err = env.upload(env.admin, "api", "x.js", "text/javascript", nil)
	requireConnectCode(t, err, connect.CodeInvalidArgument)

	firstPush, err := env.admin.config.PushConfig(ctx, connect.NewRequest(&motherbasev1.PushConfigRequest{
		Yaml:            workloadConfigYAML,
		Message:         "deploy workloads",
		ArtifactDigests: map[string]string{"api": apiV1.GetDigest(), "worker": workerV1.GetDigest()},
	}))
	if err != nil {
		t.Fatalf("PushConfig(workloads) error = %v", err)
	}
	if !firstPush.Msg.GetChanged() || firstPush.Msg.GetConfig().GetRevision() != 1 {
		t.Fatalf("first push = %+v", firstPush.Msg)
	}
	firstConfig := env.getConfig()

	workloads := env.listWorkloads()
	if len(workloads) != 2 {
		t.Fatalf("workloads = %+v", workloads)
	}
	apiStatus := workloads["api"]
	if apiStatus.GetStatus() != "deployed" || apiStatus.GetMessage() != "" || apiStatus.GetEndpoint() != "/api/*" ||
		apiStatus.GetActiveDigest() != apiV1.GetDigest() || apiStatus.GetActiveGeneration() != 1 ||
		apiStatus.GetRuntime() != "js-isolate" || apiStatus.GetVisibility() != "protected" ||
		apiStatus.GetArtifactPath() != "dist/api.js" || apiStatus.GetDesiredReplicas() != 0 || apiStatus.GetReadyReplicas() != 0 {
		t.Fatalf("api status = %+v", apiStatus)
	}
	workerStatus := workloads["worker"]
	if workerStatus.GetStatus() != "pending" || workerStatus.GetMessage() != "waiting for pods" ||
		workerStatus.GetEndpoint() != "/worker" || workerStatus.GetActiveDigest() != workerV1.GetDigest() ||
		workerStatus.GetActiveGeneration() != 1 || workerStatus.GetDesiredReplicas() != 2 || workerStatus.GetReadyReplicas() != 0 {
		t.Fatalf("worker status = %+v", workerStatus)
	}
	if _, parseErr := time.Parse(time.RFC3339, workerStatus.GetUpdatedAt()); parseErr != nil {
		t.Fatalf("worker updated_at = %q: %v", workerStatus.GetUpdatedAt(), parseErr)
	}

	if _, err := env.kube.AppsV1().Deployments("motherbase").Get(ctx, k8s.DeploymentName("api"), metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("isolate deployment lookup error = %v, want not found", err)
	}
	workerDeploy, err := env.kube.AppsV1().Deployments("motherbase").Get(ctx, k8s.DeploymentName("worker"), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("worker deployment missing: %v", err)
	}
	if workerDeploy.Spec.Replicas == nil || *workerDeploy.Spec.Replicas != 2 ||
		workerDeploy.Spec.Template.Spec.Containers[0].Image != "motherbase:dev" {
		t.Fatalf("worker deployment = %+v", workerDeploy.Spec)
	}
	workerHash := workerDeploy.Spec.Template.Annotations["motherbase.dev/config-hash"]
	if workerHash == "" {
		t.Fatal("worker config hash annotation missing")
	}
	if _, err := env.kube.CoreV1().Services("motherbase").Get(ctx, k8s.ServiceName("worker"), metav1.GetOptions{}); err != nil {
		t.Fatalf("worker service missing: %v", err)
	}
	if _, err := env.kube.NetworkingV1().NetworkPolicies("motherbase").Get(ctx, k8s.NetworkPolicyName("worker"), metav1.GetOptions{}); err != nil {
		t.Fatalf("worker network policy missing: %v", err)
	}
	secret, err := env.kube.CoreV1().Secrets("motherbase").Get(ctx, k8s.TokenSecretName("worker"), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("worker token secret missing: %v", err)
	}
	token := string(secret.Data["token"])
	if token == "" {
		token = secret.StringData["token"]
	}
	if token != WorkloadBootstrapToken(env.opts.InternalSecret, "worker") {
		t.Fatalf("worker bootstrap secret token = %q, want derived", token)
	}
	artifactOnly, err := env.push(env.admin, workloadConfigYAML, map[string]string{"api": apiV2.GetDigest()}, 0, false)
	if err != nil {
		t.Fatalf("PushConfig(artifact only) error = %v", err)
	}
	if !artifactOnly.GetChanged() || artifactOnly.GetConfig().GetRevision() != 2 ||
		len(artifactOnly.GetChanges()) != 0 || artifactOnly.GetDiff() != "" ||
		artifactOnly.GetConfig().GetYaml() != firstConfig.GetYaml() ||
		artifactOnly.GetConfig().GetEtag() != wantETag(artifactOnly.GetConfig().GetYaml(), 2) {
		t.Fatalf("artifact-only push = %+v", artifactOnly)
	}
	afterArtifact := env.listWorkloads()
	if afterArtifact["api"].GetActiveDigest() != apiV2.GetDigest() || afterArtifact["api"].GetActiveGeneration() != 2 ||
		afterArtifact["worker"].GetActiveDigest() != workerV1.GetDigest() {
		t.Fatalf("after artifact-only push = %+v", afterArtifact)
	}
	apiArtifacts, err := env.admin.artifact.ListArtifacts(ctx, connect.NewRequest(&motherbasev1.ListArtifactsRequest{Workload: "api"}))
	if err != nil {
		t.Fatalf("ListArtifacts(api) error = %v", err)
	}
	if !apiArtifacts.Msg.GetArtifacts()[0].GetActive() || apiArtifacts.Msg.GetArtifacts()[0].GetGeneration() != 2 ||
		apiArtifacts.Msg.GetArtifacts()[1].GetActive() {
		t.Fatalf("api artifacts after activation = %+v", apiArtifacts.Msg.GetArtifacts())
	}

	rollbackResp, err := env.admin.workload.RollbackWorkload(ctx, connect.NewRequest(&motherbasev1.RollbackWorkloadRequest{
		Name:       "api",
		Generation: 0,
	}))
	if err != nil {
		t.Fatalf("RollbackWorkload(api) error = %v", err)
	}
	if rollbackResp.Msg.GetWorkload().GetActiveDigest() != apiV1.GetDigest() ||
		rollbackResp.Msg.GetWorkload().GetActiveGeneration() != 1 ||
		rollbackResp.Msg.GetWorkload().GetStatus() != "deployed" {
		t.Fatalf("api rollback = %+v", rollbackResp.Msg.GetWorkload())
	}
	rolledBackConfig := env.getConfig()
	if rolledBackConfig.GetRevision() != 3 ||
		rolledBackConfig.GetEtag() != wantETag(rolledBackConfig.GetYaml(), 3) {
		t.Fatalf("config after rollback = %+v", rolledBackConfig)
	}
	apiArtifacts, err = env.admin.artifact.ListArtifacts(ctx, connect.NewRequest(&motherbasev1.ListArtifactsRequest{Workload: "api"}))
	if err != nil {
		t.Fatalf("ListArtifacts(api) after rollback error = %v", err)
	}
	if apiArtifacts.Msg.GetArtifacts()[0].GetActive() || !apiArtifacts.Msg.GetArtifacts()[1].GetActive() {
		t.Fatalf("api artifacts after rollback = %+v", apiArtifacts.Msg.GetArtifacts())
	}
	_, err = env.admin.workload.RollbackWorkload(ctx, connect.NewRequest(&motherbasev1.RollbackWorkloadRequest{Name: "api", Generation: 2}))
	if err != nil {
		t.Fatalf("RollbackWorkload(api, 2) error = %v", err)
	}
	_, err = env.admin.workload.RollbackWorkload(ctx, connect.NewRequest(&motherbasev1.RollbackWorkloadRequest{Name: "api", Generation: 999}))
	requireConnectCode(t, err, connect.CodeNotFound)
	_, err = env.admin.workload.RollbackWorkload(ctx, connect.NewRequest(&motherbasev1.RollbackWorkloadRequest{Name: "missing"}))
	requireConnectCode(t, err, connect.CodeNotFound)

	workerV2, err := env.upload(env.admin, "worker", "worker.js", "text/javascript", []byte("console.log('worker v2')"))
	if err != nil {
		t.Fatalf("upload worker v2 error = %v", err)
	}
	workerPush, err := env.push(env.admin, workloadConfigYAML, map[string]string{"worker": workerV2.GetDigest()}, 0, false)
	if err != nil {
		t.Fatalf("PushConfig(worker v2) error = %v", err)
	}
	if !workerPush.GetChanged() || workerPush.GetConfig().GetRevision() != 5 {
		t.Fatalf("worker v2 push = %+v", workerPush)
	}
	rollbackWorker, err := env.admin.workload.RollbackWorkload(ctx, connect.NewRequest(&motherbasev1.RollbackWorkloadRequest{Name: "worker", Generation: 0}))
	if err != nil {
		t.Fatalf("RollbackWorkload(worker) error = %v", err)
	}
	if rollbackWorker.Msg.GetWorkload().GetActiveDigest() != workerV1.GetDigest() ||
		rollbackWorker.Msg.GetWorkload().GetActiveGeneration() != 1 {
		t.Fatalf("worker rollback = %+v", rollbackWorker.Msg.GetWorkload())
	}

	secretsMeta1, err := env.admin.secret.SetSecret(ctx, connect.NewRequest(&motherbasev1.SetSecretRequest{Name: "API_KEY", Value: "value-one"}))
	if err != nil {
		t.Fatalf("SetSecret(first) error = %v", err)
	}
	if secretsMeta1.Msg.GetSecret().GetGeneration() != 1 || secretsMeta1.Msg.GetSecret().GetActiveVersion() != 1 ||
		secretsMeta1.Msg.GetSecret().GetPreviousVersion() != 0 {
		t.Fatalf("first secret metadata = %+v", secretsMeta1.Msg.GetSecret())
	}
	secretsMeta2, err := env.admin.secret.SetSecret(ctx, connect.NewRequest(&motherbasev1.SetSecretRequest{Name: "API_KEY", Value: "value-two"}))
	if err != nil {
		t.Fatalf("SetSecret(second) error = %v", err)
	}
	if secretsMeta2.Msg.GetSecret().GetGeneration() != 2 || secretsMeta2.Msg.GetSecret().GetActiveVersion() != 2 ||
		secretsMeta2.Msg.GetSecret().GetPreviousVersion() != 1 || secretsMeta2.Msg.GetSecret().GetUpdatedAt() == "" {
		t.Fatalf("second secret metadata = %+v", secretsMeta2.Msg.GetSecret())
	}
	viewerTokenResp, err := env.admin.auth.CreateAPIToken(ctx, connect.NewRequest(&motherbasev1.CreateAPITokenRequest{
		Name: "viewer-token",
		Role: motherbasev1.Role_ROLE_VIEWER,
	}))
	if err != nil {
		t.Fatalf("CreateAPIToken(viewer) error = %v", err)
	}
	viewer := env.clients(viewerTokenResp.Msg.GetSecret())
	secretList, err := viewer.secret.ListSecrets(ctx, connect.NewRequest(&motherbasev1.ListSecretsRequest{}))
	if err != nil {
		t.Fatalf("viewer ListSecrets() error = %v", err)
	}
	if len(secretList.Msg.GetSecrets()) != 1 || secretList.Msg.GetSecrets()[0].GetName() != "API_KEY" ||
		secretList.Msg.GetSecrets()[0].GetGeneration() != 2 || secretList.Msg.GetSecrets()[0].GetPreviousVersion() != 1 {
		t.Fatalf("secret list = %+v", secretList.Msg.GetSecrets())
	}
	rawSecrets, err := json.Marshal(secretList.Msg)
	if err != nil {
		t.Fatalf("marshal secrets error = %v", err)
	}
	if strings.Contains(string(rawSecrets), "value-one") || strings.Contains(string(rawSecrets), "value-two") {
		t.Fatalf("secret value leaked in list: %s", rawSecrets)
	}
	_, err = viewer.secret.SetSecret(ctx, connect.NewRequest(&motherbasev1.SetSecretRequest{Name: "API_KEY", Value: "nope"}))
	requireConnectCode(t, err, connect.CodePermissionDenied)
	_, err = viewer.secret.DeleteSecret(ctx, connect.NewRequest(&motherbasev1.DeleteSecretRequest{Name: "API_KEY"}))
	requireConnectCode(t, err, connect.CodePermissionDenied)
	_, err = env.admin.secret.SetSecret(ctx, connect.NewRequest(&motherbasev1.SetSecretRequest{Name: "bad-name", Value: "x"}))
	requireConnectCode(t, err, connect.CodeInvalidArgument)
	_, err = env.admin.secret.SetSecret(ctx, connect.NewRequest(&motherbasev1.SetSecretRequest{Name: "EMPTY", Value: ""}))
	requireConnectCode(t, err, connect.CodeInvalidArgument)
	_, err = env.admin.secret.DeleteSecret(ctx, connect.NewRequest(&motherbasev1.DeleteSecretRequest{Name: "MISSING"}))
	requireConnectCode(t, err, connect.CodeNotFound)
	if _, err := env.admin.secret.SetSecret(ctx, connect.NewRequest(&motherbasev1.SetSecretRequest{Name: "TEMP", Value: "x"})); err != nil {
		t.Fatalf("SetSecret(TEMP) error = %v", err)
	}
	if _, err := env.admin.secret.DeleteSecret(ctx, connect.NewRequest(&motherbasev1.DeleteSecretRequest{Name: "TEMP"})); err != nil {
		t.Fatalf("DeleteSecret(TEMP) error = %v", err)
	}

	workerToken := WorkloadBootstrapToken(env.opts.InternalSecret, "worker")
	bootstrapURL := env.baseURL + protocol.PodBootstrapPath("worker")
	status, _, body := rawRequest(t, http.MethodGet, bootstrapURL, nil, map[string]string{protocol.WorkloadTokenHeader: workerToken})
	if status != http.StatusOK {
		t.Fatalf("pod bootstrap status = %d body=%s", status, body)
	}
	var bootstrap protocol.PodBootstrap
	if err := json.Unmarshal(body, &bootstrap); err != nil {
		t.Fatalf("decode pod bootstrap: %v", err)
	}
	if bootstrap.Workload != "worker" || bootstrap.Runtime != "go-pod" || bootstrap.ArtifactDigest != workerV1.GetDigest() ||
		bootstrap.ArtifactRelPath != "artifacts/worker/"+workerV1.GetDigest()+"/worker.js" ||
		bootstrap.GatewayURL != env.opts.ControlPlaneURL || bootstrap.RefreshAfterSeconds != 840 ||
		!strings.HasPrefix(bootstrap.CapabilityToken, "mbcap.") ||
		len(bootstrap.BindingNames) != 1 || bootstrap.BindingNames[0] != "DB" ||
		bootstrap.Secrets["API_KEY"] != "value-two" || bootstrap.Secrets["API_KEY_PREVIOUS"] != "value-one" {
		t.Fatalf("pod bootstrap = %+v", bootstrap)
	}
	if _, err := time.Parse(time.RFC3339, bootstrap.CapabilityExpiresAt); err != nil {
		t.Fatalf("bootstrap expires_at = %q: %v", bootstrap.CapabilityExpiresAt, err)
	}
	capPrincipal, err := env.srv.capabilities.VerifyPrincipal(bootstrap.CapabilityToken, env.clock.Now())
	if err != nil || capPrincipal.Workload != "worker" || capPrincipal.Kind != principal.KindCapability {
		t.Fatalf("bootstrap capability = %+v err=%v", capPrincipal, err)
	}
	if _, err := env.clients(bootstrap.CapabilityToken).sqlite.Query(ctx, connect.NewRequest(&motherbasev1.QueryRequest{
		Database: "main",
		Sql:      "SELECT 1",
	})); err != nil {
		t.Fatalf("bootstrap capability sqlite Query() error = %v", err)
	}
	status, _, _ = rawRequest(t, http.MethodGet, bootstrapURL, nil, map[string]string{protocol.WorkloadTokenHeader: "wrong"})
	if status != http.StatusUnauthorized {
		t.Fatalf("pod bootstrap wrong token status = %d, want 401", status)
	}
	status, _, _ = rawRequest(t, http.MethodGet, bootstrapURL, nil, nil)
	if status != http.StatusUnauthorized {
		t.Fatalf("pod bootstrap missing token status = %d, want 401", status)
	}
	status, _, _ = rawRequest(t, http.MethodGet, env.baseURL+protocol.PodBootstrapPath("missing"), nil, map[string]string{
		protocol.WorkloadTokenHeader: WorkloadBootstrapToken(env.opts.InternalSecret, "missing"),
	})
	if status != http.StatusNotFound {
		t.Fatalf("pod bootstrap unknown workload status = %d, want 404", status)
	}
	status, _, _ = rawRequest(t, http.MethodGet, env.baseURL+protocol.PodBootstrapPath("api"), nil, map[string]string{
		protocol.WorkloadTokenHeader: WorkloadBootstrapToken(env.opts.InternalSecret, "api"),
	})
	if status != http.StatusNotFound {
		t.Fatalf("pod bootstrap isolate workload status = %d, want 404", status)
	}
	status, _, _ = rawRequest(t, http.MethodPost, bootstrapURL, nil, map[string]string{protocol.WorkloadTokenHeader: workerToken})
	if status != http.StatusMethodNotAllowed {
		t.Fatalf("pod bootstrap POST status = %d, want 405", status)
	}

	refreshURL := env.baseURL + protocol.PodRefreshPath("worker")
	status, _, body = rawRequest(t, http.MethodPost, refreshURL, nil, map[string]string{protocol.WorkloadTokenHeader: workerToken})
	if status != http.StatusOK {
		t.Fatalf("pod refresh status = %d body=%s", status, body)
	}
	var refresh protocol.PodRefreshResponse
	if err := json.Unmarshal(body, &refresh); err != nil {
		t.Fatalf("decode pod refresh: %v", err)
	}
	if !strings.HasPrefix(refresh.CapabilityToken, "mbcap.") || refresh.CapabilityToken == bootstrap.CapabilityToken {
		t.Fatalf("refresh token = %q", refresh.CapabilityToken)
	}
	if _, err := time.Parse(time.RFC3339, refresh.CapabilityExpiresAt); err != nil {
		t.Fatalf("refresh expires_at = %q: %v", refresh.CapabilityExpiresAt, err)
	}
	refreshedPrincipal, err := env.srv.capabilities.VerifyPrincipal(refresh.CapabilityToken, env.clock.Now())
	if err != nil || refreshedPrincipal.Workload != "worker" {
		t.Fatalf("refreshed principal = %+v err=%v", refreshedPrincipal, err)
	}
	if _, err := env.clients(refresh.CapabilityToken).sqlite.Query(ctx, connect.NewRequest(&motherbasev1.QueryRequest{
		Database: "main",
		Sql:      "SELECT 1",
	})); err != nil {
		t.Fatalf("refreshed capability sqlite Query() error = %v", err)
	}
	status, _, _ = rawRequest(t, http.MethodGet, refreshURL, nil, map[string]string{protocol.WorkloadTokenHeader: workerToken})
	if status != http.StatusMethodNotAllowed {
		t.Fatalf("pod refresh GET status = %d, want 405", status)
	}
	status, _, _ = rawRequest(t, http.MethodPost, refreshURL, nil, map[string]string{protocol.WorkloadTokenHeader: "wrong"})
	if status != http.StatusUnauthorized {
		t.Fatalf("pod refresh wrong token status = %d, want 401", status)
	}

	withMissingSecret := workloadConfigWithWorkerSecrets("API_KEY, MISSING")
	if withMissingSecret == workloadConfigYAML {
		t.Fatal("failed to construct config with missing secret")
	}
	if _, err := env.push(env.admin, withMissingSecret, nil, 0, false); err != nil {
		t.Fatalf("PushConfig(missing secret) error = %v", err)
	}
	status, _, body = rawRequest(t, http.MethodGet, bootstrapURL, nil, map[string]string{protocol.WorkloadTokenHeader: workerToken})
	if status != http.StatusConflict || !strings.Contains(string(body), "MISSING") {
		t.Fatalf("pod bootstrap missing secret status = %d body=%s", status, body)
	}
	if _, err := env.push(env.admin, workloadConfigYAML, nil, 0, false); err != nil {
		t.Fatalf("PushConfig(restore secret) error = %v", err)
	}

	logBatch := protocol.LogBatch{
		Workload: "worker",
		Entries: []protocol.LogLine{
			{Message: "hello stdout", Stream: "stdout"},
			{Timestamp: "2026-01-02T03:04:06.123456789Z", Message: "hello stderr", Stream: "stderr"},
			{Message: strings.Repeat("x", 70000), Stream: "stdout"},
			{Message: strings.Repeat("日", 22000), Stream: "stdout"},
		},
	}
	payload, err := json.Marshal(logBatch)
	if err != nil {
		t.Fatalf("marshal log batch error = %v", err)
	}
	status, _, body = rawRequest(t, http.MethodPost, env.baseURL+protocol.LogsPath, payload, map[string]string{protocol.WorkloadTokenHeader: workerToken})
	if status != http.StatusNoContent || len(body) != 0 {
		t.Fatalf("runtime logs status = %d body=%s", status, body)
	}
	logsResp, err := env.admin.logs.ListLogs(ctx, connect.NewRequest(&motherbasev1.ListLogsRequest{Workload: "worker", Limit: 10}))
	if err != nil {
		t.Fatalf("ListLogs(worker) error = %v", err)
	}
	entries := logsResp.Msg.GetEntries()
	runtimeEntries := make([]*motherbasev1.LogEntry, 0, 4)
	for _, entry := range entries {
		if entry.GetSource() == "workload" {
			runtimeEntries = append(runtimeEntries, entry)
		}
	}
	if len(runtimeEntries) != 4 {
		t.Fatalf("worker runtime logs count = %d, %+v", len(runtimeEntries), runtimeEntries)
	}
	if runtimeEntries[0].GetLevel() != "INFO" || runtimeEntries[0].GetSource() != "workload" ||
		runtimeEntries[0].GetMessage() != "hello stdout" ||
		runtimeEntries[0].GetAttrsJson() != `{"stream":"stdout"}` || runtimeEntries[0].GetTimestamp() == "" {
		t.Fatalf("stdout log = %+v", runtimeEntries[0])
	}
	if runtimeEntries[1].GetLevel() != "WARN" || runtimeEntries[1].GetMessage() != "hello stderr" ||
		runtimeEntries[1].GetTimestamp() != "2026-01-02T03:04:06.123456789Z" ||
		runtimeEntries[1].GetAttrsJson() != `{"stream":"stderr"}` {
		t.Fatalf("stderr log = %+v", runtimeEntries[1])
	}
	if len(runtimeEntries[2].GetMessage()) != 65536 || runtimeEntries[2].GetLevel() != "INFO" {
		t.Fatalf("large log len=%d level=%s", len(runtimeEntries[2].GetMessage()), runtimeEntries[2].GetLevel())
	}
	multibyte := runtimeEntries[3].GetMessage()
	if len(multibyte) != 65535 || runtimeEntries[3].GetLevel() != "INFO" ||
		!utf8.ValidString(multibyte) || strings.ContainsRune(multibyte, utf8.RuneError) {
		t.Fatalf("multibyte log len=%d valid=%v level=%s", len(multibyte), utf8.ValidString(multibyte), runtimeEntries[3].GetLevel())
	}
	lastRuntimeID := int64(0)
	for _, entry := range runtimeEntries {
		if entry.GetId() > lastRuntimeID {
			lastRuntimeID = entry.GetId()
		}
	}

	watchCtx, cancelWatch := context.WithCancel(ctx)
	defer cancelWatch()
	type watchResult struct {
		entry *motherbasev1.LogEntry
		err   error
	}
	received := make(chan watchResult, 1)
	go func() {
		stream, watchErr := env.admin.logs.WatchLogs(watchCtx, connect.NewRequest(&motherbasev1.WatchLogsRequest{
			AfterId:  lastRuntimeID,
			Workload: "worker",
		}))
		if watchErr != nil {
			received <- watchResult{err: watchErr}
			return
		}
		if stream.Receive() {
			entry := stream.Msg()
			_ = stream.Close()
			received <- watchResult{entry: entry}
			return
		}
		watchErr = stream.Err()
		_ = stream.Close()
		received <- watchResult{err: watchErr}
	}()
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
	status, _, body = rawRequest(t, http.MethodPost, env.baseURL+protocol.LogsPath, livePayload, map[string]string{protocol.WorkloadTokenHeader: workerToken})
	if status != http.StatusNoContent || len(body) != 0 {
		t.Fatalf("live runtime logs status = %d body=%s", status, body)
	}
	select {
	case result := <-received:
		if result.err != nil {
			t.Fatalf("WatchLogs receive error = %v", result.err)
		}
		entry := result.entry
		if entry.GetId() <= lastRuntimeID || entry.GetWorkload() != "worker" ||
			entry.GetLevel() != "INFO" || entry.GetSource() != "workload" ||
			entry.GetMessage() != "live stream acceptance" {
			t.Fatalf("WatchLogs live entry = %+v, want id > %d", entry, lastRuntimeID)
		}
	case <-time.After(5 * time.Second):
		cancelWatch()
		t.Fatal("WatchLogs did not receive the live log entry within timeout")
	}
	cancelWatch()

	status, _, _ = rawRequest(t, http.MethodPost, env.baseURL+protocol.LogsPath, payload, map[string]string{protocol.WorkloadTokenHeader: "wrong"})
	if status != http.StatusUnauthorized {
		t.Fatalf("runtime logs wrong token status = %d, want 401", status)
	}
	badWorkload, _ := json.Marshal(protocol.LogBatch{Workload: "BadName", Entries: []protocol.LogLine{{Message: "x"}}})
	status, _, _ = rawRequest(t, http.MethodPost, env.baseURL+protocol.LogsPath, badWorkload, map[string]string{protocol.WorkloadTokenHeader: workerToken})
	if status != http.StatusBadRequest {
		t.Fatalf("runtime logs invalid workload status = %d, want 400", status)
	}
	status, _, _ = rawRequest(t, http.MethodPost, env.baseURL+protocol.LogsPath, []byte("{"), map[string]string{protocol.WorkloadTokenHeader: workerToken})
	if status != http.StatusBadRequest {
		t.Fatalf("runtime logs malformed JSON status = %d, want 400", status)
	}
	tooManyEntries := make([]protocol.LogLine, 1001)
	for i := range tooManyEntries {
		tooManyEntries[i] = protocol.LogLine{Message: "x", Stream: "stdout"}
	}
	tooManyBody, _ := json.Marshal(protocol.LogBatch{Workload: "worker", Entries: tooManyEntries})
	status, _, _ = rawRequest(t, http.MethodPost, env.baseURL+protocol.LogsPath, tooManyBody, map[string]string{protocol.WorkloadTokenHeader: workerToken})
	if status != http.StatusRequestEntityTooLarge {
		t.Fatalf("runtime logs too many entries status = %d, want 413", status)
	}
	oversized := bytes.Repeat([]byte("x"), runtimeLogBodyMaxBytes+10)
	status, _, _ = rawRequest(t, http.MethodPost, env.baseURL+protocol.LogsPath, oversized, map[string]string{protocol.WorkloadTokenHeader: workerToken})
	if status != http.StatusRequestEntityTooLarge {
		t.Fatalf("runtime logs oversized body status = %d, want 413", status)
	}
	status, _, _ = rawRequest(t, http.MethodGet, env.baseURL+protocol.LogsPath, nil, nil)
	if status != http.StatusMethodNotAllowed {
		t.Fatalf("runtime logs GET status = %d, want 405", status)
	}

	apiLogs, err := env.admin.logs.ListLogs(ctx, connect.NewRequest(&motherbasev1.ListLogsRequest{Workload: "api", Limit: 50}))
	if err != nil {
		t.Fatalf("ListLogs(api) error = %v", err)
	}
	for _, entry := range apiLogs.Msg.GetEntries() {
		if entry.GetSource() == "workload" {
			t.Fatalf("api runtime logs unexpectedly present: %+v", entry)
		}
	}
}

func (e *testEnv) lookupWorkload(ctx context.Context, clients *apiClients, name string) (*motherbasev1.WorkloadStatus, error) {
	resp, err := clients.workload.GetWorkload(ctx, connect.NewRequest(&motherbasev1.GetWorkloadRequest{Name: name}))
	if err != nil {
		return nil, err
	}
	return resp.Msg.GetWorkload(), nil
}

func rawRequest(t *testing.T, method, url string, body []byte, headers map[string]string) (status int, header http.Header, responseBody []byte) {
	t.Helper()
	var reader io.Reader = http.NoBody
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, url, reader)
	if err != nil {
		t.Fatalf("NewRequest(%s %s) error = %v", method, url, err)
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
		t.Fatalf("%s %s error = %v", method, url, err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	return resp.StatusCode, resp.Header, data
}

func TestNoopReconcilerStatuses(t *testing.T) {
	env := newTestEnv(t, func(o *Options) {
		o.KubeClient = nil
	})
	env.setupAdmin()
	apiArt, err := env.upload(env.admin, "api", "api.js", "text/javascript", []byte("api"))
	if err != nil {
		t.Fatalf("upload api error = %v", err)
	}
	workerArt, err := env.upload(env.admin, "worker", "worker.js", "text/javascript", []byte("worker"))
	if err != nil {
		t.Fatalf("upload worker error = %v", err)
	}
	cronArt, err := env.upload(env.admin, "cron", "cron.js", "text/javascript", []byte("cron"))
	if err != nil {
		t.Fatalf("upload cron error = %v", err)
	}
	const noopYAML = `project:
  name: demo
  env: prod
gateway:
  rate_limit:
    enabled: false
workloads:
  api:
    runtime: js-isolate
    artifact: dist/api.js
    visibility: public
  worker:
    runtime: go-pod
    artifact: dist/worker.js
    visibility: public
    replicas: 3
    triggers:
      - type: http
        route: /worker/*
        methods: [GET]
  cron:
    runtime: js-pod
    artifact: dist/cron.js
    visibility: internal
  missing:
    runtime: go-pod
    artifact: dist/missing.js
    visibility: public
`
	if _, err := env.push(env.admin, noopYAML, map[string]string{
		"api":    apiArt.GetDigest(),
		"worker": workerArt.GetDigest(),
		"cron":   cronArt.GetDigest(),
	}, 0, false); err != nil {
		t.Fatalf("PushConfig(noop) error = %v", err)
	}
	workloads := env.listWorkloads()
	if workloads["api"].GetStatus() != "deployed" {
		t.Fatalf("api status = %+v", workloads["api"])
	}
	if workloads["worker"].GetStatus() != "pending" || workloads["worker"].GetMessage() != "kubernetes reconciler is not configured" ||
		workloads["worker"].GetDesiredReplicas() != 3 || workloads["worker"].GetEndpoint() != "/worker/*" {
		t.Fatalf("worker status = %+v", workloads["worker"])
	}
	if workloads["cron"].GetStatus() != "pending" || workloads["cron"].GetMessage() != "kubernetes reconciler is not configured" {
		t.Fatalf("cron status = %+v", workloads["cron"])
	}
	if workloads["missing"].GetStatus() != "missing_artifact" || workloads["missing"].GetMessage() == "" ||
		workloads["missing"].GetActiveDigest() != "" {
		t.Fatalf("missing status = %+v", workloads["missing"])
	}
	provider := &routeProvider{srv: env.srv}
	missingRoute, ok := provider.ResolveWorkload("missing")
	if !ok || missingRoute.Workload != "missing" || missingRoute.TargetURL != k8s.ServiceURL("missing", "motherbase") ||
		missingRoute.Visibility != "public" {
		t.Fatalf("ResolveWorkload(missing) = %+v ok=%v, want pending pod route", missingRoute, ok)
	}
}

type failingReconciler struct {
	err error
}

func (f *failingReconciler) Reconcile(context.Context, *configspec.Spec, map[string]k8s.ActiveArtifact) ([]k8s.WorkloadStatus, error) {
	return nil, f.err
}
