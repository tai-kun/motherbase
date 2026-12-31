package kv

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/tai-kun/motherbase/gen/go/motherbase/v1"
	"github.com/tai-kun/motherbase/gen/go/motherbase/v1/motherbasev1connect"
	"github.com/tai-kun/motherbase/internal/configspec"
	"github.com/tai-kun/motherbase/internal/principal"
	"github.com/tai-kun/motherbase/internal/store"
)

var _ motherbasev1connect.KVServiceHandler = (*Service)(nil)

// Service implements the KV Connect service with spec and principal checks.
type Service struct {
	store           *Store
	specFn          func() *configspec.Spec
	authz           principal.Authorizer
	nsMu            sync.Mutex
	knownNamespaces map[string]struct{}
}

// NewService creates a Service with its own Store configured from opts.
func NewService(opts Options) *Service { //nolint:gocritic // Public API takes Options by value.
	return NewServiceWithStore(New(opts), opts)
}

// NewServiceWithStore creates a Service backed by an existing Store. Positive
// limit fields and a non-nil FenceSource from opts are applied to the store.
func NewServiceWithStore(store *Store, opts Options) *Service { //nolint:gocritic // Public API takes Options by value.
	if store == nil {
		store = New(opts)
	} else {
		store.countMu.Lock()
		if opts.MaxKeyBytes > 0 {
			store.maxKeyBytes = opts.MaxKeyBytes
		}
		if opts.MaxValueBytes > 0 {
			store.maxValueBytes = opts.MaxValueBytes
		}
		if opts.MaxTTL > 0 {
			store.maxTTL = opts.MaxTTL
		}
		if opts.MaxEntriesPerNamespace > 0 {
			store.maxEntries = opts.MaxEntriesPerNamespace
		}
		if opts.MaxBytesPerNamespace > 0 {
			store.maxBytes = opts.MaxBytesPerNamespace
		}
		if opts.MaxLeaseNameBytes > 0 {
			store.maxLeaseNameBytes = opts.MaxLeaseNameBytes
		}
		if opts.MaxLeaseHolderBytes > 0 {
			store.maxLeaseHolderLen = opts.MaxLeaseHolderBytes
		}
		if opts.FenceSource != nil {
			store.fenceSource = opts.FenceSource
		}
		store.countMu.Unlock()
	}
	specFn := opts.Spec
	if specFn == nil {
		specFn = func() *configspec.Spec { return &configspec.Spec{} }
	}
	svc := &Service{
		store:           store,
		specFn:          specFn,
		authz:           opts.Authz,
		knownNamespaces: make(map[string]struct{}),
	}
	if spec := specFn(); spec != nil {
		for name := range spec.KeyValues {
			svc.knownNamespaces[name] = struct{}{}
		}
	}
	return svc
}

// PurgeNamespace clears all items, leases, and persistent fence rows for namespace.
func (s *Service) PurgeNamespace(ctx context.Context, namespace string) error {
	return s.store.PurgeNamespace(ctx, namespace)
}

func (s *Service) reconcileNamespaces(ctx context.Context) error {
	s.nsMu.Lock()
	current := make(map[string]struct{})
	spec := s.specFn()
	if spec != nil {
		for name := range spec.KeyValues {
			current[name] = struct{}{}
		}
	}
	var removed []string
	for name := range s.knownNamespaces {
		if _, ok := current[name]; !ok {
			removed = append(removed, name)
		}
	}
	s.knownNamespaces = current
	s.nsMu.Unlock()
	for _, name := range removed {
		if err := s.store.PurgeNamespace(ctx, name); err != nil {
			return err
		}
	}
	return nil
}

// Close stops the backing Store's janitor and rejects later operations.
func (s *Service) Close() error {
	return s.store.Close()
}

func (s *Service) namespaceExists(namespace string) bool {
	spec := s.specFn()
	if spec == nil || spec.KeyValues == nil {
		return false
	}
	_, ok := spec.KeyValues[namespace]
	return ok
}

func (s *Service) authorize(ctx context.Context, namespace, action string) error {
	p, _ := principal.FromContext(ctx)
	resource := principal.ResourceKV(namespace)
	if err := principal.Authorize(p, s.authz, resource, action); err != nil {
		if errors.Is(err, principal.ErrUnauthenticated) {
			return connect.NewError(connect.CodeUnauthenticated, principal.ErrUnauthenticated)
		}
		return connect.NewError(connect.CodePermissionDenied, fmt.Errorf("%w: %s on %s", principal.ErrForbidden, action, resource))
	}
	return nil
}

func kvNotFound(namespace string) error {
	return connect.NewError(connect.CodeNotFound, fmt.Errorf("kv: namespace %q not found", namespace))
}

func kvInvalid(message string) error {
	return connect.NewError(connect.CodeInvalidArgument, errors.New(message))
}

func mapKVError(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, ErrClosed):
		return connect.NewError(connect.CodeFailedPrecondition, errors.New("kv: store is closed"))
	case errors.Is(err, ErrInvalidKey), errors.Is(err, ErrKeyTooLarge),
		errors.Is(err, ErrValueTooLarge), errors.Is(err, ErrInvalidTTL),
		errors.Is(err, ErrTTLTooLarge), errors.Is(err, ErrLeaseFieldTooLarge),
		errors.Is(err, store.ErrInvalid):
		return connect.NewError(connect.CodeInvalidArgument, err)
	case errors.Is(err, ErrNamespaceFull), errors.Is(err, ErrNamespaceBytesFull),
		errors.Is(err, ErrFenceExhausted), errors.Is(err, store.ErrKVFenceLimit):
		return connect.NewError(connect.CodeResourceExhausted, err)
	case errors.Is(err, context.Canceled):
		return connect.NewError(connect.CodeCanceled, err)
	case errors.Is(err, context.DeadlineExceeded):
		return connect.NewError(connect.CodeDeadlineExceeded, err)
	default:
		return connect.NewError(connect.CodeInternal, fmt.Errorf("kv: %w", err))
	}
}

func (s *Service) ttlDuration(seconds int64, allowZero bool) (time.Duration, error) {
	if seconds < 0 || (!allowZero && seconds == 0) {
		return 0, fmt.Errorf("ttl_seconds must be positive")
	}
	if seconds > math.MaxInt64/int64(time.Second) {
		return 0, fmt.Errorf("ttl_seconds is too large")
	}
	ttl := time.Duration(seconds) * time.Second
	if ttl > s.store.maxTTL {
		return 0, fmt.Errorf("ttl_seconds exceeds maximum of %d", int64(s.store.maxTTL/time.Second))
	}
	return ttl, nil
}

func formatExpiry(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

// Get reads a key from a declared namespace.
func (s *Service) Get(ctx context.Context, req *connect.Request[v1.KVGetRequest]) (*connect.Response[v1.KVGetResponse], error) {
	namespace := req.Msg.GetNamespace()
	if err := s.authorize(ctx, namespace, principal.ActionRead); err != nil {
		return nil, err
	}
	if err := s.reconcileNamespaces(ctx); err != nil {
		return nil, mapKVError(err)
	}
	if !s.namespaceExists(namespace) {
		return nil, kvNotFound(namespace)
	}
	key := req.Msg.GetKey()
	if key == "" {
		return nil, kvInvalid("key is required")
	}
	value, expiresAt, found, err := s.store.Lookup(namespace, key)
	if err != nil {
		return nil, mapKVError(err)
	}
	if !found {
		return connect.NewResponse(&v1.KVGetResponse{Found: false}), nil
	}
	return connect.NewResponse(&v1.KVGetResponse{
		Found:     true,
		Value:     value,
		ExpiresAt: formatExpiry(expiresAt),
	}), nil
}

// Set writes a key in a declared namespace.
func (s *Service) Set(ctx context.Context, req *connect.Request[v1.KVSetRequest]) (*connect.Response[v1.KVSetResponse], error) {
	namespace := req.Msg.GetNamespace()
	if err := s.authorize(ctx, namespace, principal.ActionWrite); err != nil {
		return nil, err
	}
	if err := s.reconcileNamespaces(ctx); err != nil {
		return nil, mapKVError(err)
	}
	if !s.namespaceExists(namespace) {
		return nil, kvNotFound(namespace)
	}
	key := req.Msg.GetKey()
	if key == "" {
		return nil, kvInvalid("key is required")
	}
	ttl, err := s.ttlDuration(req.Msg.GetTtlSeconds(), true)
	if err != nil {
		return nil, kvInvalid(err.Error())
	}
	expiresAt, err := s.store.Put(namespace, key, req.Msg.GetValue(), ttl)
	if err != nil {
		return nil, mapKVError(err)
	}
	return connect.NewResponse(&v1.KVSetResponse{ExpiresAt: formatExpiry(expiresAt)}), nil
}

// Delete removes a key from a declared namespace.
func (s *Service) Delete(ctx context.Context, req *connect.Request[v1.KVDeleteRequest]) (*connect.Response[v1.KVDeleteResponse], error) {
	namespace := req.Msg.GetNamespace()
	if err := s.authorize(ctx, namespace, principal.ActionWrite); err != nil {
		return nil, err
	}
	if err := s.reconcileNamespaces(ctx); err != nil {
		return nil, mapKVError(err)
	}
	if !s.namespaceExists(namespace) {
		return nil, kvNotFound(namespace)
	}
	key := req.Msg.GetKey()
	if key == "" {
		return nil, kvInvalid("key is required")
	}
	deleted, err := s.store.Remove(namespace, key)
	if err != nil {
		return nil, mapKVError(err)
	}
	return connect.NewResponse(&v1.KVDeleteResponse{Deleted: deleted}), nil
}

// LeaseAcquire tries to acquire a lease in a declared namespace.
func (s *Service) LeaseAcquire(ctx context.Context, req *connect.Request[v1.LeaseAcquireRequest]) (*connect.Response[v1.LeaseAcquireResponse], error) {
	namespace := req.Msg.GetNamespace()
	if err := s.authorize(ctx, namespace, principal.ActionWrite); err != nil {
		return nil, err
	}
	if err := s.reconcileNamespaces(ctx); err != nil {
		return nil, mapKVError(err)
	}
	if !s.namespaceExists(namespace) {
		return nil, kvNotFound(namespace)
	}
	name := req.Msg.GetName()
	if name == "" {
		return nil, kvInvalid("name is required")
	}
	holder := req.Msg.GetHolder()
	if holder == "" {
		return nil, kvInvalid("holder is required")
	}
	ttl, err := s.ttlDuration(req.Msg.GetTtlSeconds(), false)
	if err != nil {
		return nil, kvInvalid(err.Error())
	}
	leaseID, fencingToken, expiresAt, acquired, err := s.store.AcquireLease(ctx, namespace, name, holder, ttl)
	if err != nil {
		return nil, mapKVError(err)
	}
	if !acquired {
		return connect.NewResponse(&v1.LeaseAcquireResponse{Acquired: false}), nil
	}
	return connect.NewResponse(&v1.LeaseAcquireResponse{
		Acquired:     true,
		LeaseId:      leaseID,
		FencingToken: fencingToken,
		ExpiresAt:    formatExpiry(expiresAt),
	}), nil
}

// LeaseRenew extends an active lease in a declared namespace.
func (s *Service) LeaseRenew(ctx context.Context, req *connect.Request[v1.LeaseRenewRequest]) (*connect.Response[v1.LeaseRenewResponse], error) {
	namespace := req.Msg.GetNamespace()
	if err := s.authorize(ctx, namespace, principal.ActionWrite); err != nil {
		return nil, err
	}
	if err := s.reconcileNamespaces(ctx); err != nil {
		return nil, mapKVError(err)
	}
	if !s.namespaceExists(namespace) {
		return nil, kvNotFound(namespace)
	}
	name := req.Msg.GetName()
	if name == "" {
		return nil, kvInvalid("name is required")
	}
	leaseID := req.Msg.GetLeaseId()
	if leaseID == "" {
		return nil, kvInvalid("lease_id is required")
	}
	ttl, err := s.ttlDuration(req.Msg.GetTtlSeconds(), false)
	if err != nil {
		return nil, kvInvalid(err.Error())
	}
	expiresAt, renewed, err := s.store.RenewLease(namespace, name, leaseID, ttl)
	if err != nil {
		return nil, mapKVError(err)
	}
	if !renewed {
		return connect.NewResponse(&v1.LeaseRenewResponse{Renewed: false}), nil
	}
	return connect.NewResponse(&v1.LeaseRenewResponse{
		Renewed:   true,
		ExpiresAt: formatExpiry(expiresAt),
	}), nil
}

// LeaseRelease releases an active lease in a declared namespace.
func (s *Service) LeaseRelease(ctx context.Context, req *connect.Request[v1.LeaseReleaseRequest]) (*connect.Response[v1.LeaseReleaseResponse], error) {
	namespace := req.Msg.GetNamespace()
	if err := s.authorize(ctx, namespace, principal.ActionWrite); err != nil {
		return nil, err
	}
	if err := s.reconcileNamespaces(ctx); err != nil {
		return nil, mapKVError(err)
	}
	if !s.namespaceExists(namespace) {
		return nil, kvNotFound(namespace)
	}
	name := req.Msg.GetName()
	if name == "" {
		return nil, kvInvalid("name is required")
	}
	leaseID := req.Msg.GetLeaseId()
	if leaseID == "" {
		return nil, kvInvalid("lease_id is required")
	}
	released, err := s.store.ReleaseLease(namespace, name, leaseID)
	if err != nil {
		return nil, mapKVError(err)
	}
	return connect.NewResponse(&v1.LeaseReleaseResponse{Released: released}), nil
}
