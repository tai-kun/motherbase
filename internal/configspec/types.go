// Package configspec defines the canonical MotherBase configuration model,
// YAML parsing and encoding, validation, schema generation, and diffing.
package configspec

// EgressMode identifies the egress policy mode of a workload.
type EgressMode string

const (
	// EgressModeDeny denies all outbound network access.
	EgressModeDeny EgressMode = "deny"
	// EgressModeAllow allows all outbound network access.
	EgressModeAllow EgressMode = "allow"
	// EgressModeAllowlist allows outbound access only to listed hosts or networks.
	EgressModeAllowlist EgressMode = "allowlist"
)

// Spec is the canonical MotherBase project configuration.
type Spec struct {
	Project   ProjectSpec             `yaml:"project" json:"project"`
	Auth      AuthSpec                `yaml:"auth,omitempty" json:"auth,omitempty"`
	Gateway   GatewaySpec             `yaml:"gateway,omitempty" json:"gateway,omitempty"`
	Databases map[string]DatabaseSpec `yaml:"databases,omitempty" json:"databases,omitempty"`
	KeyValues map[string]KeyValueSpec `yaml:"kv,omitempty" json:"kv,omitempty"`
	Buckets   map[string]BucketSpec   `yaml:"buckets,omitempty" json:"buckets,omitempty"`
	CRDTs     map[string]CRDTSpec     `yaml:"crdts,omitempty" json:"crdts,omitempty" jsonschema_description:"Unsupported in M1." jsonschema_extras:"deprecated=true"`
	Topics    map[string]TopicSpec    `yaml:"topics,omitempty" json:"topics,omitempty" jsonschema_description:"Unsupported in M1." jsonschema_extras:"deprecated=true"`
	Workloads map[string]WorkloadSpec `yaml:"workloads,omitempty" json:"workloads,omitempty"`
}

// ProjectSpec identifies the project and its deployment environment.
type ProjectSpec struct {
	Name   string `yaml:"name" json:"name"`
	Env    string `yaml:"env" json:"env,omitempty"`
	envSet bool
}

// AuthSpec configures the authentication mode and its providers.
type AuthSpec struct {
	Mode      string        `yaml:"mode" json:"mode,omitempty" jsonschema:"enum=builtin,enum=perimeter"`
	Perimeter PerimeterAuth `yaml:"perimeter,omitempty" json:"perimeter,omitempty"`
	Builtin   BuiltinAuth   `yaml:"builtin" json:"builtin,omitempty"`
	modeSet   bool
}

// RoleMapping maps an authenticated identity claim to a MotherBase role.
type RoleMapping struct {
	Subject string `yaml:"subject,omitempty" json:"subject,omitempty"`
	Email   string `yaml:"email,omitempty" json:"email,omitempty"`
	Login   string `yaml:"login,omitempty" json:"login,omitempty"`
	Role    string `yaml:"role" json:"role" jsonschema:"enum=admin,enum=operator,enum=viewer"`
}

// PerimeterAuth configures trusted edge authentication providers.
type PerimeterAuth struct {
	CloudflareAccess CloudflareAccess `yaml:"cloudflare_access,omitempty" json:"cloudflare_access,omitempty"`
	Tailscale        Tailscale        `yaml:"tailscale,omitempty" json:"tailscale,omitempty"`
	TrustedProxies   []string         `yaml:"trusted_proxies,omitempty" json:"trusted_proxies,omitempty" jsonschema_description:"Trusted proxy IPs or CIDRs for forwarded headers."`
	RoleMappings     []RoleMapping    `yaml:"role_mappings,omitempty" json:"role_mappings,omitempty" jsonschema_description:"Map authenticated perimeter identities to MotherBase roles."`
	DefaultRole      string           `yaml:"default_role,omitempty" json:"default_role,omitempty" jsonschema_description:"Role for perimeter users without a matching role mapping."`
}

// CloudflareAccess configures Cloudflare Access JWT verification.
type CloudflareAccess struct {
	TeamDomain string `yaml:"team_domain" json:"team_domain,omitempty"`
	Audience   string `yaml:"audience" json:"audience,omitempty"`
}

// Tailscale configures Tailscale identity header trust.
type Tailscale struct {
	TrustedCIDRs         []string `yaml:"trusted_cidrs,omitempty" json:"trusted_cidrs,omitempty" jsonschema_description:"Tailscale source IPs or CIDRs trusted for identity headers."`
	HeaderTrustedProxies []string `yaml:"header_trusted_proxies,omitempty" json:"header_trusted_proxies,omitempty" jsonschema_description:"Exact proxy IPs allowed to supply Tailscale identity headers."`
}

// BuiltinAuth configures MotherBase-managed authentication providers.
type BuiltinAuth struct {
	PasswordEnabled    bool    `yaml:"password_enabled" json:"password_enabled,omitempty"`
	Passkey            Passkey `yaml:"passkey,omitempty" json:"passkey,omitempty"`
	OIDC               OIDC    `yaml:"oidc,omitempty" json:"oidc,omitempty"`
	passwordEnabledSet bool
}

// Passkey configures WebAuthn passkey authentication.
type Passkey struct {
	Enabled bool     `yaml:"enabled" json:"enabled,omitempty"`
	RPID    string   `yaml:"rp_id" json:"rp_id,omitempty"`
	RPName  string   `yaml:"rp_name" json:"rp_name,omitempty"`
	Origins []string `yaml:"origins,omitempty" json:"origins,omitempty"`
}

// OIDC configures OpenID Connect authentication.
type OIDC struct {
	Enabled                 bool          `yaml:"enabled" json:"enabled,omitempty"`
	IssuerURL               string        `yaml:"issuer_url" json:"issuer_url,omitempty"`
	ClientID                string        `yaml:"client_id" json:"client_id,omitempty"`
	ClientSecretRef         string        `yaml:"client_secret_ref" json:"client_secret_ref,omitempty"`
	RedirectURL             string        `yaml:"redirect_url" json:"redirect_url,omitempty" jsonschema_description:"Absolute http(s) URL with path /auth/oidc/callback and no query or fragment."`
	AllowedEmails           []string      `yaml:"allowed_emails,omitempty" json:"allowed_emails,omitempty" jsonschema_description:"Optional access allowlist. Matching users are granted viewer unless role_mappings assign another role."`
	RoleMappings            []RoleMapping `yaml:"role_mappings,omitempty" json:"role_mappings,omitempty" jsonschema_description:"Map OIDC identities to MotherBase roles; required to grant admin or operator."`
	RequireEmailVerified    bool          `yaml:"require_email_verified" json:"require_email_verified,omitempty" jsonschema_description:"Require the OIDC email_verified claim (defaults to true)."`
	requireEmailVerifiedSet bool
}

// GatewaySpec configures the edge gateway.
type GatewaySpec struct {
	AdminHost       string                `yaml:"admin_host,omitempty" json:"admin_host,omitempty" jsonschema_description:"Optional admin plane host name without scheme or port. Management API, auth endpoints, and UI are served only on this host; workload routes, S3 HTTP, and invoke are served on non-admin hosts. Unset resolves to the MOTHERBASE_PUBLIC_URL host or localhost."`
	TLS             TLSConfig             `yaml:"tls,omitempty" json:"tls,omitempty"`
	CORS            CORSConfig            `yaml:"cors" json:"cors,omitempty"`
	SecurityHeaders SecurityHeadersConfig `yaml:"security_headers,omitempty" json:"security_headers,omitempty"`
	RateLimit       RateLimitConfig       `yaml:"rate_limit,omitempty" json:"rate_limit,omitempty"`
}

// TLSConfig configures TLS termination.
type TLSConfig struct {
	Mode       string   `yaml:"mode" json:"mode,omitempty" jsonschema:"enum=off,enum=custom,enum=acme"`
	Email      string   `yaml:"email" json:"email,omitempty"`
	Domains    []string `yaml:"domains,omitempty" json:"domains,omitempty"`
	CertFile   string   `yaml:"cert_file" json:"cert_file,omitempty"`
	KeyFile    string   `yaml:"key_file" json:"key_file,omitempty"`
	StorageDir string   `yaml:"storage_dir" json:"storage_dir,omitempty"`
	modeSet    bool
}

// CORSConfig configures cross-origin resource sharing.
type CORSConfig struct {
	AllowedOrigins   []string `yaml:"allowed_origins" json:"allowed_origins,omitempty"`
	AllowedMethods   []string `yaml:"allowed_methods" json:"allowed_methods,omitempty"`
	AllowedHeaders   []string `yaml:"allowed_headers" json:"allowed_headers,omitempty"`
	AllowCredentials bool     `yaml:"allow_credentials" json:"allow_credentials,omitempty"`
	MaxAgeSeconds    int      `yaml:"max_age_seconds" json:"max_age_seconds,omitempty"`
	maxAgeSecondsSet bool
}

// SecurityHeadersConfig configures HTTP security response headers.
type SecurityHeadersConfig struct {
	ContentSecurityPolicy string `yaml:"content_security_policy" json:"content_security_policy,omitempty"`
	FrameOptions          string `yaml:"frame_options" json:"frame_options,omitempty"`
	ReferrerPolicy        string `yaml:"referrer_policy" json:"referrer_policy,omitempty"`
	HSTS                  bool   `yaml:"hsts" json:"hsts,omitempty"`
	PermissionsPolicy     string `yaml:"permissions_policy" json:"permissions_policy,omitempty"`
	frameOptionsSet       bool
	referrerPolicySet     bool
	hstsSet               bool
}

// RateLimitConfig configures gateway request rate limiting.
type RateLimitConfig struct {
	Enabled              bool    `yaml:"enabled" json:"enabled,omitempty"`
	RequestsPerSecond    float64 `yaml:"requests_per_second" json:"requests_per_second,omitempty"`
	Burst                int     `yaml:"burst" json:"burst,omitempty"`
	enabledSet           bool
	requestsPerSecondSet bool
	burstSet             bool
}

// DatabaseSpec configures a shared SQLite database.
type DatabaseSpec struct {
	Type               string   `yaml:"type" json:"type,omitempty" jsonschema:"enum=sqlite"`
	Extensions         []string `yaml:"extensions" json:"extensions,omitempty" jsonschema_description:"Always enabled in M1 (fts5 and sqlite-vec); only the default set is accepted."`
	PITR               bool     `yaml:"pitr" json:"pitr,omitempty" jsonschema_description:"Unsupported in M1." jsonschema_extras:"deprecated=true"`
	DeletionProtection bool     `yaml:"deletion_protection" json:"deletion_protection,omitempty"`
	typeSet            bool
}

// KeyValueSpec configures an in-memory key-value namespace.
type KeyValueSpec struct{}

// BucketSpec configures an S3-compatible bucket.
type BucketSpec struct{}

// CRDTSpec configures a persistent collaborative CRDT document collection.
type CRDTSpec struct {
	Persist       bool   `yaml:"persist" json:"persist,omitempty"`
	AuthHook      string `yaml:"auth_hook" json:"auth_hook,omitempty"`
	OnUpdateTopic string `yaml:"on_update_topic" json:"on_update_topic,omitempty"`
}

// TopicSpec configures a pub/sub topic and its publish and subscribe permissions.
type TopicSpec struct {
	AllowPublishFrom   []string `yaml:"allow_publish_from,omitempty" json:"allow_publish_from,omitempty"`
	AllowSubscribeFrom []string `yaml:"allow_subscribe_from,omitempty" json:"allow_subscribe_from,omitempty"`
}

// WorkloadSpec configures a runnable workload on the isolate or pod runtime.
type WorkloadSpec struct {
	Runtime           string                 `yaml:"runtime" json:"runtime" jsonschema:"enum=js-isolate,enum=wasm-isolate,enum=go-pod,enum=js-pod" jsonschema_description:"M1 runtimes: js-isolate, wasm-isolate, go-pod, js-pod."`
	Artifact          string                 `yaml:"artifact,omitempty" json:"artifact,omitempty"`
	Image             string                 `yaml:"image,omitempty" json:"image,omitempty"`
	Visibility        string                 `yaml:"visibility" json:"visibility,omitempty" jsonschema:"enum=public,enum=protected,enum=internal"`
	Egress            EgressPolicy           `yaml:"egress,omitempty" json:"egress,omitempty" jsonschema_description:"deny, allow, or an allowlist. Isolate runtimes require deny and wildcard entries are unsupported in M1."`
	Secrets           []string               `yaml:"secrets,omitempty" json:"secrets,omitempty"`
	Triggers          []TriggerSpec          `yaml:"triggers,omitempty" json:"triggers,omitempty"`
	Bindings          map[string]BindingSpec `yaml:"bindings,omitempty" json:"bindings,omitempty" jsonschema_description:"Resource and service bindings. crdts/topics bindings and wasm-isolate bindings are unsupported in M1."`
	AllowRequestsFrom []RequestSourceSpec    `yaml:"allow_requests_from,omitempty" json:"allow_requests_from,omitempty"`
	Volumes           map[string]VolumeSpec  `yaml:"volumes,omitempty" json:"volumes,omitempty"`
	GPU               bool                   `yaml:"gpu,omitempty" json:"gpu,omitempty" jsonschema_description:"Unsupported in M1." jsonschema_extras:"deprecated=true"`
	Replicas          int                    `yaml:"replicas" json:"replicas,omitempty" jsonschema_description:"Isolate runtimes require 1; replicas greater than 1 are not allowed with persistent volumes."`
	Resources         ResourcesSpec          `yaml:"resources,omitempty" json:"resources,omitempty"`
	TimeoutMs         int64                  `yaml:"timeout_ms,omitempty" json:"timeout_ms,omitempty" jsonschema_description:"Per-request timeout in milliseconds for isolate runtimes (1-300000, default 30000)."`
	visibilitySet     bool
	replicasSet       bool
	timeoutMsSet      bool
}

// TriggerSpec configures a workload invocation trigger.
type TriggerSpec struct {
	Type     string   `yaml:"type" json:"type" jsonschema:"enum=http" jsonschema_description:"Only http triggers are supported in M1."`
	Route    string   `yaml:"route,omitempty" json:"route,omitempty"`
	Methods  []string `yaml:"methods,omitempty" json:"methods,omitempty"`
	Schedule string   `yaml:"schedule,omitempty" json:"schedule,omitempty"`
	Queue    string   `yaml:"queue,omitempty" json:"queue,omitempty"`
	Topic    string   `yaml:"topic,omitempty" json:"topic,omitempty"`
	CRDT     string   `yaml:"crdt,omitempty" json:"crdt,omitempty"`
}

// BindingSpec configures a workload binding to a resource or another service.
type BindingSpec struct {
	Resource string `yaml:"resource,omitempty" json:"resource,omitempty"`
	Service  string `yaml:"service,omitempty" json:"service,omitempty"`
	Access   string `yaml:"access" json:"access" jsonschema:"enum=r,enum=rw,enum=invoke"`
}

// RequestSourceSpec configures an allowed internal caller for a workload.
type RequestSourceSpec struct {
	App     string   `yaml:"app" json:"app"`
	Methods []string `yaml:"methods,omitempty" json:"methods,omitempty"`
	Paths   []string `yaml:"paths,omitempty" json:"paths,omitempty"`
}

// VolumeSpec configures a workload volume.
type VolumeSpec struct {
	Type         string `yaml:"type" json:"type,omitempty" jsonschema:"enum=pvc"`
	Tier         string `yaml:"tier" json:"tier,omitempty" jsonschema:"enum=standard,enum=fast"`
	Lifecycle    string `yaml:"lifecycle" json:"lifecycle,omitempty" jsonschema:"enum=persistent,enum=ephemeral"`
	Size         string `yaml:"size" json:"size,omitempty"`
	typeSet      bool
	tierSet      bool
	lifecycleSet bool
	sizeSet      bool
}

// ResourcesSpec configures optional CPU and memory limits for a workload.
type ResourcesSpec struct {
	CPU    string `yaml:"cpu,omitempty" json:"cpu,omitempty" jsonschema_description:"CPU limit for pod runtimes (Kubernetes quantity); per-request CPU budget in milliseconds for js-isolate. Not supported for wasm-isolate in M1."`
	Memory string `yaml:"memory,omitempty" json:"memory,omitempty"`
}
