package k8s

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"sort"
	"strconv"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/tai-kun/motherbase/internal/configspec"
)

const (
	defaultNamespace                     = "motherbase"
	defaultImage                         = "motherbase:dev"
	defaultControlPlaneURL               = "http://motherbase-control"
	defaultAppPort                 int32 = 8080
	defaultControlPlanePort        int32 = 8080
	defaultStandardStorageClass          = "local-path"
	defaultFastStorageClass              = "motherbase-fast"
	defaultGPUResourceName               = "nvidia.com/gpu"
	defaultTerminationGraceSeconds int64 = 35
	defaultPreStopSleepSeconds           = 2

	artifactTmpVolumeName              = "artifact-tmp"
	artifactTmpMountPath               = "/tmp"
	artifactTmpSizeLimit               = "512Mi"
	containerName                      = "app"
	tokenEnvName                       = "MOTHERBASE_WORKLOAD_TOKEN"
	workloadEnvName                    = "MOTHERBASE_WORKLOAD"
	controlURLEnvName                  = "MOTHERBASE_CONTROL_URL"
	controlCAFileEnvName               = "MOTHERBASE_CONTROL_CA_FILE"
	nodeExtraCACertsEnvName            = "NODE_EXTRA_CA_CERTS"
	listenEnvName                      = "MOTHERBASE_LISTEN"
	probeListenEnvName                 = "MOTHERBASE_PROBE_LISTEN"
	memoryLimitEnvName                 = "MOTHERBASE_MEMORY_LIMIT_BYTES"
	homeEnvName                        = "HOME"
	tmpDirEnvName                      = "TMPDIR"
	controlTLSVolumeName               = "control-tls"
	controlTLSCAMountPath              = "/etc/motherbase/internal-tls"
	controlTLSCAKey                    = "ca.crt"
	controlTLSCAFileName               = "ca.crt"
	defaultControlPlaneCASecret        = "motherbase-internal-tls"
	defaultControlPlaneTLSPort   int32 = 8443
	workloadProbePort            int32 = 8081
	tokenSecretKey                     = "token"
	controlPlaneNameLabel              = "app.kubernetes.io/name"
	managedByLabel                     = "app.kubernetes.io/managed-by"
	managedByValue                     = "motherbase"
	managedComponentLabel              = "app.kubernetes.io/component"
	managedComponentValue              = "workload"
	workloadLabel                      = "motherbase.dev/workload"
	volumeLabel                        = "motherbase.dev/volume"
	configHashAnnotation               = "motherbase.dev/config-hash"
	deletionProtectedAnnotation        = "motherbase.dev/deletion-protected"
	kubernetesNamespaceNameLabel       = "kubernetes.io/metadata.name"
	dnsNamespace                       = "kube-system"
	defaultControlPlaneNameValue       = "motherbase"
	defaultControlPlaneComponent       = "control"

	workloadRunAsUser  int64 = 2000
	workloadRunAsGroup int64 = 2000
	workloadFSGroup    int64 = 2000

	defaultCPURequest    = "100m"
	defaultMemoryRequest = "128Mi"
)

// ActiveArtifact identifies the deployed artifact generation for a workload.
type ActiveArtifact struct {
	Digest     string `json:"digest,omitempty"`
	Generation int64  `json:"generation,omitempty"`
}

// RenderOptions configures manifest rendering for pod workloads.
type RenderOptions struct {
	Namespace                     string
	Image                         string
	ControlPlaneURL               string
	AppPort                       int32
	StandardStorageClass          string
	FastStorageClass              string
	GPUResourceName               string
	TerminationGracePeriodSeconds int64
	PreStopSleepSeconds           int
	WorkloadTokens                map[string]string
	ActiveArtifacts               map[string]ActiveArtifact
	ResolveHost                   func(ctx context.Context, host string) ([]string, error)
	ControlPlaneLabels            map[string]string
	ControlPlaneNamespace         string
	ControlPlanePort              int32
	// ControlPlaneCASecret names the Secret carrying the control plane CA
	// (key ca.crt). Used when ControlPlaneURL is https. Empty selects the
	// installer default.
	ControlPlaneCASecret string
	// ControlPlaneTLSPort is the control plane's internal TLS container port,
	// opened in workload egress when ControlPlaneURL is https.
	ControlPlaneTLSPort int32
}

type normalizedRenderOptions struct {
	namespace                     string
	image                         string
	controlPlaneURL               string
	appPort                       int32
	standardStorageClass          string
	fastStorageClass              string
	gpuResourceName               string
	terminationGracePeriodSeconds int64
	preStopSleepSeconds           int
	workloadTokens                map[string]string
	activeArtifacts               map[string]ActiveArtifact
	resolveHost                   func(ctx context.Context, host string) ([]string, error)
	controlPlaneLabels            map[string]string
	controlPlaneNamespace         string
	controlPlanePort              int32
	controlPlaneCASecret          string
	controlPlaneTLSPort           int32
	controlPlaneTLS               bool
}

// ResourceName returns the base Kubernetes resource name for a workload.
func ResourceName(workload string) string {
	base := "mb-" + workload
	if len(base) <= 62 {
		return base
	}
	return truncatedDNSName(base)
}

// DeploymentName returns the Deployment name for a workload.
func DeploymentName(workload string) string {
	return ResourceName(workload)
}

// ServiceName returns the Service name for a workload.
func ServiceName(workload string) string {
	return ResourceName(workload)
}

// NetworkPolicyName returns the NetworkPolicy name for a workload.
func NetworkPolicyName(workload string) string {
	return ResourceName(workload)
}

// TokenSecretName returns the bootstrap token Secret name for a workload.
func TokenSecretName(workload string) string {
	return dnsName("mb-" + workload + "-token")
}

// PVCName returns the collision-resistant persistent volume claim name for a workload volume.
func PVCName(workload, volume string) string {
	sum := sha256.Sum256([]byte(workload + "\x00" + volume))
	suffix := hex.EncodeToString(sum[:6])
	return dnsName("mb-" + workload + "-" + volume + "-" + suffix)
}

// ServiceURL returns the in-cluster HTTP URL for a workload Service.
func ServiceURL(workload, namespace string) string {
	if namespace == "" {
		namespace = defaultNamespace
	}
	return "http://" + ServiceName(workload) + "." + namespace + ".svc.cluster.local:80"
}

// Render compiles pod and OCI workloads into a deterministic set of Kubernetes
// objects. Isolate workloads are handled by the shared isolate runner and are
// skipped.
func Render(ctx context.Context, spec *configspec.Spec, opts RenderOptions) ([]runtime.Object, error) { //nolint:gocritic // public API takes RenderOptions by value
	if spec == nil {
		return nil, errors.New("k8s: spec is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	normalized, err := normalizeRenderOptions(&opts)
	if err != nil {
		return nil, err
	}
	return render(ctx, spec, &normalized)
}

func normalizeRenderOptions(opts *RenderOptions) (normalizedRenderOptions, error) {
	if opts == nil {
		return normalizedRenderOptions{}, errors.New("k8s: render options are required")
	}
	namespace := opts.Namespace
	if namespace == "" {
		namespace = defaultNamespace
	}
	image := opts.Image
	if image == "" {
		image = defaultImage
	}
	controlPlaneURL := opts.ControlPlaneURL
	if controlPlaneURL == "" {
		controlPlaneURL = defaultControlPlaneURL
	}
	appPort := opts.AppPort
	if appPort == 0 {
		appPort = defaultAppPort
	}
	if appPort < 1 || appPort > 65535 {
		return normalizedRenderOptions{}, fmt.Errorf("k8s: app port %d is out of range", appPort)
	}
	standardStorageClass := opts.StandardStorageClass
	if standardStorageClass == "" {
		standardStorageClass = defaultStandardStorageClass
	}
	fastStorageClass := opts.FastStorageClass
	if fastStorageClass == "" {
		fastStorageClass = defaultFastStorageClass
	}
	gpuResourceName := opts.GPUResourceName
	if gpuResourceName == "" {
		gpuResourceName = defaultGPUResourceName
	}
	terminationGrace := opts.TerminationGracePeriodSeconds
	if terminationGrace < 0 {
		return normalizedRenderOptions{}, fmt.Errorf("k8s: termination grace period %d is negative", terminationGrace)
	}
	if terminationGrace == 0 {
		terminationGrace = defaultTerminationGraceSeconds
	}
	preStopSleep := opts.PreStopSleepSeconds
	if preStopSleep < 0 {
		return normalizedRenderOptions{}, fmt.Errorf("k8s: pre-stop sleep %d is negative", preStopSleep)
	}
	if preStopSleep == 0 {
		preStopSleep = defaultPreStopSleepSeconds
	}
	controlPlaneNamespace := opts.ControlPlaneNamespace
	if controlPlaneNamespace == "" {
		controlPlaneNamespace = namespace
	}
	controlPlanePort := opts.ControlPlanePort
	if controlPlanePort == 0 {
		controlPlanePort = defaultControlPlanePort
	}
	if controlPlanePort < 1 || controlPlanePort > 65535 {
		return normalizedRenderOptions{}, fmt.Errorf("k8s: control plane port %d is out of range", controlPlanePort)
	}
	controlPlaneTLSPort := opts.ControlPlaneTLSPort
	if controlPlaneTLSPort == 0 {
		controlPlaneTLSPort = defaultControlPlaneTLSPort
	}
	if controlPlaneTLSPort < 1 || controlPlaneTLSPort > 65535 {
		return normalizedRenderOptions{}, fmt.Errorf("k8s: control plane TLS port %d is out of range", controlPlaneTLSPort)
	}
	controlPlaneCASecret := opts.ControlPlaneCASecret
	if controlPlaneCASecret == "" {
		controlPlaneCASecret = defaultControlPlaneCASecret
	}
	controlPlaneTLS := strings.HasPrefix(strings.ToLower(controlPlaneURL), "https://")
	controlPlaneLabels := map[string]string{
		controlPlaneNameLabel: defaultControlPlaneNameValue,
		managedComponentLabel: defaultControlPlaneComponent,
	}
	if len(opts.ControlPlaneLabels) > 0 {
		controlPlaneLabels = maps.Clone(opts.ControlPlaneLabels)
	}
	resolveHost := opts.ResolveHost
	if resolveHost == nil {
		resolveHost = net.DefaultResolver.LookupHost
	}
	workloadTokens := maps.Clone(opts.WorkloadTokens)
	activeArtifacts := maps.Clone(opts.ActiveArtifacts)
	return normalizedRenderOptions{
		namespace:                     namespace,
		image:                         image,
		controlPlaneURL:               controlPlaneURL,
		appPort:                       appPort,
		standardStorageClass:          standardStorageClass,
		fastStorageClass:              fastStorageClass,
		gpuResourceName:               gpuResourceName,
		terminationGracePeriodSeconds: terminationGrace,
		preStopSleepSeconds:           preStopSleep,
		workloadTokens:                workloadTokens,
		activeArtifacts:               activeArtifacts,
		resolveHost:                   resolveHost,
		controlPlaneLabels:            controlPlaneLabels,
		controlPlaneNamespace:         controlPlaneNamespace,
		controlPlanePort:              controlPlanePort,
		controlPlaneCASecret:          controlPlaneCASecret,
		controlPlaneTLSPort:           controlPlaneTLSPort,
		controlPlaneTLS:               controlPlaneTLS,
	}, nil
}

func render(ctx context.Context, spec *configspec.Spec, opts *normalizedRenderOptions) ([]runtime.Object, error) {
	workloadNames := sortedWorkloadNames(spec.Workloads)
	objects := make([]runtime.Object, 0, len(workloadNames)*5)
	for _, name := range workloadNames {
		workload := spec.Workloads[name]
		skip, err := validateRenderRuntime(name, workload.Runtime)
		if err != nil {
			return nil, err
		}
		if skip {
			continue
		}
		rendered, err := renderWorkload(ctx, name, &workload, opts)
		if err != nil {
			return nil, err
		}
		objects = append(objects, rendered...)
	}
	sortObjects(objects)
	if err := validateUniqueObjects(objects); err != nil {
		return nil, err
	}
	return objects, nil
}

func validateRenderRuntime(name, runtimeKind string) (bool, error) {
	switch runtimeKind {
	case "js-isolate", "wasm-isolate":
		return true, nil
	case "go-pod", "js-pod":
		return false, nil
	case "oci-pod":
		return false, fmt.Errorf("k8s: workload %q uses unsupported runtime %q: OCI pods are not supported", name, runtimeKind)
	default:
		return false, fmt.Errorf("k8s: workload %q has unsupported runtime %q", name, runtimeKind)
	}
}

func validateUniqueObjects(objects []runtime.Object) error {
	seen := make(map[string]struct{}, len(objects))
	for _, object := range objects {
		kind, name := objectKindName(object)
		key := kind + "/" + name
		if _, ok := seen[key]; ok {
			return fmt.Errorf("k8s: duplicate rendered object %s", key)
		}
		seen[key] = struct{}{}
	}
	return nil
}

func renderWorkload(ctx context.Context, name string, workload *configspec.WorkloadSpec, opts *normalizedRenderOptions) ([]runtime.Object, error) {
	if !isDNSLabel(name) {
		return nil, fmt.Errorf("k8s: workload name %q is not a valid DNS-1123 label", name)
	}
	token, ok := opts.workloadTokens[name]
	if !ok || token == "" {
		return nil, fmt.Errorf("k8s: missing capability token for workload %q", name)
	}
	labels := workloadResourceLabels(name)
	selector := workloadSelectorLabels(name)
	active := opts.activeArtifacts[name]
	configHash, err := workloadConfigHash(name, workload, active)
	if err != nil {
		return nil, fmt.Errorf("k8s: hash workload %q: %w", name, err)
	}
	volumes, volumeMounts, volumeClaims, hasPersistentVolume, err := renderWorkloadVolumes(name, workload, opts, labels)
	if err != nil {
		return nil, fmt.Errorf("k8s: render volumes for workload %q: %w", name, err)
	}
	resources, memoryLimitBytes, err := renderResources(workload, opts)
	if err != nil {
		return nil, fmt.Errorf("k8s: render resources for workload %q: %w", name, err)
	}
	replicas, err := desiredReplicas(workload)
	if err != nil {
		return nil, fmt.Errorf("k8s: workload %q: %w", name, err)
	}
	if hasPersistentVolume && replicas != 1 {
		return nil, fmt.Errorf("k8s: workload %q has persistent volumes and requires replicas 1, got %d", name, replicas)
	}
	container := corev1.Container{
		Name:            containerName,
		Image:           opts.image,
		Command:         []string{"/usr/local/bin/motherbase", "pod-wrapper"},
		Env:             renderContainerEnv(name, opts, memoryLimitBytes),
		Ports:           []corev1.ContainerPort{{Name: "http", ContainerPort: opts.appPort, Protocol: corev1.ProtocolTCP}},
		VolumeMounts:    volumeMounts,
		Resources:       resources,
		SecurityContext: renderSecurityContext(),
		ReadinessProbe:  renderProbe("/readyz", workloadProbePort),
		LivenessProbe:   renderProbe("/healthz", workloadProbePort),
		Lifecycle:       renderLifecycle(opts),
	}
	terminationGrace := opts.terminationGracePeriodSeconds
	deployment := &appsv1.Deployment{
		TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      DeploymentName(name),
			Namespace: opts.namespace,
			Labels:    maps.Clone(labels),
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Strategy: deploymentStrategy(hasPersistentVolume),
			Selector: &metav1.LabelSelector{MatchLabels: workloadSelectorLabels(name)},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels:      workloadResourceLabels(name),
					Annotations: map[string]string{configHashAnnotation: configHash},
				},
				Spec: corev1.PodSpec{
					TerminationGracePeriodSeconds: &terminationGrace,
					AutomountServiceAccountToken:  ptrTo(false),
					SecurityContext:               renderPodSecurityContext(),
					RestartPolicy:                 corev1.RestartPolicyAlways,
					Containers:                    []corev1.Container{container},
					Volumes:                       volumes,
				},
			},
		},
	}
	service := &corev1.Service{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Service"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      ServiceName(name),
			Namespace: opts.namespace,
			Labels:    maps.Clone(labels),
		},
		Spec: corev1.ServiceSpec{
			Type:     corev1.ServiceTypeClusterIP,
			Selector: selector,
			Ports: []corev1.ServicePort{{
				Name:       "http",
				Protocol:   corev1.ProtocolTCP,
				Port:       80,
				TargetPort: intstr.FromInt32(opts.appPort),
			}},
		},
	}
	networkPolicy, err := renderNetworkPolicy(ctx, name, workload, opts, labels)
	if err != nil {
		return nil, fmt.Errorf("k8s: render network policy for workload %q: %w", name, err)
	}
	secret := &corev1.Secret{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      TokenSecretName(name),
			Namespace: opts.namespace,
			Labels:    maps.Clone(labels),
		},
		Type:       corev1.SecretTypeOpaque,
		StringData: map[string]string{tokenSecretKey: token},
	}
	objects := make([]runtime.Object, 0, 4+len(volumeClaims))
	objects = append(objects, deployment, service, networkPolicy, secret)
	objects = append(objects, volumeClaims...)
	return objects, nil
}

func renderContainerEnv(workload string, opts *normalizedRenderOptions, memoryLimitBytes int64) []corev1.EnvVar {
	env := []corev1.EnvVar{
		{Name: workloadEnvName, Value: workload},
		{Name: controlURLEnvName, Value: opts.controlPlaneURL},
		{Name: listenEnvName, Value: ":" + strconv.FormatInt(int64(opts.appPort), 10)},
		{Name: probeListenEnvName, Value: ":" + strconv.FormatInt(int64(workloadProbePort), 10)},
		{Name: memoryLimitEnvName, Value: strconv.FormatInt(memoryLimitBytes, 10)},
		{Name: homeEnvName, Value: artifactTmpMountPath},
		{Name: tmpDirEnvName, Value: artifactTmpMountPath},
	}
	if opts.controlPlaneTLS {
		caFile := controlTLSCAMountPath + "/" + controlTLSCAFileName
		env = append(env,
			corev1.EnvVar{Name: controlCAFileEnvName, Value: caFile},
			// NODE_EXTRA_CA_CERTS is additive for Node children; Go children
			// get a combined system+internal CA bundle via SSL_CERT_FILE that
			// the pod wrapper writes at startup.
			corev1.EnvVar{Name: nodeExtraCACertsEnvName, Value: caFile},
		)
	}
	env = append(env, corev1.EnvVar{
		Name: tokenEnvName,
		ValueFrom: &corev1.EnvVarSource{
			SecretKeyRef: &corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: TokenSecretName(workload)},
				Key:                  tokenSecretKey,
			},
		},
	})
	return env
}

func renderLifecycle(opts *normalizedRenderOptions) *corev1.Lifecycle {
	return &corev1.Lifecycle{
		PreStop: &corev1.LifecycleHandler{
			Exec: &corev1.ExecAction{Command: []string{"/bin/sh", "-c", fmt.Sprintf("sleep %d", opts.preStopSleepSeconds)}},
		},
	}
}

func renderSecurityContext() *corev1.SecurityContext {
	return &corev1.SecurityContext{
		AllowPrivilegeEscalation: ptrTo(false),
		Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
		RunAsNonRoot:             ptrTo(true),
		RunAsUser:                ptrTo(workloadRunAsUser),
		RunAsGroup:               ptrTo(workloadRunAsGroup),
		ReadOnlyRootFilesystem:   ptrTo(true),
	}
}

func renderPodSecurityContext() *corev1.PodSecurityContext {
	return &corev1.PodSecurityContext{
		RunAsNonRoot:   ptrTo(true),
		RunAsUser:      ptrTo(workloadRunAsUser),
		RunAsGroup:     ptrTo(workloadRunAsGroup),
		FSGroup:        ptrTo(workloadFSGroup),
		SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
	}
}

func renderProbe(path string, port int32) *corev1.Probe {
	return &corev1.Probe{
		ProbeHandler: corev1.ProbeHandler{
			HTTPGet: &corev1.HTTPGetAction{
				Path:   path,
				Port:   intstr.FromInt32(port),
				Scheme: corev1.URISchemeHTTP,
			},
		},
		InitialDelaySeconds: 2,
		PeriodSeconds:       5,
		TimeoutSeconds:      3,
		FailureThreshold:    6,
	}
}

func deploymentStrategy(hasPersistentVolume bool) appsv1.DeploymentStrategy {
	if hasPersistentVolume {
		return appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType}
	}
	maxSurge := intstr.FromInt32(1)
	maxUnavailable := intstr.FromInt32(0)
	return appsv1.DeploymentStrategy{
		Type: appsv1.RollingUpdateDeploymentStrategyType,
		RollingUpdate: &appsv1.RollingUpdateDeployment{
			MaxSurge:       &maxSurge,
			MaxUnavailable: &maxUnavailable,
		},
	}
}

func renderResources(workload *configspec.WorkloadSpec, opts *normalizedRenderOptions) (corev1.ResourceRequirements, int64, error) {
	cpu := resource.MustParse(defaultCPURequest)
	if workload.Resources.CPU != "" {
		quantity, err := resource.ParseQuantity(workload.Resources.CPU)
		if err != nil {
			return corev1.ResourceRequirements{}, 0, fmt.Errorf("invalid cpu limit %q: %w", workload.Resources.CPU, err)
		}
		if quantity.Sign() <= 0 {
			return corev1.ResourceRequirements{}, 0, fmt.Errorf("invalid cpu limit %q: must be positive", workload.Resources.CPU)
		}
		cpu = quantity
	}
	memory := resource.MustParse(defaultMemoryRequest)
	memoryLimitBytes := int64(0)
	if workload.Resources.Memory != "" {
		quantity, err := resource.ParseQuantity(workload.Resources.Memory)
		if err != nil {
			return corev1.ResourceRequirements{}, 0, fmt.Errorf("invalid memory limit %q: %w", workload.Resources.Memory, err)
		}
		if quantity.Sign() <= 0 {
			return corev1.ResourceRequirements{}, 0, fmt.Errorf("invalid memory limit %q: must be positive", workload.Resources.Memory)
		}
		memory = quantity
		memoryLimitBytes = quantity.Value()
	}
	requests := corev1.ResourceList{
		corev1.ResourceCPU:    cpu,
		corev1.ResourceMemory: memory,
	}
	limits := corev1.ResourceList{
		corev1.ResourceCPU:    cpu,
		corev1.ResourceMemory: memory,
	}
	if workload.GPU {
		quantity, err := resource.ParseQuantity("1")
		if err != nil {
			return corev1.ResourceRequirements{}, 0, fmt.Errorf("parse gpu quantity: %w", err)
		}
		resourceName := corev1.ResourceName(opts.gpuResourceName)
		requests[resourceName] = quantity
		limits[resourceName] = quantity
	}
	return corev1.ResourceRequirements{Requests: requests, Limits: limits}, memoryLimitBytes, nil
}

type normalizedVolume struct {
	class     string
	lifecycle string
	size      resource.Quantity
}

func renderWorkloadVolumes(workloadName string, workload *configspec.WorkloadSpec, opts *normalizedRenderOptions, labels map[string]string) ([]corev1.Volume, []corev1.VolumeMount, []runtime.Object, bool, error) {
	tmpSize := resource.MustParse(artifactTmpSizeLimit)
	volumes := []corev1.Volume{{
		Name: artifactTmpVolumeName,
		VolumeSource: corev1.VolumeSource{
			EmptyDir: &corev1.EmptyDirVolumeSource{SizeLimit: &tmpSize},
		},
	}}
	mounts := []corev1.VolumeMount{{
		Name:      artifactTmpVolumeName,
		MountPath: artifactTmpMountPath,
	}}
	if opts.controlPlaneTLS {
		volumes = append(volumes, corev1.Volume{
			Name: controlTLSVolumeName,
			VolumeSource: corev1.VolumeSource{
				Secret: &corev1.SecretVolumeSource{
					SecretName: opts.controlPlaneCASecret,
					Items:      []corev1.KeyToPath{{Key: controlTLSCAKey, Path: controlTLSCAFileName}},
				},
			},
		})
		mounts = append(mounts, corev1.VolumeMount{
			Name:      controlTLSVolumeName,
			MountPath: controlTLSCAMountPath,
			ReadOnly:  true,
		})
	}
	volumeNames := sortedVolumeNames(workload.Volumes)
	claims := make([]runtime.Object, 0, len(volumeNames))
	hasPersistentVolume := false
	for _, volumeName := range volumeNames {
		if isReservedVolumeName(volumeName) {
			return nil, nil, nil, false, fmt.Errorf("volume %q uses a reserved name", volumeName)
		}
		if !isDNSLabel(volumeName) {
			return nil, nil, nil, false, fmt.Errorf("volume %q is not a valid DNS-1123 label", volumeName)
		}
		normalized, err := normalizeVolume(workload.Volumes[volumeName], opts)
		if err != nil {
			return nil, nil, nil, false, fmt.Errorf("volume %q: %w", volumeName, err)
		}
		pvcSpec := corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceStorage: normalized.size},
			},
			StorageClassName: ptrTo(normalized.class),
		}
		switch normalized.lifecycle {
		case "persistent":
			hasPersistentVolume = true
			claimName := PVCName(workloadName, volumeName)
			claimLabels := maps.Clone(labels)
			claimLabels[volumeLabel] = volumeName
			claims = append(claims, &corev1.PersistentVolumeClaim{
				TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "PersistentVolumeClaim"},
				ObjectMeta: metav1.ObjectMeta{
					Name:        claimName,
					Namespace:   opts.namespace,
					Labels:      claimLabels,
					Annotations: map[string]string{deletionProtectedAnnotation: "true"},
				},
				Spec: pvcSpec,
			})
			volumes = append(volumes, corev1.Volume{
				Name: volumeName,
				VolumeSource: corev1.VolumeSource{
					PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claimName, ReadOnly: false},
				},
			})
		case "ephemeral":
			volumes = append(volumes, corev1.Volume{
				Name: volumeName,
				VolumeSource: corev1.VolumeSource{
					Ephemeral: &corev1.EphemeralVolumeSource{
						VolumeClaimTemplate: &corev1.PersistentVolumeClaimTemplate{Spec: pvcSpec},
					},
				},
			})
		}
		mounts = append(mounts, corev1.VolumeMount{Name: volumeName, MountPath: "/data/" + volumeName, ReadOnly: false})
	}
	return volumes, mounts, claims, hasPersistentVolume, nil
}

func isReservedVolumeName(name string) bool {
	switch name {
	case artifactTmpVolumeName, controlTLSVolumeName, "motherbase-data":
		return true
	default:
		return false
	}
}

func normalizeVolume(volume configspec.VolumeSpec, opts *normalizedRenderOptions) (normalizedVolume, error) {
	volumeType := volume.Type
	if volumeType == "" {
		volumeType = "pvc"
	}
	if volumeType != "pvc" {
		return normalizedVolume{}, fmt.Errorf("unsupported volume type %q", volume.Type)
	}
	tier := volume.Tier
	if tier == "" {
		tier = "standard"
	}
	var class string
	switch tier {
	case "standard":
		class = opts.standardStorageClass
	case "fast":
		class = opts.fastStorageClass
	default:
		return normalizedVolume{}, fmt.Errorf("unsupported volume tier %q", volume.Tier)
	}
	lifecycle := volume.Lifecycle
	if lifecycle == "" {
		lifecycle = "persistent"
	}
	switch lifecycle {
	case "persistent", "ephemeral":
	default:
		return normalizedVolume{}, fmt.Errorf("unsupported volume lifecycle %q", volume.Lifecycle)
	}
	size := volume.Size
	if size == "" {
		size = "1Gi"
	}
	quantity, err := resource.ParseQuantity(size)
	if err != nil {
		return normalizedVolume{}, fmt.Errorf("invalid volume size %q: %w", size, err)
	}
	if quantity.Sign() <= 0 {
		return normalizedVolume{}, fmt.Errorf("invalid volume size %q: must be positive", size)
	}
	return normalizedVolume{class: class, lifecycle: lifecycle, size: quantity}, nil
}

func renderNetworkPolicy(ctx context.Context, name string, workload *configspec.WorkloadSpec, opts *normalizedRenderOptions, labels map[string]string) (*networkingv1.NetworkPolicy, error) {
	egress, err := renderEgressRules(ctx, workload.Egress, opts)
	if err != nil {
		return nil, err
	}
	return &networkingv1.NetworkPolicy{
		TypeMeta: metav1.TypeMeta{APIVersion: "networking.k8s.io/v1", Kind: "NetworkPolicy"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      NetworkPolicyName(name),
			Namespace: opts.namespace,
			Labels:    maps.Clone(labels),
		},
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{MatchLabels: workloadSelectorLabels(name)},
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress},
			Ingress: []networkingv1.NetworkPolicyIngressRule{
				{
					From: []networkingv1.NetworkPolicyPeer{{
						NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{kubernetesNamespaceNameLabel: opts.controlPlaneNamespace}},
						PodSelector:       &metav1.LabelSelector{MatchLabels: maps.Clone(opts.controlPlaneLabels)},
					}},
					Ports: []networkingv1.NetworkPolicyPort{{
						Protocol: protocolPtr(corev1.ProtocolTCP),
						Port:     portPtr(opts.appPort),
					}},
				},
				{
					Ports: []networkingv1.NetworkPolicyPort{{
						Protocol: protocolPtr(corev1.ProtocolTCP),
						Port:     portPtr(workloadProbePort),
					}},
				},
			},
			Egress: egress,
		},
	}, nil
}

func renderEgressRules(ctx context.Context, egress configspec.EgressPolicy, opts *normalizedRenderOptions) ([]networkingv1.NetworkPolicyEgressRule, error) {
	rules := []networkingv1.NetworkPolicyEgressRule{
		{
			To: []networkingv1.NetworkPolicyPeer{{
				NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{kubernetesNamespaceNameLabel: dnsNamespace}},
			}},
			Ports: []networkingv1.NetworkPolicyPort{
				{Protocol: protocolPtr(corev1.ProtocolUDP), Port: portPtr(53)},
				{Protocol: protocolPtr(corev1.ProtocolTCP), Port: portPtr(53)},
			},
		},
		{
			To: []networkingv1.NetworkPolicyPeer{{
				NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{kubernetesNamespaceNameLabel: opts.controlPlaneNamespace}},
				PodSelector:       &metav1.LabelSelector{MatchLabels: maps.Clone(opts.controlPlaneLabels)},
			}},
			Ports: []networkingv1.NetworkPolicyPort{{
				Protocol: protocolPtr(corev1.ProtocolTCP),
				Port:     portPtr(opts.controlPlanePort),
			}},
		},
	}
	if opts.controlPlaneTLS {
		// Internal communication is TLS-only: workloads reach the control
		// plane through its internal TLS port, never the plaintext port.
		rules[1].Ports = []networkingv1.NetworkPolicyPort{{
			Protocol: protocolPtr(corev1.ProtocolTCP),
			Port:     portPtr(opts.controlPlaneTLSPort),
		}}
	}
	switch {
	case egress.IsDeny():
		return rules, nil
	case egress.IsAllowAll():
		rules = append(rules, networkingv1.NetworkPolicyEgressRule{})
		return rules, nil
	case egress.IsAllowlist():
		cidrs, err := resolveAllowlist(ctx, egress.Hosts(), opts.resolveHost)
		if err != nil {
			return nil, err
		}
		if len(cidrs) > 0 {
			peers := make([]networkingv1.NetworkPolicyPeer, 0, len(cidrs))
			for _, cidr := range cidrs {
				peers = append(peers, networkingv1.NetworkPolicyPeer{IPBlock: &networkingv1.IPBlock{CIDR: cidr}})
			}
			rules = append(rules, networkingv1.NetworkPolicyEgressRule{
				To:    peers,
				Ports: []networkingv1.NetworkPolicyPort{{Protocol: protocolPtr(corev1.ProtocolTCP), Port: portPtr(443)}},
			})
		}
		return rules, nil
	default:
		return nil, fmt.Errorf("unsupported egress mode %q", egress.Mode)
	}
}

func resolveAllowlist(ctx context.Context, allowed []string, resolveHost func(context.Context, string) ([]string, error)) ([]string, error) {
	if len(allowed) == 0 {
		return nil, nil
	}
	cidrs := make(map[string]struct{}, len(allowed))
	for _, entry := range allowed {
		if strings.Contains(entry, "/") {
			_, network, err := net.ParseCIDR(entry)
			if err != nil {
				return nil, fmt.Errorf("invalid egress CIDR %q: %w", entry, err)
			}
			cidrs[network.String()] = struct{}{}
			continue
		}
		if ip := net.ParseIP(entry); ip != nil {
			cidrs[ipCIDR(ip)] = struct{}{}
			continue
		}
		if entry == "" || strings.ContainsAny(entry, " \t\r\n\x00") {
			return nil, fmt.Errorf("invalid egress host %q", entry)
		}
		addresses, err := resolveHost(ctx, entry)
		if err != nil {
			return nil, fmt.Errorf("resolve egress host %q: %w", entry, err)
		}
		if len(addresses) == 0 {
			return nil, fmt.Errorf("resolve egress host %q: no IP addresses", entry)
		}
		for _, address := range addresses {
			ip := net.ParseIP(address)
			if ip == nil {
				return nil, fmt.Errorf("resolve egress host %q: invalid IP address %q", entry, address)
			}
			cidrs[ipCIDR(ip)] = struct{}{}
		}
	}
	ordered := make([]string, 0, len(cidrs))
	for cidr := range cidrs {
		ordered = append(ordered, cidr)
	}
	sort.Strings(ordered)
	return ordered, nil
}

func ipCIDR(ip net.IP) string {
	if ipv4 := ip.To4(); ipv4 != nil {
		return ipv4.String() + "/32"
	}
	return ip.String() + "/128"
}

func workloadSelectorLabels(workload string) map[string]string {
	return map[string]string{
		controlPlaneNameLabel: defaultControlPlaneNameValue,
		workloadLabel:         workload,
	}
}

func workloadResourceLabels(workload string) map[string]string {
	labels := workloadSelectorLabels(workload)
	labels[managedByLabel] = managedByValue
	labels[managedComponentLabel] = managedComponentValue
	return labels
}

func workloadConfigHash(name string, workload *configspec.WorkloadSpec, active ActiveArtifact) (string, error) {
	input := struct {
		Name     string                  `json:"name"`
		Workload configspec.WorkloadSpec `json:"workload"`
		Artifact ActiveArtifact          `json:"artifact"`
	}{
		Name:     name,
		Workload: *workload,
		Artifact: active,
	}
	data, err := json.Marshal(input)
	if err != nil {
		return "", fmt.Errorf("encode config hash input: %w", err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

func desiredReplicas(workload *configspec.WorkloadSpec) (int32, error) {
	if workload.Replicas <= 0 {
		return 1, nil
	}
	if int64(workload.Replicas) > int64(1<<31-1) {
		return 0, fmt.Errorf("replicas %d is out of range", workload.Replicas)
	}
	return int32(workload.Replicas), nil //nolint:gosec // bounded by the range check above
}

func sortedWorkloadNames(workloads map[string]configspec.WorkloadSpec) []string {
	names := make([]string, 0, len(workloads))
	for name := range workloads {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func sortedVolumeNames(volumes map[string]configspec.VolumeSpec) []string {
	names := make([]string, 0, len(volumes))
	for name := range volumes {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func sortObjects(objects []runtime.Object) {
	sort.SliceStable(objects, func(i, j int) bool {
		priorityI := objectApplyPriority(objects[i])
		priorityJ := objectApplyPriority(objects[j])
		if priorityI != priorityJ {
			return priorityI < priorityJ
		}
		kindI, nameI := objectKindName(objects[i])
		kindJ, nameJ := objectKindName(objects[j])
		if kindI != kindJ {
			return kindI < kindJ
		}
		return nameI < nameJ
	})
}

func objectApplyPriority(object runtime.Object) int {
	switch object.(type) {
	case *corev1.PersistentVolumeClaim:
		return 0
	case *corev1.Secret:
		return 1
	case *networkingv1.NetworkPolicy:
		return 2
	case *corev1.Service:
		return 3
	case *appsv1.Deployment:
		return 4
	default:
		return 100
	}
}

func objectKindName(object runtime.Object) (kind, name string) {
	switch typed := object.(type) {
	case *appsv1.Deployment:
		return "Deployment", typed.Name
	case *corev1.Service:
		return "Service", typed.Name
	case *corev1.Secret:
		return "Secret", typed.Name
	case *corev1.PersistentVolumeClaim:
		return "PersistentVolumeClaim", typed.Name
	case *networkingv1.NetworkPolicy:
		return "NetworkPolicy", typed.Name
	default:
		return fmt.Sprintf("%T", object), ""
	}
}

func dnsName(base string) string {
	if len(base) <= 63 {
		return base
	}
	return truncatedDNSName(base)
}

func truncatedDNSName(base string) string {
	sum := sha256.Sum256([]byte(base))
	suffix := hex.EncodeToString(sum[:6])
	maxPrefix := 63 - 1 - len(suffix)
	prefix := strings.TrimRight(base[:maxPrefix], "-")
	if prefix == "" {
		prefix = "mb"
	}
	return prefix + "-" + suffix
}

func isDNSLabel(value string) bool {
	if value == "" || len(value) > 63 {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		isAlnum := c >= 'a' && c <= 'z' || c >= '0' && c <= '9'
		if i == 0 || i == len(value)-1 {
			if !isAlnum {
				return false
			}
			continue
		}
		if !isAlnum && c != '-' {
			return false
		}
	}
	return true
}

func protocolPtr(protocol corev1.Protocol) *corev1.Protocol {
	return &protocol
}

func portPtr(port int32) *intstr.IntOrString {
	value := intstr.FromInt32(port)
	return &value
}

func ptrTo[T any](value T) *T {
	return &value
}
