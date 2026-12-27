// Package principal defines shared authentication and authorization contracts
// used by all MotherBase services.
package principal

import (
	"context"
	"errors"
	"time"
)

// Kind identifies the authentication mechanism of a principal.
type Kind string

const (
	// KindAnonymous is an unauthenticated caller.
	KindAnonymous Kind = "anonymous"
	// KindSession is an interactive browser session.
	KindSession Kind = "session"
	// KindAPIToken is a personal or service API token.
	KindAPIToken Kind = "api_token"
	// KindPerimeter is a caller authenticated by a trusted edge provider.
	KindPerimeter Kind = "perimeter"
	// KindCapability is an internal workload presenting a capability token.
	KindCapability Kind = "capability"
)

// Role identifies a principal's RBAC role.
type Role string

const (
	// RoleAdmin has full administrative access.
	RoleAdmin Role = "admin"
	// RoleOperator manages workloads and data resources.
	RoleOperator Role = "operator"
	// RoleViewer has read-only access.
	RoleViewer Role = "viewer"
)

// Principal is an authenticated actor or anonymous caller.
type Principal struct {
	Kind      Kind      `json:"kind" yaml:"kind"`
	UserID    string    `json:"user_id,omitempty" yaml:"user_id,omitempty"`
	TokenID   string    `json:"token_id,omitempty" yaml:"token_id,omitempty"`
	Username  string    `json:"username,omitempty" yaml:"username,omitempty"`
	Email     string    `json:"email,omitempty" yaml:"email,omitempty"`
	Role      Role      `json:"role,omitempty" yaml:"role,omitempty"`
	Workload  string    `json:"workload,omitempty" yaml:"workload,omitempty"`
	ExpiresAt time.Time `json:"expires_at,omitempty" yaml:"expires_at,omitempty"`
}

// Anonymous returns an unauthenticated principal.
func Anonymous() Principal {
	return Principal{Kind: KindAnonymous}
}

// IsAuthenticated reports whether the principal is anything other than anonymous.
func (p Principal) IsAuthenticated() bool { //nolint:gocritic // value receiver keeps Principal method sets usable on values
	return p.Kind != "" && p.Kind != KindAnonymous
}

// IsHuman reports whether the principal represents a human user.
func (p Principal) IsHuman() bool { //nolint:gocritic // value receiver keeps Principal method sets usable on values
	switch p.Kind {
	case KindSession, KindAPIToken, KindPerimeter:
		return true
	default:
		return false
	}
}

// IsAdmin reports whether the principal is authenticated with the admin role.
func (p Principal) IsAdmin() bool { //nolint:gocritic // value receiver keeps Principal method sets usable on values
	return p.IsAuthenticated() && p.Role == RoleAdmin
}

type contextKey struct{}

// WithContext returns a child context carrying the principal.
func WithContext(ctx context.Context, p Principal) context.Context { //nolint:gocritic // public API takes Principal by value
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, contextKey{}, p)
}

// FromContext retrieves the principal stored in a context.
func FromContext(ctx context.Context) (Principal, bool) {
	if ctx == nil {
		return Principal{}, false
	}
	p, ok := ctx.Value(contextKey{}).(Principal)
	return p, ok
}

// Authorizer evaluates resource and invocation permissions. Capability tokens
// are validated by the implementation.
type Authorizer interface {
	// Can reports whether the principal may perform action on resource.
	Can(p Principal, resource, action string) bool
	// CanInvoke reports whether the caller workload may call target service method path.
	CanInvoke(caller, target, method, path string) bool
}

// Resource and action names used by authorization checks.
const (
	// ActionRead grants read access to a resource.
	ActionRead = "read"
	// ActionWrite grants write access to a resource.
	ActionWrite = "write"
	// ActionInvoke grants invocation of a service action.
	ActionInvoke = "invoke"
)

// ResourceSQLite returns the authorization resource name for a database.
func ResourceSQLite(name string) string {
	return "sqlite:" + name
}

// ResourceKV returns the authorization resource name for a key-value store.
func ResourceKV(name string) string {
	return "kv:" + name
}

// ResourceS3 returns the authorization resource name for a bucket.
func ResourceS3(name string) string {
	return "s3:" + name
}

// ResourceCRDT returns the authorization resource name for a CRDT collection.
func ResourceCRDT(name string) string {
	return "crdt:" + name
}

// ResourceTopic returns the authorization resource name for a topic.
func ResourceTopic(name string) string {
	return "topic:" + name
}

// ResourceService returns the authorization resource name for a service.
func ResourceService(name string) string {
	return "service:" + name
}

// BindingResourceToAuthorization maps a configuration resource kind and name to
// its authorization resource string, returning "" for unknown kinds.
func BindingResourceToAuthorization(kind, name string) string {
	switch kind {
	case "databases":
		return ResourceSQLite(name)
	case "kv":
		return ResourceKV(name)
	case "buckets":
		return ResourceS3(name)
	case "crdts":
		return ResourceCRDT(name)
	case "topics":
		return ResourceTopic(name)
	default:
		return ""
	}
}

var (
	// ErrUnauthenticated indicates the caller has no authenticated principal.
	ErrUnauthenticated = errors.New("unauthenticated")
	// ErrForbidden indicates the caller is authenticated but not permitted.
	ErrForbidden = errors.New("forbidden")
)

// Authorize checks whether p may perform action on resource via authz.
func Authorize(p Principal, authz Authorizer, resource, action string) error { //nolint:gocritic // public API takes Principal by value
	if !p.IsAuthenticated() {
		return ErrUnauthenticated
	}
	if authz == nil {
		return ErrForbidden
	}
	if !authz.Can(p, resource, action) {
		return ErrForbidden
	}
	return nil
}
