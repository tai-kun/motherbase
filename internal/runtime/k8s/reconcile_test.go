package k8s

import (
	"context"
	"errors"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	apiruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/tai-kun/motherbase/internal/configspec"
)

func mustGetDeployment(t *testing.T, client *fake.Clientset, namespace, name string) *appsv1.Deployment {
	t.Helper()
	deployment, err := client.AppsV1().Deployments(namespace).Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get deployment %s/%s: %v", namespace, name, err)
	}
	return deployment
}

func mustGetService(t *testing.T, client *fake.Clientset, namespace, name string) *corev1.Service {
	t.Helper()
	service, err := client.CoreV1().Services(namespace).Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get service %s/%s: %v", namespace, name, err)
	}
	return service
}

func mustGetSecret(t *testing.T, client *fake.Clientset, namespace, name string) *corev1.Secret {
	t.Helper()
	secret, err := client.CoreV1().Secrets(namespace).Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get secret %s/%s: %v", namespace, name, err)
	}
	return secret
}

func secretToken(secret *corev1.Secret) string {
	if secret.Data != nil {
		if value, ok := secret.Data[tokenSecretKey]; ok {
			return string(value)
		}
	}
	return secret.StringData[tokenSecretKey]
}

func assertNotFound(t *testing.T, err error, resourceName string) {
	t.Helper()
	if !apierrors.IsNotFound(err) {
		t.Fatalf("%s still exists or unexpected error: %v", resourceName, err)
	}
}

func TestReconcileCreatesStatusesAndIsIdempotent(t *testing.T) {
	// Arrange
	spec := mustParseSpec(t, `
project:
  name: test
workloads:
  worker:
    runtime: go-pod
    artifact: ./worker
    replicas: 1
    volumes:
      persist:
        tier: standard
        lifecycle: persistent
      scratch:
        tier: fast
        lifecycle: ephemeral
`)
	client := fake.NewSimpleClientset()
	reconciler := NewReconciler(client, ReconcilerOptions{RenderOptions: RenderOptions{
		Namespace:      "apps",
		WorkloadTokens: map[string]string{"worker": "token-worker"},
	}})
	active := map[string]ActiveArtifact{"worker": {Digest: "sha256:v1", Generation: 1}}

	// Act
	statuses, err := reconciler.Reconcile(context.Background(), spec, active)

	// Assert
	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	if len(statuses) != 1 {
		t.Fatalf("statuses = %+v, want 1", statuses)
	}
	status := statuses[0]
	if status.Name != "worker" || status.Status != "pending" || status.Message != "waiting for pods" ||
		status.Endpoint != "http://mb-worker.apps.svc.cluster.local:80" || status.DesiredReplicas != 1 || status.ReadyReplicas != 0 {
		t.Fatalf("status = %+v", status)
	}
	deployment := mustGetDeployment(t, client, "apps", "mb-worker")
	hash := deployment.Spec.Template.Annotations[configHashAnnotation]
	if hash == "" {
		t.Fatal("deployment config hash is empty")
	}
	if deployment.Labels[managedByLabel] != managedByValue {
		t.Fatalf("deployment labels = %v", deployment.Labels)
	}
	if mustGetService(t, client, "apps", "mb-worker").Spec.Ports[0].Port != 80 {
		t.Fatal("service port was not 80")
	}
	if _, err := client.NetworkingV1().NetworkPolicies("apps").Get(context.Background(), "mb-worker", metav1.GetOptions{}); err != nil {
		t.Fatalf("network policy missing: %v", err)
	}
	if secret := mustGetSecret(t, client, "apps", "mb-worker-token"); secretToken(secret) != "token-worker" {
		t.Fatalf("secret token = %q", secretToken(secret))
	}
	if _, err := client.CoreV1().PersistentVolumeClaims("apps").Get(context.Background(), PVCName("worker", "persist"), metav1.GetOptions{}); err != nil {
		t.Fatalf("persistent pvc missing: %v", err)
	}
	if _, err := client.CoreV1().PersistentVolumeClaims("apps").Get(context.Background(), PVCName("worker", "scratch"), metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("ephemeral pvc should not exist, error = %v", err)
	}

	// Act idempotent second reconcile
	statusesAgain, err := reconciler.Reconcile(context.Background(), spec, active)

	// Assert
	if err != nil {
		t.Fatalf("second Reconcile() error = %v", err)
	}
	if len(statusesAgain) != 1 || statusesAgain[0] != status {
		t.Fatalf("second statuses = %+v, want %+v", statusesAgain, status)
	}
	if got := mustGetDeployment(t, client, "apps", "mb-worker").Spec.Template.Annotations[configHashAnnotation]; got != hash {
		t.Fatalf("second reconcile changed config hash: %q != %q", got, hash)
	}

	// Act deployment becomes ready
	deployment.Status.ReadyReplicas = 1
	deployment.Status.UpdatedReplicas = 1
	deployment.Status.ObservedGeneration = deployment.Generation
	if _, err := client.AppsV1().Deployments("apps").Update(context.Background(), deployment, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("update deployment status: %v", err)
	}
	readyStatuses, err := reconciler.Reconcile(context.Background(), spec, active)

	// Assert
	if err != nil {
		t.Fatalf("ready Reconcile() error = %v", err)
	}
	if len(readyStatuses) != 1 {
		t.Fatalf("ready statuses = %+v", readyStatuses)
	}
	ready := readyStatuses[0]
	if ready.Status != "deployed" || ready.Message != "" || ready.ReadyReplicas != 1 || ready.DesiredReplicas != 1 {
		t.Fatalf("ready status = %+v", ready)
	}
	finalDeployment := mustGetDeployment(t, client, "apps", "mb-worker")
	if finalDeployment.Status.ReadyReplicas != 1 || finalDeployment.Spec.Template.Annotations[configHashAnnotation] != hash {
		t.Fatalf("deployment after reconcile = status:%d hash:%q", finalDeployment.Status.ReadyReplicas, finalDeployment.Spec.Template.Annotations[configHashAnnotation])
	}
}

func TestReconcileUpdatesArtifactConfigAndSecret(t *testing.T) {
	// Arrange
	spec := mustParseSpec(t, `
project:
  name: test
workloads:
  worker:
    runtime: go-pod
    artifact: ./worker
    egress: deny
`)
	client := fake.NewSimpleClientset()
	reconciler := NewReconciler(client, ReconcilerOptions{RenderOptions: RenderOptions{
		Namespace:      "apps",
		WorkloadTokens: map[string]string{"worker": "token-a"},
	}})
	if _, err := reconciler.Reconcile(context.Background(), spec, map[string]ActiveArtifact{
		"worker": {Digest: "sha256:aaa", Generation: 1},
	}); err != nil {
		t.Fatalf("initial Reconcile() error = %v", err)
	}
	hashA := mustGetDeployment(t, client, "apps", "mb-worker").Spec.Template.Annotations[configHashAnnotation]

	// Act artifact update
	if _, err := reconciler.Reconcile(context.Background(), spec, map[string]ActiveArtifact{
		"worker": {Digest: "sha256:bbb", Generation: 2},
	}); err != nil {
		t.Fatalf("artifact Reconcile() error = %v", err)
	}

	// Assert
	hashB := mustGetDeployment(t, client, "apps", "mb-worker").Spec.Template.Annotations[configHashAnnotation]
	if hashB == hashA {
		t.Fatal("artifact change did not update deployment config hash")
	}
	if secret := mustGetSecret(t, client, "apps", "mb-worker-token"); secretToken(secret) != "token-a" {
		t.Fatalf("secret token changed unexpectedly: %q", secretToken(secret))
	}

	// Act token rotation with unchanged artifact
	rotated := NewReconciler(client, ReconcilerOptions{RenderOptions: RenderOptions{
		Namespace:      "apps",
		WorkloadTokens: map[string]string{"worker": "token-b"},
	}})
	if _, err := rotated.Reconcile(context.Background(), spec, map[string]ActiveArtifact{
		"worker": {Digest: "sha256:bbb", Generation: 2},
	}); err != nil {
		t.Fatalf("token Reconcile() error = %v", err)
	}

	// Assert token updated, deployment template hash unchanged
	if secret := mustGetSecret(t, client, "apps", "mb-worker-token"); secretToken(secret) != "token-b" {
		t.Fatalf("rotated secret token = %q, want token-b", secretToken(secret))
	}
	hashAfterToken := mustGetDeployment(t, client, "apps", "mb-worker").Spec.Template.Annotations[configHashAnnotation]
	if hashAfterToken != hashB {
		t.Fatalf("token rotation changed config hash: %q != %q", hashAfterToken, hashB)
	}

	// Act egress policy update to allowlist
	egressSpec := mustParseSpec(t, `
project:
  name: test
workloads:
  worker:
    runtime: go-pod
    artifact: ./worker
    egress:
      - api.openai.com
`)
	allowlistReconciler := NewReconciler(client, ReconcilerOptions{RenderOptions: RenderOptions{
		Namespace:      "apps",
		WorkloadTokens: map[string]string{"worker": "token-b"},
		ResolveHost: func(context.Context, string) ([]string, error) {
			return []string{"203.0.113.10"}, nil
		},
	}})
	if _, err := allowlistReconciler.Reconcile(context.Background(), egressSpec, map[string]ActiveArtifact{
		"worker": {Digest: "sha256:bbb", Generation: 2},
	}); err != nil {
		t.Fatalf("egress Reconcile() error = %v", err)
	}

	// Assert network policy updated
	policy, err := client.NetworkingV1().NetworkPolicies("apps").Get(context.Background(), "mb-worker", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get network policy: %v", err)
	}
	if len(policy.Spec.Egress) != 3 {
		t.Fatalf("egress rules after allowlist update = %+v", policy.Spec.Egress)
	}
	allowlistRule := policy.Spec.Egress[2]
	if len(allowlistRule.To) != 1 || allowlistRule.To[0].IPBlock == nil || allowlistRule.To[0].IPBlock.CIDR != "203.0.113.10/32" {
		t.Fatalf("allowlist rule = %+v", allowlistRule)
	}
	hashAfterEgress := mustGetDeployment(t, client, "apps", "mb-worker").Spec.Template.Annotations[configHashAnnotation]
	if hashAfterEgress == hashB {
		t.Fatal("egress config change did not update deployment hash")
	}
}

func TestReconcilePrunesStaleAndRetainsProtectedPVC(t *testing.T) {
	// Arrange
	specWithVolumes := mustParseSpec(t, `
project:
  name: test
workloads:
  worker:
    runtime: go-pod
    artifact: ./worker
    volumes:
      persist:
        tier: standard
        lifecycle: persistent
      scratch:
        tier: fast
        lifecycle: ephemeral
`)
	client := fake.NewSimpleClientset()
	reconciler := NewReconciler(client, ReconcilerOptions{RenderOptions: RenderOptions{
		Namespace:      "apps",
		WorkloadTokens: map[string]string{"worker": "token-worker"},
	}})
	if _, err := reconciler.Reconcile(context.Background(), specWithVolumes, nil); err != nil {
		t.Fatalf("initial Reconcile() error = %v", err)
	}
	// Pre-create an unprotected stale managed PVC and an unrelated PVC.
	_, err := client.CoreV1().PersistentVolumeClaims("apps").Create(context.Background(), &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "legacy-unprotected",
			Namespace: "apps",
			Labels:    map[string]string{managedByLabel: managedByValue, workloadLabel: "old"},
		},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("create stale pvc: %v", err)
	}
	_, err = client.CoreV1().PersistentVolumeClaims("apps").Create(context.Background(), &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: "foreign", Namespace: "apps"},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("create foreign pvc: %v", err)
	}

	// Act remove persistent volume from existing workload
	specWithoutVolume := mustParseSpec(t, `
project:
  name: test
workloads:
  worker:
    runtime: go-pod
    artifact: ./worker
    volumes:
      scratch:
        tier: fast
        lifecycle: ephemeral
`)
	if _, err := reconciler.Reconcile(context.Background(), specWithoutVolume, nil); err != nil {
		t.Fatalf("volume removal Reconcile() error = %v", err)
	}

	// Assert protected PVC remains while unprotected stale PVC is pruned
	if _, err := client.CoreV1().PersistentVolumeClaims("apps").Get(context.Background(), PVCName("worker", "persist"), metav1.GetOptions{}); err != nil {
		t.Fatalf("deletion-protected PVC was deleted: %v", err)
	}
	_, err = client.CoreV1().PersistentVolumeClaims("apps").Get(context.Background(), "legacy-unprotected", metav1.GetOptions{})
	assertNotFound(t, err, "legacy-unprotected PVC")

	// Act remove workload entirely
	emptySpec := mustParseSpec(t, `
project:
  name: test
`)
	if _, err := reconciler.Reconcile(context.Background(), emptySpec, nil); err != nil {
		t.Fatalf("empty Reconcile() error = %v", err)
	}

	// Assert stale non-PVC resources and secrets pruned, PVCs retained
	_, err = client.AppsV1().Deployments("apps").Get(context.Background(), "mb-worker", metav1.GetOptions{})
	assertNotFound(t, err, "deployment")
	_, err = client.CoreV1().Services("apps").Get(context.Background(), "mb-worker", metav1.GetOptions{})
	assertNotFound(t, err, "service")
	_, err = client.NetworkingV1().NetworkPolicies("apps").Get(context.Background(), "mb-worker", metav1.GetOptions{})
	assertNotFound(t, err, "network policy")
	_, err = client.CoreV1().Secrets("apps").Get(context.Background(), "mb-worker-token", metav1.GetOptions{})
	assertNotFound(t, err, "secret")
	if _, err := client.CoreV1().PersistentVolumeClaims("apps").Get(context.Background(), PVCName("worker", "persist"), metav1.GetOptions{}); err != nil {
		t.Fatalf("deletion-protected PVC should be retained after workload removal: %v", err)
	}
	if _, err := client.CoreV1().PersistentVolumeClaims("apps").Get(context.Background(), "foreign", metav1.GetOptions{}); err != nil {
		t.Fatalf("unrelated PVC was deleted: %v", err)
	}
	statuses, err := reconciler.Reconcile(context.Background(), emptySpec, nil)
	if err != nil || len(statuses) != 0 {
		t.Fatalf("empty statuses = (%+v, %v), want empty nil", statuses, err)
	}
}

func TestReconcilePreservesAllocatedServiceAndPVCFields(t *testing.T) {
	// Arrange
	spec := mustParseSpec(t, `
project:
  name: test
workloads:
  worker:
    runtime: go-pod
    artifact: ./worker
    volumes:
      persist:
        tier: standard
        lifecycle: persistent
`)
	client := fake.NewSimpleClientset()
	initial := NewReconciler(client, ReconcilerOptions{RenderOptions: RenderOptions{
		Namespace:      "apps",
		WorkloadTokens: map[string]string{"worker": "token-worker"},
	}})
	if _, err := initial.Reconcile(context.Background(), spec, nil); err != nil {
		t.Fatalf("initial Reconcile() error = %v", err)
	}
	service := mustGetService(t, client, "apps", "mb-worker")
	service.Spec.ClusterIP = "10.96.0.10"
	service.Spec.ClusterIPs = []string{"10.96.0.10"}
	if _, err := client.CoreV1().Services("apps").Update(context.Background(), service, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("update service cluster IP: %v", err)
	}
	pvc, err := client.CoreV1().PersistentVolumeClaims("apps").Get(context.Background(), PVCName("worker", "persist"), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get pvc: %v", err)
	}
	pvc.Spec.VolumeName = "pv-existing"
	if _, err := client.CoreV1().PersistentVolumeClaims("apps").Update(context.Background(), pvc, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("update pvc volumeName: %v", err)
	}

	// Act apply options that change the rendered service port and container port
	updated := NewReconciler(client, ReconcilerOptions{RenderOptions: RenderOptions{
		Namespace:      "apps",
		AppPort:        9090,
		WorkloadTokens: map[string]string{"worker": "token-worker"},
	}})
	if _, err := updated.Reconcile(context.Background(), spec, nil); err != nil {
		t.Fatalf("updated Reconcile() error = %v", err)
	}

	// Assert
	gotService := mustGetService(t, client, "apps", "mb-worker")
	if gotService.Spec.ClusterIP != "10.96.0.10" || len(gotService.Spec.ClusterIPs) != 1 || gotService.Spec.ClusterIPs[0] != "10.96.0.10" {
		t.Fatalf("service cluster IP was not preserved: %+v", gotService.Spec)
	}
	if gotService.Spec.Ports[0].TargetPort.IntValue() != 9090 {
		t.Fatalf("service target port = %+v, want 9090", gotService.Spec.Ports[0].TargetPort)
	}
	gotPVC, err := client.CoreV1().PersistentVolumeClaims("apps").Get(context.Background(), PVCName("worker", "persist"), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get pvc after reconcile: %v", err)
	}
	if gotPVC.Spec.VolumeName != "pv-existing" {
		t.Fatalf("pvc volumeName = %q, want pv-existing", gotPVC.Spec.VolumeName)
	}
	if gotPVC.Spec.StorageClassName == nil || *gotPVC.Spec.StorageClassName != defaultStandardStorageClass {
		t.Fatalf("pvc storageClassName = %v, want existing %q", gotPVC.Spec.StorageClassName, defaultStandardStorageClass)
	}
	if gotPVC.Annotations[deletionProtectedAnnotation] != "true" {
		t.Fatalf("pvc deletion protection annotation = %v", gotPVC.Annotations)
	}
	deployment := mustGetDeployment(t, client, "apps", "mb-worker")
	if deployment.Spec.Template.Spec.Containers[0].Ports[0].ContainerPort != 9090 {
		t.Fatalf("deployment app port = %d, want 9090", deployment.Spec.Template.Spec.Containers[0].Ports[0].ContainerPort)
	}
}

func TestReconcileErrors(t *testing.T) {
	spec := mustParseSpec(t, `
project:
  name: test
workloads:
  worker:
    runtime: go-pod
    artifact: ./worker
`)
	if _, err := NewReconciler(nil, ReconcilerOptions{}).Reconcile(context.Background(), spec, nil); err == nil {
		t.Fatal("Reconcile with nil client error = nil, want error")
	}
	client := fake.NewSimpleClientset()
	reconciler := NewReconciler(client, ReconcilerOptions{RenderOptions: RenderOptions{Namespace: "apps"}})
	if _, err := reconciler.Reconcile(context.Background(), nil, nil); err == nil {
		t.Fatal("Reconcile with nil spec error = nil, want error")
	}
	if _, err := reconciler.Reconcile(context.Background(), spec, nil); err == nil {
		t.Fatal("Reconcile with missing token error = nil, want error")
	}
	deployments, err := client.AppsV1().Deployments("apps").List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatalf("list deployments: %v", err)
	}
	if len(deployments.Items) != 0 {
		t.Fatalf("deployments created despite render error: %d", len(deployments.Items))
	}
}

func TestReconcileIsolatesOmittedFromStatuses(t *testing.T) {
	// Arrange spec with isolate + pod
	spec := mustParseSpec(t, `
project:
  name: test
workloads:
  web:
    runtime: js-isolate
    artifact: ./web.js
  worker:
    runtime: go-pod
    artifact: ./worker
`)
	client := fake.NewSimpleClientset()
	reconciler := NewReconciler(client, ReconcilerOptions{RenderOptions: RenderOptions{
		Namespace:      "apps",
		WorkloadTokens: map[string]string{"worker": "token-worker"},
	}})

	// Act
	statuses, err := reconciler.Reconcile(context.Background(), spec, nil)

	// Assert
	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	if len(statuses) != 1 || statuses[0].Name != "worker" {
		t.Fatalf("statuses = %+v, want only worker", statuses)
	}
	if _, err := client.AppsV1().Deployments("apps").Get(context.Background(), "mb-web", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("isolate workload rendered deployment, error = %v", err)
	}
	if _, err := client.NetworkingV1().NetworkPolicies("apps").Get(context.Background(), "mb-worker", metav1.GetOptions{}); err != nil {
		t.Fatalf("worker network policy missing: %v", err)
	}
}

func baseInstallLabels(component string) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":      "motherbase",
		"app.kubernetes.io/component": component,
		managedByLabel:                managedByValue,
	}
}

func TestReconcilePrunePreservesBaseInstallResources(t *testing.T) {
	// Arrange
	client := fake.NewSimpleClientset(
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "motherbase-control", Namespace: "apps", Labels: baseInstallLabels("control")}},
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "motherbase-control", Namespace: "apps", Labels: baseInstallLabels("control")}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "motherbase-control-secret", Namespace: "apps", Labels: baseInstallLabels("control")}},
		&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "motherbase-data-base", Namespace: "apps", Labels: baseInstallLabels("control")}},
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "motherbase-isolate-runner", Namespace: "apps", Labels: baseInstallLabels("isolate-runner")}},
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "motherbase-isolate-runner", Namespace: "apps", Labels: baseInstallLabels("isolate-runner")}},
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{
			Name:      "mb-stale",
			Namespace: "apps",
			Labels:    map[string]string{managedByLabel: managedByValue, workloadLabel: "stale"},
		}},
	)
	reconciler := NewReconciler(client, ReconcilerOptions{RenderOptions: RenderOptions{
		Namespace:      "apps",
		WorkloadTokens: map[string]string{"worker": "token-worker"},
	}})
	emptySpec := mustParseSpec(t, `
project:
  name: test
`)
	workerSpec := mustParseSpec(t, `
project:
  name: test
workloads:
  worker:
    runtime: go-pod
    artifact: ./worker
    volumes:
      persist:
        tier: standard
        lifecycle: persistent
`)
	assertBaseInstallResources := func(t *testing.T) {
		t.Helper()
		if _, err := client.AppsV1().Deployments("apps").Get(context.Background(), "motherbase-control", metav1.GetOptions{}); err != nil {
			t.Fatalf("control deployment deleted: %v", err)
		}
		if _, err := client.CoreV1().Services("apps").Get(context.Background(), "motherbase-control", metav1.GetOptions{}); err != nil {
			t.Fatalf("control service deleted: %v", err)
		}
		if _, err := client.CoreV1().Secrets("apps").Get(context.Background(), "motherbase-control-secret", metav1.GetOptions{}); err != nil {
			t.Fatalf("control secret deleted: %v", err)
		}
		if _, err := client.CoreV1().PersistentVolumeClaims("apps").Get(context.Background(), "motherbase-data-base", metav1.GetOptions{}); err != nil {
			t.Fatalf("control pvc deleted: %v", err)
		}
		if _, err := client.AppsV1().Deployments("apps").Get(context.Background(), "motherbase-isolate-runner", metav1.GetOptions{}); err != nil {
			t.Fatalf("isolate runner deployment deleted: %v", err)
		}
		if _, err := client.CoreV1().Services("apps").Get(context.Background(), "motherbase-isolate-runner", metav1.GetOptions{}); err != nil {
			t.Fatalf("isolate runner service deleted: %v", err)
		}
	}

	// Act empty/default reconcile prunes only workload-managed resources
	statuses, err := reconciler.Reconcile(context.Background(), emptySpec, nil)

	// Assert
	if err != nil {
		t.Fatalf("empty Reconcile() error = %v", err)
	}
	if len(statuses) != 0 {
		t.Fatalf("empty statuses = %+v, want none", statuses)
	}
	assertBaseInstallResources(t)
	_, err = client.AppsV1().Deployments("apps").Get(context.Background(), "mb-stale", metav1.GetOptions{})
	assertNotFound(t, err, "stale workload deployment")

	// Act reconcile with a workload
	statuses, err = reconciler.Reconcile(context.Background(), workerSpec, nil)

	// Assert workload and base resources coexist; all workload resources carry workload label
	if err != nil || len(statuses) != 1 {
		t.Fatalf("worker Reconcile() = (%+v, %v), want 1 status and nil", statuses, err)
	}
	assertBaseInstallResources(t)
	deployment := mustGetDeployment(t, client, "apps", "mb-worker")
	if deployment.Labels[workloadLabel] != "worker" || deployment.Labels[managedByLabel] != managedByValue {
		t.Fatalf("deployment labels = %v", deployment.Labels)
	}
	service := mustGetService(t, client, "apps", "mb-worker")
	if service.Labels[workloadLabel] != "worker" || service.Labels[managedByLabel] != managedByValue {
		t.Fatalf("service labels = %v", service.Labels)
	}
	policy, err := client.NetworkingV1().NetworkPolicies("apps").Get(context.Background(), "mb-worker", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get network policy: %v", err)
	}
	if policy.Labels[workloadLabel] != "worker" || policy.Labels[managedByLabel] != managedByValue {
		t.Fatalf("network policy labels = %v", policy.Labels)
	}
	secret := mustGetSecret(t, client, "apps", "mb-worker-token")
	if secret.Labels[workloadLabel] != "worker" || secret.Labels[managedByLabel] != managedByValue {
		t.Fatalf("secret labels = %v", secret.Labels)
	}
	pvc, err := client.CoreV1().PersistentVolumeClaims("apps").Get(context.Background(), PVCName("worker", "persist"), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get pvc: %v", err)
	}
	if pvc.Labels[workloadLabel] != "worker" || pvc.Labels[managedByLabel] != managedByValue {
		t.Fatalf("pvc labels = %v", pvc.Labels)
	}

	// Act remove workload
	statuses, err = reconciler.Reconcile(context.Background(), emptySpec, nil)

	// Assert workload resources pruned, protected PVC and base resources retained
	if err != nil || len(statuses) != 0 {
		t.Fatalf("removal Reconcile() = (%+v, %v), want none and nil", statuses, err)
	}
	_, err = client.AppsV1().Deployments("apps").Get(context.Background(), "mb-worker", metav1.GetOptions{})
	assertNotFound(t, err, "worker deployment")
	_, err = client.CoreV1().Services("apps").Get(context.Background(), "mb-worker", metav1.GetOptions{})
	assertNotFound(t, err, "worker service")
	_, err = client.NetworkingV1().NetworkPolicies("apps").Get(context.Background(), "mb-worker", metav1.GetOptions{})
	assertNotFound(t, err, "worker network policy")
	_, err = client.CoreV1().Secrets("apps").Get(context.Background(), "mb-worker-token", metav1.GetOptions{})
	assertNotFound(t, err, "worker secret")
	if _, err := client.CoreV1().PersistentVolumeClaims("apps").Get(context.Background(), PVCName("worker", "persist"), metav1.GetOptions{}); err != nil {
		t.Fatalf("protected pvc deleted: %v", err)
	}
	assertBaseInstallResources(t)
}

func TestReconcileStatusRolloutChecks(t *testing.T) {
	// Arrange
	spec := mustParseSpec(t, `
project:
  name: test
workloads:
  worker:
    runtime: go-pod
    artifact: ./worker
    replicas: 2
`)
	client := fake.NewSimpleClientset()
	reconciler := NewReconciler(client, ReconcilerOptions{RenderOptions: RenderOptions{
		Namespace:      "apps",
		WorkloadTokens: map[string]string{"worker": "token-worker"},
	}})
	if _, err := reconciler.Reconcile(context.Background(), spec, nil); err != nil {
		t.Fatalf("initial Reconcile() error = %v", err)
	}
	deployment := mustGetDeployment(t, client, "apps", "mb-worker")
	deployment.Generation = 2
	deployment.Status.ObservedGeneration = 2
	deployment.Status.ReadyReplicas = 2
	deployment.Status.UpdatedReplicas = 0
	if _, err := client.AppsV1().Deployments("apps").Update(context.Background(), deployment, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("update deployment old pods ready: %v", err)
	}

	// Act old pods ready during new rollout
	statuses, err := reconciler.Reconcile(context.Background(), spec, nil)

	// Assert not deployed until updated replicas are ready
	if err != nil || len(statuses) != 1 {
		t.Fatalf("Reconcile(old pods) = (%+v, %v)", statuses, err)
	}
	if statuses[0].Status != statusPending || statuses[0].ReadyReplicas != 2 || statuses[0].DesiredReplicas != 2 {
		t.Fatalf("old pods status = %+v, want pending with ready 2", statuses[0])
	}

	// Act observed generation lags
	deployment = mustGetDeployment(t, client, "apps", "mb-worker")
	deployment.Generation = 3
	deployment.Status.ObservedGeneration = 2
	deployment.Status.UpdatedReplicas = 2
	deployment.Status.ReadyReplicas = 2
	if _, err := client.AppsV1().Deployments("apps").Update(context.Background(), deployment, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("update deployment stale generation: %v", err)
	}
	statuses, err = reconciler.Observe(context.Background(), spec)

	// Assert
	if err != nil || len(statuses) != 1 {
		t.Fatalf("Observe(stale generation) = (%+v, %v)", statuses, err)
	}
	if statuses[0].Status != statusPending || statuses[0].Message != messageWaitingForRollout || statuses[0].ReadyReplicas != 2 {
		t.Fatalf("stale generation status = %+v, want pending %q", statuses[0], messageWaitingForRollout)
	}

	// Act generation observed and new replicas ready
	deployment.Status.ObservedGeneration = 3
	if _, err := client.AppsV1().Deployments("apps").Update(context.Background(), deployment, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("update deployment observed generation: %v", err)
	}
	statuses, err = reconciler.Reconcile(context.Background(), spec, nil)

	// Assert
	if err != nil || len(statuses) != 1 {
		t.Fatalf("Reconcile(ready) = (%+v, %v)", statuses, err)
	}
	if statuses[0].Status != statusDeployed || statuses[0].Message != "" || statuses[0].ReadyReplicas != 2 {
		t.Fatalf("ready status = %+v, want deployed", statuses[0])
	}
	observed, err := reconciler.Observe(context.Background(), spec)
	if err != nil || len(observed) != 1 || observed[0] != statuses[0] {
		t.Fatalf("Observe(ready) = (%+v, %v), want %+v", observed, err, statuses[0])
	}
}

func TestReconcileStatusFailureConditions(t *testing.T) {
	spec := mustParseSpec(t, `
project:
  name: test
workloads:
  worker:
    runtime: go-pod
    artifact: ./worker
    replicas: 2
`)
	cases := []struct {
		name          string
		condition     appsv1.DeploymentCondition
		wantStatus    string
		wantMessage   string
		checkPrefix   bool
		checkEllipsis bool
	}{
		{
			name: "progress deadline exceeded",
			condition: appsv1.DeploymentCondition{
				Type:    appsv1.DeploymentProgressing,
				Status:  corev1.ConditionFalse,
				Reason:  progressDeadlineExceeded,
				Message: "ReplicaSet has timed out progressing",
			},
			wantStatus:  statusError,
			wantMessage: "ReplicaSet has timed out progressing",
		},
		{
			name: "replica failure",
			condition: appsv1.DeploymentCondition{
				Type:    appsv1.DeploymentReplicaFailure,
				Status:  corev1.ConditionTrue,
				Reason:  "FailedCreate",
				Message: "failed to create pods",
			},
			wantStatus:  statusError,
			wantMessage: "failed to create pods",
		},
		{
			name: "huge condition message truncated",
			condition: appsv1.DeploymentCondition{
				Type:    appsv1.DeploymentProgressing,
				Status:  corev1.ConditionFalse,
				Reason:  progressDeadlineExceeded,
				Message: strings.Repeat("x", 1000),
			},
			wantStatus:    statusError,
			wantMessage:   strings.Repeat("x", 200),
			checkPrefix:   true,
			checkEllipsis: true,
		},
		{
			name: "non-error progressing condition",
			condition: appsv1.DeploymentCondition{
				Type:    appsv1.DeploymentProgressing,
				Status:  corev1.ConditionTrue,
				Reason:  "NewReplicaSetAvailable",
				Message: "all good",
			},
			wantStatus:  statusDeployed,
			wantMessage: "",
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			client := fake.NewSimpleClientset()
			reconciler := NewReconciler(client, ReconcilerOptions{RenderOptions: RenderOptions{
				Namespace:      "apps",
				WorkloadTokens: map[string]string{"worker": "token-worker"},
			}})
			if _, err := reconciler.Reconcile(context.Background(), spec, nil); err != nil {
				t.Fatalf("initial Reconcile() error = %v", err)
			}
			deployment := mustGetDeployment(t, client, "apps", "mb-worker")
			deployment.Generation = 1
			deployment.Status.ObservedGeneration = 1
			deployment.Status.UpdatedReplicas = 2
			deployment.Status.ReadyReplicas = 2
			deployment.Status.Conditions = []appsv1.DeploymentCondition{tt.condition}
			if _, err := client.AppsV1().Deployments("apps").Update(context.Background(), deployment, metav1.UpdateOptions{}); err != nil {
				t.Fatalf("update deployment conditions: %v", err)
			}

			// Act
			statuses, err := reconciler.Observe(context.Background(), spec)

			// Assert
			if err != nil || len(statuses) != 1 {
				t.Fatalf("Observe() = (%+v, %v), want 1 status", statuses, err)
			}
			status := statuses[0]
			if status.Status != tt.wantStatus || status.ReadyReplicas != 2 {
				t.Fatalf("status = %+v, want %q with ready 2", status, tt.wantStatus)
			}
			if tt.checkPrefix {
				if !strings.HasPrefix(status.Message, tt.wantMessage) || !strings.HasSuffix(status.Message, statusMessageEllipsis) {
					t.Fatalf("truncated message = %q, want prefix and ellipsis", status.Message)
				}
				if len([]rune(status.Message)) > maxStatusMessageRunes {
					t.Fatalf("truncated message length = %d, want <= %d", len([]rune(status.Message)), maxStatusMessageRunes)
				}
				return
			}
			if status.Message != tt.wantMessage {
				t.Fatalf("message = %q, want %q", status.Message, tt.wantMessage)
			}
		})
	}
}

func TestObserveStatusAndNoMutation(t *testing.T) {
	// Arrange
	spec := mustParseSpec(t, `
project:
  name: test
workloads:
  web:
    runtime: js-isolate
    artifact: ./web.js
  worker:
    runtime: go-pod
    artifact: ./worker
    replicas: 2
`)
	client := fake.NewSimpleClientset()
	reconciler := NewReconciler(client, ReconcilerOptions{RenderOptions: RenderOptions{
		Namespace:      "apps",
		WorkloadTokens: map[string]string{"worker": "token-worker"},
	}})

	// Assert nil guards
	var nilReconciler *Reconciler
	if _, err := nilReconciler.Observe(context.Background(), spec); err == nil {
		t.Fatal("nil reconciler Observe() error = nil, want error")
	}
	if _, err := NewReconciler(nil, ReconcilerOptions{}).Observe(context.Background(), spec); err == nil {
		t.Fatal("nil client Observe() error = nil, want error")
	}
	if _, err := reconciler.Observe(context.Background(), nil); err == nil {
		t.Fatal("nil spec Observe() error = nil, want error")
	}

	// Act missing deployment
	statuses, err := reconciler.Observe(context.Background(), spec)

	// Assert
	if err != nil || len(statuses) != 1 {
		t.Fatalf("Observe(missing) = (%+v, %v), want 1 status", statuses, err)
	}
	missing := statuses[0]
	if missing.Name != "worker" || missing.Status != statusPending || missing.Message != messageDeploymentNotFound ||
		missing.DesiredReplicas != 2 || missing.ReadyReplicas != 0 || missing.Endpoint != "http://mb-worker.apps.svc.cluster.local:80" {
		t.Fatalf("missing status = %+v", missing)
	}
	_, err = client.AppsV1().Deployments("apps").Get(context.Background(), "mb-worker", metav1.GetOptions{})
	assertNotFound(t, err, "deployment after Observe")

	// Act initial reconcile then status update observed by Observe
	if _, err := reconciler.Reconcile(context.Background(), spec, nil); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	deployment := mustGetDeployment(t, client, "apps", "mb-worker")
	deployment.Generation = 4
	deployment.Status.ObservedGeneration = 4
	deployment.Status.UpdatedReplicas = 2
	deployment.Status.ReadyReplicas = 2
	if _, err := client.AppsV1().Deployments("apps").Update(context.Background(), deployment, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("update deployment status: %v", err)
	}
	statuses, err = reconciler.Observe(context.Background(), spec)

	// Assert
	if err != nil || len(statuses) != 1 {
		t.Fatalf("Observe(ready) = (%+v, %v)", statuses, err)
	}
	if statuses[0].Status != statusDeployed || statuses[0].Message != "" || statuses[0].ReadyReplicas != 2 || statuses[0].DesiredReplicas != 2 {
		t.Fatalf("ready status = %+v", statuses[0])
	}

	// Act stale workload resource must not be pruned by Observe
	stale := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{
		Name:      "mb-stale",
		Namespace: "apps",
		Labels:    map[string]string{managedByLabel: managedByValue, workloadLabel: "stale"},
	}}
	if _, err := client.AppsV1().Deployments("apps").Create(context.Background(), stale, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create stale deployment: %v", err)
	}
	if _, err := reconciler.Observe(context.Background(), spec); err != nil {
		t.Fatalf("second Observe() error = %v", err)
	}
	if _, err := client.AppsV1().Deployments("apps").Get(context.Background(), "mb-stale", metav1.GetOptions{}); err != nil {
		t.Fatalf("Observe pruned stale deployment: %v", err)
	}

	// Act Reconcile still prunes and reports same status
	reconciled, err := reconciler.Reconcile(context.Background(), spec, nil)
	if err != nil || len(reconciled) != 1 || reconciled[0] != statuses[0] {
		t.Fatalf("Reconcile(ready) = (%+v, %v), want %+v", reconciled, err, statuses[0])
	}
	_, err = client.AppsV1().Deployments("apps").Get(context.Background(), "mb-stale", metav1.GetOptions{})
	assertNotFound(t, err, "stale deployment after Reconcile")
}

func TestReconcileStatusUnavailableReplicas(t *testing.T) {
	// Arrange
	spec := mustParseSpec(t, `
project:
  name: test
workloads:
  worker:
    runtime: go-pod
    artifact: ./worker
    replicas: 1
`)
	client := fake.NewSimpleClientset()
	reconciler := NewReconciler(client, ReconcilerOptions{RenderOptions: RenderOptions{
		Namespace:      "apps",
		WorkloadTokens: map[string]string{"worker": "token-worker"},
	}})
	if _, err := reconciler.Reconcile(context.Background(), spec, nil); err != nil {
		t.Fatalf("initial Reconcile() error = %v", err)
	}
	deployment := mustGetDeployment(t, client, "apps", "mb-worker")
	deployment.Generation = 4
	deployment.Status.ObservedGeneration = 4
	deployment.Status.UpdatedReplicas = 1
	deployment.Status.ReadyReplicas = 1
	deployment.Status.UnavailableReplicas = 1
	if _, err := client.AppsV1().Deployments("apps").Update(context.Background(), deployment, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("update deployment unavailable status: %v", err)
	}

	// Act broken rollout while old pod reports ready
	observed, err := reconciler.Observe(context.Background(), spec)
	reconciled, reconcileErr := reconciler.Reconcile(context.Background(), spec, nil)

	// Assert
	if err != nil || len(observed) != 1 {
		t.Fatalf("Observe(unavailable) = (%+v, %v), want 1 status", observed, err)
	}
	if observed[0].Status != statusPending || observed[0].Message != messageWaitingForPods || observed[0].ReadyReplicas != 1 {
		t.Fatalf("Observe(unavailable) status = %+v, want pending waiting for pods", observed[0])
	}
	if reconcileErr != nil || len(reconciled) != 1 {
		t.Fatalf("Reconcile(unavailable) = (%+v, %v), want 1 status", reconciled, reconcileErr)
	}
	if reconciled[0].Status != statusPending || reconciled[0].Message != messageWaitingForPods {
		t.Fatalf("Reconcile(unavailable) status = %+v, want pending waiting for pods", reconciled[0])
	}

	// Act unavailable replicas reach zero
	deployment = mustGetDeployment(t, client, "apps", "mb-worker")
	deployment.Status.UnavailableReplicas = 0
	deployment.Status.ObservedGeneration = deployment.Generation
	if _, err := client.AppsV1().Deployments("apps").Update(context.Background(), deployment, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("update deployment available status: %v", err)
	}
	observed, err = reconciler.Observe(context.Background(), spec)
	reconciled, reconcileErr = reconciler.Reconcile(context.Background(), spec, nil)

	// Assert
	if err != nil || len(observed) != 1 || observed[0].Status != statusDeployed || observed[0].Message != "" {
		t.Fatalf("Observe(available) = (%+v, %v), want deployed", observed, err)
	}
	if reconcileErr != nil || len(reconciled) != 1 || reconciled[0].Status != statusDeployed || reconciled[0].Message != "" {
		t.Fatalf("Reconcile(available) = (%+v, %v), want deployed", reconciled, reconcileErr)
	}
}

func TestReconcileApplyOrder(t *testing.T) {
	// Arrange
	spec := mustParseSpec(t, `
project:
  name: test
workloads:
  worker:
    runtime: go-pod
    artifact: ./worker
    volumes:
      persist:
        tier: standard
        lifecycle: persistent
`)
	client := fake.NewSimpleClientset()
	var createOrder []string
	client.PrependReactor("create", "*", func(action k8stesting.Action) (bool, apiruntime.Object, error) {
		createOrder = append(createOrder, action.GetResource().Resource)
		return false, nil, nil
	})
	reconciler := NewReconciler(client, ReconcilerOptions{RenderOptions: RenderOptions{
		Namespace:      "apps",
		WorkloadTokens: map[string]string{"worker": "token"},
	}})

	// Act
	if _, err := reconciler.Reconcile(context.Background(), spec, nil); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}

	// Assert
	want := []string{"persistentvolumeclaims", "secrets", "networkpolicies", "services", "deployments"}
	if strings.Join(createOrder, ",") != strings.Join(want, ",") {
		t.Fatalf("create order = %v, want %v", createOrder, want)
	}
}

func TestReconcileContinuesOnErrorsAndPrunes(t *testing.T) {
	// Arrange
	spec := mustParseSpec(t, `
project:
  name: test
workloads:
  worker:
    runtime: go-pod
    artifact: ./worker
    volumes:
      persist:
        tier: standard
        lifecycle: persistent
`)
	labels := workloadResourceLabels("worker")
	client := fake.NewSimpleClientset(
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "mb-worker", Namespace: "apps", Labels: labels}},
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "mb-worker", Namespace: "apps", Labels: labels}},
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{
			Name: "mb-stale", Namespace: "apps",
			Labels: map[string]string{managedByLabel: managedByValue, workloadLabel: "old"},
		}},
	)
	client.PrependReactor("update", "deployments", func(action k8stesting.Action) (bool, apiruntime.Object, error) {
		return true, nil, errors.New("deployment update boom")
	})
	client.PrependReactor("update", "services", func(action k8stesting.Action) (bool, apiruntime.Object, error) {
		return true, nil, errors.New("service update boom")
	})
	reconciler := NewReconciler(client, ReconcilerOptions{RenderOptions: RenderOptions{
		Namespace:      "apps",
		WorkloadTokens: map[string]string{"worker": "token"},
	}})

	// Act
	_, err := reconciler.Reconcile(context.Background(), spec, nil)

	// Assert
	if err == nil {
		t.Fatal("Reconcile() error = nil, want joined apply errors")
	}
	for _, want := range []string{"deployment update boom", "service update boom"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("Reconcile() error = %v, want substring %q", err, want)
		}
	}
	if _, getErr := client.AppsV1().Deployments("apps").Get(context.Background(), "mb-stale", metav1.GetOptions{}); !apierrors.IsNotFound(getErr) {
		t.Fatalf("stale deployment was not pruned after apply errors: %v", getErr)
	}
	if _, getErr := client.AppsV1().Deployments("apps").Get(context.Background(), "mb-worker", metav1.GetOptions{}); getErr != nil {
		t.Fatalf("desired deployment was pruned after apply failure: %v", getErr)
	}
	if _, getErr := client.CoreV1().Services("apps").Get(context.Background(), "mb-worker", metav1.GetOptions{}); getErr != nil {
		t.Fatalf("desired service was pruned after apply failure: %v", getErr)
	}
	if _, getErr := client.CoreV1().PersistentVolumeClaims("apps").Get(context.Background(), PVCName("worker", "persist"), metav1.GetOptions{}); getErr != nil {
		t.Fatalf("desired pvc was not applied after earlier errors: %v", getErr)
	}
	if _, getErr := client.NetworkingV1().NetworkPolicies("apps").Get(context.Background(), "mb-worker", metav1.GetOptions{}); getErr != nil {
		t.Fatalf("desired network policy was not applied after earlier errors: %v", getErr)
	}
	if secret, getErr := client.CoreV1().Secrets("apps").Get(context.Background(), "mb-worker-token", metav1.GetOptions{}); getErr != nil || secretToken(secret) != "token" {
		t.Fatalf("desired secret was not applied after earlier errors: %v", getErr)
	}
}

func TestReconcileRetriesOnConflict(t *testing.T) {
	// Arrange
	spec := mustParseSpec(t, `
project:
  name: test
workloads:
  worker:
    runtime: go-pod
    artifact: ./worker
`)
	client := fake.NewSimpleClientset()
	reconciler := NewReconciler(client, ReconcilerOptions{RenderOptions: RenderOptions{
		Namespace:      "apps",
		WorkloadTokens: map[string]string{"worker": "token"},
	}})
	if _, err := reconciler.Reconcile(context.Background(), spec, nil); err != nil {
		t.Fatalf("initial Reconcile() error = %v", err)
	}
	deployment := mustGetDeployment(t, client, "apps", "mb-worker")
	deployment.Spec.Template.Spec.Containers[0].Image = "drifted:image"
	if _, err := client.AppsV1().Deployments("apps").Update(context.Background(), deployment, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("drift deployment: %v", err)
	}
	updateCalls := 0
	client.PrependReactor("update", "deployments", func(action k8stesting.Action) (bool, apiruntime.Object, error) {
		updateCalls++
		if updateCalls == 1 {
			return true, nil, apierrors.NewConflict(schema.GroupResource{Group: "apps", Resource: "deployments"}, "mb-worker", errors.New("resource version conflict"))
		}
		return false, nil, nil
	})

	// Act
	if _, err := reconciler.Reconcile(context.Background(), spec, nil); err != nil {
		t.Fatalf("Reconcile() after conflict error = %v", err)
	}

	// Assert
	if updateCalls != 2 {
		t.Fatalf("deployment update calls = %d, want 2 (conflict + retry)", updateCalls)
	}
	if got := mustGetDeployment(t, client, "apps", "mb-worker").Spec.Template.Spec.Containers[0].Image; got != defaultImage {
		t.Fatalf("deployment image after conflict retry = %q, want %q", got, defaultImage)
	}
}

func TestReconcileRejectsForeignObjects(t *testing.T) {
	// Arrange
	spec := mustParseSpec(t, `
project:
  name: test
workloads:
  worker:
    runtime: go-pod
    artifact: ./worker
    volumes:
      persist:
        tier: standard
        lifecycle: persistent
`)
	client := fake.NewSimpleClientset(
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "mb-worker", Namespace: "apps", Labels: map[string]string{"foreign": "deployment"}}},
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "mb-worker", Namespace: "apps", Labels: map[string]string{"foreign": "service"}}},
		&networkingv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Name: "mb-worker", Namespace: "apps", Labels: map[string]string{"foreign": "policy"}}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "mb-worker-token", Namespace: "apps", Labels: map[string]string{"foreign": "secret"}}},
		&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: PVCName("worker", "persist"), Namespace: "apps", Labels: map[string]string{"foreign": "pvc"}}},
	)
	reconciler := NewReconciler(client, ReconcilerOptions{RenderOptions: RenderOptions{
		Namespace:      "apps",
		WorkloadTokens: map[string]string{"worker": "token"},
	}})

	// Act
	_, err := reconciler.Reconcile(context.Background(), spec, nil)

	// Assert
	if err == nil {
		t.Fatal("Reconcile() error = nil, want foreign ownership errors")
	}
	for _, want := range []string{"refusing to adopt", "deployment", "service", "network policy", "secret", "pvc"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("Reconcile() error = %v, want substring %q", err, want)
		}
	}
	deployment, getErr := client.AppsV1().Deployments("apps").Get(context.Background(), "mb-worker", metav1.GetOptions{})
	if getErr != nil {
		t.Fatalf("get foreign deployment: %v", getErr)
	}
	if deployment.Labels[managedByLabel] != "" || deployment.Labels["foreign"] != "deployment" {
		t.Fatalf("foreign deployment labels were modified: %v", deployment.Labels)
	}
}

func TestReconcileRejectsMismatchedWorkloadLabel(t *testing.T) {
	// Arrange
	spec := mustParseSpec(t, `
project:
  name: test
workloads:
  worker:
    runtime: go-pod
    artifact: ./worker
`)
	client := fake.NewSimpleClientset(&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{
		Name: "mb-worker", Namespace: "apps",
		Labels: map[string]string{managedByLabel: managedByValue, workloadLabel: "other"},
	}})
	reconciler := NewReconciler(client, ReconcilerOptions{RenderOptions: RenderOptions{
		Namespace:      "apps",
		WorkloadTokens: map[string]string{"worker": "token"},
	}})

	// Act
	_, err := reconciler.Reconcile(context.Background(), spec, nil)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "refusing to adopt") {
		t.Fatalf("Reconcile() error = %v, want ownership mismatch error", err)
	}
}

func TestReconcilePVCDrift(t *testing.T) {
	// Arrange
	spec := func(size string) *configspec.Spec {
		return mustParseSpec(t, `
project:
  name: test
workloads:
  worker:
    runtime: go-pod
    artifact: ./worker
    volumes:
      persist:
        tier: standard
        lifecycle: persistent
        size: `+size+`
`)
	}
	client := fake.NewSimpleClientset()
	reconciler := NewReconciler(client, ReconcilerOptions{RenderOptions: RenderOptions{
		Namespace:      "apps",
		WorkloadTokens: map[string]string{"worker": "token"},
	}})
	if _, err := reconciler.Reconcile(context.Background(), spec("1Gi"), nil); err != nil {
		t.Fatalf("initial Reconcile() error = %v", err)
	}
	pvcName := PVCName("worker", "persist")
	pvc, err := client.CoreV1().PersistentVolumeClaims("apps").Get(context.Background(), pvcName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get pvc: %v", err)
	}
	pvc.Spec.VolumeName = "pv-existing"
	if _, err := client.CoreV1().PersistentVolumeClaims("apps").Update(context.Background(), pvc, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("update pvc volumeName: %v", err)
	}

	// Act grow
	if _, err := reconciler.Reconcile(context.Background(), spec("2Gi"), nil); err != nil {
		t.Fatalf("grow Reconcile() error = %v", err)
	}

	// Assert grow
	pvc, err = client.CoreV1().PersistentVolumeClaims("apps").Get(context.Background(), pvcName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get pvc after grow: %v", err)
	}
	if got := pvc.Spec.Resources.Requests.Storage().String(); got != "2Gi" {
		t.Fatalf("pvc storage after grow = %q, want 2Gi", got)
	}
	if pvc.Spec.VolumeName != "pv-existing" || pvc.Annotations[deletionProtectedAnnotation] != "true" {
		t.Fatalf("pvc fields not preserved after grow: volumeName=%q annotations=%v", pvc.Spec.VolumeName, pvc.Annotations)
	}

	// Act shrink
	_, err = reconciler.Reconcile(context.Background(), spec("512Mi"), nil)
	if err == nil || !strings.Contains(err.Error(), "shrink") || !strings.Contains(err.Error(), "worker") || !strings.Contains(err.Error(), "persist") {
		t.Fatalf("shrink Reconcile() error = %v, want workload/volume shrink error", err)
	}

	// Assert shrink rejected
	pvc, err = client.CoreV1().PersistentVolumeClaims("apps").Get(context.Background(), pvcName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get pvc after shrink: %v", err)
	}
	if got := pvc.Spec.Resources.Requests.Storage().String(); got != "2Gi" {
		t.Fatalf("pvc storage after rejected shrink = %q, want 2Gi", got)
	}

	// Act storage class change
	classChanged := NewReconciler(client, ReconcilerOptions{RenderOptions: RenderOptions{
		Namespace:            "apps",
		StandardStorageClass: "other-class",
		WorkloadTokens:       map[string]string{"worker": "token"},
	}})
	_, err = classChanged.Reconcile(context.Background(), spec("2Gi"), nil)
	if err == nil || !strings.Contains(err.Error(), "storage class") || !strings.Contains(err.Error(), "worker") || !strings.Contains(err.Error(), "persist") {
		t.Fatalf("storage class Reconcile() error = %v, want workload/volume class error", err)
	}
	pvc, err = client.CoreV1().PersistentVolumeClaims("apps").Get(context.Background(), pvcName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get pvc after class change: %v", err)
	}
	if pvc.Spec.StorageClassName == nil || *pvc.Spec.StorageClassName != defaultStandardStorageClass {
		t.Fatalf("pvc storage class after rejected change = %v, want %q", pvc.Spec.StorageClassName, defaultStandardStorageClass)
	}

	// Act access mode change
	pvc.Spec.AccessModes = []corev1.PersistentVolumeAccessMode{corev1.ReadOnlyMany}
	if _, err := client.CoreV1().PersistentVolumeClaims("apps").Update(context.Background(), pvc, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("mutate pvc access modes: %v", err)
	}
	_, err = reconciler.Reconcile(context.Background(), spec("2Gi"), nil)
	if err == nil || !strings.Contains(err.Error(), "access modes") || !strings.Contains(err.Error(), "worker") || !strings.Contains(err.Error(), "persist") {
		t.Fatalf("access modes Reconcile() error = %v, want workload/volume access mode error", err)
	}

	// Act deletion protection drift
	pvc, err = client.CoreV1().PersistentVolumeClaims("apps").Get(context.Background(), pvcName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get pvc after access modes: %v", err)
	}
	pvc.Spec.AccessModes = []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}
	pvc.Annotations[deletionProtectedAnnotation] = "false"
	if _, err := client.CoreV1().PersistentVolumeClaims("apps").Update(context.Background(), pvc, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("mutate pvc annotation: %v", err)
	}
	if _, err := reconciler.Reconcile(context.Background(), spec("2Gi"), nil); err != nil {
		t.Fatalf("restore deletion protection Reconcile() error = %v", err)
	}
	pvc, err = client.CoreV1().PersistentVolumeClaims("apps").Get(context.Background(), pvcName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get pvc after annotation restore: %v", err)
	}
	if pvc.Annotations[deletionProtectedAnnotation] != "true" {
		t.Fatalf("deletion protection annotation = %v, want true", pvc.Annotations)
	}
}

func TestReconcileCorrectsDeploymentDrift(t *testing.T) {
	// Arrange
	spec := mustParseSpec(t, `
project:
  name: test
workloads:
  worker:
    runtime: go-pod
    artifact: ./worker
`)
	resourceQuantity := resource.MustParse("1Gi")
	cases := []struct {
		name   string
		mutate func(*appsv1.Deployment)
		assert func(*testing.T, *appsv1.Deployment)
	}{
		{
			name: "strategy",
			mutate: func(d *appsv1.Deployment) {
				d.Spec.Strategy = appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType}
			},
			assert: func(t *testing.T, d *appsv1.Deployment) {
				if d.Spec.Strategy.Type != appsv1.RollingUpdateDeploymentStrategyType || d.Spec.Strategy.RollingUpdate == nil ||
					d.Spec.Strategy.RollingUpdate.MaxSurge.IntValue() != 1 || d.Spec.Strategy.RollingUpdate.MaxUnavailable.IntValue() != 0 {
					t.Fatalf("strategy drift not corrected: %+v", d.Spec.Strategy)
				}
			},
		},
		{
			name: "pod securityContext",
			mutate: func(d *appsv1.Deployment) {
				d.Spec.Template.Spec.SecurityContext.FSGroup = ptrTo(int64(999))
				d.Spec.Template.Spec.SecurityContext.SeccompProfile = &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeUnconfined}
			},
			assert: func(t *testing.T, d *appsv1.Deployment) {
				sc := d.Spec.Template.Spec.SecurityContext
				if sc == nil || sc.FSGroup == nil || *sc.FSGroup != workloadFSGroup ||
					sc.SeccompProfile == nil || sc.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault {
					t.Fatalf("pod securityContext drift not corrected: %+v", sc)
				}
			},
		},
		{
			name: "service account",
			mutate: func(d *appsv1.Deployment) {
				d.Spec.Template.Spec.ServiceAccountName = "default"
			},
			assert: func(t *testing.T, d *appsv1.Deployment) {
				if d.Spec.Template.Spec.ServiceAccountName != "" {
					t.Fatalf("serviceAccountName drift not corrected: %q", d.Spec.Template.Spec.ServiceAccountName)
				}
			},
		},
		{
			name: "readiness probe",
			mutate: func(d *appsv1.Deployment) {
				d.Spec.Template.Spec.Containers[0].ReadinessProbe.HTTPGet.Path = "/healthz"
			},
			assert: func(t *testing.T, d *appsv1.Deployment) {
				if got := d.Spec.Template.Spec.Containers[0].ReadinessProbe.HTTPGet.Path; got != "/readyz" {
					t.Fatalf("readiness probe drift not corrected: %q", got)
				}
			},
		},
		{
			name: "liveness probe",
			mutate: func(d *appsv1.Deployment) {
				d.Spec.Template.Spec.Containers[0].LivenessProbe.HTTPGet.Path = "/wrong"
			},
			assert: func(t *testing.T, d *appsv1.Deployment) {
				if got := d.Spec.Template.Spec.Containers[0].LivenessProbe.HTTPGet.Path; got != "/healthz" {
					t.Fatalf("liveness probe drift not corrected: %q", got)
				}
			},
		},
		{
			name: "readOnlyRootFilesystem",
			mutate: func(d *appsv1.Deployment) {
				d.Spec.Template.Spec.Containers[0].SecurityContext.ReadOnlyRootFilesystem = ptrTo(false)
			},
			assert: func(t *testing.T, d *appsv1.Deployment) {
				sc := d.Spec.Template.Spec.Containers[0].SecurityContext
				if sc == nil || sc.ReadOnlyRootFilesystem == nil || !*sc.ReadOnlyRootFilesystem {
					t.Fatalf("readOnlyRootFilesystem drift not corrected: %+v", sc)
				}
			},
		},
		{
			name: "env",
			mutate: func(d *appsv1.Deployment) {
				env := d.Spec.Template.Spec.Containers[0].Env
				for i := range env {
					if env[i].Name == memoryLimitEnvName {
						env[i].Value = "123"
					}
				}
			},
			assert: func(t *testing.T, d *appsv1.Deployment) {
				if got := envByName(&d.Spec.Template.Spec.Containers[0])[memoryLimitEnvName].Value; got != "0" {
					t.Fatalf("env drift not corrected: %q", got)
				}
			},
		},
		{
			name: "resources",
			mutate: func(d *appsv1.Deployment) {
				d.Spec.Template.Spec.Containers[0].Resources.Limits[corev1.ResourceMemory] = resourceQuantity
			},
			assert: func(t *testing.T, d *appsv1.Deployment) {
				assertQuantity(t, d.Spec.Template.Spec.Containers[0].Resources.Limits, corev1.ResourceMemory, "128Mi")
				assertQuantity(t, d.Spec.Template.Spec.Containers[0].Resources.Requests, corev1.ResourceMemory, "128Mi")
			},
		},
		{
			name: "volumes",
			mutate: func(d *appsv1.Deployment) {
				d.Spec.Template.Spec.Volumes = append(d.Spec.Template.Spec.Volumes, corev1.Volume{
					Name: "rogue",
					VolumeSource: corev1.VolumeSource{
						PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "motherbase-data"},
					},
				})
			},
			assert: func(t *testing.T, d *appsv1.Deployment) {
				if len(d.Spec.Template.Spec.Volumes) != 1 || d.Spec.Template.Spec.Volumes[0].Name != artifactTmpVolumeName {
					t.Fatalf("volume drift not corrected: %+v", d.Spec.Template.Spec.Volumes)
				}
			},
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			client := fake.NewSimpleClientset()
			reconciler := NewReconciler(client, ReconcilerOptions{RenderOptions: RenderOptions{
				Namespace:      "apps",
				WorkloadTokens: map[string]string{"worker": "token"},
			}})
			if _, err := reconciler.Reconcile(context.Background(), spec, nil); err != nil {
				t.Fatalf("initial Reconcile() error = %v", err)
			}
			deployment := mustGetDeployment(t, client, "apps", "mb-worker")
			tt.mutate(deployment)
			if _, err := client.AppsV1().Deployments("apps").Update(context.Background(), deployment, metav1.UpdateOptions{}); err != nil {
				t.Fatalf("apply drift: %v", err)
			}

			// Act
			if _, err := reconciler.Reconcile(context.Background(), spec, nil); err != nil {
				t.Fatalf("Reconcile() error = %v", err)
			}

			// Assert
			tt.assert(t, mustGetDeployment(t, client, "apps", "mb-worker"))
		})
	}
}
