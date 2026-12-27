package k8s

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"

	"github.com/tai-kun/motherbase/internal/configspec"
)

// WorkloadStatus reports the observed rollout state of a pod or OCI workload.
type WorkloadStatus struct {
	Name            string
	Status          string
	Message         string
	Endpoint        string
	DesiredReplicas int32
	ReadyReplicas   int32
}

// ReconcilerOptions configures the Kubernetes reconciler.
type ReconcilerOptions struct {
	RenderOptions
	FieldManager string
	Logger       *slog.Logger
}

// Reconciler applies rendered workload manifests and prunes stale managed
// resources while retaining deletion-protected persistent volumes.
type Reconciler struct {
	client kubernetes.Interface
	opts   ReconcilerOptions
}

// NewReconciler creates a reconciler using the given Kubernetes client.
func NewReconciler(client kubernetes.Interface, opts ReconcilerOptions) *Reconciler { //nolint:gocritic // public API takes ReconcilerOptions by value
	return &Reconciler{client: client, opts: opts}
}

// Reconcile renders the spec with the active artifacts, applies every desired
// object in dependency order, prunes stale managed resources, and returns
// workload statuses together with any per-object errors.
func (r *Reconciler) Reconcile(ctx context.Context, spec *configspec.Spec, active map[string]ActiveArtifact) ([]WorkloadStatus, error) {
	if r == nil || r.client == nil {
		return nil, errors.New("k8s: reconciler requires a Kubernetes client")
	}
	if spec == nil {
		return nil, errors.New("k8s: spec is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	renderOpts := r.opts.RenderOptions
	renderOpts.ActiveArtifacts = maps.Clone(active)
	opts, err := normalizeRenderOptions(&renderOpts)
	if err != nil {
		return nil, err
	}
	objects, err := render(ctx, spec, &opts)
	if err != nil {
		return nil, err
	}
	desired := newDesiredResources()
	appliedDeployments := make(map[string]*appsv1.Deployment)
	var applyErrs []error
	for _, object := range objects {
		switch typed := object.(type) {
		case *appsv1.Deployment:
			desired.deployments[typed.Name] = struct{}{}
			applied, err := r.applyDeployment(ctx, typed)
			if err != nil {
				applyErrs = append(applyErrs, err)
				continue
			}
			appliedDeployments[typed.Name] = applied
		case *corev1.Service:
			desired.services[typed.Name] = struct{}{}
			if _, err := r.applyService(ctx, typed); err != nil {
				applyErrs = append(applyErrs, err)
			}
		case *networkingv1.NetworkPolicy:
			desired.networkPolicies[typed.Name] = struct{}{}
			if _, err := r.applyNetworkPolicy(ctx, typed); err != nil {
				applyErrs = append(applyErrs, err)
			}
		case *corev1.Secret:
			desired.secrets[typed.Name] = struct{}{}
			if _, err := r.applySecret(ctx, typed); err != nil {
				applyErrs = append(applyErrs, err)
			}
		case *corev1.PersistentVolumeClaim:
			desired.pvcs[typed.Name] = struct{}{}
			if _, err := r.applyPVC(ctx, typed); err != nil {
				applyErrs = append(applyErrs, err)
			}
		default:
			applyErrs = append(applyErrs, fmt.Errorf("k8s: unsupported rendered object type %T", object))
		}
	}
	if err := r.prune(ctx, opts.namespace, desired); err != nil {
		applyErrs = append(applyErrs, err)
	}
	statuses, statusErr := buildStatuses(spec, appliedDeployments, opts.namespace)
	if statusErr != nil {
		applyErrs = append(applyErrs, statusErr)
	}
	if len(applyErrs) > 0 {
		return statuses, errors.Join(applyErrs...)
	}
	return statuses, nil
}

// Observe reports the current rollout status of pod workloads without
// applying or pruning any resources.
func (r *Reconciler) Observe(ctx context.Context, spec *configspec.Spec) ([]WorkloadStatus, error) {
	if r == nil || r.client == nil {
		return nil, errors.New("k8s: reconciler requires a Kubernetes client")
	}
	if spec == nil {
		return nil, errors.New("k8s: spec is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	renderOpts := r.opts.RenderOptions
	opts, err := normalizeRenderOptions(&renderOpts)
	if err != nil {
		return nil, err
	}
	deployments := make(map[string]*appsv1.Deployment)
	for _, name := range sortedWorkloadNames(spec.Workloads) {
		workload := spec.Workloads[name]
		skip, err := validateRenderRuntime(name, workload.Runtime)
		if err != nil {
			return nil, err
		}
		if skip {
			continue
		}
		deploymentName := DeploymentName(name)
		deployment, err := r.client.AppsV1().Deployments(opts.namespace).Get(ctx, deploymentName, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("k8s: get deployment %q: %w", deploymentName, err)
		}
		deployments[deploymentName] = deployment
	}
	return buildStatuses(spec, deployments, opts.namespace)
}

type desiredResources struct {
	deployments     map[string]struct{}
	services        map[string]struct{}
	networkPolicies map[string]struct{}
	secrets         map[string]struct{}
	pvcs            map[string]struct{}
}

func newDesiredResources() desiredResources {
	return desiredResources{
		deployments:     make(map[string]struct{}),
		services:        make(map[string]struct{}),
		networkPolicies: make(map[string]struct{}),
		secrets:         make(map[string]struct{}),
		pvcs:            make(map[string]struct{}),
	}
}

const (
	statusDeployed            = "deployed"
	statusPending             = "pending"
	statusError               = "error"
	messageWaitingForPods     = "waiting for pods"
	messageWaitingForRollout  = "waiting for rollout"
	messageDeploymentNotFound = "deployment not found"
	maxStatusMessageRunes     = 256
	statusMessageEllipsis     = "..."
	progressDeadlineExceeded  = "ProgressDeadlineExceeded"
)

func buildStatuses(spec *configspec.Spec, deployments map[string]*appsv1.Deployment, namespace string) ([]WorkloadStatus, error) {
	names := sortedWorkloadNames(spec.Workloads)
	statuses := make([]WorkloadStatus, 0, len(names))
	for _, name := range names {
		workload := spec.Workloads[name]
		skip, err := validateRenderRuntime(name, workload.Runtime)
		if err != nil {
			return nil, err
		}
		if skip {
			continue
		}
		status, err := workloadStatus(name, &workload, deployments[DeploymentName(name)], namespace)
		if err != nil {
			return nil, fmt.Errorf("k8s: workload %q: %w", name, err)
		}
		statuses = append(statuses, status)
	}
	return statuses, nil
}

func workloadStatus(name string, workload *configspec.WorkloadSpec, deployment *appsv1.Deployment, namespace string) (WorkloadStatus, error) {
	desiredReplicas, err := desiredReplicas(workload)
	if err != nil {
		return WorkloadStatus{}, err
	}
	status := WorkloadStatus{
		Name:            name,
		Status:          statusPending,
		Message:         messageDeploymentNotFound,
		Endpoint:        ServiceURL(name, namespace),
		DesiredReplicas: desiredReplicas,
	}
	if deployment == nil {
		return status, nil
	}
	status.ReadyReplicas = deployment.Status.ReadyReplicas
	if message, failed := deploymentError(deployment); failed {
		status.Status = statusError
		status.Message = message
		return status, nil
	}
	if deployment.Generation > 0 && deployment.Status.ObservedGeneration < deployment.Generation {
		status.Status = statusPending
		status.Message = messageWaitingForRollout
		return status, nil
	}
	if desiredReplicas > 0 &&
		deployment.Status.UpdatedReplicas >= desiredReplicas &&
		deployment.Status.ReadyReplicas >= desiredReplicas &&
		deployment.Status.UnavailableReplicas == 0 {
		status.Status = statusDeployed
		status.Message = ""
		return status, nil
	}
	status.Status = statusPending
	status.Message = messageWaitingForPods
	return status, nil
}

func deploymentError(deployment *appsv1.Deployment) (message string, failed bool) {
	for _, condition := range deployment.Status.Conditions {
		matches := false
		switch condition.Type {
		case appsv1.DeploymentProgressing:
			matches = condition.Status == corev1.ConditionFalse && condition.Reason == progressDeadlineExceeded
		case appsv1.DeploymentReplicaFailure:
			matches = condition.Status == corev1.ConditionTrue
		}
		if !matches {
			continue
		}
		message := condition.Message
		if message == "" {
			message = condition.Reason
		}
		return truncateStatusMessage(message), true
	}
	return "", false
}

func truncateStatusMessage(message string) string {
	runes := []rune(message)
	if len(runes) <= maxStatusMessageRunes {
		return message
	}
	return string(runes[:maxStatusMessageRunes-len(statusMessageEllipsis)]) + statusMessageEllipsis
}

func ensureManagedForWorkload(kind, name string, existingLabels, desiredLabels map[string]string) error {
	workload := desiredLabels[workloadLabel]
	nameLabel := desiredLabels[controlPlaneNameLabel]
	if workload != "" &&
		existingLabels[managedByLabel] == managedByValue &&
		existingLabels[workloadLabel] == workload &&
		(nameLabel == "" || existingLabels[controlPlaneNameLabel] == nameLabel) {
		return nil
	}
	return fmt.Errorf(
		"k8s: refusing to adopt existing %s %q: not managed by motherbase for workload %q (got %s=%q, %s=%q, %s=%q)",
		kind, name, workload, managedByLabel, existingLabels[managedByLabel], workloadLabel, existingLabels[workloadLabel], controlPlaneNameLabel, existingLabels[controlPlaneNameLabel],
	)
}

func (r *Reconciler) applyDeployment(ctx context.Context, desired *appsv1.Deployment) (*appsv1.Deployment, error) {
	client := r.client.AppsV1().Deployments(desired.Namespace)
	var result *appsv1.Deployment
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		existing, err := client.Get(ctx, desired.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			created, createErr := client.Create(ctx, desired.DeepCopy(), metav1.CreateOptions{FieldManager: r.opts.FieldManager})
			if createErr != nil {
				return fmt.Errorf("k8s: create deployment %q: %w", desired.Name, createErr)
			}
			result = created
			return nil
		}
		if err != nil {
			return fmt.Errorf("k8s: get deployment %q: %w", desired.Name, err)
		}
		if err := ensureManagedForWorkload("deployment", desired.Name, existing.Labels, desired.Labels); err != nil {
			return err
		}
		if deploymentMatches(existing, desired) {
			result = existing
			return nil
		}
		updated := existing.DeepCopy()
		updated.Labels = mergeMaps(existing.Labels, desired.Labels)
		updated.Annotations = mergeMaps(existing.Annotations, desired.Annotations)
		updated.Spec = *desired.Spec.DeepCopy()
		updatedResult, updateErr := client.Update(ctx, updated, metav1.UpdateOptions{FieldManager: r.opts.FieldManager})
		if updateErr != nil {
			return updateErr
		}
		result = updatedResult
		return nil
	})
	if err != nil {
		if apierrors.IsConflict(err) {
			return nil, fmt.Errorf("k8s: update deployment %q: %w", desired.Name, err)
		}
		return nil, fmt.Errorf("k8s: apply deployment %q: %w", desired.Name, err)
	}
	return result, nil
}

func deploymentMatches(existing, desired *appsv1.Deployment) bool {
	if !mapContains(existing.Labels, desired.Labels) || !mapContains(existing.Annotations, desired.Annotations) {
		return false
	}
	if existing.Spec.Paused != desired.Spec.Paused || existing.Spec.MinReadySeconds != desired.Spec.MinReadySeconds {
		return false
	}
	if !equality.Semantic.DeepEqual(existing.Spec.Strategy, desired.Spec.Strategy) {
		return false
	}
	if !reflect.DeepEqual(existing.Spec.Replicas, desired.Spec.Replicas) {
		return false
	}
	if existing.Spec.Selector == nil || desired.Spec.Selector == nil || !maps.Equal(existing.Spec.Selector.MatchLabels, desired.Spec.Selector.MatchLabels) {
		return false
	}
	if !mapContains(existing.Spec.Template.Labels, desired.Spec.Template.Labels) || !mapContains(existing.Spec.Template.Annotations, desired.Spec.Template.Annotations) {
		return false
	}
	existingPod := &existing.Spec.Template.Spec
	desiredPod := &desired.Spec.Template.Spec
	if !reflect.DeepEqual(existingPod.TerminationGracePeriodSeconds, desiredPod.TerminationGracePeriodSeconds) {
		return false
	}
	if !reflect.DeepEqual(existingPod.AutomountServiceAccountToken, desiredPod.AutomountServiceAccountToken) {
		return false
	}
	if existingPod.RestartPolicy != desiredPod.RestartPolicy || existingPod.ServiceAccountName != desiredPod.ServiceAccountName {
		return false
	}
	if !equality.Semantic.DeepEqual(existingPod.SecurityContext, desiredPod.SecurityContext) {
		return false
	}
	if len(existingPod.Containers) != len(desiredPod.Containers) {
		return false
	}
	for i := range desiredPod.Containers {
		if !containerMatches(&existingPod.Containers[i], &desiredPod.Containers[i]) {
			return false
		}
	}
	if len(existingPod.Volumes) != len(desiredPod.Volumes) {
		return false
	}
	for i := range desiredPod.Volumes {
		existingVolume := &existingPod.Volumes[i]
		desiredVolume := &desiredPod.Volumes[i]
		if existingVolume.Name != desiredVolume.Name || !equality.Semantic.DeepEqual(existingVolume.VolumeSource, desiredVolume.VolumeSource) {
			return false
		}
	}
	return true
}

func containerMatches(existing, desired *corev1.Container) bool {
	if existing.Name != desired.Name || existing.Image != desired.Image {
		return false
	}
	if !slices.Equal(existing.Command, desired.Command) || !slices.Equal(existing.Args, desired.Args) {
		return false
	}
	if existing.WorkingDir != desired.WorkingDir {
		return false
	}
	return equality.Semantic.DeepEqual(existing.Env, desired.Env) &&
		equality.Semantic.DeepEqual(existing.EnvFrom, desired.EnvFrom) &&
		equality.Semantic.DeepEqual(existing.VolumeMounts, desired.VolumeMounts) &&
		equality.Semantic.DeepEqual(existing.Ports, desired.Ports) &&
		equality.Semantic.DeepEqual(existing.Resources, desired.Resources) &&
		equality.Semantic.DeepEqual(existing.SecurityContext, desired.SecurityContext) &&
		equality.Semantic.DeepEqual(existing.Lifecycle, desired.Lifecycle) &&
		equality.Semantic.DeepEqual(existing.LivenessProbe, desired.LivenessProbe) &&
		equality.Semantic.DeepEqual(existing.ReadinessProbe, desired.ReadinessProbe) &&
		equality.Semantic.DeepEqual(existing.StartupProbe, desired.StartupProbe)
}

func (r *Reconciler) applyService(ctx context.Context, desired *corev1.Service) (*corev1.Service, error) {
	client := r.client.CoreV1().Services(desired.Namespace)
	var result *corev1.Service
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		existing, err := client.Get(ctx, desired.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			created, createErr := client.Create(ctx, desired.DeepCopy(), metav1.CreateOptions{FieldManager: r.opts.FieldManager})
			if createErr != nil {
				return fmt.Errorf("k8s: create service %q: %w", desired.Name, createErr)
			}
			result = created
			return nil
		}
		if err != nil {
			return fmt.Errorf("k8s: get service %q: %w", desired.Name, err)
		}
		if err := ensureManagedForWorkload("service", desired.Name, existing.Labels, desired.Labels); err != nil {
			return err
		}
		if serviceMatches(existing, desired) {
			result = existing
			return nil
		}
		updated := existing.DeepCopy()
		updated.Labels = mergeMaps(existing.Labels, desired.Labels)
		updated.Annotations = mergeMaps(existing.Annotations, desired.Annotations)
		updated.Spec.Type = desired.Spec.Type
		updated.Spec.Selector = maps.Clone(desired.Spec.Selector)
		updated.Spec.Ports = slices.Clone(desired.Spec.Ports)
		updatedResult, updateErr := client.Update(ctx, updated, metav1.UpdateOptions{FieldManager: r.opts.FieldManager})
		if updateErr != nil {
			return updateErr
		}
		result = updatedResult
		return nil
	})
	if err != nil {
		if apierrors.IsConflict(err) {
			return nil, fmt.Errorf("k8s: update service %q: %w", desired.Name, err)
		}
		return nil, fmt.Errorf("k8s: apply service %q: %w", desired.Name, err)
	}
	return result, nil
}

func serviceMatches(existing, desired *corev1.Service) bool {
	if !mapContains(existing.Labels, desired.Labels) || !mapContains(existing.Annotations, desired.Annotations) {
		return false
	}
	if existing.Spec.Type != desired.Spec.Type || !maps.Equal(existing.Spec.Selector, desired.Spec.Selector) {
		return false
	}
	return equality.Semantic.DeepEqual(existing.Spec.Ports, desired.Spec.Ports)
}

func (r *Reconciler) applyNetworkPolicy(ctx context.Context, desired *networkingv1.NetworkPolicy) (*networkingv1.NetworkPolicy, error) {
	client := r.client.NetworkingV1().NetworkPolicies(desired.Namespace)
	var result *networkingv1.NetworkPolicy
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		existing, err := client.Get(ctx, desired.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			created, createErr := client.Create(ctx, desired.DeepCopy(), metav1.CreateOptions{FieldManager: r.opts.FieldManager})
			if createErr != nil {
				return fmt.Errorf("k8s: create network policy %q: %w", desired.Name, createErr)
			}
			result = created
			return nil
		}
		if err != nil {
			return fmt.Errorf("k8s: get network policy %q: %w", desired.Name, err)
		}
		if err := ensureManagedForWorkload("network policy", desired.Name, existing.Labels, desired.Labels); err != nil {
			return err
		}
		if networkPolicyMatches(existing, desired) {
			result = existing
			return nil
		}
		updated := existing.DeepCopy()
		updated.Labels = mergeMaps(existing.Labels, desired.Labels)
		updated.Annotations = mergeMaps(existing.Annotations, desired.Annotations)
		updated.Spec = *desired.Spec.DeepCopy()
		updatedResult, updateErr := client.Update(ctx, updated, metav1.UpdateOptions{FieldManager: r.opts.FieldManager})
		if updateErr != nil {
			return updateErr
		}
		result = updatedResult
		return nil
	})
	if err != nil {
		if apierrors.IsConflict(err) {
			return nil, fmt.Errorf("k8s: update network policy %q: %w", desired.Name, err)
		}
		return nil, fmt.Errorf("k8s: apply network policy %q: %w", desired.Name, err)
	}
	return result, nil
}

func networkPolicyMatches(existing, desired *networkingv1.NetworkPolicy) bool {
	if !mapContains(existing.Labels, desired.Labels) || !mapContains(existing.Annotations, desired.Annotations) {
		return false
	}
	return equality.Semantic.DeepEqual(existing.Spec, desired.Spec)
}

func (r *Reconciler) applySecret(ctx context.Context, desired *corev1.Secret) (*corev1.Secret, error) {
	client := r.client.CoreV1().Secrets(desired.Namespace)
	var result *corev1.Secret
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		existing, err := client.Get(ctx, desired.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			created, createErr := client.Create(ctx, desired.DeepCopy(), metav1.CreateOptions{FieldManager: r.opts.FieldManager})
			if createErr != nil {
				return fmt.Errorf("k8s: create secret %q: %w", desired.Name, createErr)
			}
			result = created
			return nil
		}
		if err != nil {
			return fmt.Errorf("k8s: get secret %q: %w", desired.Name, err)
		}
		if err := ensureManagedForWorkload("secret", desired.Name, existing.Labels, desired.Labels); err != nil {
			return err
		}
		if secretMatches(existing, desired) {
			result = existing
			return nil
		}
		updated := existing.DeepCopy()
		updated.Labels = mergeMaps(existing.Labels, desired.Labels)
		updated.Annotations = mergeMaps(existing.Annotations, desired.Annotations)
		updated.Type = desired.Type
		if updated.Data != nil {
			delete(updated.Data, tokenSecretKey)
			if len(updated.Data) == 0 {
				updated.Data = nil
			}
		}
		updated.StringData = maps.Clone(desired.StringData)
		updatedResult, updateErr := client.Update(ctx, updated, metav1.UpdateOptions{FieldManager: r.opts.FieldManager})
		if updateErr != nil {
			return updateErr
		}
		result = updatedResult
		return nil
	})
	if err != nil {
		if apierrors.IsConflict(err) {
			return nil, fmt.Errorf("k8s: update secret %q: %w", desired.Name, err)
		}
		return nil, fmt.Errorf("k8s: apply secret %q: %w", desired.Name, err)
	}
	return result, nil
}

func secretMatches(existing, desired *corev1.Secret) bool {
	if !mapContains(existing.Labels, desired.Labels) || !mapContains(existing.Annotations, desired.Annotations) {
		return false
	}
	if existing.Type != desired.Type {
		return false
	}
	token, ok := desired.StringData[tokenSecretKey]
	if !ok {
		return false
	}
	if value, ok := existing.StringData[tokenSecretKey]; ok && value == token {
		return true
	}
	if value, ok := existing.Data[tokenSecretKey]; ok && string(value) == token {
		return true
	}
	return false
}

func (r *Reconciler) applyPVC(ctx context.Context, desired *corev1.PersistentVolumeClaim) (*corev1.PersistentVolumeClaim, error) {
	client := r.client.CoreV1().PersistentVolumeClaims(desired.Namespace)
	var result *corev1.PersistentVolumeClaim
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		existing, err := client.Get(ctx, desired.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			created, createErr := client.Create(ctx, desired.DeepCopy(), metav1.CreateOptions{FieldManager: r.opts.FieldManager})
			if createErr != nil {
				return fmt.Errorf("k8s: create pvc %q: %w", desired.Name, createErr)
			}
			result = created
			return nil
		}
		if err != nil {
			return fmt.Errorf("k8s: get pvc %q: %w", desired.Name, err)
		}
		if err := ensureManagedForWorkload("pvc", desired.Name, existing.Labels, desired.Labels); err != nil {
			return err
		}
		workload, volume := pvcIdentity(desired)
		desiredStorage, hasDesiredStorage := desired.Spec.Resources.Requests[corev1.ResourceStorage]
		if !hasDesiredStorage {
			return fmt.Errorf("k8s: pvc %q for workload %q volume %q: desired storage request is missing", desired.Name, workload, volume)
		}
		if err := validatePVCImmutability(existing, desired, workload, volume); err != nil {
			return err
		}
		existingStorage := existing.Spec.Resources.Requests[corev1.ResourceStorage]
		storageGrow := desiredStorage.Cmp(existingStorage) > 0
		metadataUpdate := !mapContains(existing.Labels, desired.Labels) ||
			!mapContains(existing.Annotations, desired.Annotations)
		if !metadataUpdate && !storageGrow {
			result = existing
			return nil
		}
		updated := existing.DeepCopy()
		updated.Labels = mergeMaps(existing.Labels, desired.Labels)
		updated.Annotations = mergeMaps(existing.Annotations, desired.Annotations)
		if updated.Annotations == nil {
			updated.Annotations = map[string]string{}
		}
		updated.Annotations[deletionProtectedAnnotation] = "true"
		if storageGrow {
			if updated.Spec.Resources.Requests == nil {
				updated.Spec.Resources.Requests = corev1.ResourceList{}
			}
			updated.Spec.Resources.Requests[corev1.ResourceStorage] = desiredStorage
		}
		updatedResult, updateErr := client.Update(ctx, updated, metav1.UpdateOptions{FieldManager: r.opts.FieldManager})
		if updateErr != nil {
			return updateErr
		}
		result = updatedResult
		return nil
	})
	if err != nil {
		if apierrors.IsConflict(err) {
			return nil, fmt.Errorf("k8s: update pvc %q: %w", desired.Name, err)
		}
		return nil, fmt.Errorf("k8s: apply pvc %q: %w", desired.Name, err)
	}
	return result, nil
}

func pvcIdentity(desired *corev1.PersistentVolumeClaim) (workload, volume string) {
	workload = desired.Labels[workloadLabel]
	volume = desired.Labels[volumeLabel]
	if volume == "" {
		volume = desired.Name
	}
	return workload, volume
}

func validatePVCImmutability(existing, desired *corev1.PersistentVolumeClaim, workload, volume string) error {
	existingClass := ""
	if existing.Spec.StorageClassName != nil {
		existingClass = *existing.Spec.StorageClassName
	}
	desiredClass := ""
	if desired.Spec.StorageClassName != nil {
		desiredClass = *desired.Spec.StorageClassName
	}
	if existingClass != desiredClass {
		return fmt.Errorf(
			"k8s: pvc %q for workload %q volume %q: storage class is immutable (existing %q, desired %q)",
			existing.Name, workload, volume, existingClass, desiredClass,
		)
	}
	if !accessModesEqual(existing.Spec.AccessModes, desired.Spec.AccessModes) {
		return fmt.Errorf(
			"k8s: pvc %q for workload %q volume %q: access modes are immutable (existing %v, desired %v)",
			existing.Name, workload, volume, existing.Spec.AccessModes, desired.Spec.AccessModes,
		)
	}
	existingStorage := existing.Spec.Resources.Requests[corev1.ResourceStorage]
	desiredStorage := desired.Spec.Resources.Requests[corev1.ResourceStorage]
	if desiredStorage.Cmp(existingStorage) < 0 {
		return fmt.Errorf(
			"k8s: pvc %q for workload %q volume %q: cannot shrink storage request from %s to %s",
			existing.Name, workload, volume, existingStorage.String(), desiredStorage.String(),
		)
	}
	return nil
}

func accessModesEqual(existing, desired []corev1.PersistentVolumeAccessMode) bool {
	if len(existing) != len(desired) {
		return false
	}
	a := slices.Clone(existing)
	b := slices.Clone(desired)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

func (r *Reconciler) prune(ctx context.Context, namespace string, desired desiredResources) error {
	selector := managedByLabel + "=" + managedByValue + "," + workloadLabel
	var pruneErrs []error
	deployments, err := r.client.AppsV1().Deployments(namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		pruneErrs = append(pruneErrs, fmt.Errorf("k8s: list deployments: %w", err))
	} else {
		for i := range deployments.Items {
			deployment := &deployments.Items[i]
			if !isManaged(deployment.Labels) {
				continue
			}
			if _, ok := desired.deployments[deployment.Name]; ok {
				continue
			}
			if err := r.client.AppsV1().Deployments(namespace).Delete(ctx, deployment.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
				pruneErrs = append(pruneErrs, fmt.Errorf("k8s: delete stale deployment %q: %w", deployment.Name, err))
			}
		}
	}
	services, err := r.client.CoreV1().Services(namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		pruneErrs = append(pruneErrs, fmt.Errorf("k8s: list services: %w", err))
	} else {
		for i := range services.Items {
			service := &services.Items[i]
			if !isManaged(service.Labels) {
				continue
			}
			if _, ok := desired.services[service.Name]; ok {
				continue
			}
			if err := r.client.CoreV1().Services(namespace).Delete(ctx, service.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
				pruneErrs = append(pruneErrs, fmt.Errorf("k8s: delete stale service %q: %w", service.Name, err))
			}
		}
	}
	secrets, err := r.client.CoreV1().Secrets(namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		pruneErrs = append(pruneErrs, fmt.Errorf("k8s: list secrets: %w", err))
	} else {
		for i := range secrets.Items {
			secret := &secrets.Items[i]
			if !isManaged(secret.Labels) {
				continue
			}
			if _, ok := desired.secrets[secret.Name]; ok {
				continue
			}
			if err := r.client.CoreV1().Secrets(namespace).Delete(ctx, secret.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
				pruneErrs = append(pruneErrs, fmt.Errorf("k8s: delete stale secret %q: %w", secret.Name, err))
			}
		}
	}
	pvcs, err := r.client.CoreV1().PersistentVolumeClaims(namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		pruneErrs = append(pruneErrs, fmt.Errorf("k8s: list persistent volume claims: %w", err))
	} else {
		for i := range pvcs.Items {
			pvc := &pvcs.Items[i]
			if !isManaged(pvc.Labels) {
				continue
			}
			if _, ok := desired.pvcs[pvc.Name]; ok {
				continue
			}
			if pvc.Annotations[deletionProtectedAnnotation] == "true" {
				continue
			}
			if err := r.client.CoreV1().PersistentVolumeClaims(namespace).Delete(ctx, pvc.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
				pruneErrs = append(pruneErrs, fmt.Errorf("k8s: delete stale pvc %q: %w", pvc.Name, err))
			}
		}
	}
	policies, err := r.client.NetworkingV1().NetworkPolicies(namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		pruneErrs = append(pruneErrs, fmt.Errorf("k8s: list network policies: %w", err))
	} else {
		for i := range policies.Items {
			policy := &policies.Items[i]
			if !isManaged(policy.Labels) {
				continue
			}
			if _, ok := desired.networkPolicies[policy.Name]; ok {
				continue
			}
			if err := r.client.NetworkingV1().NetworkPolicies(namespace).Delete(ctx, policy.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
				pruneErrs = append(pruneErrs, fmt.Errorf("k8s: delete stale network policy %q: %w", policy.Name, err))
			}
		}
	}
	return errors.Join(pruneErrs...)
}

func isManaged(labels map[string]string) bool {
	return labels[managedByLabel] == managedByValue && labels[workloadLabel] != ""
}

func mapContains(actual, desired map[string]string) bool {
	for key, value := range desired {
		if actual[key] != value {
			return false
		}
	}
	return true
}

func mergeMaps(base, overlay map[string]string) map[string]string {
	if len(base) == 0 && len(overlay) == 0 {
		return nil
	}
	merged := make(map[string]string, len(base)+len(overlay))
	maps.Copy(merged, base)
	maps.Copy(merged, overlay)
	return merged
}
