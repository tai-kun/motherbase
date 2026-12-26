package kv

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/tai-kun/motherbase/gen/go/motherbase/v1"
	"github.com/tai-kun/motherbase/internal/configspec"
	"github.com/tai-kun/motherbase/internal/principal"
)

func kvSpec() *configspec.Spec {
	return &configspec.Spec{
		KeyValues: map[string]configspec.KeyValueSpec{
			"cache":    {},
			"sessions": {},
		},
	}
}

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func newTestClock() *testClock {
	return &testClock{now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

type kvMatrixAuthorizer struct{}

func (kvMatrixAuthorizer) Can(p principal.Principal, _ string, action string) bool { //nolint:gocritic // Interface method signature uses value Principal.
	switch p.Kind {
	case principal.KindSession, principal.KindAPIToken, principal.KindPerimeter:
		switch p.Role {
		case principal.RoleAdmin, principal.RoleOperator:
			return true
		case principal.RoleViewer:
			return action == principal.ActionRead
		}
	case principal.KindCapability:
		switch p.Workload {
		case "reader":
			return action == principal.ActionRead
		case "writer":
			return true
		}
	}
	return false
}

func (kvMatrixAuthorizer) CanInvoke(string, string, string, string) bool { return false }

func adminPrincipal() principal.Principal {
	return principal.Principal{Kind: principal.KindSession, UserID: "u1", Role: principal.RoleAdmin}
}

func withPrincipal(p principal.Principal) context.Context { //nolint:gocritic // Test helper matches value Principal API.
	return principal.WithContext(context.Background(), p)
}

func newTestService(t *testing.T, clock *testClock, authz principal.Authorizer) *Service {
	t.Helper()
	now := time.Now
	if clock != nil {
		now = clock.Now
	}
	svc := NewService(Options{
		Spec:   kvSpec,
		Authz:  authz,
		Now:    now,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	t.Cleanup(func() {
		if err := svc.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	})
	return svc
}

func TestServiceTTLAndCRUD(t *testing.T) {
	// Arrange
	clock := newTestClock()
	svc := newTestService(t, clock, kvMatrixAuthorizer{})
	ctx := withPrincipal(adminPrincipal())

	// Act: Set without TTL and Get
	value := []byte{0x00, 0x01, 0xff}
	setResp, err := svc.Set(ctx, connect.NewRequest(&v1.KVSetRequest{Namespace: "cache", Key: "bin", Value: value}))
	if err != nil {
		t.Fatalf("Set() error = %v", err)
	}
	if setResp.Msg.GetExpiresAt() != "" {
		t.Fatalf("Set() no-ttl expires_at = %q, want empty", setResp.Msg.GetExpiresAt())
	}
	getResp, err := svc.Get(ctx, connect.NewRequest(&v1.KVGetRequest{Namespace: "cache", Key: "bin"}))
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	if !getResp.Msg.GetFound() || !bytes.Equal(getResp.Msg.GetValue(), value) || getResp.Msg.GetExpiresAt() != "" {
		t.Fatalf("Get() = %+v, want found binary value and empty expiry", getResp.Msg)
	}

	// Act: overwrite updates value
	if _, err := svc.Set(ctx, connect.NewRequest(&v1.KVSetRequest{Namespace: "cache", Key: "bin", Value: []byte("v2")})); err != nil {
		t.Fatalf("overwrite Set() error = %v", err)
	}
	getResp, err = svc.Get(ctx, connect.NewRequest(&v1.KVGetRequest{Namespace: "cache", Key: "bin"}))
	if err != nil || string(getResp.Msg.GetValue()) != "v2" {
		t.Fatalf("overwritten Get() = (%+v, %v)", getResp, err)
	}

	// Act: Delete semantics
	delResp, err := svc.Delete(ctx, connect.NewRequest(&v1.KVDeleteRequest{Namespace: "cache", Key: "bin"}))
	if err != nil || !delResp.Msg.GetDeleted() {
		t.Fatalf("Delete() = (%+v, %v), want deleted true", delResp, err)
	}
	delResp, err = svc.Delete(ctx, connect.NewRequest(&v1.KVDeleteRequest{Namespace: "cache", Key: "bin"}))
	if err != nil || delResp.Msg.GetDeleted() {
		t.Fatalf("second Delete() = (%+v, %v), want deleted false", delResp, err)
	}
	getResp, err = svc.Get(ctx, connect.NewRequest(&v1.KVGetRequest{Namespace: "cache", Key: "bin"}))
	if err != nil || getResp.Msg.GetFound() {
		t.Fatalf("Get after Delete = (%+v, %v), want found false", getResp, err)
	}

	// Act: TTL exact boundaries with injected clock
	ttlResp, err := svc.Set(ctx, connect.NewRequest(&v1.KVSetRequest{Namespace: "cache", Key: "ttl", Value: []byte("x"), TtlSeconds: 10}))
	if err != nil {
		t.Fatalf("TTL Set() error = %v", err)
	}
	wantExpiry := clock.Now().Add(10 * time.Second)
	gotExpiry, err := time.Parse(time.RFC3339Nano, ttlResp.Msg.GetExpiresAt())
	if err != nil || !gotExpiry.Equal(wantExpiry) {
		t.Fatalf("TTL expires_at = %q (parsed %v, err %v), want %v", ttlResp.Msg.GetExpiresAt(), gotExpiry, err, wantExpiry)
	}
	clock.Advance(9 * time.Second)
	if getResp, err = svc.Get(ctx, connect.NewRequest(&v1.KVGetRequest{Namespace: "cache", Key: "ttl"})); err != nil || !getResp.Msg.GetFound() {
		t.Fatalf("Get before expiry = (%+v, %v), want found", getResp, err)
	}
	clock.Advance(time.Second)
	if getResp, err = svc.Get(ctx, connect.NewRequest(&v1.KVGetRequest{Namespace: "cache", Key: "ttl"})); err != nil || getResp.Msg.GetFound() || len(getResp.Msg.GetValue()) != 0 {
		t.Fatalf("Get at expiry = (%+v, %v), want expired/missing", getResp, err)
	}
	if delResp, err = svc.Delete(ctx, connect.NewRequest(&v1.KVDeleteRequest{Namespace: "cache", Key: "ttl"})); err != nil || delResp.Msg.GetDeleted() {
		t.Fatalf("Delete expired = (%+v, %v), want deleted false", delResp, err)
	}

	// Act: Set with ttl 0 after TTL clears expiry
	if _, err := svc.Set(ctx, connect.NewRequest(&v1.KVSetRequest{Namespace: "cache", Key: "ttl", Value: []byte("y"), TtlSeconds: 5})); err != nil {
		t.Fatalf("Set ttl 5 error = %v", err)
	}
	clearResp, err := svc.Set(ctx, connect.NewRequest(&v1.KVSetRequest{Namespace: "cache", Key: "ttl", Value: []byte("z")}))
	if err != nil || clearResp.Msg.GetExpiresAt() != "" {
		t.Fatalf("Set clear ttl = (%+v, %v)", clearResp, err)
	}
	clock.Advance(24 * time.Hour)
	if getResp, err = svc.Get(ctx, connect.NewRequest(&v1.KVGetRequest{Namespace: "cache", Key: "ttl"})); err != nil || !getResp.Msg.GetFound() || string(getResp.Msg.GetValue()) != "z" {
		t.Fatalf("Get after clearing TTL = (%+v, %v)", getResp, err)
	}

	// Act: validation and unknown namespace
	if _, err := svc.Set(ctx, connect.NewRequest(&v1.KVSetRequest{Namespace: "cache", Key: "k", TtlSeconds: -1})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("negative ttl error = %v, want InvalidArgument", err)
	}
	if _, err := svc.Set(ctx, connect.NewRequest(&v1.KVSetRequest{Namespace: "cache", Key: ""})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("empty key error = %v, want InvalidArgument", err)
	}
	if _, err := svc.Get(ctx, connect.NewRequest(&v1.KVGetRequest{Namespace: "missing", Key: "k"})); connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("unknown namespace error = %v, want NotFound", err)
	}
}

func TestServiceLeasesFencingAndExpiry(t *testing.T) {
	// Arrange
	clock := newTestClock()
	svc := newTestService(t, clock, kvMatrixAuthorizer{})
	ctx := withPrincipal(adminPrincipal())

	// Act: acquire
	acquire, err := svc.LeaseAcquire(ctx, connect.NewRequest(&v1.LeaseAcquireRequest{
		Namespace: "cache", Name: "lock", Holder: "h1", TtlSeconds: 10,
	}))
	if err != nil {
		t.Fatalf("LeaseAcquire() error = %v", err)
	}
	if !acquire.Msg.GetAcquired() || acquire.Msg.GetLeaseId() == "" || acquire.Msg.GetFencingToken() != 1 {
		t.Fatalf("first acquire = %+v", acquire.Msg)
	}
	if _, err := hex.DecodeString(acquire.Msg.GetLeaseId()); err != nil {
		t.Fatalf("lease_id %q is not hex: %v", acquire.Msg.GetLeaseId(), err)
	}
	firstID := acquire.Msg.GetLeaseId()
	expiresAt, err := time.Parse(time.RFC3339Nano, acquire.Msg.GetExpiresAt())
	if err != nil || !expiresAt.Equal(clock.Now().Add(10*time.Second)) {
		t.Fatalf("first expires_at = %q (err %v)", acquire.Msg.GetExpiresAt(), err)
	}

	// Act: contention
	for _, holder := range []string{"h2", "h1"} {
		resp, err := svc.LeaseAcquire(ctx, connect.NewRequest(&v1.LeaseAcquireRequest{
			Namespace: "cache", Name: "lock", Holder: holder, TtlSeconds: 10,
		}))
		if err != nil {
			t.Fatalf("contended LeaseAcquire(%q) error = %v", holder, err)
		}
		if resp.Msg.GetAcquired() || resp.Msg.GetLeaseId() != "" || resp.Msg.GetFencingToken() != 0 || resp.Msg.GetExpiresAt() != "" {
			t.Fatalf("contended LeaseAcquire(%q) = %+v, want not acquired with empty fields", holder, resp.Msg)
		}
	}

	// Act: renew wrong and right
	renewWrong, err := svc.LeaseRenew(ctx, connect.NewRequest(&v1.LeaseRenewRequest{
		Namespace: "cache", Name: "lock", LeaseId: "wrong", TtlSeconds: 20,
	}))
	if err != nil || renewWrong.Msg.GetRenewed() || renewWrong.Msg.GetExpiresAt() != "" {
		t.Fatalf("renew wrong = (%+v, %v)", renewWrong, err)
	}
	clock.Advance(5 * time.Second)
	renew, err := svc.LeaseRenew(ctx, connect.NewRequest(&v1.LeaseRenewRequest{
		Namespace: "cache", Name: "lock", LeaseId: firstID, TtlSeconds: 20,
	}))
	if err != nil || !renew.Msg.GetRenewed() {
		t.Fatalf("renew right = (%+v, %v)", renew, err)
	}
	wantRenewed := clock.Now().Add(20 * time.Second)
	gotRenewed, err := time.Parse(time.RFC3339Nano, renew.Msg.GetExpiresAt())
	if err != nil || !gotRenewed.Equal(wantRenewed) {
		t.Fatalf("renewed expires_at = %q (err %v), want %v", renew.Msg.GetExpiresAt(), err, wantRenewed)
	}

	// Act: expiry allows reacquire with higher fencing token
	clock.Advance(20 * time.Second)
	renewExpired, err := svc.LeaseRenew(ctx, connect.NewRequest(&v1.LeaseRenewRequest{
		Namespace: "cache", Name: "lock", LeaseId: firstID, TtlSeconds: 20,
	}))
	if err != nil || renewExpired.Msg.GetRenewed() {
		t.Fatalf("renew expired = (%+v, %v), want renewed false", renewExpired, err)
	}
	releaseExpired, err := svc.LeaseRelease(ctx, connect.NewRequest(&v1.LeaseReleaseRequest{
		Namespace: "cache", Name: "lock", LeaseId: firstID,
	}))
	if err != nil || releaseExpired.Msg.GetReleased() {
		t.Fatalf("release expired = (%+v, %v), want released false", releaseExpired, err)
	}
	second, err := svc.LeaseAcquire(ctx, connect.NewRequest(&v1.LeaseAcquireRequest{
		Namespace: "cache", Name: "lock", Holder: "h2", TtlSeconds: 10,
	}))
	if err != nil || !second.Msg.GetAcquired() || second.Msg.GetFencingToken() != 2 || second.Msg.GetLeaseId() == firstID {
		t.Fatalf("second acquire = (%+v, %v)", second, err)
	}
	secondID := second.Msg.GetLeaseId()

	// Act: release matching, wrong, and duplicate
	releaseWrong, err := svc.LeaseRelease(ctx, connect.NewRequest(&v1.LeaseReleaseRequest{
		Namespace: "cache", Name: "lock", LeaseId: firstID,
	}))
	if err != nil || releaseWrong.Msg.GetReleased() {
		t.Fatalf("release wrong = (%+v, %v), want released false", releaseWrong, err)
	}
	release, err := svc.LeaseRelease(ctx, connect.NewRequest(&v1.LeaseReleaseRequest{
		Namespace: "cache", Name: "lock", LeaseId: secondID,
	}))
	if err != nil || !release.Msg.GetReleased() {
		t.Fatalf("release matching = (%+v, %v), want released true", release, err)
	}
	releaseAgain, err := svc.LeaseRelease(ctx, connect.NewRequest(&v1.LeaseReleaseRequest{
		Namespace: "cache", Name: "lock", LeaseId: secondID,
	}))
	if err != nil || releaseAgain.Msg.GetReleased() {
		t.Fatalf("release again = (%+v, %v), want released false", releaseAgain, err)
	}
	third, err := svc.LeaseAcquire(ctx, connect.NewRequest(&v1.LeaseAcquireRequest{
		Namespace: "cache", Name: "lock", Holder: "h3", TtlSeconds: 10,
	}))
	if err != nil || !third.Msg.GetAcquired() || third.Msg.GetFencingToken() != 3 {
		t.Fatalf("third acquire = (%+v, %v), want fence 3", third, err)
	}

	// Act: independent names and namespaces
	otherName, err := svc.LeaseAcquire(ctx, connect.NewRequest(&v1.LeaseAcquireRequest{
		Namespace: "cache", Name: "other", Holder: "h1", TtlSeconds: 10,
	}))
	if err != nil || !otherName.Msg.GetAcquired() || otherName.Msg.GetFencingToken() != 1 {
		t.Fatalf("other name acquire = (%+v, %v)", otherName, err)
	}
	otherNS, err := svc.LeaseAcquire(ctx, connect.NewRequest(&v1.LeaseAcquireRequest{
		Namespace: "sessions", Name: "lock", Holder: "h1", TtlSeconds: 10,
	}))
	if err != nil || !otherNS.Msg.GetAcquired() || otherNS.Msg.GetFencingToken() != 1 {
		t.Fatalf("other namespace acquire = (%+v, %v)", otherNS, err)
	}

	// Act: validation
	for name, req := range map[string]*v1.LeaseAcquireRequest{
		"zero ttl":     {Namespace: "cache", Name: "v", Holder: "h", TtlSeconds: 0},
		"negative ttl": {Namespace: "cache", Name: "v", Holder: "h", TtlSeconds: -2},
		"empty holder": {Namespace: "cache", Name: "v", Holder: "", TtlSeconds: 5},
		"empty name":   {Namespace: "cache", Name: "", Holder: "h", TtlSeconds: 5},
	} {
		if _, err := svc.LeaseAcquire(ctx, connect.NewRequest(req)); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("LeaseAcquire %s error = %v, want InvalidArgument", name, err)
		}
	}
	if _, err := svc.LeaseRenew(ctx, connect.NewRequest(&v1.LeaseRenewRequest{
		Namespace: "cache", Name: "lock", LeaseId: third.Msg.GetLeaseId(), TtlSeconds: 0,
	})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("LeaseRenew zero ttl error = %v, want InvalidArgument", err)
	}
}

func TestAuthMatrix(t *testing.T) {
	clock := newTestClock()
	svc := newTestService(t, clock, kvMatrixAuthorizer{})
	adminCtx := withPrincipal(adminPrincipal())
	if _, err := svc.Set(adminCtx, connect.NewRequest(&v1.KVSetRequest{Namespace: "cache", Key: "seed", Value: []byte("v")})); err != nil {
		t.Fatalf("seed Set() error = %v", err)
	}

	viewer := principal.Principal{Kind: principal.KindSession, UserID: "v", Role: principal.RoleViewer}
	operator := principal.Principal{Kind: principal.KindSession, UserID: "o", Role: principal.RoleOperator}
	reader := principal.Principal{Kind: principal.KindCapability, Workload: "reader"}
	writer := principal.Principal{Kind: principal.KindCapability, Workload: "writer"}
	denied := principal.Principal{Kind: principal.KindCapability, Workload: "denied"}
	okCode := connect.Code(0)

	type call struct {
		name string
		fn   func() error
		want connect.Code
	}
	get := func(ctx context.Context) error {
		_, err := svc.Get(ctx, connect.NewRequest(&v1.KVGetRequest{Namespace: "cache", Key: "seed"}))
		return err
	}
	set := func(ctx context.Context) error {
		_, err := svc.Set(ctx, connect.NewRequest(&v1.KVSetRequest{Namespace: "cache", Key: "k", Value: []byte("x")}))
		return err
	}
	del := func(ctx context.Context) error {
		_, err := svc.Delete(ctx, connect.NewRequest(&v1.KVDeleteRequest{Namespace: "cache", Key: "k"}))
		return err
	}
	acquire := func(ctx context.Context) error {
		_, err := svc.LeaseAcquire(ctx, connect.NewRequest(&v1.LeaseAcquireRequest{
			Namespace: "cache", Name: "auth-lock", Holder: "h", TtlSeconds: 30,
		}))
		return err
	}
	renew := func(ctx context.Context) error {
		_, err := svc.LeaseRenew(ctx, connect.NewRequest(&v1.LeaseRenewRequest{
			Namespace: "cache", Name: "auth-lock", LeaseId: "any", TtlSeconds: 30,
		}))
		return err
	}
	release := func(ctx context.Context) error {
		_, err := svc.LeaseRelease(ctx, connect.NewRequest(&v1.LeaseReleaseRequest{
			Namespace: "cache", Name: "auth-lock", LeaseId: "any",
		}))
		return err
	}

	cases := []call{
		{name: "anonymous get", fn: func() error { return get(context.Background()) }, want: connect.CodeUnauthenticated},
		{name: "missing principal set", fn: func() error { return set(context.Background()) }, want: connect.CodeUnauthenticated},
		{name: "anonymous lease", fn: func() error { return acquire(context.Background()) }, want: connect.CodeUnauthenticated},
		{name: "viewer get", fn: func() error { return get(withPrincipal(viewer)) }, want: okCode},
		{name: "viewer set denied", fn: func() error { return set(withPrincipal(viewer)) }, want: connect.CodePermissionDenied},
		{name: "viewer delete denied", fn: func() error { return del(withPrincipal(viewer)) }, want: connect.CodePermissionDenied},
		{name: "viewer acquire denied", fn: func() error { return acquire(withPrincipal(viewer)) }, want: connect.CodePermissionDenied},
		{name: "viewer renew denied", fn: func() error { return renew(withPrincipal(viewer)) }, want: connect.CodePermissionDenied},
		{name: "viewer release denied", fn: func() error { return release(withPrincipal(viewer)) }, want: connect.CodePermissionDenied},
		{name: "operator set", fn: func() error { return set(withPrincipal(operator)) }, want: okCode},
		{name: "admin set", fn: func() error { return set(adminCtx) }, want: okCode},
		{name: "capability reader get", fn: func() error { return get(withPrincipal(reader)) }, want: okCode},
		{name: "capability reader set denied", fn: func() error { return set(withPrincipal(reader)) }, want: connect.CodePermissionDenied},
		{name: "capability reader delete denied", fn: func() error { return del(withPrincipal(reader)) }, want: connect.CodePermissionDenied},
		{name: "capability reader acquire denied", fn: func() error { return acquire(withPrincipal(reader)) }, want: connect.CodePermissionDenied},
		{name: "capability reader renew denied", fn: func() error { return renew(withPrincipal(reader)) }, want: connect.CodePermissionDenied},
		{name: "capability reader release denied", fn: func() error { return release(withPrincipal(reader)) }, want: connect.CodePermissionDenied},
		{name: "capability writer get", fn: func() error { return get(withPrincipal(writer)) }, want: okCode},
		{name: "capability writer set", fn: func() error { return set(withPrincipal(writer)) }, want: okCode},
		{name: "capability writer delete", fn: func() error { return del(withPrincipal(writer)) }, want: okCode},
		{name: "capability writer acquire", fn: func() error { return acquire(withPrincipal(writer)) }, want: okCode},
		{name: "capability writer renew", fn: func() error { return renew(withPrincipal(writer)) }, want: okCode},
		{name: "capability writer release", fn: func() error { return release(withPrincipal(writer)) }, want: okCode},
		{name: "capability denied get", fn: func() error { return get(withPrincipal(denied)) }, want: connect.CodePermissionDenied},
		{name: "capability denied set", fn: func() error { return set(withPrincipal(denied)) }, want: connect.CodePermissionDenied},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.fn()
			if tc.want == okCode {
				if err != nil {
					t.Fatalf("error = %v, want nil", err)
				}
				return
			}
			if connect.CodeOf(err) != tc.want {
				t.Fatalf("code = %v (err %v), want %v", connect.CodeOf(err), err, tc.want)
			}
		})
	}

	// Act unknown namespace with admin allowed
	_, err := svc.Set(adminCtx, connect.NewRequest(&v1.KVSetRequest{Namespace: "missing", Key: "k"}))
	if connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("unknown namespace error = %v, want NotFound", err)
	}

	// Act nil authorizer denies authenticated callers
	noAuth := newTestService(t, clock, nil)
	_, err = noAuth.Get(adminCtx, connect.NewRequest(&v1.KVGetRequest{Namespace: "cache", Key: "seed"}))
	if connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("nil authz Get error = %v, want PermissionDenied", err)
	}
}

func TestStoreConcurrentLeaseAndCRUD(t *testing.T) {
	// Arrange
	store := New(Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	defer store.Close()

	// Act: only one goroutine acquires the lease
	const contenders = 32
	start := make(chan struct{})
	results := make(chan string, contenders)
	tokens := make(chan int64, contenders)
	leaseErrs := make(chan error, contenders)
	var wg sync.WaitGroup
	for i := range contenders {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			<-start
			leaseID, token, _, acquired, err := store.AcquireLease(context.Background(), "cache", "hot", "h"+string(rune('A'+id%26)), time.Second)
			if err != nil {
				leaseErrs <- err
				return
			}
			if acquired {
				results <- leaseID
				tokens <- token
			}
		}(i)
	}
	close(start)
	wg.Wait()
	close(results)
	close(tokens)
	close(leaseErrs)
	for err := range leaseErrs {
		t.Errorf("AcquireLease error = %v", err)
	}

	var winners []string
	for id := range results {
		winners = append(winners, id)
	}
	var winningTokens []int64
	for token := range tokens {
		winningTokens = append(winningTokens, token)
	}
	// Assert
	if len(winners) != 1 || len(winningTokens) != 1 || winningTokens[0] != 1 {
		t.Fatalf("concurrent acquires = winners %v tokens %v, want exactly one fence 1", winners, winningTokens)
	}
	if released, err := store.ReleaseLease("cache", "hot", winners[0]); err != nil || !released {
		t.Fatalf("ReleaseLease winner = (%v, %v), want released", released, err)
	}

	// Act: next acquisition gets fencing token 2
	secondID, secondToken, _, acquired, err := store.AcquireLease(context.Background(), "cache", "hot", "next", time.Second)
	if err != nil || !acquired || secondToken != 2 || secondID == winners[0] {
		t.Fatalf("second acquire = (%q, %d, %v, %v), want fence 2 and new id", secondID, secondToken, acquired, err)
	}
	if released, err := store.ReleaseLease("cache", "hot", secondID); err != nil || !released {
		t.Fatalf("ReleaseLease second = (%v, %v), want released", released, err)
	}

	// Act: concurrent independent key operations
	var keyWG sync.WaitGroup
	errCh := make(chan error, 8)
	for g := range 8 {
		keyWG.Add(1)
		go func(worker int) {
			defer keyWG.Done()
			for i := range 50 {
				key := "key-" + string(rune('a'+worker)) + "-" + string(rune('0'+i%10))
				if _, err := store.Put("ns", key, []byte(key), time.Minute); err != nil {
					errCh <- err
					return
				}
				got, _, ok, err := store.Lookup("ns", key)
				if err != nil {
					errCh <- err
					return
				}
				if !ok || string(got) != key {
					errCh <- errors.New("unexpected concurrent Get value")
					return
				}
				if i%3 == 0 {
					if _, err := store.Remove("ns", key); err != nil {
						errCh <- err
						return
					}
				}
			}
		}(g)
	}
	keyWG.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}
}

func TestStoreCopiesAndDirectNamespaceCreation(t *testing.T) {
	// Arrange
	store := New(Options{})
	defer store.Close()
	src := []byte("abc")

	// Act: Put copies input and Lookup copies output
	if _, err := store.Put("new-namespace", "k", src, 0); err != nil {
		t.Fatalf("Put error = %v", err)
	}
	src[0] = 'z'
	got, _, ok, err := store.Lookup("new-namespace", "k")
	if err != nil || !ok || string(got) != "abc" {
		t.Fatalf("Lookup after mutating source = (%q, %v, %v), want abc", got, ok, err)
	}
	got[0] = 'y'
	again, _, ok, err := store.Lookup("new-namespace", "k")
	if err != nil || !ok || string(again) != "abc" {
		t.Fatalf("Lookup after mutating returned slice = (%q, %v, %v), want abc", again, ok, err)
	}
	deleted, err := store.Remove("new-namespace", "k")
	if err != nil || !deleted {
		t.Fatalf("Remove existing key = (%v, %v), want true", deleted, err)
	}
	deleted, err = store.Remove("new-namespace", "k")
	if err != nil || deleted {
		t.Fatalf("Remove missing key = (%v, %v), want false", deleted, err)
	}
	if _, _, ok, err := store.Lookup("new-namespace", "k"); err != nil || ok {
		t.Fatalf("Lookup deleted key = (%v, %v), want not found", ok, err)
	}
}

func countStoreEntries(store *Store) int {
	total := 0
	for i := range store.shards {
		sh := &store.shards[i]
		sh.mu.Lock()
		total += len(sh.items) + len(sh.leases)
		sh.mu.Unlock()
	}
	return total
}

func TestStoreJanitorAndClose(t *testing.T) {
	// Arrange
	clock := newTestClock()
	store := New(Options{
		Now:             clock.Now,
		JanitorInterval: 2 * time.Millisecond,
		Logger:          slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if _, err := store.Put("cache", "k", []byte("v"), time.Second); err != nil {
		t.Fatalf("Put error = %v", err)
	}
	if _, _, _, acquired, err := store.AcquireLease(context.Background(), "cache", "lock", "h", time.Second); err != nil || !acquired {
		t.Fatalf("AcquireLease = (%v, %v), want acquired", acquired, err)
	}
	if got := countStoreEntries(store); got != 2 {
		t.Fatalf("entries before expiry = %d, want 2", got)
	}

	// Act: advance clock and let janitor sweep
	clock.Advance(2 * time.Second)
	deadline := time.Now().Add(time.Second)
	for countStoreEntries(store) != 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}

	// Assert
	if got := countStoreEntries(store); got != 0 {
		t.Fatalf("entries after janitor sweep = %d, want 0", got)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("second Close() error = %v", err)
	}

	// Act: store without janitor closes cleanly
	quiet := New(Options{})
	if err := quiet.Close(); err != nil {
		t.Fatalf("quiet Close() error = %v", err)
	}
}
