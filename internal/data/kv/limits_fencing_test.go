package kv

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/tai-kun/motherbase/gen/go/motherbase/v1"
	"github.com/tai-kun/motherbase/internal/configspec"
	"github.com/tai-kun/motherbase/internal/store"
)

func countStoreFences(s *Store) int {
	total := 0
	for i := range s.shards {
		sh := &s.shards[i]
		sh.mu.Lock()
		total += len(sh.fences)
		sh.mu.Unlock()
	}
	return total
}

func TestServiceLimitsQuotaValidationAndClosed(t *testing.T) {
	// Arrange
	clock := newTestClock()
	svc := NewService(Options{
		Spec:                   kvSpec,
		Authz:                  kvMatrixAuthorizer{},
		Now:                    clock.Now,
		Logger:                 slog.New(slog.NewTextHandler(io.Discard, nil)),
		MaxKeyBytes:            4,
		MaxValueBytes:          8,
		MaxTTL:                 10 * time.Second,
		MaxEntriesPerNamespace: 2,
	})
	t.Cleanup(func() { _ = svc.Close() })
	ctx := withPrincipal(adminPrincipal())

	// Act/Assert: key, value, and TTL limits map to InvalidArgument.
	if _, err := svc.Set(ctx, connect.NewRequest(&v1.KVSetRequest{Namespace: "cache", Key: "12345", Value: []byte("v")})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("oversized key error = %v, want InvalidArgument", err)
	}
	if _, err := svc.Set(ctx, connect.NewRequest(&v1.KVSetRequest{Namespace: "cache", Key: "k", Value: []byte("123456789")})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("oversized value error = %v, want InvalidArgument", err)
	}
	if _, err := svc.Set(ctx, connect.NewRequest(&v1.KVSetRequest{Namespace: "cache", Key: "k", Value: []byte("v"), TtlSeconds: 11})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("oversized ttl error = %v, want InvalidArgument", err)
	}

	// Act: TTL 0 is infinite and max TTL is accepted; entry quota rejects third entry.
	if _, err := svc.Set(ctx, connect.NewRequest(&v1.KVSetRequest{Namespace: "cache", Key: "t", Value: []byte("v"), TtlSeconds: 10})); err != nil {
		t.Fatalf("Set(max ttl) error = %v", err)
	}
	if _, err := svc.Set(ctx, connect.NewRequest(&v1.KVSetRequest{Namespace: "cache", Key: "u", Value: []byte("v")})); err != nil {
		t.Fatalf("Set(infinite ttl) error = %v", err)
	}
	if _, err := svc.Set(ctx, connect.NewRequest(&v1.KVSetRequest{Namespace: "cache", Key: "z", Value: []byte("v")})); connect.CodeOf(err) != connect.CodeResourceExhausted {
		t.Fatalf("quota exceeded Set error = %v, want ResourceExhausted", err)
	}
	if _, err := svc.Set(ctx, connect.NewRequest(&v1.KVSetRequest{Namespace: "cache", Key: "t", Value: []byte("v2"), TtlSeconds: 10})); err != nil {
		t.Fatalf("overwrite at quota error = %v", err)
	}

	// Act: delete and lazy expiry release quota counts.
	if _, err := svc.Delete(ctx, connect.NewRequest(&v1.KVDeleteRequest{Namespace: "cache", Key: "u"})); err != nil {
		t.Fatalf("Delete(u) error = %v", err)
	}
	if _, err := svc.Set(ctx, connect.NewRequest(&v1.KVSetRequest{Namespace: "cache", Key: "z", Value: []byte("v")})); err != nil {
		t.Fatalf("Set(z) after delete error = %v", err)
	}
	clock.Advance(11 * time.Second)
	getResp, err := svc.Get(ctx, connect.NewRequest(&v1.KVGetRequest{Namespace: "cache", Key: "t"}))
	if err != nil || getResp.Msg.GetFound() {
		t.Fatalf("expired Get(t) = (%+v, %v), want not found", getResp, err)
	}
	if _, err := svc.Set(ctx, connect.NewRequest(&v1.KVSetRequest{Namespace: "cache", Key: "w", Value: []byte("v")})); err != nil {
		t.Fatalf("Set(w) after lazy expiry error = %v", err)
	}
	if _, err := svc.Set(ctx, connect.NewRequest(&v1.KVSetRequest{Namespace: "cache", Key: "x", Value: []byte("v")})); connect.CodeOf(err) != connect.CodeResourceExhausted {
		t.Fatalf("Set(x) over quota error = %v, want ResourceExhausted", err)
	}

	// Act: a second namespace accepts its own entry.
	if _, err := svc.Set(ctx, connect.NewRequest(&v1.KVSetRequest{Namespace: "sessions", Key: "s", Value: []byte("v")})); err != nil {
		t.Fatalf("Set(sessions) error = %v", err)
	}

	// Act: leases count toward quota and validate TTL/lease_id semantics.
	leaseSvc := NewService(Options{
		Spec:                   kvSpec,
		Authz:                  kvMatrixAuthorizer{},
		Now:                    clock.Now,
		Logger:                 slog.New(slog.NewTextHandler(io.Discard, nil)),
		MaxTTL:                 10 * time.Second,
		MaxEntriesPerNamespace: 1,
	})
	t.Cleanup(func() { _ = leaseSvc.Close() })
	if _, err := leaseSvc.Set(ctx, connect.NewRequest(&v1.KVSetRequest{Namespace: "cache", Key: "a", Value: []byte("v")})); err != nil {
		t.Fatalf("leaseSvc Set(a) error = %v", err)
	}
	if _, err := leaseSvc.LeaseAcquire(ctx, connect.NewRequest(&v1.LeaseAcquireRequest{Namespace: "cache", Name: "lock", Holder: "h", TtlSeconds: 5})); connect.CodeOf(err) != connect.CodeResourceExhausted {
		t.Fatalf("LeaseAcquire over quota error = %v, want ResourceExhausted", err)
	}
	if _, err := leaseSvc.Delete(ctx, connect.NewRequest(&v1.KVDeleteRequest{Namespace: "cache", Key: "a"})); err != nil {
		t.Fatalf("leaseSvc Delete(a) error = %v", err)
	}
	acquired, err := leaseSvc.LeaseAcquire(ctx, connect.NewRequest(&v1.LeaseAcquireRequest{Namespace: "cache", Name: "lock", Holder: "h", TtlSeconds: 5}))
	if err != nil || !acquired.Msg.GetAcquired() {
		t.Fatalf("LeaseAcquire after delete = (%+v, %v), want acquired", acquired, err)
	}
	if _, err := leaseSvc.LeaseAcquire(ctx, connect.NewRequest(&v1.LeaseAcquireRequest{Namespace: "cache", Name: "lock2", Holder: "h", TtlSeconds: 5})); connect.CodeOf(err) != connect.CodeResourceExhausted {
		t.Fatalf("second lease over quota error = %v, want ResourceExhausted", err)
	}
	leaseID := acquired.Msg.GetLeaseId()
	if _, err := leaseSvc.LeaseRenew(ctx, connect.NewRequest(&v1.LeaseRenewRequest{Namespace: "cache", Name: "lock", LeaseId: "", TtlSeconds: 5})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("LeaseRenew empty lease_id error = %v, want InvalidArgument", err)
	}
	if _, err := leaseSvc.LeaseRelease(ctx, connect.NewRequest(&v1.LeaseReleaseRequest{Namespace: "cache", Name: "lock", LeaseId: ""})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("LeaseRelease empty lease_id error = %v, want InvalidArgument", err)
	}
	if _, err := leaseSvc.LeaseAcquire(ctx, connect.NewRequest(&v1.LeaseAcquireRequest{Namespace: "cache", Name: "other", Holder: "h", TtlSeconds: 11})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("LeaseAcquire oversized ttl error = %v, want InvalidArgument", err)
	}
	if _, err := leaseSvc.LeaseRenew(ctx, connect.NewRequest(&v1.LeaseRenewRequest{Namespace: "cache", Name: "lock", LeaseId: leaseID, TtlSeconds: 11})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("LeaseRenew oversized ttl error = %v, want InvalidArgument", err)
	}
	if _, err := leaseSvc.LeaseRelease(ctx, connect.NewRequest(&v1.LeaseReleaseRequest{Namespace: "cache", Name: "lock", LeaseId: leaseID})); err != nil {
		t.Fatalf("LeaseRelease error = %v", err)
	}
	// Act: janitor sweep updates counts.
	sweepStore := New(Options{
		Now:             clock.Now,
		JanitorInterval: 2 * time.Millisecond,
		Logger:          slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if _, err := sweepStore.Put("cache", "key", []byte("v"), time.Second); err != nil {
		t.Fatalf("sweepStore Put error = %v", err)
	}
	if _, _, _, ok, err := sweepStore.AcquireLease(context.Background(), "cache", "lease", "holder", time.Second); err != nil || !ok {
		t.Fatalf("sweepStore AcquireLease = (%v, %v), want acquired", ok, err)
	}
	if got := countStoreEntries(sweepStore); got != 2 {
		t.Fatalf("entries before sweep = %d, want 2", got)
	}
	clock.Advance(2 * time.Second)
	deadline := time.Now().Add(time.Second)
	for countStoreEntries(sweepStore) != 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := countStoreEntries(sweepStore); got != 0 {
		t.Fatalf("entries after sweep = %d, want 0", got)
	}
	if err := sweepStore.Close(); err != nil {
		t.Fatalf("sweepStore Close() error = %v", err)
	}

	// Act/Assert: closed store and service reject operations.
	closedStore := New(Options{Spec: kvSpec, Authz: kvMatrixAuthorizer{}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	closedSvc := NewServiceWithStore(closedStore, Options{Spec: kvSpec, Authz: kvMatrixAuthorizer{}})
	if err := closedSvc.Close(); err != nil {
		t.Fatalf("closedSvc Close() error = %v", err)
	}
	if _, err := closedSvc.Get(ctx, connect.NewRequest(&v1.KVGetRequest{Namespace: "cache", Key: "k"})); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("closed Get error = %v, want FailedPrecondition", err)
	}
	if _, err := closedSvc.Set(ctx, connect.NewRequest(&v1.KVSetRequest{Namespace: "cache", Key: "k", Value: []byte("v")})); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("closed Set error = %v, want FailedPrecondition", err)
	}
	if _, err := closedSvc.Delete(ctx, connect.NewRequest(&v1.KVDeleteRequest{Namespace: "cache", Key: "k"})); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("closed Delete error = %v, want FailedPrecondition", err)
	}
	if _, err := closedSvc.LeaseAcquire(ctx, connect.NewRequest(&v1.LeaseAcquireRequest{Namespace: "cache", Name: "l", Holder: "h", TtlSeconds: 5})); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("closed LeaseAcquire error = %v, want FailedPrecondition", err)
	}
	if _, err := closedSvc.LeaseRenew(ctx, connect.NewRequest(&v1.LeaseRenewRequest{Namespace: "cache", Name: "l", LeaseId: "id", TtlSeconds: 5})); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("closed LeaseRenew error = %v, want FailedPrecondition", err)
	}
	if _, err := closedSvc.LeaseRelease(ctx, connect.NewRequest(&v1.LeaseReleaseRequest{Namespace: "cache", Name: "l", LeaseId: "id"})); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("closed LeaseRelease error = %v, want FailedPrecondition", err)
	}
	if _, err := closedStore.Put("cache", "k", []byte("v"), 0); !errors.Is(err, ErrClosed) {
		t.Errorf("closed Store.Put error = %v, want ErrClosed", err)
	}
	if _, _, _, err := closedStore.Lookup("cache", "k"); !errors.Is(err, ErrClosed) {
		t.Errorf("closed Store.Lookup error = %v, want ErrClosed", err)
	}
	if _, err := closedStore.Remove("cache", "k"); !errors.Is(err, ErrClosed) {
		t.Errorf("closed Store.Remove error = %v, want ErrClosed", err)
	}
	if _, _, _, _, err := closedStore.AcquireLease(context.Background(), "cache", "l", "h", time.Second); !errors.Is(err, ErrClosed) {
		t.Errorf("closed Store.AcquireLease error = %v, want ErrClosed", err)
	}

	// Act/Assert: service options can override limits on an existing store.
	existing := New(Options{Spec: kvSpec, Authz: kvMatrixAuthorizer{}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	t.Cleanup(func() { _ = existing.Close() })
	overrideSvc := NewServiceWithStore(existing, Options{
		Spec:          kvSpec,
		Authz:         kvMatrixAuthorizer{},
		MaxValueBytes: 4,
	})
	if _, err := overrideSvc.Set(ctx, connect.NewRequest(&v1.KVSetRequest{Namespace: "cache", Key: "k", Value: []byte("12345")})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("service-overridden value limit error = %v, want InvalidArgument", err)
	}
}

func TestFencingPersistentWithStoreBackedSource(t *testing.T) {
	// Arrange
	ctx := context.Background()
	fenceStore, err := store.Open(filepath.Join(t.TempDir(), "control.db"))
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	t.Cleanup(func() { _ = fenceStore.Close() })
	clock := newTestClock()
	adminCtx := withPrincipal(adminPrincipal())

	// Act: store options carry the persistent fence source into NewServiceWithStore.
	firstStore := New(Options{
		Spec:        kvSpec,
		Authz:       kvMatrixAuthorizer{},
		Now:         clock.Now,
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		FenceSource: fenceStore,
	})
	firstSvc := NewServiceWithStore(firstStore, Options{
		Spec:  kvSpec,
		Authz: kvMatrixAuthorizer{},
		Now:   clock.Now,
	})
	first, err := firstSvc.LeaseAcquire(adminCtx, connect.NewRequest(&v1.LeaseAcquireRequest{
		Namespace: "cache", Name: "lock", Holder: "h1", TtlSeconds: 10,
	}))
	if err != nil || !first.Msg.GetAcquired() || first.Msg.GetFencingToken() != 1 {
		t.Fatalf("first persistent acquire = (%+v, %v), want token 1", first, err)
	}
	if got := countStoreFences(firstStore); got != 0 {
		t.Fatalf("local fences with external source = %d, want 0", got)
	}
	if err := firstSvc.Close(); err != nil {
		t.Fatalf("firstSvc Close() error = %v", err)
	}

	// Act: restart with service-only FenceSource gets strictly greater token.
	secondStore := New(Options{
		Spec:   kvSpec,
		Authz:  kvMatrixAuthorizer{},
		Now:    clock.Now,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	secondSvc := NewServiceWithStore(secondStore, Options{
		Spec:        kvSpec,
		Authz:       kvMatrixAuthorizer{},
		Now:         clock.Now,
		FenceSource: fenceStore,
	})
	second, err := secondSvc.LeaseAcquire(adminCtx, connect.NewRequest(&v1.LeaseAcquireRequest{
		Namespace: "cache", Name: "lock", Holder: "h2", TtlSeconds: 10,
	}))
	if err != nil || !second.Msg.GetAcquired() || second.Msg.GetFencingToken() <= first.Msg.GetFencingToken() {
		t.Fatalf("second persistent acquire = (%+v, %v), want token > %d", second, err, first.Msg.GetFencingToken())
	}
	if got := countStoreFences(secondStore); got != 0 {
		t.Fatalf("local fences after restart with external source = %d, want 0", got)
	}
	if err := secondSvc.Close(); err != nil {
		t.Fatalf("secondSvc Close() error = %v", err)
	}

	// Act: third restart via New(FenceSource) returns a strictly greater token again.
	thirdStore := New(Options{
		Spec:        kvSpec,
		Authz:       kvMatrixAuthorizer{},
		Now:         clock.Now,
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		FenceSource: fenceStore,
	})
	thirdSvc := NewServiceWithStore(thirdStore, Options{Spec: kvSpec, Authz: kvMatrixAuthorizer{}, Now: clock.Now})
	third, err := thirdSvc.LeaseAcquire(adminCtx, connect.NewRequest(&v1.LeaseAcquireRequest{
		Namespace: "cache", Name: "lock", Holder: "h3", TtlSeconds: 10,
	}))
	if err != nil || !third.Msg.GetAcquired() || third.Msg.GetFencingToken() <= second.Msg.GetFencingToken() {
		t.Fatalf("third persistent acquire = (%+v, %v), want token > %d", third, err, second.Msg.GetFencingToken())
	}
	if err := thirdSvc.Close(); err != nil {
		t.Fatalf("thirdSvc Close() error = %v", err)
	}

	// Assert: independent lease names start at 1 in the persistent source.
	otherStore := New(Options{
		Spec:        kvSpec,
		Authz:       kvMatrixAuthorizer{},
		Now:         clock.Now,
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		FenceSource: fenceStore,
	})
	t.Cleanup(func() { _ = otherStore.Close() })
	if _, token, _, acquired, err := otherStore.AcquireLease(ctx, "cache", "other", "h", time.Second); err != nil || !acquired || token != 1 {
		t.Fatalf("other lease acquire = (token %d, acquired %v, err %v), want token 1", token, acquired, err)
	}

	// Assert: fallback in-memory fencing still works when no FenceSource exists.
	memStore := New(Options{Spec: kvSpec, Authz: kvMatrixAuthorizer{}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	t.Cleanup(func() { _ = memStore.Close() })
	id, token, _, acquired, err := memStore.AcquireLease(ctx, "cache", "mem", "h", time.Second)
	if err != nil || !acquired || token != 1 || id == "" {
		t.Fatalf("fallback acquire = (%q, %d, %v, %v)", id, token, acquired, err)
	}
	if released, err := memStore.ReleaseLease("cache", "mem", id); err != nil || !released {
		t.Fatalf("fallback ReleaseLease = (%v, %v), want released", released, err)
	}
	if _, token2, _, acquired2, err := memStore.AcquireLease(ctx, "cache", "mem", "h", time.Second); err != nil || !acquired2 || token2 != 2 {
		t.Fatalf("fallback reacquire = (token %d, acquired %v, err %v), want token 2", token2, acquired2, err)
	}
	if got := countStoreFences(memStore); got != 1 {
		t.Fatalf("fallback fences count = %d, want 1", got)
	}
}

func TestServiceByteQuotaAndLeaseBounds(t *testing.T) {
	// Arrange
	clock := newTestClock()
	svc := NewService(Options{
		Spec:                   kvSpec,
		Authz:                  kvMatrixAuthorizer{},
		Now:                    clock.Now,
		Logger:                 slog.New(slog.NewTextHandler(io.Discard, nil)),
		MaxKeyBytes:            64,
		MaxValueBytes:          64,
		MaxTTL:                 time.Minute,
		MaxEntriesPerNamespace: 100,
		MaxBytesPerNamespace:   20,
		MaxLeaseNameBytes:      4,
		MaxLeaseHolderBytes:    4,
	})
	t.Cleanup(func() { _ = svc.Close() })
	ctx := withPrincipal(adminPrincipal())

	// Act/Assert: aggregate namespace byte quota counts keys and values.
	if _, err := svc.Set(ctx, connect.NewRequest(&v1.KVSetRequest{Namespace: "cache", Key: "a", Value: []byte("1234567890")})); err != nil {
		t.Fatalf("Set(a) error = %v", err)
	}
	if _, err := svc.Set(ctx, connect.NewRequest(&v1.KVSetRequest{Namespace: "cache", Key: "b", Value: []byte("12345")})); err != nil {
		t.Fatalf("Set(b) error = %v", err)
	}
	if _, err := svc.Set(ctx, connect.NewRequest(&v1.KVSetRequest{Namespace: "cache", Key: "b", Value: []byte("1234567890")})); connect.CodeOf(err) != connect.CodeResourceExhausted {
		t.Fatalf("Set(b oversized overwrite) error = %v, want ResourceExhausted", err)
	}
	kept, err := svc.Get(ctx, connect.NewRequest(&v1.KVGetRequest{Namespace: "cache", Key: "b"}))
	if err != nil || string(kept.Msg.GetValue()) != "12345" {
		t.Fatalf("Get(b) after rejected overwrite = (%q, %v)", kept.Msg.GetValue(), err)
	}
	if _, err := svc.Delete(ctx, connect.NewRequest(&v1.KVDeleteRequest{Namespace: "cache", Key: "a"})); err != nil {
		t.Fatalf("Delete(a) error = %v", err)
	}
	if _, err := svc.Set(ctx, connect.NewRequest(&v1.KVSetRequest{Namespace: "cache", Key: "b", Value: []byte("1234567890")})); err != nil {
		t.Fatalf("Set(b resized) error = %v", err)
	}

	// Act/Assert: lease entries count toward byte quota and enforce field lengths.
	first, err := svc.LeaseAcquire(ctx, connect.NewRequest(&v1.LeaseAcquireRequest{
		Namespace: "cache", Name: "lock", Holder: "hold", TtlSeconds: 5,
	}))
	if err != nil || !first.Msg.GetAcquired() {
		t.Fatalf("LeaseAcquire(lock) = (%+v, %v), want acquired", first, err)
	}
	if _, err := svc.LeaseAcquire(ctx, connect.NewRequest(&v1.LeaseAcquireRequest{
		Namespace: "cache", Name: "l2", Holder: "hh", TtlSeconds: 5,
	})); connect.CodeOf(err) != connect.CodeResourceExhausted {
		t.Fatalf("LeaseAcquire over byte quota error = %v, want ResourceExhausted", err)
	}
	if _, err := svc.LeaseRelease(ctx, connect.NewRequest(&v1.LeaseReleaseRequest{
		Namespace: "cache", Name: "lock", LeaseId: first.Msg.GetLeaseId(),
	})); err != nil {
		t.Fatalf("LeaseRelease(lock) error = %v", err)
	}
	if _, err := svc.LeaseAcquire(ctx, connect.NewRequest(&v1.LeaseAcquireRequest{
		Namespace: "cache", Name: "l2", Holder: "hh", TtlSeconds: 5,
	})); err != nil {
		t.Fatalf("LeaseAcquire(l2) after release error = %v", err)
	}
	if _, err := svc.LeaseAcquire(ctx, connect.NewRequest(&v1.LeaseAcquireRequest{
		Namespace: "sessions", Name: "12345", Holder: "h", TtlSeconds: 5,
	})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("LeaseAcquire oversized name error = %v, want InvalidArgument", err)
	}
	if _, err := svc.LeaseAcquire(ctx, connect.NewRequest(&v1.LeaseAcquireRequest{
		Namespace: "sessions", Name: "ok", Holder: "12345", TtlSeconds: 5,
	})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("LeaseAcquire oversized holder error = %v, want InvalidArgument", err)
	}
	if _, err := svc.LeaseAcquire(ctx, connect.NewRequest(&v1.LeaseAcquireRequest{
		Namespace: "sessions", Name: "okay", Holder: "hold", TtlSeconds: 5,
	})); err != nil {
		t.Errorf("LeaseAcquire boundary lengths error = %v, want nil", err)
	}
}

func TestFenceLimitPurgeAndNamespaceRemoval(t *testing.T) {
	// Arrange
	ctx := context.Background()
	fenceStore, err := store.Open(filepath.Join(t.TempDir(), "fences.db"), store.WithKVFenceLimitPerNamespace(2))
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	t.Cleanup(func() { _ = fenceStore.Close() })
	clock := newTestClock()
	spec := kvSpec()
	specFn := func() *configspec.Spec { return spec }
	adminCtx := withPrincipal(adminPrincipal())
	kvStore := New(Options{
		Spec:        specFn,
		Authz:       kvMatrixAuthorizer{},
		Now:         clock.Now,
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		FenceSource: fenceStore,
	})
	svc := NewServiceWithStore(kvStore, Options{
		Spec:  specFn,
		Authz: kvMatrixAuthorizer{},
		Now:   clock.Now,
	})
	t.Cleanup(func() { _ = svc.Close() })

	// Act: persistent fence rows are bounded per namespace.
	first, err := svc.LeaseAcquire(adminCtx, connect.NewRequest(&v1.LeaseAcquireRequest{
		Namespace: "cache", Name: "a", Holder: "h", TtlSeconds: 5,
	}))
	if err != nil || !first.Msg.GetAcquired() || first.Msg.GetFencingToken() != 1 {
		t.Fatalf("first lease acquire = (%+v, %v), want token 1", first, err)
	}
	second, err := svc.LeaseAcquire(adminCtx, connect.NewRequest(&v1.LeaseAcquireRequest{
		Namespace: "cache", Name: "b", Holder: "h", TtlSeconds: 5,
	}))
	if err != nil || !second.Msg.GetAcquired() || second.Msg.GetFencingToken() != 1 {
		t.Fatalf("second lease acquire = (%+v, %v), want token 1", second, err)
	}
	if _, err := svc.LeaseAcquire(adminCtx, connect.NewRequest(&v1.LeaseAcquireRequest{
		Namespace: "cache", Name: "c", Holder: "h", TtlSeconds: 5,
	})); connect.CodeOf(err) != connect.CodeResourceExhausted {
		t.Fatalf("third unique lease fence limit error = %v, want ResourceExhausted", err)
	}

	// Arrange: populate cache and sessions before removing cache from spec.
	if _, err := svc.Set(adminCtx, connect.NewRequest(&v1.KVSetRequest{Namespace: "cache", Key: "k", Value: []byte("v")})); err != nil {
		t.Fatalf("Set(cache) error = %v", err)
	}
	if _, err := svc.Set(adminCtx, connect.NewRequest(&v1.KVSetRequest{Namespace: "sessions", Key: "s", Value: []byte("v")})); err != nil {
		t.Fatalf("Set(sessions) error = %v", err)
	}

	// Act: removing cache from spec purges its data, leases, and fence rows on next call.
	delete(spec.KeyValues, "cache")
	if _, err := svc.Get(adminCtx, connect.NewRequest(&v1.KVGetRequest{Namespace: "cache", Key: "k"})); connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("Get removed namespace error = %v, want NotFound", err)
	}
	spec.KeyValues["cache"] = configspec.KeyValueSpec{}
	gotCache, err := svc.Get(adminCtx, connect.NewRequest(&v1.KVGetRequest{Namespace: "cache", Key: "k"}))
	if err != nil || gotCache.Msg.GetFound() {
		t.Fatalf("Get(cache) after re-add = (%+v, %v), want not found", gotCache, err)
	}
	reacquired, err := svc.LeaseAcquire(adminCtx, connect.NewRequest(&v1.LeaseAcquireRequest{
		Namespace: "cache", Name: "a", Holder: "h", TtlSeconds: 5,
	}))
	if err != nil || !reacquired.Msg.GetAcquired() || reacquired.Msg.GetFencingToken() != 1 {
		t.Fatalf("LeaseAcquire after namespace purge = (%+v, %v), want token 1", reacquired, err)
	}
	gotSessions, err := svc.Get(adminCtx, connect.NewRequest(&v1.KVGetRequest{Namespace: "sessions", Key: "s"}))
	if err != nil || !gotSessions.Msg.GetFound() || string(gotSessions.Msg.GetValue()) != "v" {
		t.Fatalf("Get(sessions) after cache purge = (%+v, %v), want preserved value", gotSessions, err)
	}

	// Act: explicit PurgeNamespace clears active namespace data and fence rows.
	if err := svc.PurgeNamespace(ctx, "cache"); err != nil {
		t.Fatalf("PurgeNamespace(cache) error = %v", err)
	}
	if _, token, _, acquired, err := kvStore.AcquireLease(ctx, "cache", "a", "h", time.Second); err != nil || !acquired || token != 1 {
		t.Fatalf("AcquireLease after explicit purge = (token %d, acquired %v, err %v), want token 1", token, acquired, err)
	}
}
