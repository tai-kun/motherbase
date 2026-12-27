package principal

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestPrincipalMethods(t *testing.T) {
	anon := Anonymous()
	if anon.Kind != KindAnonymous || anon.IsAuthenticated() || anon.IsHuman() || anon.IsAdmin() {
		t.Fatalf("Anonymous() = %+v", anon)
	}
	zero := Principal{}
	if zero.IsAuthenticated() || zero.IsHuman() || zero.IsAdmin() {
		t.Fatalf("zero Principal should be unauthenticated: %+v", zero)
	}

	tests := []struct {
		name      string
		principal Principal
		wantAuth  bool
		wantHuman bool
		wantAdmin bool
	}{
		{name: "session viewer", principal: Principal{Kind: KindSession, Role: RoleViewer}, wantAuth: true, wantHuman: true},
		{name: "session admin", principal: Principal{Kind: KindSession, Role: RoleAdmin}, wantAuth: true, wantHuman: true, wantAdmin: true},
		{name: "session operator", principal: Principal{Kind: KindSession, Role: RoleOperator}, wantAuth: true, wantHuman: true},
		{name: "api token", principal: Principal{Kind: KindAPIToken, Role: RoleOperator}, wantAuth: true, wantHuman: true},
		{name: "perimeter", principal: Principal{Kind: KindPerimeter, Email: "a@example.com", Role: RoleViewer}, wantAuth: true, wantHuman: true},
		{name: "capability", principal: Principal{Kind: KindCapability, Workload: "api", Role: RoleAdmin}, wantAuth: true, wantHuman: false, wantAdmin: true},
		{name: "anonymous with admin role", principal: Principal{Kind: KindAnonymous, Role: RoleAdmin}, wantAuth: false, wantHuman: false, wantAdmin: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.principal.IsAuthenticated(); got != tt.wantAuth {
				t.Errorf("IsAuthenticated() = %v, want %v", got, tt.wantAuth)
			}
			if got := tt.principal.IsHuman(); got != tt.wantHuman {
				t.Errorf("IsHuman() = %v, want %v", got, tt.wantHuman)
			}
			if got := tt.principal.IsAdmin(); got != tt.wantAdmin {
				t.Errorf("IsAdmin() = %v, want %v", got, tt.wantAdmin)
			}
		})
	}
}

func TestContextHelpers(t *testing.T) {
	// Arrange
	expires := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	want := Principal{
		Kind:      KindSession,
		UserID:    "u1",
		TokenID:   "t1",
		Username:  "alice",
		Email:     "alice@example.com",
		Role:      RoleAdmin,
		Workload:  "api",
		ExpiresAt: expires,
	}

	// Act
	ctx := WithContext(context.Background(), want)
	got, ok := FromContext(ctx)

	// Assert
	if !ok || got != want {
		t.Fatalf("FromContext() = (%+v, %v), want (%+v, true)", got, ok, want)
	}

	// Act empty context
	if got, ok := FromContext(context.Background()); ok || got != (Principal{}) {
		t.Fatalf("FromContext(background) = (%+v, %v), want zero/false", got, ok)
	}
	var nilCtx context.Context
	if got, ok := FromContext(nilCtx); ok || got != (Principal{}) {
		t.Fatalf("FromContext(nil) = (%+v, %v), want zero/false", got, ok)
	}

	// Act nil context
	ctx = WithContext(nilCtx, want)
	if got, ok := FromContext(ctx); !ok || got != want {
		t.Fatalf("WithContext(nil) round trip = (%+v, %v)", got, ok)
	}

	// Act overwrite
	replacement := Principal{Kind: KindAPIToken, Role: RoleViewer}
	overwritten := WithContext(ctx, replacement)
	if got, _ := FromContext(ctx); got != want {
		t.Fatal("WithContext mutated parent context")
	}
	if got, _ := FromContext(overwritten); got != replacement {
		t.Fatalf("overwritten principal = %+v", got)
	}
}

func TestBindingResourceToAuthorization(t *testing.T) {
	tests := []struct {
		kind string
		name string
		want string
	}{
		{kind: "databases", name: "main", want: "sqlite:main"},
		{kind: "kv", name: "cache", want: "kv:cache"},
		{kind: "buckets", name: "assets", want: "s3:assets"},
		{kind: "crdts", name: "notes", want: "crdt:notes"},
		{kind: "topics", name: "events.notes", want: "topic:events.notes"},
		{kind: "unknown", name: "x", want: ""},
		{kind: "service", name: "api", want: ""},
		{kind: "", name: "", want: ""},
	}
	for _, tt := range tests {
		if got := BindingResourceToAuthorization(tt.kind, tt.name); got != tt.want {
			t.Errorf("BindingResourceToAuthorization(%q, %q) = %q, want %q", tt.kind, tt.name, got, tt.want)
		}
	}
	if got := ResourceService("api"); got != "service:api" {
		t.Fatalf("ResourceService() = %q", got)
	}
	if ActionRead != "read" || ActionWrite != "write" || ActionInvoke != "invoke" {
		t.Fatalf("action constants changed: %q %q %q", ActionRead, ActionWrite, ActionInvoke)
	}
}

type fakeAuthorizer struct {
	allowed  bool
	canCalls int
	lastP    Principal
	lastRes  string
	lastAct  string
}

func (f *fakeAuthorizer) Can(p Principal, resource, action string) bool { //nolint:gocritic // interface signature uses value Principal
	f.canCalls++
	f.lastP = p
	f.lastRes = resource
	f.lastAct = action
	return f.allowed
}

func (f *fakeAuthorizer) CanInvoke(string, string, string, string) bool { return false }

func TestAuthorize(t *testing.T) {
	user := Principal{Kind: KindSession, UserID: "u1", Role: RoleViewer}

	tests := []struct {
		name      string
		principal Principal
		authz     Authorizer
		wantErr   error
	}{
		{name: "anonymous", principal: Anonymous(), authz: &fakeAuthorizer{allowed: true}, wantErr: ErrUnauthenticated},
		{name: "zero principal", principal: Principal{}, authz: &fakeAuthorizer{allowed: true}, wantErr: ErrUnauthenticated},
		{name: "nil authorizer", principal: user, authz: nil, wantErr: ErrForbidden},
		{name: "denied", principal: user, authz: &fakeAuthorizer{allowed: false}, wantErr: ErrForbidden},
		{name: "allowed", principal: user, authz: &fakeAuthorizer{allowed: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			err := Authorize(tt.principal, tt.authz, "sqlite:main", ActionRead)

			// Assert
			if tt.wantErr == nil {
				if err != nil {
					t.Fatalf("Authorize() error = %v, want nil", err)
				}
				return
			}
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Authorize() error = %v, want %v", err, tt.wantErr)
			}
		})
	}

	// Arrange/Act verify authorizer invocation args
	authz := &fakeAuthorizer{allowed: true}
	if err := Authorize(user, authz, ResourceSQLite("main"), ActionWrite); err != nil {
		t.Fatalf("Authorize() error = %v", err)
	}
	if authz.canCalls != 1 || authz.lastP != user || authz.lastRes != "sqlite:main" || authz.lastAct != ActionWrite {
		t.Fatalf("authorizer called with %+v", authz)
	}
}
