package k8s

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/tai-kun/motherbase/internal/configspec"
)

func mustParseSpec(t *testing.T, yaml string) *configspec.Spec {
	t.Helper()
	spec, err := configspec.Parse([]byte(yaml))
	if err != nil {
		t.Fatalf("configspec.Parse() error = %v", err)
	}
	return spec
}

func mustParseStoredSpec(t *testing.T, yaml string) *configspec.Spec {
	t.Helper()
	spec, err := configspec.ParseStored([]byte(yaml))
	if err != nil {
		t.Fatalf("configspec.ParseStored() error = %v", err)
	}
	return spec
}

func findDeployment(t *testing.T, objects []runtime.Object, name string) *appsv1.Deployment {
	t.Helper()
	for _, object := range objects {
		deployment, ok := object.(*appsv1.Deployment)
		if ok && deployment.Name == name {
			return deployment
		}
	}
	t.Fatalf("deployment %q not found in rendered objects", name)
	return nil
}

func findService(t *testing.T, objects []runtime.Object, name string) *corev1.Service {
	t.Helper()
	for _, object := range objects {
		service, ok := object.(*corev1.Service)
		if ok && service.Name == name {
			return service
		}
	}
	t.Fatalf("service %q not found in rendered objects", name)
	return nil
}

func findSecret(t *testing.T, objects []runtime.Object, name string) *corev1.Secret {
	t.Helper()
	for _, object := range objects {
		secret, ok := object.(*corev1.Secret)
		if ok && secret.Name == name {
			return secret
		}
	}
	t.Fatalf("secret %q not found in rendered objects", name)
	return nil
}

func findNetworkPolicy(t *testing.T, objects []runtime.Object, name string) *networkingv1.NetworkPolicy {
	t.Helper()
	for _, object := range objects {
		policy, ok := object.(*networkingv1.NetworkPolicy)
		if ok && policy.Name == name {
			return policy
		}
	}
	t.Fatalf("network policy %q not found in rendered objects", name)
	return nil
}

func findPVC(t *testing.T, objects []runtime.Object, name string) *corev1.PersistentVolumeClaim {
	t.Helper()
	for _, object := range objects {
		pvc, ok := object.(*corev1.PersistentVolumeClaim)
		if ok && pvc.Name == name {
			return pvc
		}
	}
	t.Fatalf("pvc %q not found in rendered objects", name)
	return nil
}

func objectKindsNames(objects []runtime.Object) []string {
	out := make([]string, 0, len(objects))
	for _, object := range objects {
		kind, name := objectKindName(object)
		out = append(out, kind+"/"+name)
	}
	return out
}

func envByName(container *corev1.Container) map[string]corev1.EnvVar {
	env := make(map[string]corev1.EnvVar, len(container.Env))
	for i := range container.Env {
		entry := &container.Env[i]
		env[entry.Name] = *entry
	}
	return env
}

func assertQuantity(t *testing.T, list corev1.ResourceList, name corev1.ResourceName, want string) {
	t.Helper()
	quantity, ok := list[name]
	if !ok {
		t.Fatalf("resource %q missing from %v", name, list)
	}
	if got := quantity.String(); got != want {
		t.Fatalf("resource %q = %q, want %q", name, got, want)
	}
}

func assertNoControlDataVolume(t *testing.T, podSpec *corev1.PodSpec) {
	t.Helper()
	for i := range podSpec.Volumes {
		volume := &podSpec.Volumes[i]
		if volume.Name == "motherbase-data" || volume.Name == dataVolumeNameLegacy {
			t.Fatalf("pod volume %q must not be mounted", volume.Name)
		}
		if volume.PersistentVolumeClaim != nil && volume.PersistentVolumeClaim.ClaimName == "motherbase-data" {
			t.Fatalf("pod mounts shared motherbase-data PVC: %+v", volume)
		}
	}
	for i := range podSpec.Containers {
		container := &podSpec.Containers[i]
		for j := range container.VolumeMounts {
			mount := &container.VolumeMounts[j]
			if mount.MountPath == "/var/lib/motherbase" || mount.Name == "motherbase-data" {
				t.Fatalf("container mounts control data path: %+v", mount)
			}
		}
	}
}

const dataVolumeNameLegacy = "motherbase-data"

func TestRenderGoPod(t *testing.T) {
	// Arrange
	spec := mustParseSpec(t, `
project:
  name: test
workloads:
  worker:
    runtime: go-pod
    artifact: ./bin/worker
    replicas: 1
    resources:
      cpu: 500m
      memory: 256Mi
    egress: deny
    volumes:
      cache:
        type: pvc
        tier: standard
        lifecycle: persistent
        size: 2Gi
      scratch:
        type: pvc
        tier: fast
        lifecycle: ephemeral
        size: 512Mi
`)
	opts := RenderOptions{
		Namespace:             "apps",
		ControlPlaneNamespace: "control",
		WorkloadTokens:        map[string]string{"worker": "token-worker"},
	}
	worker := spec.Workloads["worker"]
	worker.GPU = true
	spec.Workloads["worker"] = worker

	// Act
	objects, err := Render(context.Background(), spec, opts)

	// Assert
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	cachePVCName := PVCName("worker", "cache")
	wantKinds := []string{
		"PersistentVolumeClaim/" + cachePVCName,
		"Secret/mb-worker-token",
		"NetworkPolicy/mb-worker",
		"Service/mb-worker",
		"Deployment/mb-worker",
	}
	if got := objectKindsNames(objects); strings.Join(got, ",") != strings.Join(wantKinds, ",") {
		t.Fatalf("rendered objects = %v, want %v", got, wantKinds)
	}

	deployment := findDeployment(t, objects, "mb-worker")
	if deployment.Namespace != "apps" {
		t.Fatalf("deployment namespace = %q", deployment.Namespace)
	}
	if deployment.Labels[managedByLabel] != managedByValue || deployment.Labels[workloadLabel] != "worker" {
		t.Fatalf("deployment labels = %v", deployment.Labels)
	}
	if deployment.Spec.Replicas == nil || *deployment.Spec.Replicas != 1 {
		t.Fatalf("deployment replicas = %v, want 1", deployment.Spec.Replicas)
	}
	if deployment.Spec.Strategy.Type != appsv1.RecreateDeploymentStrategyType || deployment.Spec.Strategy.RollingUpdate != nil {
		t.Fatalf("deployment strategy = %+v, want Recreate for persistent volume", deployment.Spec.Strategy)
	}
	wantSelector := map[string]string{
		controlPlaneNameLabel: defaultControlPlaneNameValue,
		workloadLabel:         "worker",
	}
	if deployment.Spec.Selector == nil || len(deployment.Spec.Selector.MatchLabels) != len(wantSelector) {
		t.Fatalf("deployment selector = %v", deployment.Spec.Selector)
	}
	for key, value := range wantSelector {
		if deployment.Spec.Selector.MatchLabels[key] != value {
			t.Fatalf("deployment selector[%q] = %q, want %q", key, deployment.Spec.Selector.MatchLabels[key], value)
		}
	}
	hash := deployment.Spec.Template.Annotations[configHashAnnotation]
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(hash) {
		t.Fatalf("config hash = %q, want 64 hex characters", hash)
	}
	if deployment.Spec.Template.Labels[workloadLabel] != "worker" || deployment.Spec.Template.Labels[managedByLabel] != managedByValue {
		t.Fatalf("pod template labels = %v", deployment.Spec.Template.Labels)
	}
	podSpec := deployment.Spec.Template.Spec
	if podSpec.TerminationGracePeriodSeconds == nil || *podSpec.TerminationGracePeriodSeconds != defaultTerminationGraceSeconds {
		t.Fatalf("terminationGracePeriodSeconds = %v, want %d", podSpec.TerminationGracePeriodSeconds, defaultTerminationGraceSeconds)
	}
	if podSpec.AutomountServiceAccountToken == nil || *podSpec.AutomountServiceAccountToken {
		t.Fatalf("automountServiceAccountToken = %v, want false", podSpec.AutomountServiceAccountToken)
	}
	if podSpec.SecurityContext == nil || podSpec.SecurityContext.RunAsNonRoot == nil || !*podSpec.SecurityContext.RunAsNonRoot ||
		podSpec.SecurityContext.RunAsUser == nil || *podSpec.SecurityContext.RunAsUser != workloadRunAsUser ||
		podSpec.SecurityContext.RunAsGroup == nil || *podSpec.SecurityContext.RunAsGroup != workloadRunAsGroup ||
		podSpec.SecurityContext.FSGroup == nil || *podSpec.SecurityContext.FSGroup != workloadFSGroup ||
		podSpec.SecurityContext.SeccompProfile == nil || podSpec.SecurityContext.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault {
		t.Fatalf("pod securityContext = %+v", podSpec.SecurityContext)
	}
	if len(podSpec.Containers) != 1 {
		t.Fatalf("containers = %d, want 1", len(podSpec.Containers))
	}
	container := &podSpec.Containers[0]
	if container.Name != "app" || container.Image != defaultImage {
		t.Fatalf("container = %s/%s, want app/%s", container.Name, container.Image, defaultImage)
	}
	if len(container.Command) != 2 || container.Command[0] != "/usr/local/bin/motherbase" || container.Command[1] != "pod-wrapper" {
		t.Fatalf("container command = %v", container.Command)
	}
	env := envByName(container)
	if env[workloadEnvName].Value != "worker" || env[controlURLEnvName].Value != "http://motherbase-control" ||
		env[listenEnvName].Value != ":8080" || env[probeListenEnvName].Value != ":8081" ||
		env[memoryLimitEnvName].Value != "268435456" ||
		env[homeEnvName].Value != "/tmp" || env[tmpDirEnvName].Value != "/tmp" {
		t.Fatalf("container env = %+v", env)
	}
	if _, ok := env["MOTHERBASE_DATA_DIR"]; ok {
		t.Fatalf("container env must not set MOTHERBASE_DATA_DIR: %+v", env["MOTHERBASE_DATA_DIR"])
	}
	tokenEnv := env[tokenEnvName]
	if tokenEnv.ValueFrom == nil || tokenEnv.ValueFrom.SecretKeyRef == nil ||
		tokenEnv.ValueFrom.SecretKeyRef.Name != "mb-worker-token" || tokenEnv.ValueFrom.SecretKeyRef.Key != "token" {
		t.Fatalf("token env = %+v", tokenEnv)
	}
	if len(container.Ports) != 1 || container.Ports[0].ContainerPort != defaultAppPort || container.Ports[0].Name != "http" || container.Ports[0].Protocol != corev1.ProtocolTCP {
		t.Fatalf("container ports = %+v", container.Ports)
	}
	if container.ReadinessProbe == nil || container.ReadinessProbe.HTTPGet == nil || container.ReadinessProbe.HTTPGet.Path != "/readyz" ||
		container.ReadinessProbe.HTTPGet.Port != intstr.FromInt32(workloadProbePort) || container.ReadinessProbe.HTTPGet.Scheme != corev1.URISchemeHTTP {
		t.Fatalf("readiness probe = %+v", container.ReadinessProbe)
	}
	if container.LivenessProbe == nil || container.LivenessProbe.HTTPGet == nil || container.LivenessProbe.HTTPGet.Path != "/healthz" ||
		container.LivenessProbe.HTTPGet.Port != intstr.FromInt32(workloadProbePort) || container.LivenessProbe.HTTPGet.Scheme != corev1.URISchemeHTTP {
		t.Fatalf("liveness probe = %+v", container.LivenessProbe)
	}
	if len(container.VolumeMounts) != 3 {
		t.Fatalf("volume mounts = %+v", container.VolumeMounts)
	}
	wantMounts := []corev1.VolumeMount{
		{Name: artifactTmpVolumeName, MountPath: "/tmp"},
		{Name: "cache", MountPath: "/data/cache"},
		{Name: "scratch", MountPath: "/data/scratch"},
	}
	for i, want := range wantMounts {
		got := container.VolumeMounts[i]
		if got.Name != want.Name || got.MountPath != want.MountPath || got.ReadOnly != want.ReadOnly {
			t.Fatalf("volumeMount[%d] = %+v, want %+v", i, got, want)
		}
	}
	assertQuantity(t, container.Resources.Requests, corev1.ResourceCPU, "500m")
	assertQuantity(t, container.Resources.Requests, corev1.ResourceMemory, "256Mi")
	assertQuantity(t, container.Resources.Limits, corev1.ResourceCPU, "500m")
	assertQuantity(t, container.Resources.Limits, corev1.ResourceMemory, "256Mi")
	assertQuantity(t, container.Resources.Limits, corev1.ResourceName(defaultGPUResourceName), "1")
	assertQuantity(t, container.Resources.Requests, corev1.ResourceName(defaultGPUResourceName), "1")
	security := container.SecurityContext
	if security == nil || security.AllowPrivilegeEscalation == nil || *security.AllowPrivilegeEscalation {
		t.Fatalf("allowPrivilegeEscalation = %+v", security)
	}
	if security.RunAsNonRoot == nil || !*security.RunAsNonRoot || security.RunAsUser == nil || *security.RunAsUser != workloadRunAsUser ||
		security.RunAsGroup == nil || *security.RunAsGroup != workloadRunAsGroup {
		t.Fatalf("runAsNonRoot/runAsUser/runAsGroup = %+v", security)
	}
	if security.ReadOnlyRootFilesystem == nil || !*security.ReadOnlyRootFilesystem {
		t.Fatalf("readOnlyRootFilesystem = %+v", security.ReadOnlyRootFilesystem)
	}
	if security.Capabilities == nil || len(security.Capabilities.Drop) != 1 || security.Capabilities.Drop[0] != "ALL" {
		t.Fatalf("capabilities = %+v", security.Capabilities)
	}
	if container.Lifecycle == nil || container.Lifecycle.PreStop == nil || container.Lifecycle.PreStop.Exec == nil {
		t.Fatalf("preStop lifecycle missing: %+v", container.Lifecycle)
	}
	wantPreStop := []string{"/bin/sh", "-c", "sleep 2"}
	if got := container.Lifecycle.PreStop.Exec.Command; len(got) != len(wantPreStop) || got[0] != wantPreStop[0] || got[1] != wantPreStop[1] || got[2] != wantPreStop[2] {
		t.Fatalf("preStop command = %v, want %v", got, wantPreStop)
	}

	assertNoControlDataVolume(t, &podSpec)
	if len(podSpec.Volumes) != 3 {
		t.Fatalf("pod volumes = %+v", podSpec.Volumes)
	}
	tmpVolume := podSpec.Volumes[0]
	if tmpVolume.Name != artifactTmpVolumeName || tmpVolume.EmptyDir == nil || tmpVolume.EmptyDir.SizeLimit == nil ||
		tmpVolume.EmptyDir.SizeLimit.Cmp(resource.MustParse(artifactTmpSizeLimit)) != 0 {
		t.Fatalf("artifact tmp volume = %+v", tmpVolume)
	}
	cacheVolume := podSpec.Volumes[1]
	if cacheVolume.Name != "cache" || cacheVolume.PersistentVolumeClaim == nil ||
		cacheVolume.PersistentVolumeClaim.ClaimName != cachePVCName || cacheVolume.PersistentVolumeClaim.ReadOnly {
		t.Fatalf("cache volume = %+v", cacheVolume)
	}
	scratchVolume := podSpec.Volumes[2]
	if scratchVolume.Name != "scratch" || scratchVolume.Ephemeral == nil || scratchVolume.Ephemeral.VolumeClaimTemplate == nil {
		t.Fatalf("scratch volume = %+v", scratchVolume)
	}
	scratchTemplate := scratchVolume.Ephemeral.VolumeClaimTemplate
	if scratchTemplate.Spec.StorageClassName == nil || *scratchTemplate.Spec.StorageClassName != defaultFastStorageClass {
		t.Fatalf("scratch storageClassName = %v", scratchTemplate.Spec.StorageClassName)
	}
	assertQuantity(t, scratchTemplate.Spec.Resources.Requests, corev1.ResourceStorage, "512Mi")

	secret := findSecret(t, objects, "mb-worker-token")
	if secret.Namespace != "apps" || secret.StringData["token"] != "token-worker" || secret.Labels[managedByLabel] != managedByValue {
		t.Fatalf("secret = %+v", secret)
	}
	if secret.Type != corev1.SecretTypeOpaque {
		t.Fatalf("secret type = %q", secret.Type)
	}

	service := findService(t, objects, "mb-worker")
	if service.Namespace != "apps" || service.Spec.Type != corev1.ServiceTypeClusterIP {
		t.Fatalf("service = %+v", service)
	}
	if len(service.Spec.Ports) != 1 || service.Spec.Ports[0].Port != 80 ||
		service.Spec.Ports[0].TargetPort != intstr.FromInt32(defaultAppPort) || service.Spec.Ports[0].Protocol != corev1.ProtocolTCP {
		t.Fatalf("service ports = %+v", service.Spec.Ports)
	}
	if service.Spec.Selector[workloadLabel] != "worker" || service.Spec.Selector[controlPlaneNameLabel] != defaultControlPlaneNameValue {
		t.Fatalf("service selector = %v", service.Spec.Selector)
	}

	policy := findNetworkPolicy(t, objects, "mb-worker")
	if policy.Namespace != "apps" {
		t.Fatalf("network policy namespace = %q", policy.Namespace)
	}
	if policy.Spec.PodSelector.MatchLabels[workloadLabel] != "worker" {
		t.Fatalf("network policy pod selector = %v", policy.Spec.PodSelector)
	}
	if len(policy.Spec.PolicyTypes) != 2 || policy.Spec.PolicyTypes[0] != networkingv1.PolicyTypeIngress || policy.Spec.PolicyTypes[1] != networkingv1.PolicyTypeEgress {
		t.Fatalf("policy types = %v", policy.Spec.PolicyTypes)
	}
	if len(policy.Spec.Ingress) != 2 || len(policy.Spec.Ingress[0].From) != 1 || len(policy.Spec.Ingress[0].Ports) != 1 {
		t.Fatalf("ingress rules = %+v, want control appPort + any-source probe port", policy.Spec.Ingress)
	}
	ingressSource := policy.Spec.Ingress[0].From[0]
	if ingressSource.NamespaceSelector == nil || ingressSource.NamespaceSelector.MatchLabels[kubernetesNamespaceNameLabel] != "control" {
		t.Fatalf("ingress source namespace selector = %+v", ingressSource.NamespaceSelector)
	}
	if ingressSource.PodSelector == nil || ingressSource.PodSelector.MatchLabels[controlPlaneNameLabel] != defaultControlPlaneNameValue ||
		ingressSource.PodSelector.MatchLabels[managedComponentLabel] != defaultControlPlaneComponent {
		t.Fatalf("ingress source pod selector = %+v", ingressSource.PodSelector)
	}
	ingressPort := policy.Spec.Ingress[0].Ports[0]
	if ingressPort.Protocol == nil || *ingressPort.Protocol != corev1.ProtocolTCP || ingressPort.Port == nil || *ingressPort.Port != intstr.FromInt32(defaultAppPort) {
		t.Fatalf("ingress port = %+v", ingressPort)
	}
	probeIngress := policy.Spec.Ingress[1]
	if len(probeIngress.From) != 0 || len(probeIngress.Ports) != 1 {
		t.Fatalf("probe ingress rule = %+v, want any source on probe port only", probeIngress)
	}
	probeIngressPort := probeIngress.Ports[0]
	if probeIngressPort.Protocol == nil || *probeIngressPort.Protocol != corev1.ProtocolTCP || probeIngressPort.Port == nil || *probeIngressPort.Port != intstr.FromInt32(workloadProbePort) {
		t.Fatalf("probe ingress port = %+v, want TCP %d", probeIngressPort, workloadProbePort)
	}
	if len(policy.Spec.Egress) != 2 {
		t.Fatalf("egress rules = %+v, want DNS and control plane only", policy.Spec.Egress)
	}
	dnsRule := policy.Spec.Egress[0]
	if len(dnsRule.To) != 1 || dnsRule.To[0].NamespaceSelector == nil || dnsRule.To[0].NamespaceSelector.MatchLabels[kubernetesNamespaceNameLabel] != "kube-system" {
		t.Fatalf("dns egress rule = %+v", dnsRule)
	}
	if len(dnsRule.Ports) != 2 || *dnsRule.Ports[0].Protocol != corev1.ProtocolUDP || *dnsRule.Ports[1].Protocol != corev1.ProtocolTCP ||
		*dnsRule.Ports[0].Port != intstr.FromInt32(53) || *dnsRule.Ports[1].Port != intstr.FromInt32(53) {
		t.Fatalf("dns ports = %+v", dnsRule.Ports)
	}
	controlRule := policy.Spec.Egress[1]
	if len(controlRule.To) != 1 || controlRule.To[0].NamespaceSelector.MatchLabels[kubernetesNamespaceNameLabel] != "control" {
		t.Fatalf("control egress peer = %+v", controlRule.To)
	}
	if len(controlRule.Ports) != 1 || *controlRule.Ports[0].Protocol != corev1.ProtocolTCP || *controlRule.Ports[0].Port != intstr.FromInt32(defaultControlPlanePort) {
		t.Fatalf("control egress port = %+v", controlRule.Ports)
	}

	pvc := findPVC(t, objects, cachePVCName)
	if pvc.Namespace != "apps" || pvc.Annotations[deletionProtectedAnnotation] != "true" ||
		pvc.Labels[workloadLabel] != "worker" || pvc.Labels[volumeLabel] != "cache" {
		t.Fatalf("pvc metadata = %+v", pvc.ObjectMeta)
	}
	if pvc.Spec.StorageClassName == nil || *pvc.Spec.StorageClassName != defaultStandardStorageClass {
		t.Fatalf("pvc storageClassName = %v", pvc.Spec.StorageClassName)
	}
	if len(pvc.Spec.AccessModes) != 1 || pvc.Spec.AccessModes[0] != corev1.ReadWriteOnce {
		t.Fatalf("pvc accessModes = %v", pvc.Spec.AccessModes)
	}
	assertQuantity(t, pvc.Spec.Resources.Requests, corev1.ResourceStorage, "2Gi")

	// Act determinism check
	again, err := Render(context.Background(), spec, opts)
	if err != nil {
		t.Fatalf("second Render() error = %v", err)
	}
	if strings.Join(objectKindsNames(again), ",") != strings.Join(objectKindsNames(objects), ",") {
		t.Fatalf("Render() order is not deterministic")
	}
	againDeployment := findDeployment(t, again, "mb-worker")
	if againDeployment.Spec.Template.Annotations[configHashAnnotation] != hash {
		t.Fatal("Render() config hash is not deterministic")
	}
}

func TestRenderDefaultsAndHardening(t *testing.T) {
	// Arrange
	spec := mustParseSpec(t, `
project:
  name: test
workloads:
  worker:
    runtime: js-pod
    artifact: ./worker.js
    replicas: 2
`)
	// Act
	objects, err := Render(context.Background(), spec, RenderOptions{
		WorkloadTokens: map[string]string{"worker": "token"},
	})

	// Assert
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	deployment := findDeployment(t, objects, "mb-worker")
	if deployment.Spec.Replicas == nil || *deployment.Spec.Replicas != 2 {
		t.Fatalf("replicas = %v, want 2", deployment.Spec.Replicas)
	}
	if deployment.Spec.Strategy.Type != appsv1.RollingUpdateDeploymentStrategyType ||
		deployment.Spec.Strategy.RollingUpdate == nil ||
		deployment.Spec.Strategy.RollingUpdate.MaxSurge == nil || deployment.Spec.Strategy.RollingUpdate.MaxSurge.IntValue() != 1 ||
		deployment.Spec.Strategy.RollingUpdate.MaxUnavailable == nil || deployment.Spec.Strategy.RollingUpdate.MaxUnavailable.IntValue() != 0 {
		t.Fatalf("strategy = %+v, want RollingUpdate maxSurge=1 maxUnavailable=0", deployment.Spec.Strategy)
	}
	podSpec := deployment.Spec.Template.Spec
	assertNoControlDataVolume(t, &podSpec)
	if len(podSpec.Volumes) != 1 || podSpec.Volumes[0].Name != artifactTmpVolumeName || podSpec.Volumes[0].EmptyDir == nil ||
		podSpec.Volumes[0].EmptyDir.SizeLimit == nil ||
		podSpec.Volumes[0].EmptyDir.SizeLimit.Cmp(resource.MustParse(artifactTmpSizeLimit)) != 0 {
		t.Fatalf("volumes = %+v, want only artifact-tmp emptyDir", podSpec.Volumes)
	}
	container := &podSpec.Containers[0]
	env := envByName(container)
	if env[memoryLimitEnvName].Value != "0" {
		t.Fatalf("memory limit env = %q, want 0 when resources.memory unset", env[memoryLimitEnvName].Value)
	}
	if env[listenEnvName].Value != ":8080" || env[probeListenEnvName].Value != ":8081" {
		t.Fatalf("listen/probe env = %q/%q", env[listenEnvName].Value, env[probeListenEnvName].Value)
	}
	if _, ok := env["MOTHERBASE_DATA_DIR"]; ok {
		t.Fatal("MOTHERBASE_DATA_DIR must not be set")
	}
	if len(container.VolumeMounts) != 1 || container.VolumeMounts[0].Name != artifactTmpVolumeName || container.VolumeMounts[0].MountPath != "/tmp" {
		t.Fatalf("volumeMounts = %+v", container.VolumeMounts)
	}
	assertQuantity(t, container.Resources.Requests, corev1.ResourceCPU, "100m")
	assertQuantity(t, container.Resources.Requests, corev1.ResourceMemory, "128Mi")
	assertQuantity(t, container.Resources.Limits, corev1.ResourceCPU, "100m")
	assertQuantity(t, container.Resources.Limits, corev1.ResourceMemory, "128Mi")
	if container.ReadinessProbe == nil || container.ReadinessProbe.HTTPGet == nil || container.ReadinessProbe.HTTPGet.Path != "/readyz" ||
		container.ReadinessProbe.HTTPGet.Port != intstr.FromInt32(workloadProbePort) {
		t.Fatalf("readiness probe = %+v", container.ReadinessProbe)
	}
	if container.LivenessProbe == nil || container.LivenessProbe.HTTPGet == nil || container.LivenessProbe.HTTPGet.Path != "/healthz" ||
		container.LivenessProbe.HTTPGet.Port != intstr.FromInt32(workloadProbePort) {
		t.Fatalf("liveness probe = %+v", container.LivenessProbe)
	}
	if podSpec.SecurityContext == nil || podSpec.SecurityContext.SeccompProfile == nil ||
		podSpec.SecurityContext.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault ||
		podSpec.SecurityContext.RunAsUser == nil || *podSpec.SecurityContext.RunAsUser != workloadRunAsUser ||
		podSpec.SecurityContext.RunAsGroup == nil || *podSpec.SecurityContext.RunAsGroup != workloadRunAsGroup ||
		podSpec.SecurityContext.FSGroup == nil || *podSpec.SecurityContext.FSGroup != workloadFSGroup {
		t.Fatalf("pod securityContext = %+v", podSpec.SecurityContext)
	}
	if container.SecurityContext == nil || container.SecurityContext.ReadOnlyRootFilesystem == nil || !*container.SecurityContext.ReadOnlyRootFilesystem {
		t.Fatalf("container securityContext = %+v", container.SecurityContext)
	}
}

func TestRenderRejectsOCIPodAndUnsupportedRuntime(t *testing.T) {
	// Arrange
	oci := mustParseStoredSpec(t, `
project:
  name: test
workloads:
  custom:
    runtime: oci-pod
    image: ghcr.io/example/app:v1
    volumes:
      tmp:
        type: pvc
        tier: fast
        lifecycle: ephemeral
`)
	// Act
	objects, err := Render(context.Background(), oci, RenderOptions{WorkloadTokens: map[string]string{"custom": "token-custom"}})

	// Assert
	if err == nil || !strings.Contains(err.Error(), "oci-pod") || !strings.Contains(err.Error(), "unsupported") {
		t.Fatalf("Render(oci-pod) error = %v, want clear unsupported runtime error", err)
	}
	if len(objects) != 0 {
		t.Fatalf("Render(oci-pod) returned %d objects on error", len(objects))
	}

	ociNoImage := &configspec.Spec{Workloads: map[string]configspec.WorkloadSpec{"custom": {Runtime: "oci-pod"}}}
	if _, err := Render(context.Background(), ociNoImage, RenderOptions{WorkloadTokens: map[string]string{"custom": "tok"}}); err == nil {
		t.Fatal("Render(oci without image) error = nil, want unsupported runtime error")
	}

	unknown := &configspec.Spec{Workloads: map[string]configspec.WorkloadSpec{"bad": {Runtime: "docker"}}}
	if _, err := Render(context.Background(), unknown, RenderOptions{WorkloadTokens: map[string]string{"bad": "tok"}}); err == nil {
		t.Fatal("Render(unknown runtime) error = nil, want error")
	}
}

func TestRenderPersistentVolumeReplicaConstraint(t *testing.T) {
	// Arrange
	spec := mustParseStoredSpec(t, `
project:
  name: test
workloads:
  worker:
    runtime: go-pod
    artifact: ./worker
    replicas: 2
    volumes:
      persist:
        type: pvc
        tier: standard
        lifecycle: persistent
`)

	// Act
	_, err := Render(context.Background(), spec, RenderOptions{WorkloadTokens: map[string]string{"worker": "token"}})

	// Assert
	if err == nil || !strings.Contains(err.Error(), "persistent") || !strings.Contains(err.Error(), "replicas 1") {
		t.Fatalf("Render(replicas>1 with persistent volume) error = %v, want replica constraint error", err)
	}
}

func TestRenderResourcesMemoryBytesAndInvalidValues(t *testing.T) {
	// Arrange
	spec := mustParseSpec(t, `
project:
  name: test
workloads:
  worker:
    runtime: go-pod
    artifact: ./worker
    resources:
      cpu: 750m
      memory: 512Mi
`)
	objects, err := Render(context.Background(), spec, RenderOptions{WorkloadTokens: map[string]string{"worker": "token"}})
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	container := &findDeployment(t, objects, "mb-worker").Spec.Template.Spec.Containers[0]
	if got := envByName(container)[memoryLimitEnvName].Value; got != "536870912" {
		t.Fatalf("memory limit env = %q, want 536870912", got)
	}
	assertQuantity(t, container.Resources.Requests, corev1.ResourceCPU, "750m")
	assertQuantity(t, container.Resources.Limits, corev1.ResourceCPU, "750m")
	assertQuantity(t, container.Resources.Requests, corev1.ResourceMemory, "512Mi")
	assertQuantity(t, container.Resources.Limits, corev1.ResourceMemory, "512Mi")

	for _, resources := range []configspec.ResourcesSpec{
		{CPU: "-1"},
		{CPU: "0"},
		{Memory: "-1Gi"},
		{Memory: "0"},
		{CPU: "lots"},
		{Memory: "huge"},
	} {
		invalid := &configspec.Spec{Workloads: map[string]configspec.WorkloadSpec{
			"worker": {Runtime: "go-pod", Artifact: "./worker", Resources: resources},
		}}
		if _, err := Render(context.Background(), invalid, RenderOptions{WorkloadTokens: map[string]string{"worker": "token"}}); err == nil {
			t.Fatalf("Render(resources %+v) error = nil, want error", resources)
		}
	}
}

func TestRenderRejectsReservedVolumesAndInvalidNames(t *testing.T) {
	tests := []struct {
		name    string
		yaml    string
		wantSub string
	}{
		{
			name: "reserved artifact-tmp volume",
			yaml: `
project:
  name: test
workloads:
  worker:
    runtime: go-pod
    artifact: ./worker
    volumes:
      artifact-tmp:
        type: pvc
`,
			wantSub: "reserved",
		},
		{
			name: "reserved motherbase-data volume",
			yaml: `
project:
  name: test
workloads:
  worker:
    runtime: go-pod
    artifact: ./worker
    volumes:
      motherbase-data:
        type: pvc
`,
			wantSub: "reserved",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec := mustParseStoredSpec(t, tt.yaml)
			_, err := Render(context.Background(), spec, RenderOptions{WorkloadTokens: map[string]string{"worker": "token"}})
			if err == nil || !strings.Contains(err.Error(), tt.wantSub) {
				t.Fatalf("Render() error = %v, want substring %q", err, tt.wantSub)
			}
		})
	}
	invalidName := &configspec.Spec{Workloads: map[string]configspec.WorkloadSpec{
		"worker-": {Runtime: "go-pod", Artifact: "./worker"},
	}}
	if _, err := Render(context.Background(), invalidName, RenderOptions{WorkloadTokens: map[string]string{"worker-": "token"}}); err == nil {
		t.Fatal("Render(invalid workload name) error = nil, want error")
	}
}

func TestRenderPVCNameCollisionResistance(t *testing.T) {
	// Arrange: ambiguous separator names must not collide.
	spec := mustParseSpec(t, `
project:
  name: test
workloads:
  a:
    runtime: go-pod
    artifact: ./a
    volumes:
      b-c:
        type: pvc
        lifecycle: persistent
  a-b:
    runtime: go-pod
    artifact: ./ab
    volumes:
      c:
        type: pvc
        lifecycle: persistent
`)
	// Act
	objects, err := Render(context.Background(), spec, RenderOptions{WorkloadTokens: map[string]string{"a": "ta", "a-b": "tab"}})

	// Assert
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	nameA := PVCName("a", "b-c")
	nameB := PVCName("a-b", "c")
	if nameA == nameB {
		t.Fatalf("PVC names collided: %q", nameA)
	}
	findPVC(t, objects, nameA)
	findPVC(t, objects, nameB)
	seen := map[string]struct{}{}
	for _, object := range objects {
		kind, name := objectKindName(object)
		key := kind + "/" + name
		if _, ok := seen[key]; ok {
			t.Fatalf("duplicate rendered object %s", key)
		}
		seen[key] = struct{}{}
	}
}

func TestRenderEgressAllowlist(t *testing.T) {
	// Arrange
	spec := mustParseSpec(t, `
project:
  name: test
workloads:
  worker:
    runtime: go-pod
    artifact: ./worker
    egress:
      - api.openai.com
      - example.org
      - 10.20.0.0/16
      - 2001:db8::1
`)
	resolved := make(map[string]int)
	resolveHost := func(ctx context.Context, host string) ([]string, error) {
		if ctx == nil {
			t.Fatal("resolver received nil context")
		}
		resolved[host]++
		switch host {
		case "api.openai.com":
			return []string{"203.0.113.10", "203.0.113.11", "203.0.113.10"}, nil
		case "example.org":
			return []string{"2001:db8::5"}, nil
		default:
			return nil, errors.New("unexpected host")
		}
	}

	// Act
	objects, err := Render(context.Background(), spec, RenderOptions{
		WorkloadTokens: map[string]string{"worker": "token-worker"},
		ResolveHost:    resolveHost,
	})

	// Assert
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	if resolved["api.openai.com"] != 1 || resolved["example.org"] != 1 || len(resolved) != 2 {
		t.Fatalf("resolver calls = %v, want one call per hostname only", resolved)
	}
	policy := findNetworkPolicy(t, objects, "mb-worker")
	if len(policy.Spec.Egress) != 3 {
		t.Fatalf("egress rules = %+v, want DNS + control + allowlist", policy.Spec.Egress)
	}
	allowlist := policy.Spec.Egress[2]
	wantCIDRs := []string{
		"10.20.0.0/16",
		"2001:db8::1/128",
		"2001:db8::5/128",
		"203.0.113.10/32",
		"203.0.113.11/32",
	}
	if len(allowlist.To) != len(wantCIDRs) {
		t.Fatalf("allowlist peers = %+v, want %d CIDRs", allowlist.To, len(wantCIDRs))
	}
	for i, want := range wantCIDRs {
		if allowlist.To[i].IPBlock == nil || allowlist.To[i].IPBlock.CIDR != want {
			t.Fatalf("allowlist peer[%d] = %+v, want CIDR %q", i, allowlist.To[i], want)
		}
	}
	if len(allowlist.Ports) != 1 || allowlist.Ports[0].Protocol == nil || *allowlist.Ports[0].Protocol != corev1.ProtocolTCP ||
		allowlist.Ports[0].Port == nil || *allowlist.Ports[0].Port != intstr.FromInt32(443) {
		t.Fatalf("allowlist ports = %+v, want TCP 443", allowlist.Ports)
	}
}

func TestRenderEgressAllowlistErrors(t *testing.T) {
	spec := mustParseSpec(t, `
project:
  name: test
workloads:
  worker:
    runtime: go-pod
    artifact: ./worker
    egress:
      - api.openai.com
`)
	tokens := map[string]string{"worker": "token-worker"}

	cases := []struct {
		name        string
		resolveHost func(context.Context, string) ([]string, error)
	}{
		{
			name: "resolver error",
			resolveHost: func(context.Context, string) ([]string, error) {
				return nil, errors.New("dns failure")
			},
		},
		{
			name: "empty resolution",
			resolveHost: func(context.Context, string) ([]string, error) {
				return []string{}, nil
			},
		},
		{
			name: "invalid resolved IP",
			resolveHost: func(context.Context, string) ([]string, error) {
				return []string{"not-an-ip"}, nil
			},
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			objects, err := Render(context.Background(), spec, RenderOptions{
				WorkloadTokens: tokens,
				ResolveHost:    tt.resolveHost,
			})

			// Assert
			if err == nil {
				t.Fatal("Render() error = nil, want resolution failure")
			}
			if len(objects) != 0 {
				t.Fatalf("Render() returned %d objects on error", len(objects))
			}
		})
	}
}

func TestRenderIsolatesSkippedAndMissingToken(t *testing.T) {
	// Arrange isolates do not require tokens and render nothing
	isolates := mustParseSpec(t, `
project:
  name: test
workloads:
  js:
    runtime: js-isolate
    artifact: ./js.js
  wasm:
    runtime: wasm-isolate
    artifact: ./wasm.wasm
`)

	// Act
	objects, err := Render(context.Background(), isolates, RenderOptions{})

	// Assert
	if err != nil {
		t.Fatalf("Render(isolates) error = %v", err)
	}
	if len(objects) != 0 {
		t.Fatalf("Render(isolates) returned %d objects, want 0", len(objects))
	}

	pods := mustParseSpec(t, `
project:
  name: test
workloads:
  worker:
    runtime: go-pod
    artifact: ./worker
`)
	for _, tokens := range []map[string]string{nil, {}, {"worker": ""}} {
		objects, err := Render(context.Background(), pods, RenderOptions{WorkloadTokens: tokens})
		if err == nil {
			t.Fatal("Render(missing token) error = nil, want error")
		}
		if len(objects) != 0 {
			t.Fatalf("Render(missing token) returned %d objects", len(objects))
		}
	}

	if _, err := Render(context.Background(), nil, RenderOptions{}); err == nil {
		t.Fatal("Render(nil spec) error = nil, want error")
	}
	if _, err := Render(context.Background(), pods, RenderOptions{WorkloadTokens: map[string]string{"worker": "tok"}, AppPort: 70000}); err == nil {
		t.Fatal("Render(invalid app port) error = nil, want error")
	}
	if _, err := Render(context.Background(), pods, RenderOptions{WorkloadTokens: map[string]string{"worker": "tok"}, PreStopSleepSeconds: -1}); err == nil {
		t.Fatal("Render(negative pre-stop) error = nil, want error")
	}
}

func TestRenderVolumePatterns(t *testing.T) {
	// Arrange
	spec := mustParseSpec(t, `
project:
  name: test
workloads:
  worker:
    runtime: go-pod
    artifact: ./worker
    volumes:
      std-persist:
        tier: standard
        lifecycle: persistent
        size: 1Gi
      fast-persist:
        tier: fast
        lifecycle: persistent
        size: 2Gi
      std-eph:
        tier: standard
        lifecycle: ephemeral
      fast-eph:
        tier: fast
        lifecycle: ephemeral
        size: 4Gi
`)
	stdPersistName := PVCName("worker", "std-persist")
	fastPersistName := PVCName("worker", "fast-persist")

	// Act
	objects, err := Render(context.Background(), spec, RenderOptions{
		WorkloadTokens: map[string]string{"worker": "token"},
	})

	// Assert
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	pvcCount := 0
	for _, object := range objects {
		if _, ok := object.(*corev1.PersistentVolumeClaim); ok {
			pvcCount++
		}
	}
	if pvcCount != 2 {
		t.Fatalf("PersistentVolumeClaim objects = %d, want 2 (persistent only)", pvcCount)
	}
	stdPVC := findPVC(t, objects, stdPersistName)
	if stdPVC.Spec.StorageClassName == nil || *stdPVC.Spec.StorageClassName != defaultStandardStorageClass {
		t.Fatalf("standard pvc class = %v", stdPVC.Spec.StorageClassName)
	}
	assertQuantity(t, stdPVC.Spec.Resources.Requests, corev1.ResourceStorage, "1Gi")
	if stdPVC.Annotations[deletionProtectedAnnotation] != "true" {
		t.Fatalf("standard persistent pvc annotations = %v", stdPVC.Annotations)
	}
	fastPVC := findPVC(t, objects, fastPersistName)
	if fastPVC.Spec.StorageClassName == nil || *fastPVC.Spec.StorageClassName != defaultFastStorageClass {
		t.Fatalf("fast pvc class = %v", fastPVC.Spec.StorageClassName)
	}
	assertQuantity(t, fastPVC.Spec.Resources.Requests, corev1.ResourceStorage, "2Gi")

	deployment := findDeployment(t, objects, "mb-worker")
	podSpec := deployment.Spec.Template.Spec
	assertNoControlDataVolume(t, &podSpec)
	if len(podSpec.Volumes) != 5 {
		t.Fatalf("pod volumes = %d, want artifact-tmp + 4", len(podSpec.Volumes))
	}
	volumesByName := make(map[string]corev1.Volume, len(podSpec.Volumes))
	for i := range podSpec.Volumes {
		volume := &podSpec.Volumes[i]
		volumesByName[volume.Name] = *volume
	}
	if volumesByName[artifactTmpVolumeName].EmptyDir == nil {
		t.Fatalf("artifact-tmp volume = %+v", volumesByName[artifactTmpVolumeName])
	}
	if volumesByName["std-persist"].PersistentVolumeClaim == nil || volumesByName["std-persist"].PersistentVolumeClaim.ClaimName != stdPersistName {
		t.Fatalf("std-persist volume = %+v", volumesByName["std-persist"])
	}
	if volumesByName["fast-persist"].PersistentVolumeClaim == nil || volumesByName["fast-persist"].PersistentVolumeClaim.ClaimName != fastPersistName {
		t.Fatalf("fast-persist volume = %+v", volumesByName["fast-persist"])
	}
	stdEph := volumesByName["std-eph"]
	if stdEph.Ephemeral == nil || stdEph.Ephemeral.VolumeClaimTemplate == nil {
		t.Fatalf("std-eph volume = %+v", stdEph)
	}
	if *stdEph.Ephemeral.VolumeClaimTemplate.Spec.StorageClassName != defaultStandardStorageClass {
		t.Fatalf("std-eph class = %v", stdEph.Ephemeral.VolumeClaimTemplate.Spec.StorageClassName)
	}
	assertQuantity(t, stdEph.Ephemeral.VolumeClaimTemplate.Spec.Resources.Requests, corev1.ResourceStorage, "1Gi")
	if _, ok := stdEph.Ephemeral.VolumeClaimTemplate.Annotations[deletionProtectedAnnotation]; ok {
		t.Fatal("ephemeral volume template should not be deletion protected")
	}
	fastEph := volumesByName["fast-eph"]
	if fastEph.Ephemeral == nil || fastEph.Ephemeral.VolumeClaimTemplate == nil {
		t.Fatalf("fast-eph volume = %+v", fastEph)
	}
	if *fastEph.Ephemeral.VolumeClaimTemplate.Spec.StorageClassName != defaultFastStorageClass {
		t.Fatalf("fast-eph class = %v", fastEph.Ephemeral.VolumeClaimTemplate.Spec.StorageClassName)
	}
	assertQuantity(t, fastEph.Ephemeral.VolumeClaimTemplate.Spec.Resources.Requests, corev1.ResourceStorage, "4Gi")
	for _, name := range []string{"std-eph", "fast-eph"} {
		for _, object := range objects {
			if pvc, ok := object.(*corev1.PersistentVolumeClaim); ok && pvc.Name == PVCName("worker", name) {
				t.Fatalf("ephemeral volume %q rendered standalone PVC", name)
			}
		}
	}
	mounts := make(map[string]corev1.VolumeMount, len(podSpec.Containers[0].VolumeMounts))
	for i := range podSpec.Containers[0].VolumeMounts {
		mount := &podSpec.Containers[0].VolumeMounts[i]
		mounts[mount.Name] = *mount
	}
	if mount := mounts[artifactTmpVolumeName]; mount.MountPath != "/tmp" {
		t.Fatalf("artifact-tmp mount = %+v", mount)
	}
	for _, name := range []string{"std-persist", "fast-persist", "std-eph", "fast-eph"} {
		mount, ok := mounts[name]
		if !ok || mount.MountPath != "/data/"+name || mount.ReadOnly {
			t.Fatalf("mount %q = %+v", name, mount)
		}
	}
}

func TestRenderConfigHash(t *testing.T) {
	// Arrange
	specYAML := `
project:
  name: test
workloads:
  worker:
    runtime: go-pod
    artifact: ./worker
    replicas: 1
`
	spec := mustParseSpec(t, specYAML)
	render := func(t *testing.T, spec *configspec.Spec, token string, active ActiveArtifact) string {
		t.Helper()
		objects, err := Render(context.Background(), spec, RenderOptions{
			WorkloadTokens:  map[string]string{"worker": token},
			ActiveArtifacts: map[string]ActiveArtifact{"worker": active},
		})
		if err != nil {
			t.Fatalf("Render() error = %v", err)
		}
		return findDeployment(t, objects, "mb-worker").Spec.Template.Annotations[configHashAnnotation]
	}
	active := ActiveArtifact{Digest: "sha256:aaa", Generation: 1}

	// Act
	baseHash := render(t, spec, "token-a", active)
	tokenChangedHash := render(t, spec, "token-b", active)
	digestChangedHash := render(t, spec, "token-a", ActiveArtifact{Digest: "sha256:bbb", Generation: 1})
	generationChangedHash := render(t, spec, "token-a", ActiveArtifact{Digest: "sha256:aaa", Generation: 2})
	changedSpec := mustParseSpec(t, strings.Replace(specYAML, "replicas: 1", "replicas: 3", 1))
	configChangedHash := render(t, changedSpec, "token-a", active)

	// Assert
	if baseHash == "" {
		t.Fatal("config hash is empty")
	}
	if tokenChangedHash != baseHash {
		t.Fatal("config hash changed when only workload token changed")
	}
	if digestChangedHash == baseHash {
		t.Fatal("config hash did not change when artifact digest changed")
	}
	if generationChangedHash == baseHash {
		t.Fatal("config hash did not change when artifact generation changed")
	}
	if configChangedHash == baseHash {
		t.Fatal("config hash did not change when workload config changed")
	}
}

func TestRenderCustomOptions(t *testing.T) {
	// Arrange
	spec := mustParseSpec(t, `
project:
  name: test
workloads:
  worker:
    runtime: go-pod
    artifact: ./worker
    egress: deny
    volumes:
      data:
        tier: standard
        lifecycle: persistent
`)
	worker := spec.Workloads["worker"]
	worker.GPU = true
	spec.Workloads["worker"] = worker
	opts := RenderOptions{
		Namespace:                     "custom-ns",
		Image:                         "registry.example/motherbase:v9",
		ControlPlaneURL:               "http://control.internal:9090",
		AppPort:                       9090,
		StandardStorageClass:          "sc-standard",
		FastStorageClass:              "sc-fast",
		GPUResourceName:               "amd.com/gpu",
		TerminationGracePeriodSeconds: 60,
		PreStopSleepSeconds:           5,
		ControlPlaneLabels:            map[string]string{"app": "cp"},
		ControlPlaneNamespace:         "cp-system",
		ControlPlanePort:              9091,
		WorkloadTokens:                map[string]string{"worker": "tok"},
	}

	// Act
	objects, err := Render(context.Background(), spec, opts)

	// Assert
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	deployment := findDeployment(t, objects, "mb-worker")
	if deployment.Namespace != "custom-ns" {
		t.Fatalf("deployment namespace = %q", deployment.Namespace)
	}
	podSpec := deployment.Spec.Template.Spec
	if *podSpec.TerminationGracePeriodSeconds != 60 {
		t.Fatalf("termination grace = %d", *podSpec.TerminationGracePeriodSeconds)
	}
	assertNoControlDataVolume(t, &podSpec)
	container := &podSpec.Containers[0]
	if container.Image != "registry.example/motherbase:v9" {
		t.Fatalf("image = %q", container.Image)
	}
	env := envByName(container)
	if env[controlURLEnvName].Value != "http://control.internal:9090" ||
		env[listenEnvName].Value != ":9090" || env[probeListenEnvName].Value != ":8081" || env[memoryLimitEnvName].Value != "0" {
		t.Fatalf("env = %+v", env)
	}
	if _, ok := env["MOTHERBASE_DATA_DIR"]; ok {
		t.Fatal("MOTHERBASE_DATA_DIR must not be set")
	}
	if container.Ports[0].ContainerPort != 9090 {
		t.Fatalf("port = %d", container.Ports[0].ContainerPort)
	}
	if container.ReadinessProbe.HTTPGet.Port != intstr.FromInt32(workloadProbePort) || container.LivenessProbe.HTTPGet.Port != intstr.FromInt32(workloadProbePort) {
		t.Fatalf("probe ports = %d/%d", container.ReadinessProbe.HTTPGet.Port.IntValue(), container.LivenessProbe.HTTPGet.Port.IntValue())
	}
	if len(container.VolumeMounts) != 2 || container.VolumeMounts[0].MountPath != "/tmp" || container.VolumeMounts[1].MountPath != "/data/data" {
		t.Fatalf("volume mounts = %+v", container.VolumeMounts)
	}
	if len(podSpec.Volumes) != 2 || podSpec.Volumes[0].Name != artifactTmpVolumeName || podSpec.Volumes[1].PersistentVolumeClaim.ClaimName != PVCName("worker", "data") {
		t.Fatalf("pod volumes = %+v", podSpec.Volumes)
	}
	if got := container.Lifecycle.PreStop.Exec.Command[2]; got != "sleep 5" {
		t.Fatalf("preStop command = %q", got)
	}
	assertQuantity(t, container.Resources.Limits, corev1.ResourceCPU, "100m")
	assertQuantity(t, container.Resources.Limits, corev1.ResourceMemory, "128Mi")
	assertQuantity(t, container.Resources.Requests, corev1.ResourceCPU, "100m")
	assertQuantity(t, container.Resources.Requests, corev1.ResourceMemory, "128Mi")
	assertQuantity(t, container.Resources.Limits, corev1.ResourceName("amd.com/gpu"), "1")
	service := findService(t, objects, "mb-worker")
	if service.Namespace != "custom-ns" || service.Spec.Ports[0].TargetPort != intstr.FromInt32(9090) {
		t.Fatalf("service = %+v", service.Spec)
	}
	pvc := findPVC(t, objects, PVCName("worker", "data"))
	if pvc.Spec.StorageClassName == nil || *pvc.Spec.StorageClassName != "sc-standard" {
		t.Fatalf("pvc class = %v", pvc.Spec.StorageClassName)
	}
	policy := findNetworkPolicy(t, objects, "mb-worker")
	if policy.Namespace != "custom-ns" {
		t.Fatalf("policy namespace = %q", policy.Namespace)
	}
	ingress := policy.Spec.Ingress[0]
	if ingress.From[0].NamespaceSelector.MatchLabels[kubernetesNamespaceNameLabel] != "cp-system" || ingress.From[0].PodSelector.MatchLabels["app"] != "cp" {
		t.Fatalf("ingress peer = %+v", ingress.From[0])
	}
	if *ingress.Ports[0].Port != intstr.FromInt32(9090) {
		t.Fatalf("ingress port = %+v", ingress.Ports[0])
	}
	if len(policy.Spec.Ingress) != 2 {
		t.Fatalf("ingress rules = %+v, want app + probe ingress", policy.Spec.Ingress)
	}
	probeIngress := policy.Spec.Ingress[1]
	if len(probeIngress.From) != 0 || len(probeIngress.Ports) != 1 || probeIngress.Ports[0].Port == nil ||
		*probeIngress.Ports[0].Port != intstr.FromInt32(workloadProbePort) ||
		probeIngress.Ports[0].Protocol == nil || *probeIngress.Ports[0].Protocol != corev1.ProtocolTCP {
		t.Fatalf("probe ingress rule = %+v, want any source on TCP %d", probeIngress, workloadProbePort)
	}
	controlEgress := policy.Spec.Egress[1]
	if controlEgress.To[0].NamespaceSelector.MatchLabels[kubernetesNamespaceNameLabel] != "cp-system" ||
		controlEgress.To[0].PodSelector.MatchLabels["app"] != "cp" {
		t.Fatalf("control egress peer = %+v", controlEgress.To[0])
	}
	if *controlEgress.Ports[0].Port != intstr.FromInt32(9091) {
		t.Fatalf("control egress port = %+v", controlEgress.Ports[0])
	}
}

func TestServiceURLAndNaming(t *testing.T) {
	if got := ResourceName("api"); got != "mb-api" {
		t.Fatalf("ResourceName(api) = %q", got)
	}
	if DeploymentName("api") != "mb-api" || ServiceName("api") != "mb-api" || NetworkPolicyName("api") != "mb-api" {
		t.Fatal("workload resource names mismatch")
	}
	if got := TokenSecretName("api"); got != "mb-api-token" {
		t.Fatalf("TokenSecretName(api) = %q", got)
	}
	if got := PVCName("api", "cache"); !regexp.MustCompile(`^mb-api-cache-[0-9a-f]{12}$`).MatchString(got) {
		t.Fatalf("PVCName(api, cache) = %q, want hashed suffix", got)
	}
	if got := ServiceURL("api", "prod"); got != "http://mb-api.prod.svc.cluster.local:80" {
		t.Fatalf("ServiceURL(api, prod) = %q", got)
	}
	if got := ServiceURL("api", ""); got != "http://mb-api.motherbase.svc.cluster.local:80" {
		t.Fatalf("ServiceURL(api, empty) = %q", got)
	}

	long := strings.Repeat("a", 63)
	names := []string{ResourceName(long), TokenSecretName(long), PVCName(long, strings.Repeat("b", 63))}
	validLabel := regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	for _, name := range names {
		if len(name) > 63 || !validLabel.MatchString(name) {
			t.Fatalf("long resource name %q is not a valid DNS label", name)
		}
	}
	if !regexp.MustCompile(`^mb-a{47}-[0-9a-f]{12}$`).MatchString(ResourceName(long)) {
		t.Fatalf("ResourceName(long) = %q, want 12-hex hash suffix", ResourceName(long))
	}
	otherLong := strings.Repeat("a", 62) + "b"
	if ResourceName(long) == ResourceName(otherLong) {
		t.Fatal("hashed long resource names collided")
	}
	crafted := strings.TrimPrefix(ResourceName(long), "mb-")
	if !isDNSLabel(crafted) {
		t.Fatalf("crafted collision candidate %q is not a valid label", crafted)
	}
	if ResourceName(long) == ResourceName(crafted) {
		t.Fatalf("truncated resource name %q collided with short workload name", ResourceName(long))
	}
	if got := ServiceURL(long, "default"); !strings.HasPrefix(got, "http://"+ResourceName(long)+".default.svc.cluster.local:80") {
		t.Fatalf("ServiceURL(long) = %q", got)
	}
}

func TestTruncatedDNSNameAvoidsDoubleHyphenAtBoundary(t *testing.T) {
	// Arrange: maxPrefix = 63 - 1 - 12 = 50.
	cases := []struct {
		name       string
		base       string
		wantPrefix string
	}{
		{
			name:       "single trailing hyphen at boundary",
			base:       strings.Repeat("a", 49) + "-" + strings.Repeat("b", 20),
			wantPrefix: strings.Repeat("a", 49) + "-",
		},
		{
			name:       "multiple hyphens at boundary",
			base:       strings.Repeat("a", 47) + "---" + strings.Repeat("b", 20),
			wantPrefix: strings.Repeat("a", 47) + "-",
		},
		{
			name:       "all hyphens falls back to mb prefix",
			base:       strings.Repeat("-", 70),
			wantPrefix: "mb-",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got := truncatedDNSName(tc.base)

			// Assert
			if len(got) > 63 {
				t.Fatalf("truncatedDNSName() len = %d, want <= 63 (%q)", len(got), got)
			}
			if strings.Contains(got, "--") {
				t.Fatalf("truncatedDNSName() = %q, contains consecutive hyphens", got)
			}
			if !strings.HasPrefix(got, tc.wantPrefix) {
				t.Fatalf("truncatedDNSName() = %q, want prefix %q", got, tc.wantPrefix)
			}
			if !isDNSLabel(got) {
				t.Fatalf("truncatedDNSName() = %q is not a valid DNS label", got)
			}
		})
	}
}
