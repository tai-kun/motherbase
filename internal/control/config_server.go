package control

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"connectrpc.com/connect"
	"k8s.io/client-go/kubernetes"

	motherbasev1 "github.com/tai-kun/motherbase/gen/go/motherbase/v1"
	"github.com/tai-kun/motherbase/gen/go/motherbase/v1/motherbasev1connect"
	"github.com/tai-kun/motherbase/internal/configspec"
	"github.com/tai-kun/motherbase/internal/gateway"
	"github.com/tai-kun/motherbase/internal/mesh"
	"github.com/tai-kun/motherbase/internal/principal"
	"github.com/tai-kun/motherbase/internal/runtime/k8s"
	"github.com/tai-kun/motherbase/internal/store"
)

const (
	missingArtifactMessage = "no active artifact; upload an artifact and push configuration with artifact_digests"
	resourceCleanupTimeout = 10 * time.Second
)

var (
	_ motherbasev1connect.ConfigServiceHandler   = (*Server)(nil)
	_ motherbasev1connect.WorkloadServiceHandler = (*Server)(nil)
	_ motherbasev1connect.ArtifactServiceHandler = (*Server)(nil)
	_ motherbasev1connect.SecretServiceHandler   = (*Server)(nil)
	_ motherbasev1connect.HostServiceHandler     = (*Server)(nil)
)

type workloadReconciler interface {
	Reconcile(ctx context.Context, spec *configspec.Spec, active map[string]k8s.ActiveArtifact) ([]k8s.WorkloadStatus, error)
}

type workloadObserver interface {
	Observe(ctx context.Context, spec *configspec.Spec) ([]k8s.WorkloadStatus, error)
}

type noopReconciler struct {
	namespace string
}

func (n *noopReconciler) Reconcile(_ context.Context, spec *configspec.Spec, active map[string]k8s.ActiveArtifact) ([]k8s.WorkloadStatus, error) {
	if spec == nil {
		return nil, nil
	}
	statuses := make([]k8s.WorkloadStatus, 0, len(spec.Workloads))
	for _, name := range sortedWorkloadNames(spec.Workloads) {
		workload := spec.Workloads[name]
		if !isPodOrOCI(workload.Runtime) {
			continue
		}
		if workload.Runtime != "oci-pod" && active[name].Digest == "" {
			continue
		}
		statuses = append(statuses, k8s.WorkloadStatus{
			Name:            name,
			Status:          "pending",
			Message:         "kubernetes reconciler is not configured",
			Endpoint:        k8s.ServiceURL(name, n.namespace),
			DesiredReplicas: workloadDesiredReplicas(&workload),
		})
	}
	return statuses, nil
}

type k8sReconciler struct {
	client         kubernetes.Interface
	base           k8s.ReconcilerOptions
	internalSecret string
}

func (k *k8sReconciler) Reconcile(ctx context.Context, spec *configspec.Spec, active map[string]k8s.ActiveArtifact) ([]k8s.WorkloadStatus, error) {
	opts := k.base
	tokens := make(map[string]string)
	if spec != nil {
		for name := range spec.Workloads {
			workload := spec.Workloads[name]
			if isPodOrOCI(workload.Runtime) {
				tokens[name] = WorkloadBootstrapToken(k.internalSecret, name)
			}
		}
	}
	opts.WorkloadTokens = tokens
	reconciler := k8s.NewReconciler(k.client, opts)
	return reconciler.Reconcile(ctx, spec, active)
}

func (k *k8sReconciler) Observe(ctx context.Context, spec *configspec.Spec) ([]k8s.WorkloadStatus, error) {
	reconciler := k8s.NewReconciler(k.client, k.base)
	observer, ok := any(reconciler).(workloadObserver)
	if !ok {
		return nil, errors.New("k8s reconciler does not support observation")
	}
	return observer.Observe(ctx, spec)
}

func (s *Server) authorize(ctx context.Context, resource, action string) error {
	p, ok := principal.FromContext(ctx)
	if !ok || !p.IsAuthenticated() {
		return connect.NewError(connect.CodeUnauthenticated, principal.ErrUnauthenticated)
	}
	if err := principal.Authorize(p, s.authorizer, resource, action); err != nil {
		if errors.Is(err, principal.ErrUnauthenticated) {
			return connect.NewError(connect.CodeUnauthenticated, err)
		}
		if errors.Is(err, principal.ErrForbidden) {
			return connect.NewError(connect.CodePermissionDenied, fmt.Errorf("%w: %s on %s", principal.ErrForbidden, action, resource))
		}
		return connect.NewError(connect.CodeInternal, err)
	}
	return nil
}

func gatewaySecurity(spec *configspec.Spec) gateway.SecuritySettings {
	return gateway.SecuritySettings{
		CORS:      spec.Gateway.CORS,
		Headers:   spec.Gateway.SecurityHeaders,
		RateLimit: spec.Gateway.RateLimit,
	}
}

func isPodOrOCI(runtime string) bool {
	switch runtime {
	case "go-pod", "js-pod", "oci-pod":
		return true
	default:
		return false
	}
}

func isIsolate(runtime string) bool {
	switch runtime {
	case "js-isolate", "wasm-isolate":
		return true
	default:
		return false
	}
}

func sortedWorkloadNames(workloads map[string]configspec.WorkloadSpec) []string {
	names := make([]string, 0, len(workloads))
	for name := range workloads {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func sortedMapKeys[T any](m map[string]T) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func firstHTTPRoute(workload *configspec.WorkloadSpec) string {
	for i := range workload.Triggers {
		trigger := workload.Triggers[i]
		if trigger.Type == "http" && trigger.Route != "" {
			return trigger.Route
		}
	}
	return ""
}

func workloadDesiredReplicas(workload *configspec.WorkloadSpec) int32 {
	if isIsolate(workload.Runtime) {
		return 0
	}
	if workload.Replicas <= 0 {
		return 1
	}
	if int64(workload.Replicas) > math.MaxInt32 {
		return math.MaxInt32
	}
	return int32(workload.Replicas) //nolint:gosec // bounded by the math.MaxInt32 check above
}

func truncateMessage(message string, maxBytes int) string {
	if len(message) <= maxBytes {
		return message
	}
	return message[:maxBytes]
}

func formatTimestamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func configRevisionProto(revision *store.ConfigRevision) *motherbasev1.ConfigRevision {
	return &motherbasev1.ConfigRevision{
		Revision:  revision.Revision,
		Yaml:      revision.YAML,
		UpdatedAt: formatTimestamp(revision.UpdatedAt),
		Message:   revision.Message,
		Etag:      revision.ETag,
	}
}

func validationErrorStrings(err error) []string {
	if err == nil {
		return nil
	}
	text := err.Error()
	if strings.TrimSpace(text) == "" {
		return []string{"invalid configuration"}
	}
	return strings.Split(text, "\n")
}

func toProtoChanges(changes []configspec.Change) []*motherbasev1.ConfigChange {
	if len(changes) == 0 {
		return nil
	}
	out := make([]*motherbasev1.ConfigChange, 0, len(changes))
	for i := range changes {
		change := changes[i]
		kind := change.Kind
		switch kind {
		case configspec.ChangeKindAdded:
			kind = "add"
		case configspec.ChangeKindRemoved:
			kind = "remove"
		case configspec.ChangeKindChanged:
			kind = "change"
		}
		out = append(out, &motherbasev1.ConfigChange{
			Kind:    kind,
			Path:    change.Path,
			Summary: change.Summary,
			Before:  change.Before,
			After:   change.After,
		})
	}
	return out
}

// GetConfig returns the current configuration revision.
func (s *Server) GetConfig(ctx context.Context, _ *connect.Request[motherbasev1.GetConfigRequest]) (*connect.Response[motherbasev1.GetConfigResponse], error) {
	if err := s.authorize(ctx, "config", principal.ActionRead); err != nil {
		return nil, err
	}
	snap := s.currentState()
	if snap == nil {
		return nil, connect.NewError(connect.CodeInternal, errors.New("control: configuration is not loaded"))
	}
	return connect.NewResponse(&motherbasev1.GetConfigResponse{Config: configRevisionProto(&snap.revision)}), nil
}

// DiffConfig compares a proposed configuration with the current one.
func (s *Server) DiffConfig(ctx context.Context, req *connect.Request[motherbasev1.DiffConfigRequest]) (*connect.Response[motherbasev1.DiffConfigResponse], error) {
	if err := s.authorize(ctx, "config", principal.ActionRead); err != nil {
		return nil, err
	}
	if req == nil || req.Msg == nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("request is required"))
	}
	newSpec, err := configspec.Parse([]byte(req.Msg.GetYaml()))
	if err != nil {
		return connect.NewResponse(&motherbasev1.DiffConfigResponse{
			Valid:  false,
			Errors: validationErrorStrings(err),
		}), nil
	}
	snap := s.currentState()
	if snap == nil {
		return nil, connect.NewError(connect.CodeInternal, errors.New("control: configuration is not loaded"))
	}
	if transitionErrs := configspec.ValidateTransition(snap.spec, newSpec, false); len(transitionErrs) > 0 {
		return connect.NewResponse(&motherbasev1.DiffConfigResponse{
			Valid:  false,
			Errors: validationErrorStrings(fmt.Errorf("config transition rejected:\n%w", transitionErrs)),
		}), nil
	}
	if _, authzErr := mesh.NewAuthorizer(newSpec); authzErr != nil {
		return connect.NewResponse(&motherbasev1.DiffConfigResponse{
			Valid:  false,
			Errors: []string{fmt.Sprintf("compile configuration authorization: %v", authzErr)},
		}), nil
	}
	probe, gatewayErr := gateway.New(gateway.Options{})
	if gatewayErr != nil {
		return nil, connect.NewError(connect.CodeInternal, gatewayErr)
	}
	if securityErr := probe.UpdateSecurity(gatewaySecurity(newSpec)); securityErr != nil {
		return connect.NewResponse(&motherbasev1.DiffConfigResponse{
			Valid:  false,
			Errors: []string{fmt.Sprintf("gateway security: %v", securityErr)},
		}), nil
	}
	diff := configspec.Diff(snap.spec, newSpec)
	return connect.NewResponse(&motherbasev1.DiffConfigResponse{
		Valid:   true,
		Changes: toProtoChanges(diff.Changes),
		Diff:    diff.Text,
	}), nil
}

// GetSchema returns the configuration JSON Schema.
func (s *Server) GetSchema(ctx context.Context, _ *connect.Request[motherbasev1.GetSchemaRequest]) (*connect.Response[motherbasev1.GetSchemaResponse], error) {
	if err := s.authorize(ctx, "config", principal.ActionRead); err != nil {
		return nil, err
	}
	schema, err := configspec.GenerateSchema()
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	return connect.NewResponse(&motherbasev1.GetSchemaResponse{SchemaJson: string(schema)}), nil
}

func activeMapsEqual(a, b map[string]k8s.ActiveArtifact) bool {
	if len(a) != len(b) {
		return false
	}
	for name, artifact := range a {
		other, ok := b[name]
		if !ok || other != artifact {
			return false
		}
	}
	return true
}

func (s *Server) requireAdmin(ctx context.Context) error {
	p, ok := principal.FromContext(ctx)
	if !ok || !p.IsAuthenticated() {
		return connect.NewError(connect.CodeUnauthenticated, principal.ErrUnauthenticated)
	}
	if !p.IsAdmin() {
		return connect.NewError(connect.CodePermissionDenied, fmt.Errorf("%w: admin role required", principal.ErrForbidden))
	}
	return nil
}

func sensitiveConfigPath(path string) bool {
	parts := strings.Split(path, ".")
	if len(parts) == 0 {
		return false
	}
	switch parts[0] {
	case "auth":
		return true
	case "gateway":
		if len(parts) < 2 {
			return false
		}
		switch parts[1] {
		case "tls", "cors", "security_headers", "rate_limit", "admin_host":
			return true
		}
	case "workloads":
		if len(parts) < 3 {
			return false
		}
		switch parts[2] {
		case "secrets", "bindings", "allow_requests_from", "visibility", "egress":
			return true
		}
	case "databases":
		if len(parts) == 2 {
			return true
		}
		if len(parts) >= 3 && parts[2] == "deletion_protection" {
			return true
		}
	}
	return false
}

func workloadHasSecrets(workload *configspec.WorkloadSpec) bool {
	return workload != nil && len(workload.Secrets) > 0
}

func workloadEntryHasSensitiveFields(workload *configspec.WorkloadSpec) bool {
	if workload == nil {
		return false
	}
	if len(workload.Secrets) > 0 || len(workload.Bindings) > 0 || len(workload.AllowRequestsFrom) > 0 {
		return true
	}
	return workload.Egress.Mode != "" && workload.Egress.Mode != configspec.EgressModeDeny || len(workload.Egress.Allowed) > 0
}

func sensitiveConfigChange(oldSpec, newSpec *configspec.Spec, changes []configspec.Change) bool {
	for _, change := range changes {
		if sensitiveConfigPath(change.Path) {
			return true
		}
		parts := strings.Split(change.Path, ".")
		if len(parts) >= 2 && parts[0] == "workloads" {
			name := parts[1]
			var oldWorkload, newWorkload *configspec.WorkloadSpec
			if oldSpec != nil {
				if workload, ok := oldSpec.Workloads[name]; ok {
					oldWorkload = &workload
				}
			}
			if newSpec != nil {
				if workload, ok := newSpec.Workloads[name]; ok {
					newWorkload = &workload
				}
			}
			if len(parts) == 2 && (workloadEntryHasSensitiveFields(oldWorkload) || workloadEntryHasSensitiveFields(newWorkload)) {
				return true
			}
			if len(parts) >= 3 && parts[2] == "artifact" &&
				(workloadHasSecrets(oldWorkload) || workloadHasSecrets(newWorkload)) {
				return true
			}
		}
	}
	return false
}

func (s *Server) authorizeSecretWorkloadArtifactChange(ctx context.Context, snap *snapshot, newSpec *configspec.Spec, desiredActive map[string]k8s.ActiveArtifact) error {
	names := make(map[string]struct{})
	for name, desired := range desiredActive {
		if snap.active[name] != desired {
			names[name] = struct{}{}
		}
	}
	for name, current := range snap.active {
		if desired, ok := desiredActive[name]; !ok || desired != current {
			names[name] = struct{}{}
		}
	}
	for name := range names {
		if oldWorkload, ok := snap.spec.Workloads[name]; ok && workloadHasSecrets(&oldWorkload) {
			return s.requireAdmin(ctx)
		}
		if newWorkload, ok := newSpec.Workloads[name]; ok && workloadHasSecrets(&newWorkload) {
			return s.requireAdmin(ctx)
		}
	}
	return nil
}

func activeRefsFor(spec *configspec.Spec, active map[string]k8s.ActiveArtifact) map[string]store.ActiveRef {
	refs := make(map[string]store.ActiveRef, len(spec.Workloads))
	for name := range spec.Workloads {
		artifact := active[name]
		refs[name] = store.ActiveRef{
			Digest:     artifact.Digest,
			Generation: artifact.Generation,
		}
	}
	return refs
}

func (s *Server) cleanupRemovedDataResources(ctx context.Context, oldSpec, newSpec *configspec.Spec) error {
	if oldSpec == nil || newSpec == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var errs []error
	if s.kvService != nil {
		for _, namespace := range sortedMapKeys(oldSpec.KeyValues) {
			if _, exists := newSpec.KeyValues[namespace]; exists {
				continue
			}
			purgeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), resourceCleanupTimeout)
			purgeErr := s.kvService.PurgeNamespace(purgeCtx, namespace)
			cancel()
			if purgeErr != nil {
				errs = append(errs, fmt.Errorf("purge kv namespace %q: %w", namespace, purgeErr))
			}
		}
	}
	if s.sqliteService != nil {
		declared := make(map[string]bool, len(newSpec.Databases))
		for name := range newSpec.Databases {
			declared[name] = true
		}
		if evictErr := s.sqliteService.EvictRemovedDatabases(declared); evictErr != nil {
			errs = append(errs, fmt.Errorf("evict removed sqlite databases: %w", evictErr))
		}
	}
	if s.s3Service != nil {
		for _, bucket := range sortedMapKeys(oldSpec.Buckets) {
			if _, exists := newSpec.Buckets[bucket]; exists {
				continue
			}
			if purgeErr := s.purgeS3BucketWithDebt(ctx, bucket); purgeErr != nil {
				errs = append(errs, purgeErr)
			}
		}
	}
	return errors.Join(errs...)
}

func (s *Server) purgeS3BucketWithDebt(ctx context.Context, bucket string) error {
	debtCtx, cancelDebt := context.WithTimeout(context.WithoutCancel(ctx), resourceCleanupTimeout)
	recordErr := s.store.RecordS3PurgeDebt(debtCtx, bucket)
	cancelDebt()
	if recordErr != nil {
		return fmt.Errorf("record s3 purge debt for bucket %q: %w", bucket, recordErr)
	}
	purgeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), resourceCleanupTimeout)
	purgeErr := s.s3Service.PurgeBucket(purgeCtx, bucket)
	cancel()
	if purgeErr != nil {
		return fmt.Errorf("purge s3 bucket %q: %w", bucket, purgeErr)
	}
	clearCtx, cancelClear := context.WithTimeout(context.WithoutCancel(ctx), resourceCleanupTimeout)
	clearErr := s.store.DeleteS3PurgeDebt(clearCtx, bucket)
	cancelClear()
	if clearErr != nil {
		return fmt.Errorf("clear s3 purge debt for bucket %q: %w", bucket, clearErr)
	}
	return nil
}

func (s *Server) reconcileS3BucketStorage(ctx context.Context) error {
	if s.store == nil || s.s3Service == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	spec := s.currentSpec()
	declared := make(map[string]struct{}, len(spec.Buckets))
	for bucket := range spec.Buckets {
		declared[bucket] = struct{}{}
	}
	listCtx, cancelList := context.WithTimeout(context.WithoutCancel(ctx), resourceCleanupTimeout)
	stored, err := s.s3Service.StoredBuckets(listCtx)
	cancelList()
	if err != nil {
		return fmt.Errorf("list stored s3 buckets: %w", err)
	}
	var errs []error
	for _, bucket := range stored {
		if _, exists := declared[bucket]; exists {
			continue
		}
		if purgeErr := s.purgeS3BucketWithDebt(ctx, bucket); purgeErr != nil {
			errs = append(errs, fmt.Errorf("reconcile s3 bucket storage: %w", purgeErr))
		}
	}
	return errors.Join(errs...)
}

func (s *Server) retryS3PurgeDebts(ctx context.Context) error {
	if s.store == nil || s.s3Service == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	listCtx, cancelList := context.WithTimeout(context.WithoutCancel(ctx), resourceCleanupTimeout)
	debts, err := s.store.ListS3PurgeDebts(listCtx)
	cancelList()
	if err != nil {
		return fmt.Errorf("list s3 purge debts: %w", err)
	}
	var errs []error
	for _, bucket := range debts {
		purgeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), resourceCleanupTimeout)
		purgeErr := s.s3Service.PurgeBucket(purgeCtx, bucket)
		cancel()
		if purgeErr != nil {
			errs = append(errs, fmt.Errorf("s3 bucket %q purge failure is unresolved: %w", bucket, purgeErr))
			continue
		}
		clearCtx, cancelClear := context.WithTimeout(context.WithoutCancel(ctx), resourceCleanupTimeout)
		clearErr := s.store.DeleteS3PurgeDebt(clearCtx, bucket)
		cancelClear()
		if clearErr != nil {
			errs = append(errs, fmt.Errorf("clear s3 purge debt for bucket %q: %w", bucket, clearErr))
		}
	}
	return errors.Join(errs...)
}

type configPushResult struct {
	snap          *snapshot
	diff          configspec.DiffResult
	specChanged   bool
	activeChanged bool
	saved         store.ConfigRevision
	noChange      bool
}

// PushConfig validates and applies a configuration revision and artifact
// activations.
func (s *Server) PushConfig(ctx context.Context, req *connect.Request[motherbasev1.PushConfigRequest]) (*connect.Response[motherbasev1.PushConfigResponse], error) {
	if err := s.authorize(ctx, "config", principal.ActionWrite); err != nil {
		return nil, err
	}
	if req == nil || req.Msg == nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("request is required"))
	}
	msg := req.Msg
	if msg.BaseRevision < 0 {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("base_revision must not be negative"))
	}
	newSpec, err := configspec.Parse([]byte(msg.GetYaml()))
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("config: %w", err))
	}
	canonicalBytes, err := configspec.EncodeYAML(newSpec)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	newCanonicalYAML := string(canonicalBytes)

	var result configPushResult
	if err := s.applyConfigPush(ctx, msg, newSpec, newCanonicalYAML, &result); err != nil {
		return nil, err
	}
	if result.noChange {
		if reconcileErr := s.reconcileWithTimeout(ctx); reconcileErr != nil {
			s.logger.Error("reconciliation after no-change configuration push failed", "revision", result.snap.revision.Revision, "error", reconcileErr)
			return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("configuration revision %d is unchanged, but reconciliation failed: %w", result.snap.revision.Revision, reconcileErr))
		}
		return connect.NewResponse(&motherbasev1.PushConfigResponse{
			Config:  configRevisionProto(&result.snap.revision),
			Changed: false,
		}), nil
	}
	if reconcileErr := s.reconcileWithTimeout(ctx); reconcileErr != nil {
		s.logger.Error("reconciliation after configuration push failed", "revision", result.saved.Revision, "error", reconcileErr)
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("configuration revision %d was saved and activated, but reconciliation failed: %w", result.saved.Revision, reconcileErr))
	}
	return connect.NewResponse(&motherbasev1.PushConfigResponse{
		Config:  configRevisionProto(&result.saved),
		Changed: true,
		Changes: toProtoChanges(result.diff.Changes),
		Diff:    result.diff.Text,
	}), nil
}

func lockContextError(err error) error {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return connect.NewError(connect.CodeDeadlineExceeded, err)
	case errors.Is(err, context.Canceled):
		return connect.NewError(connect.CodeCanceled, err)
	default:
		return connect.NewError(connect.CodeInternal, err)
	}
}

func (s *Server) applyConfigPush(ctx context.Context, msg *motherbasev1.PushConfigRequest, newSpec *configspec.Spec, newCanonicalYAML string, result *configPushResult) error {
	ctx, handle, err := s.configMu.Lock(ctx)
	if err != nil {
		return lockContextError(err)
	}
	defer handle.ReleaseOnce()

	snap := s.currentState()
	if snap == nil {
		return connect.NewError(connect.CodeInternal, errors.New("control: configuration is not loaded"))
	}
	result.snap = snap
	if retryErr := s.retryS3PurgeDebts(ctx); retryErr != nil {
		return connect.NewError(connect.CodeInternal, fmt.Errorf("configuration push rejected: %w", retryErr))
	}
	diff := configspec.Diff(snap.spec, newSpec)
	result.diff = diff
	if sensitiveConfigChange(snap.spec, newSpec, diff.Changes) {
		if adminErr := s.requireAdmin(ctx); adminErr != nil {
			return adminErr
		}
	}
	if msg.GetForceDeleteProtected() {
		if adminErr := s.requireAdmin(ctx); adminErr != nil {
			return adminErr
		}
	}
	if msg.BaseRevision > 0 && msg.BaseRevision != snap.revision.Revision && !msg.Force {
		return connect.NewError(connect.CodeAborted, fmt.Errorf("config revision conflict: current revision is %d", snap.revision.Revision))
	}
	if transitionErrs := configspec.ValidateTransition(snap.spec, newSpec, msg.GetForceDeleteProtected()); len(transitionErrs) > 0 {
		return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("config transition rejected:\n%w", transitionErrs))
	}
	specChanged := newCanonicalYAML != snap.canonicalYAML

	artifactUpdates := make(map[string]store.Artifact, len(msg.ArtifactDigests))
	for _, workloadName := range sortedMapKeys(msg.ArtifactDigests) {
		digest := strings.TrimSpace(msg.ArtifactDigests[workloadName])
		if workloadName == "" || digest == "" {
			return connect.NewError(connect.CodeInvalidArgument, errors.New("artifact_digests entries require a workload name and digest"))
		}
		workload, exists := newSpec.Workloads[workloadName]
		if !exists {
			return connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("artifact_digests references unknown workload %q", workloadName))
		}
		if workload.Runtime == "oci-pod" {
			return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("oci-pod workload %q does not use artifacts", workloadName))
		}
		artifact, artifactErr := s.store.ArtifactByDigest(ctx, workloadName, digest)
		if errors.Is(artifactErr, store.ErrNotFound) {
			return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("artifact %s not found for workload %q", digest, workloadName))
		}
		if artifactErr != nil {
			return connect.NewError(connect.CodeInternal, fmt.Errorf("load artifact for workload %q: %w", workloadName, artifactErr))
		}
		if verifyErr := s.artifactStore.VerifyArtifact(artifact); verifyErr != nil {
			return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("artifact %s for workload %q is unavailable: %w", digest, workloadName, verifyErr))
		}
		artifactUpdates[workloadName] = artifact
	}

	desiredActive := make(map[string]k8s.ActiveArtifact, len(newSpec.Workloads))
	for name := range newSpec.Workloads {
		workload := newSpec.Workloads[name]
		if workload.Runtime == "oci-pod" {
			continue
		}
		if artifact, ok := artifactUpdates[name]; ok {
			desiredActive[name] = k8s.ActiveArtifact{
				Digest:     artifact.Digest,
				Generation: artifact.Generation,
			}
			continue
		}
		oldWorkload, previouslyConfigured := snap.spec.Workloads[name]
		if !previouslyConfigured || oldWorkload.Artifact != workload.Artifact {
			continue
		}
		current, ok := snap.active[name]
		if !ok || current.Digest == "" {
			continue
		}
		preserved, preserveErr := s.store.ArtifactByDigest(ctx, name, current.Digest)
		if errors.Is(preserveErr, store.ErrNotFound) {
			continue
		}
		if preserveErr != nil {
			return connect.NewError(connect.CodeInternal, fmt.Errorf("load active artifact for workload %q: %w", name, preserveErr))
		}
		if verifyErr := s.artifactStore.VerifyArtifact(preserved); verifyErr != nil {
			return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("active artifact for workload %q is unavailable: %w", name, verifyErr))
		}
		desiredActive[name] = k8s.ActiveArtifact{
			Digest:     preserved.Digest,
			Generation: preserved.Generation,
		}
	}

	activeChanged := !activeMapsEqual(snap.active, desiredActive)
	if activeChanged {
		if adminErr := s.authorizeSecretWorkloadArtifactChange(ctx, snap, newSpec, desiredActive); adminErr != nil {
			return adminErr
		}
	}
	result.specChanged = specChanged
	result.activeChanged = activeChanged
	if !specChanged && !activeChanged {
		s.logger.Debug("configuration push had no changes", "revision", snap.revision.Revision)
		result.noChange = true
		return nil
	}

	if specChanged {
		if _, authzErr := mesh.NewAuthorizer(newSpec); authzErr != nil {
			return connect.NewError(connect.CodeInternal, fmt.Errorf("compile configuration authorization: %w", authzErr))
		}
		probe, gatewayErr := gateway.New(gateway.Options{})
		if gatewayErr != nil {
			return connect.NewError(connect.CodeInternal, gatewayErr)
		}
		if securityErr := probe.UpdateSecurity(gatewaySecurity(newSpec)); securityErr != nil {
			return connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("gateway security: %w", securityErr))
		}
	}

	activeRefs := activeRefsFor(newSpec, desiredActive)
	saved, saveErr := s.store.SaveConfigAndActivate(ctx, newCanonicalYAML, msg.GetMessage(), activeRefs, true)
	if saveErr != nil {
		switch {
		case errors.Is(saveErr, store.ErrConflict):
			return connect.NewError(connect.CodeAborted, fmt.Errorf("save configuration: %w", saveErr))
		case errors.Is(saveErr, store.ErrInvalid):
			return connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("save configuration: %w", saveErr))
		case errors.Is(saveErr, context.Canceled):
			return connect.NewError(connect.CodeCanceled, fmt.Errorf("save configuration: %w", saveErr))
		case errors.Is(saveErr, context.DeadlineExceeded):
			return connect.NewError(connect.CodeDeadlineExceeded, fmt.Errorf("save configuration: %w", saveErr))
		default:
			return connect.NewError(connect.CodeInternal, fmt.Errorf("save configuration: %w", saveErr))
		}
	}

	var postCommitErrs []error
	if snap.spec.Auth.Mode != newSpec.Auth.Mode {
		if purgeErr := s.store.DeleteAllSessions(ctx); purgeErr != nil {
			s.logger.Error("purge sessions after auth mode switch failed", "revision", saved.Revision, "error", purgeErr)
			postCommitErrs = append(postCommitErrs, fmt.Errorf("purge sessions: %w", purgeErr))
		}
	}

	s.state.Store(&snapshot{
		spec:          newSpec,
		active:        desiredActive,
		revision:      saved,
		canonicalYAML: newCanonicalYAML,
	})
	s.updateTLSConfig(newSpec)
	if cleanupErr := s.cleanupRemovedDataResources(ctx, snap.spec, newSpec); cleanupErr != nil {
		s.logger.Error("cleanup removed data resources after configuration push failed", "revision", saved.Revision, "error", cleanupErr)
		postCommitErrs = append(postCommitErrs, fmt.Errorf("cleanup removed data resources: %w", cleanupErr))
	}
	if specChanged {
		if updateErr := s.authorizer.Update(newSpec); updateErr != nil {
			s.logger.Error("update authorizer failed", "revision", saved.Revision, "error", updateErr)
			postCommitErrs = append(postCommitErrs, fmt.Errorf("update authorization: %w", updateErr))
		}
		if securityErr := s.gateway.UpdateSecurity(gatewaySecurity(newSpec)); securityErr != nil {
			s.logger.Error("update gateway security failed", "revision", saved.Revision, "error", securityErr)
			postCommitErrs = append(postCommitErrs, fmt.Errorf("update gateway security: %w", securityErr))
		}
	}
	if len(postCommitErrs) > 0 {
		return connect.NewError(connect.CodeInternal, fmt.Errorf("configuration saved as revision %d but live update failed: %w", saved.Revision, errors.Join(postCommitErrs...)))
	}

	s.logger.Info("configuration pushed",
		"revision", saved.Revision,
		"spec_changed", specChanged,
		"artifact_changes", activeChanged,
	)
	result.saved = saved
	return nil
}

type resolvedWorkloadStatus struct {
	status   string
	message  string
	endpoint string
	desired  int32
	ready    int32
}

func resolvedPodStatus(workload *configspec.WorkloadSpec, result *k8s.WorkloadStatus) resolvedWorkloadStatus {
	endpoint := firstHTTPRoute(workload)
	resolved := resolvedWorkloadStatus{
		status:   "pending",
		endpoint: endpoint,
		desired:  workloadDesiredReplicas(workload),
	}
	if result == nil {
		return resolved
	}
	if result.Status != "" {
		resolved.status = result.Status
	}
	resolved.message = result.Message
	if endpoint == "" {
		resolved.endpoint = result.Endpoint
	}
	resolved.desired = result.DesiredReplicas
	resolved.ready = result.ReadyReplicas
	return resolved
}

func workloadUnsupportedMessage(name string, workload *configspec.WorkloadSpec) string {
	issues := configspec.UnsupportedWorkloadFeatures(name, workload)
	if len(issues) == 0 {
		return ""
	}
	return "unsupported in M1: " + strings.Join(issues, "; ")
}

func reconcilableSpec(spec *configspec.Spec) *configspec.Spec {
	if spec == nil {
		return nil
	}
	filtered := spec.Clone()
	for name := range filtered.Workloads {
		workload := filtered.Workloads[name]
		if workloadUnsupportedMessage(name, &workload) != "" {
			delete(filtered.Workloads, name)
		}
	}
	return filtered
}

func (s *Server) reconcileTimeout() time.Duration {
	if s != nil && s.opts.ReconcileTimeout > 0 {
		return s.opts.ReconcileTimeout
	}
	return defaultReconcileTimeout
}

func (s *Server) reconcileWithTimeout(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	lockCtx, handle, err := s.reconcileMu.Lock(ctx)
	if err != nil {
		return err
	}
	defer handle.ReleaseOnce()
	reconcileCtx, cancel := context.WithTimeout(lockCtx, s.reconcileTimeout())
	defer cancel()
	return s.reconcile(reconcileCtx)
}

func (s *Server) reconcile(ctx context.Context) error {
	snap := s.currentState()
	if snap == nil || snap.spec == nil {
		return errors.New("control: configuration is not loaded")
	}
	spec := snap.spec
	statuses := make(map[string]resolvedWorkloadStatus, len(spec.Workloads))

	for name := range spec.Workloads {
		workload := spec.Workloads[name]
		if message := workloadUnsupportedMessage(name, &workload); message != "" {
			statuses[name] = resolvedWorkloadStatus{
				status:   "unsupported",
				message:  message,
				endpoint: firstHTTPRoute(&workload),
				desired:  workloadDesiredReplicas(&workload),
			}
			continue
		}
		active := snap.active[name]
		switch {
		case isIsolate(workload.Runtime):
			if active.Digest != "" {
				statuses[name] = resolvedWorkloadStatus{
					status:   "deployed",
					endpoint: firstHTTPRoute(&workload),
				}
			} else {
				statuses[name] = resolvedWorkloadStatus{
					status:  "missing_artifact",
					message: missingArtifactMessage,
				}
			}
		case workload.Runtime == "go-pod" || workload.Runtime == "js-pod":
			if active.Digest == "" {
				statuses[name] = resolvedWorkloadStatus{
					status:  "missing_artifact",
					message: missingArtifactMessage,
				}
			}
		default:
			statuses[name] = resolvedWorkloadStatus{
				status:  "error",
				message: "unsupported runtime",
			}
		}
	}

	k8sActive := make(map[string]k8s.ActiveArtifact)
	for name := range spec.Workloads {
		workload := spec.Workloads[name]
		if !isPodOrOCI(workload.Runtime) {
			continue
		}
		if artifact, ok := snap.active[name]; ok && artifact.Digest != "" {
			k8sActive[name] = artifact
		}
	}

	var reconcileErr error
	if s.reconciler != nil {
		results, err := s.reconciler.Reconcile(ctx, reconcilableSpec(spec), k8sActive)
		if err != nil {
			reconcileErr = fmt.Errorf("reconcile workloads: %w", err)
			s.logger.Error("workload reconciliation failed", "error", err)
			message := truncateMessage(err.Error(), 500)
			for name := range spec.Workloads {
				workload := spec.Workloads[name]
				if !isPodOrOCI(workload.Runtime) {
					continue
				}
				if _, exists := statuses[name]; exists {
					continue
				}
				statuses[name] = resolvedWorkloadStatus{
					status:   "error",
					message:  message,
					endpoint: firstHTTPRoute(&workload),
					desired:  workloadDesiredReplicas(&workload),
				}
			}
		} else {
			byName := make(map[string]k8s.WorkloadStatus, len(results))
			for i := range results {
				byName[results[i].Name] = results[i]
			}
			for _, name := range sortedWorkloadNames(spec.Workloads) {
				workload := spec.Workloads[name]
				if !isPodOrOCI(workload.Runtime) {
					continue
				}
				if _, exists := statuses[name]; exists {
					continue
				}
				if result, ok := byName[name]; ok {
					statuses[name] = resolvedPodStatus(&workload, &result)
				} else {
					resolved := resolvedPodStatus(&workload, nil)
					resolved.message = "reconciler returned no status for workload"
					statuses[name] = resolved
				}
			}
		}
	}

	var errs []error
	if reconcileErr != nil {
		errs = append(errs, reconcileErr)
	}
	now := s.now()
	present := make(map[string]struct{}, len(spec.Workloads))
	for _, name := range sortedWorkloadNames(spec.Workloads) {
		workload := spec.Workloads[name]
		present[name] = struct{}{}
		resolved, ok := statuses[name]
		if !ok {
			resolved = resolvedWorkloadStatus{
				status:   "pending",
				endpoint: firstHTTPRoute(&workload),
				desired:  workloadDesiredReplicas(&workload),
			}
		}
		if resolved.status == "" {
			resolved.status = "pending"
		}
		var active k8s.ActiveArtifact
		if workload.Runtime != "oci-pod" {
			active = snap.active[name]
		}
		state := store.WorkloadState{
			Name:             name,
			ActiveDigest:     active.Digest,
			Status:           resolved.status,
			Message:          resolved.message,
			Endpoint:         resolved.endpoint,
			UpdatedAt:        now,
			ActiveGeneration: active.Generation,
			DesiredReplicas:  resolved.desired,
			ReadyReplicas:    resolved.ready,
		}
		if err := s.store.UpsertWorkloadState(ctx, state); err != nil {
			errs = append(errs, fmt.Errorf("upsert workload state %q: %w", name, err))
		}
	}
	existing, err := s.store.ListWorkloadStates(ctx)
	if err != nil {
		errs = append(errs, fmt.Errorf("list workload states: %w", err))
	} else {
		for i := range existing {
			state := existing[i]
			if _, ok := present[state.Name]; ok {
				continue
			}
			if deleteErr := s.store.DeleteWorkloadState(ctx, state.Name); deleteErr != nil && !errors.Is(deleteErr, store.ErrNotFound) {
				errs = append(errs, fmt.Errorf("delete workload state %q: %w", state.Name, deleteErr))
			}
		}
	}
	return errors.Join(errs...)
}

func (s *Server) refreshObservedWorkloads(ctx context.Context) error {
	snap := s.currentState()
	if snap == nil || snap.spec == nil || s.reconciler == nil {
		return nil
	}
	observer, ok := s.reconciler.(workloadObserver)
	if !ok {
		return nil
	}
	results, err := observer.Observe(ctx, reconcilableSpec(snap.spec))
	if err != nil {
		s.logger.Warn("observe workload status failed", "error", err)
		return nil
	}
	if s.currentState() != snap {
		return nil
	}
	now := s.now()
	var errs []error
	for i := range results {
		result := &results[i]
		workload, exists := snap.spec.Workloads[result.Name]
		if !exists || !isPodOrOCI(workload.Runtime) {
			continue
		}
		if workloadUnsupportedMessage(result.Name, &workload) != "" {
			continue
		}
		active := snap.active[result.Name]
		if workload.Runtime != "oci-pod" && active.Digest == "" {
			continue
		}
		resolved := resolvedPodStatus(&workload, result)
		if resolved.status == "" {
			resolved.status = "pending"
		}
		state := store.WorkloadState{
			Name:             result.Name,
			ActiveDigest:     active.Digest,
			Status:           resolved.status,
			Message:          resolved.message,
			Endpoint:         resolved.endpoint,
			UpdatedAt:        now,
			ActiveGeneration: active.Generation,
			DesiredReplicas:  resolved.desired,
			ReadyReplicas:    resolved.ready,
		}
		if upsertErr := s.store.UpsertWorkloadState(ctx, state); upsertErr != nil {
			errs = append(errs, fmt.Errorf("refresh workload state %q: %w", result.Name, upsertErr))
		}
	}
	return errors.Join(errs...)
}

func fallbackWorkloadState(snap *snapshot, name string, workload *configspec.WorkloadSpec) store.WorkloadState {
	if message := workloadUnsupportedMessage(name, workload); message != "" {
		return store.WorkloadState{
			Name:            name,
			Status:          "unsupported",
			Message:         message,
			DesiredReplicas: workloadDesiredReplicas(workload),
		}
	}
	state := store.WorkloadState{
		Name:            name,
		Status:          "pending",
		DesiredReplicas: workloadDesiredReplicas(workload),
	}
	if workload.Runtime != "oci-pod" {
		if active, ok := snap.active[name]; ok {
			state.ActiveDigest = active.Digest
			state.ActiveGeneration = active.Generation
		}
	}
	if workload.Runtime != "oci-pod" && state.ActiveDigest == "" {
		state.Status = "missing_artifact"
		state.Message = missingArtifactMessage
	}
	return state
}

func workloadStatusProto(name string, workload *configspec.WorkloadSpec, state *store.WorkloadState) *motherbasev1.WorkloadStatus {
	status := &motherbasev1.WorkloadStatus{
		Name:             name,
		Runtime:          workload.Runtime,
		Visibility:       workload.Visibility,
		ActiveDigest:     state.ActiveDigest,
		ActiveGeneration: state.ActiveGeneration,
		Status:           state.Status,
		Endpoint:         state.Endpoint,
		Message:          state.Message,
		UpdatedAt:        formatTimestamp(state.UpdatedAt),
		DesiredReplicas:  state.DesiredReplicas,
		ReadyReplicas:    state.ReadyReplicas,
	}
	if workload.Runtime != "oci-pod" {
		status.ArtifactPath = workload.Artifact
	}
	return status
}

// ListWorkloads returns the status for every configured workload.
func (s *Server) ListWorkloads(ctx context.Context, _ *connect.Request[motherbasev1.ListWorkloadsRequest]) (*connect.Response[motherbasev1.ListWorkloadsResponse], error) {
	if err := s.authorize(ctx, "workloads:all", principal.ActionRead); err != nil {
		return nil, err
	}
	snap := s.currentState()
	if snap == nil {
		return nil, connect.NewError(connect.CodeInternal, errors.New("control: configuration is not loaded"))
	}
	if refreshErr := s.refreshObservedWorkloads(ctx); refreshErr != nil {
		s.logger.Warn("refresh workload status failed", "error", refreshErr)
	}
	snap = s.currentState()
	if snap == nil {
		return nil, connect.NewError(connect.CodeInternal, errors.New("control: configuration is not loaded"))
	}
	states, err := s.store.ListWorkloadStates(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("list workload states: %w", err))
	}
	byName := make(map[string]store.WorkloadState, len(states))
	for i := range states {
		byName[states[i].Name] = states[i]
	}
	names := sortedWorkloadNames(snap.spec.Workloads)
	workloads := make([]*motherbasev1.WorkloadStatus, 0, len(names))
	for _, name := range names {
		workload := snap.spec.Workloads[name]
		state, ok := byName[name]
		if !ok {
			state = fallbackWorkloadState(snap, name, &workload)
		}
		workloads = append(workloads, workloadStatusProto(name, &workload, &state))
	}
	return connect.NewResponse(&motherbasev1.ListWorkloadsResponse{Workloads: workloads}), nil
}

// GetWorkload returns the status for a single configured workload.
func (s *Server) GetWorkload(ctx context.Context, req *connect.Request[motherbasev1.GetWorkloadRequest]) (*connect.Response[motherbasev1.GetWorkloadResponse], error) {
	if req == nil || req.Msg == nil || req.Msg.GetName() == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("workload name is required"))
	}
	name := req.Msg.GetName()
	if err := s.authorize(ctx, "workloads:"+name, principal.ActionRead); err != nil {
		return nil, err
	}
	snap := s.currentState()
	if snap == nil {
		return nil, connect.NewError(connect.CodeInternal, errors.New("control: configuration is not loaded"))
	}
	workload, exists := snap.spec.Workloads[name]
	if !exists {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("workload %q not found", name))
	}
	if refreshErr := s.refreshObservedWorkloads(ctx); refreshErr != nil {
		s.logger.Warn("refresh workload status failed", "error", refreshErr)
	}
	snap = s.currentState()
	if snap == nil {
		return nil, connect.NewError(connect.CodeInternal, errors.New("control: configuration is not loaded"))
	}
	workload, exists = snap.spec.Workloads[name]
	if !exists {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("workload %q not found", name))
	}
	state, err := s.store.GetWorkloadState(ctx, name)
	if errors.Is(err, store.ErrNotFound) {
		state = fallbackWorkloadState(snap, name, &workload)
	} else if err != nil {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("load workload state: %w", err))
	}
	return connect.NewResponse(&motherbasev1.GetWorkloadResponse{
		Workload: workloadStatusProto(name, &workload, &state),
	}), nil
}

// RollbackWorkload activates a previous artifact generation for a workload.
func (s *Server) RollbackWorkload(ctx context.Context, req *connect.Request[motherbasev1.RollbackWorkloadRequest]) (*connect.Response[motherbasev1.RollbackWorkloadResponse], error) {
	if req == nil || req.Msg == nil || req.Msg.GetName() == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("workload name is required"))
	}
	name := req.Msg.GetName()
	if err := s.authorize(ctx, "workloads:"+name, principal.ActionWrite); err != nil {
		return nil, err
	}
	var (
		workload      configspec.WorkloadSpec
		target        store.Artifact
		changed       bool
		savedRevision int64
	)
	commitErr := func() error {
		ctx, handle, err := s.configMu.Lock(ctx)
		if err != nil {
			return lockContextError(err)
		}
		defer handle.ReleaseOnce()

		snap := s.currentState()
		if snap == nil {
			return connect.NewError(connect.CodeInternal, errors.New("control: configuration is not loaded"))
		}
		var exists bool
		workload, exists = snap.spec.Workloads[name]
		if !exists {
			return connect.NewError(connect.CodeNotFound, fmt.Errorf("workload %q not found", name))
		}
		if workload.Runtime == "oci-pod" {
			return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("oci-pod workload %q does not use artifacts", name))
		}
		if workloadHasSecrets(&workload) {
			if adminErr := s.requireAdmin(ctx); adminErr != nil {
				return adminErr
			}
		}
		target, err = s.artifactStore.RollbackTarget(ctx, name, req.Msg.GetGeneration())
		switch {
		case errors.Is(err, store.ErrNotFound):
			return connect.NewError(connect.CodeNotFound, err)
		case errors.Is(err, store.ErrInvalid):
			return connect.NewError(connect.CodeInvalidArgument, err)
		case err != nil:
			return connect.NewError(connect.CodeInternal, fmt.Errorf("rollback workload %q: %w", name, err))
		}
		current, hasCurrent := snap.active[name]
		if hasCurrent && current.Digest == target.Digest && current.Generation == target.Generation {
			return nil
		}
		newActive := make(map[string]k8s.ActiveArtifact, len(snap.active)+1)
		for key, value := range snap.active {
			if key == name {
				continue
			}
			newActive[key] = value
		}
		newActive[name] = k8s.ActiveArtifact{
			Digest:     target.Digest,
			Generation: target.Generation,
		}
		activeRefs := activeRefsFor(snap.spec, newActive)
		message := fmt.Sprintf("rollback %s to generation %d", name, target.Generation)
		saved, saveErr := s.store.SaveConfigAndActivate(ctx, snap.canonicalYAML, message, activeRefs, true)
		if saveErr != nil {
			switch {
			case errors.Is(saveErr, store.ErrConflict):
				return connect.NewError(connect.CodeAborted, fmt.Errorf("rollback workload %q: %w", name, saveErr))
			case errors.Is(saveErr, store.ErrInvalid):
				return connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("rollback workload %q: %w", name, saveErr))
			case errors.Is(saveErr, context.Canceled):
				return connect.NewError(connect.CodeCanceled, fmt.Errorf("rollback workload %q: %w", name, saveErr))
			case errors.Is(saveErr, context.DeadlineExceeded):
				return connect.NewError(connect.CodeDeadlineExceeded, fmt.Errorf("rollback workload %q: %w", name, saveErr))
			default:
				return connect.NewError(connect.CodeInternal, fmt.Errorf("rollback workload %q: %w", name, saveErr))
			}
		}
		s.state.Store(&snapshot{
			spec:          snap.spec,
			active:        newActive,
			revision:      saved,
			canonicalYAML: snap.canonicalYAML,
		})
		s.updateTLSConfig(snap.spec)
		if cleanupErr := s.cleanupRemovedDataResources(ctx, snap.spec, snap.spec); cleanupErr != nil {
			s.logger.Error("cleanup removed data resources after rollback failed", "workload", name, "revision", saved.Revision, "error", cleanupErr)
		}
		changed = true
		savedRevision = saved.Revision
		s.logger.Info("workload rolled back", "workload", name, "generation", target.Generation, "revision", saved.Revision)
		return nil
	}()
	if commitErr != nil {
		return nil, commitErr
	}
	if changed {
		if reconcileErr := s.reconcileWithTimeout(ctx); reconcileErr != nil {
			s.logger.Error("reconciliation after rollback failed", "workload", name, "revision", savedRevision, "error", reconcileErr)
			return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("configuration revision %d was saved and workload %q rolled back to generation %d, but reconciliation failed: %w", savedRevision, name, target.Generation, reconcileErr))
		}
	}
	state, err := s.store.GetWorkloadState(ctx, name)
	if errors.Is(err, store.ErrNotFound) {
		state = fallbackWorkloadState(s.currentState(), name, &workload)
	} else if err != nil {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("load workload state: %w", err))
	}
	return connect.NewResponse(&motherbasev1.RollbackWorkloadResponse{
		Workload: workloadStatusProto(name, &workload, &state),
	}), nil
}
