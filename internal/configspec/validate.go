package configspec

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// ValidationError describes a single validation failure at a config path.
type ValidationError struct {
	Path    string `json:"path" yaml:"path"`
	Message string `json:"message" yaml:"message"`
}

// ValidationErrors is a collection of validation failures.
type ValidationErrors []ValidationError

// Error formats validation failures as sorted "path: message" lines.
func (e ValidationErrors) Error() string {
	if len(e) == 0 {
		return ""
	}
	sorted := make(ValidationErrors, len(e))
	copy(sorted, e)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Path != sorted[j].Path {
			return sorted[i].Path < sorted[j].Path
		}
		return sorted[i].Message < sorted[j].Message
	})
	lines := make([]string, len(sorted))
	for i, err := range sorted {
		if err.Path == "" {
			lines[i] = err.Message
		} else {
			lines[i] = err.Path + ": " + err.Message
		}
	}
	return strings.Join(lines, "\n")
}

var (
	resourceNameRE  = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
	topicNameRE     = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)
	bindingKeyRE    = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
	secretNameRE    = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)
	volumeNameRE    = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	triggerMethodRE = regexp.MustCompile(`^[A-Z]+$`)
	quantityRE      = regexp.MustCompile(`^(\+|-)?(([0-9]+(\.[0-9]*)?)|(\.[0-9]+))(([KMGTPE]i)|[numkMGTPE]|([eE](\+|-)?(([0-9]+(\.[0-9]*)?)|(\.[0-9]+))))?$`)
	emailRE         = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)
	dnsLabelRE      = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
)

type validator struct {
	spec   *Spec
	legacy bool
	errs   ValidationErrors
}

func (v *validator) add(path, message string) {
	v.errs = append(v.errs, ValidationError{Path: path, Message: message})
}

const (
	// DefaultTimeoutMs is the default per-request timeout for isolate runtimes.
	DefaultTimeoutMs int64 = 30000
	// MaxTimeoutMs is the maximum allowed per-request timeout for isolate runtimes.
	MaxTimeoutMs int64 = 300000
)

// Validate checks a canonicalized spec against all structural, reference, and
// M1 semantic configuration rules.
func Validate(s *Spec) ValidationErrors {
	return validateSpec(s, false)
}

func validateSpec(s *Spec, legacy bool) ValidationErrors {
	if s == nil {
		return ValidationErrors{{Path: "spec", Message: "spec is required"}}
	}
	v := &validator{spec: s, legacy: legacy}

	if s.Project.Name == "" {
		v.add("project.name", "must not be empty")
	}
	if s.Project.Env == "" {
		v.add("project.env", "must not be empty")
	}
	v.validateAuth(&s.Auth)
	v.validateGateway(&s.Gateway)
	v.validateDatabases(s.Databases)
	v.validateKeyValues(s.KeyValues)
	v.validateBuckets(s.Buckets)
	v.validateCRDTs(s.CRDTs)
	v.validateTopics(s.Topics)
	v.validateWorkloads(s.Workloads)
	return v.errs
}

func (v *validator) validateAuth(a *AuthSpec) {
	switch a.Mode {
	case "builtin", "perimeter":
	default:
		v.add("auth.mode", "must be one of builtin, perimeter")
	}

	cf := a.Perimeter.CloudflareAccess
	cfConfigured := cf.TeamDomain != "" || cf.Audience != ""
	if cfConfigured {
		if cf.TeamDomain == "" {
			v.add("auth.perimeter.cloudflare_access.team_domain", "is required when Cloudflare Access is configured")
		} else if !validHTTPSURLOrLoopback(cf.TeamDomain) {
			v.add("auth.perimeter.cloudflare_access.team_domain", "must be an https URL (http is only allowed for loopback hosts)")
		}
		if cf.Audience == "" {
			v.add("auth.perimeter.cloudflare_access.audience", "is required when Cloudflare Access is configured")
		}
	}

	tsConfigured := len(a.Perimeter.Tailscale.TrustedCIDRs) > 0
	for i, cidr := range a.Perimeter.Tailscale.TrustedCIDRs {
		if !validTrustedIPOrCIDR(cidr) {
			v.add(fmt.Sprintf("auth.perimeter.tailscale.trusted_cidrs[%d]", i), "must be a valid IP or non-zero CIDR without unspecified addresses")
		}
	}
	for i, proxy := range a.Perimeter.TrustedProxies {
		if !validTrustedIPOrCIDR(proxy) {
			v.add(fmt.Sprintf("auth.perimeter.trusted_proxies[%d]", i), "must be a valid IP or non-zero CIDR without unspecified addresses")
		}
	}
	if a.Mode == "perimeter" && tsConfigured && len(a.Perimeter.Tailscale.HeaderTrustedProxies) == 0 {
		v.add("auth.perimeter.tailscale.header_trusted_proxies", "at least one trusted proxy IP is required when Tailscale is configured")
	}
	for i, proxy := range a.Perimeter.Tailscale.HeaderTrustedProxies {
		if !validExactIP(proxy) {
			v.add(fmt.Sprintf("auth.perimeter.tailscale.header_trusted_proxies[%d]", i), "must be a specific IP address without CIDR or wildcard")
		}
	}
	if a.Mode == "perimeter" && !cfConfigured && !tsConfigured {
		v.add("auth.perimeter", "at least one perimeter provider must be configured")
	}
	v.validateRoleMappings("auth.perimeter.role_mappings", a.Perimeter.RoleMappings)
	if a.Perimeter.DefaultRole != "" && !validAuthRole(a.Perimeter.DefaultRole) {
		v.add("auth.perimeter.default_role", "must be one of admin, operator, viewer")
	}

	if a.Builtin.Passkey.Enabled {
		p := a.Builtin.Passkey
		if p.RPID == "" {
			v.add("auth.builtin.passkey.rp_id", "is required when passkey authentication is enabled")
		} else if !v.legacy && !validRPID(p.RPID) {
			message := "must be a valid domain name"
			if isIPAddressLiteral(p.RPID) {
				message = "must be a valid domain name, not an IP address"
			}
			v.add("auth.builtin.passkey.rp_id", message)
		}
		if p.RPName == "" {
			v.add("auth.builtin.passkey.rp_name", "is required when passkey authentication is enabled")
		}
		if len(p.Origins) == 0 {
			v.add("auth.builtin.passkey.origins", "at least one origin is required when passkey authentication is enabled")
		}
		for i, origin := range p.Origins {
			if v.legacy {
				if !validHTTPURL(origin) {
					v.add(fmt.Sprintf("auth.builtin.passkey.origins[%d]", i), "must be an absolute http or https URL")
				}
				continue
			}
			if !validPasskeyOrigin(origin) {
				v.add(fmt.Sprintf("auth.builtin.passkey.origins[%d]", i), "must be an origin without path, query, or userinfo")
			}
		}
	}

	if a.Builtin.OIDC.Enabled {
		o := a.Builtin.OIDC
		if o.IssuerURL == "" {
			v.add("auth.builtin.oidc.issuer_url", "is required when OIDC is enabled")
		} else if !validHTTPSURLOrLoopback(o.IssuerURL) {
			v.add("auth.builtin.oidc.issuer_url", "must be an https URL (http is only allowed for loopback hosts)")
		}
		if o.ClientID == "" {
			v.add("auth.builtin.oidc.client_id", "is required when OIDC is enabled")
		}
		if o.ClientSecretRef == "" {
			v.add("auth.builtin.oidc.client_secret_ref", "is required when OIDC is enabled")
		} else if !secretNameRE.MatchString(o.ClientSecretRef) {
			v.add("auth.builtin.oidc.client_secret_ref", "must be an environment-like secret reference")
		}
		if o.RedirectURL == "" {
			v.add("auth.builtin.oidc.redirect_url", "is required when OIDC is enabled")
		} else if !validOIDCRedirectURL(o.RedirectURL) {
			v.add("auth.builtin.oidc.redirect_url", "must be an absolute http(s) URL with path /auth/oidc/callback and no query or fragment")
		}
	}

	for i, email := range a.Builtin.OIDC.AllowedEmails {
		if !emailRE.MatchString(email) {
			v.add(fmt.Sprintf("auth.builtin.oidc.allowed_emails[%d]", i), "must be a valid email address")
		}
	}
	v.validateRoleMappings("auth.builtin.oidc.role_mappings", a.Builtin.OIDC.RoleMappings)
}

func (v *validator) validateRoleMappings(base string, mappings []RoleMapping) {
	type seenMapping struct {
		role  string
		index int
	}
	seen := make(map[string]seenMapping)
	for i, mapping := range mappings {
		path := fmt.Sprintf("%s[%d]", base, i)
		subject := strings.TrimSpace(mapping.Subject)
		email := strings.TrimSpace(mapping.Email)
		login := strings.TrimSpace(mapping.Login)
		role := strings.TrimSpace(mapping.Role)
		if subject == "" && email == "" && login == "" {
			v.add(path, "at least one of subject, email, or login is required")
		}
		if !validAuthRole(role) {
			v.add(path+".role", "must be one of admin, operator, viewer")
		}
		identities := []struct {
			kind  string
			value string
		}{
			{kind: "subject", value: subject},
			{kind: "email", value: strings.ToLower(email)},
			{kind: "login", value: login},
		}
		for _, identity := range identities {
			if identity.value == "" {
				continue
			}
			key := identity.kind + "\x00" + identity.value
			prev, ok := seen[key]
			if !ok {
				seen[key] = seenMapping{role: role, index: i}
				continue
			}
			if prev.role != role {
				v.add(path+".role", fmt.Sprintf("conflicts with role mapping %d for %s %q", prev.index, identity.kind, strings.TrimSpace(mappingField(mapping, identity.kind))))
			} else {
				v.add(path, fmt.Sprintf("duplicates role mapping %d for %s %q", prev.index, identity.kind, strings.TrimSpace(mappingField(mapping, identity.kind))))
			}
		}
	}
}

func mappingField(mapping RoleMapping, kind string) string {
	switch kind {
	case "subject":
		return mapping.Subject
	case "email":
		return mapping.Email
	case "login":
		return mapping.Login
	default:
		return ""
	}
}

func validAuthRole(role string) bool {
	switch role {
	case "admin", "operator", "viewer":
		return true
	default:
		return false
	}
}

func (v *validator) validateGateway(g *GatewaySpec) {
	if g.AdminHost != "" {
		if !validAdminHost(g.AdminHost) {
			v.add("gateway.admin_host", "must be a valid host name without scheme, port, path, or whitespace")
		} else {
			for _, domain := range g.TLS.Domains {
				if adminHostMatchesDomain(g.AdminHost, domain) {
					v.add("gateway.admin_host", fmt.Sprintf("must not overlap gateway delivery domain %q", domain))
					break
				}
			}
		}
	}

	switch g.TLS.Mode {
	case "off":
	case "custom":
		if g.TLS.CertFile == "" {
			v.add("gateway.tls.cert_file", "is required when TLS mode is custom")
		}
		if g.TLS.KeyFile == "" {
			v.add("gateway.tls.key_file", "is required when TLS mode is custom")
		}
	case "acme":
		if g.TLS.Email == "" {
			v.add("gateway.tls.email", "is required when TLS mode is acme")
		}
		if len(g.TLS.Domains) == 0 {
			v.add("gateway.tls.domains", "at least one domain is required when TLS mode is acme")
		}
		for i, domain := range g.TLS.Domains {
			if domain == "" || strings.ContainsAny(domain, " \t\r\n") {
				v.add(fmt.Sprintf("gateway.tls.domains[%d]", i), "must be a non-empty domain without whitespace")
			}
		}
	default:
		v.add("gateway.tls.mode", "must be one of off, custom, acme")
	}

	if g.CORS.AllowCredentials {
		for _, origin := range g.CORS.AllowedOrigins {
			if strings.TrimSpace(origin) == "*" {
				v.add("gateway.cors.allowed_origins", "wildcard origin \"*\" cannot be combined with allow_credentials")
				break
			}
		}
	}

	if v.legacy {
		if !(g.RateLimit.RequestsPerSecond > 0) {
			v.add("gateway.rate_limit.requests_per_second", "must be greater than 0")
		}
		if g.RateLimit.Burst < 1 {
			v.add("gateway.rate_limit.burst", "must be at least 1")
		}
		return
	}
	if g.RateLimit.Enabled {
		if !(g.RateLimit.RequestsPerSecond > 0) {
			v.add("gateway.rate_limit.requests_per_second", "must be greater than 0")
		}
		if g.RateLimit.Burst < 1 {
			v.add("gateway.rate_limit.burst", "must be at least 1")
		}
	} else {
		if g.RateLimit.RequestsPerSecond < 0 {
			v.add("gateway.rate_limit.requests_per_second", "must not be negative")
		}
		if g.RateLimit.Burst < 0 {
			v.add("gateway.rate_limit.burst", "must not be negative")
		}
	}
}

func validAdminHost(raw string) bool {
	h := strings.TrimSpace(raw)
	if h == "" || len(h) > 253 {
		return false
	}
	if net.ParseIP(h) != nil {
		return true
	}
	if strings.HasSuffix(h, ".") {
		return false
	}
	for _, label := range strings.Split(h, ".") {
		if !dnsLabelRE.MatchString(label) {
			return false
		}
	}
	return true
}

func adminHostMatchesDomain(adminHost, domain string) bool {
	h := strings.ToLower(strings.TrimSpace(adminHost))
	d := strings.ToLower(strings.TrimSpace(domain))
	if d == "" {
		return false
	}
	if h == d {
		return true
	}
	if base, ok := strings.CutPrefix(d, "*."); ok {
		return strings.HasSuffix(h, "."+base)
	}
	return false
}

func (v *validator) validateDatabases(databases map[string]DatabaseSpec) {
	for _, name := range sortedKeys(databases) {
		db := databases[name]
		base := "databases." + name
		if !resourceNameRE.MatchString(name) {
			v.add(base, "must match ^[a-z][a-z0-9-]{0,62}$")
		}
		if db.Type != "sqlite" {
			v.add(base+".type", "must be sqlite")
		}
		if !v.legacy {
			v.errs = append(v.errs, m1DatabaseErrors(base, &db)...)
		}
		for i, ext := range db.Extensions {
			if ext != "fts5" && ext != "sqlite-vec" {
				v.add(fmt.Sprintf("%s.extensions[%d]", base, i), "unsupported SQLite extension")
			}
		}
	}
}

func (v *validator) validateKeyValues(keyValues map[string]KeyValueSpec) {
	for _, name := range sortedKeys(keyValues) {
		if !resourceNameRE.MatchString(name) {
			v.add("kv."+name, "must match ^[a-z][a-z0-9-]{0,62}$")
		}
	}
}

func (v *validator) validateBuckets(buckets map[string]BucketSpec) {
	for _, name := range sortedKeys(buckets) {
		if !resourceNameRE.MatchString(name) {
			v.add("buckets."+name, "must match ^[a-z][a-z0-9-]{0,62}$")
		}
	}
}

func (v *validator) validateCRDTs(crdts map[string]CRDTSpec) {
	for _, name := range sortedKeys(crdts) {
		if !resourceNameRE.MatchString(name) {
			v.add("crdts."+name, "must match ^[a-z][a-z0-9-]{0,62}$")
		}
		if !v.legacy {
			v.add("crdts."+name, "crdts are not supported in M1")
		}
	}
}

func (v *validator) validateTopics(topics map[string]TopicSpec) {
	for _, name := range sortedKeys(topics) {
		if !topicNameRE.MatchString(name) {
			v.add("topics."+name, "must match ^[a-z0-9][a-z0-9._-]{0,127}$")
		}
		if !v.legacy {
			v.add("topics."+name, "topics are not supported in M1")
		}
	}
}

type httpTriggerRef struct {
	workload string
	index    int
	route    string
	methods  []string
}

func (v *validator) validateWorkloads(workloads map[string]WorkloadSpec) {
	var seenHTTP []httpTriggerRef
	seenPVCs := make(map[string]string)

	for _, name := range sortedKeys(workloads) {
		w := workloads[name]
		base := "workloads." + name
		if !resourceNameRE.MatchString(name) {
			v.add(base, "must match ^[a-z][a-z0-9-]{0,62}$")
		}
		if !v.legacy {
			v.errs = append(v.errs, m1WorkloadErrors(base, name, &w)...)
			v.checkGeneratedPVCs(base, name, w.Volumes, seenPVCs)
		}

		v.validateWorkloadRuntime(base, &w)
		switch w.Visibility {
		case "public", "protected", "internal":
		default:
			v.add(base+".visibility", "must be one of public, protected, internal")
		}
		if w.Replicas < 1 {
			v.add(base+".replicas", "must be at least 1")
		}
		if w.Runtime == "js-isolate" || w.Runtime == "wasm-isolate" {
			if v.legacy && w.GPU {
				v.add(base+".gpu", "is not allowed for isolate runtimes")
			}
			if len(w.Volumes) > 0 {
				v.add(base+".volumes", "volumes are not allowed for isolate runtimes")
			}
		}

		v.validateEgress(base+".egress", w.Egress)
		v.validateSecrets(base, w.Secrets)
		v.validateResources(base+".resources", w.Resources)
		if (w.timeoutMsSet && w.TimeoutMs == 0) || w.TimeoutMs < 0 || w.TimeoutMs > MaxTimeoutMs {
			v.add(base+".timeout_ms", fmt.Sprintf("must be between 1 and %d", MaxTimeoutMs))
		}
		if (w.timeoutMsSet || w.TimeoutMs != 0) && !isIsolateRuntime(w.Runtime) {
			v.add(base+".timeout_ms", "is only supported for isolate runtimes")
		}

		for i := range w.Triggers {
			trigger := w.Triggers[i]
			triggerBase := fmt.Sprintf("%s.triggers[%d]", base, i)
			v.validateTrigger(triggerBase, &trigger)
			if trigger.Type == "http" && strings.HasPrefix(trigger.Route, "/") {
				for _, prev := range seenHTTP {
					if prev.route != trigger.Route && (v.legacy || !httpRoutesOverlap(prev.route, trigger.Route)) {
						continue
					}
					if methodsOverlap(prev.methods, trigger.Methods) {
						v.add(triggerBase+".route", fmt.Sprintf("HTTP route overlaps with workload %q trigger %d", prev.workload, prev.index))
					}
				}
				seenHTTP = append(seenHTTP, httpTriggerRef{
					workload: name,
					index:    i,
					route:    trigger.Route,
					methods:  trigger.Methods,
				})
			}
		}

		v.validateBindings(base, name, w.Bindings)
		v.validateAllowRequestsFrom(base, name, w.AllowRequestsFrom)
		v.validateVolumes(base, w.Volumes)
	}
}

func (v *validator) checkGeneratedPVCs(base, workloadName string, volumes map[string]VolumeSpec, seen map[string]string) {
	for _, volumeName := range sortedKeys(volumes) {
		volume := volumes[volumeName]
		if volume.Lifecycle == "ephemeral" {
			continue
		}
		pvcName := generatedPVCName(workloadName, volumeName)
		owner := "workloads." + workloadName + ".volumes." + volumeName
		if previous, exists := seen[pvcName]; exists {
			v.add(base+".volumes."+volumeName, fmt.Sprintf("generated PVC name %q conflicts with %s", pvcName, previous))
			continue
		}
		seen[pvcName] = owner
	}
}

func (v *validator) validateWorkloadRuntime(base string, w *WorkloadSpec) {
	switch w.Runtime {
	case "", "js-isolate", "wasm-isolate", "go-pod", "js-pod", "oci-pod":
		if w.Runtime == "" {
			v.add(base+".runtime", "is required")
		}
	default:
		v.add(base+".runtime", "must be one of js-isolate, wasm-isolate, go-pod, js-pod, oci-pod")
	}

	if w.Runtime == "oci-pod" {
		if w.Image == "" {
			v.add(base+".image", "is required for oci-pod runtime")
		}
		if w.Artifact != "" {
			v.add(base+".artifact", "is not allowed for oci-pod runtime")
		}
		return
	}
	if w.Artifact == "" {
		v.add(base+".artifact", "is required for non-oci-pod runtime")
	}
	if w.Image != "" {
		v.add(base+".image", "is only allowed for oci-pod runtime")
	}
}

func (v *validator) validateEgress(path string, e EgressPolicy) {
	switch e.Mode {
	case EgressModeDeny, EgressModeAllow:
		if len(e.Allowed) > 0 {
			v.add(path, "allowed hosts are only valid for an allowlist policy")
		}
	case EgressModeAllowlist:
		for i, entry := range e.Allowed {
			if !validEgressEntry(entry) {
				v.add(fmt.Sprintf("%s[%d]", path, i), "must be a non-empty domain or CIDR without whitespace")
			}
		}
	default:
		v.add(path, "must be deny, allow, or a list of domains/CIDRs")
	}
}

func (v *validator) validateSecrets(base string, secrets []string) {
	seen := make(map[string]struct{}, len(secrets))
	for i, secret := range secrets {
		path := fmt.Sprintf("%s.secrets[%d]", base, i)
		if !secretNameRE.MatchString(secret) {
			v.add(path, "must match ^[A-Z_][A-Z0-9_]*$")
		}
		if _, ok := seen[secret]; ok {
			v.add(path, fmt.Sprintf("duplicate secret name %q", secret))
			continue
		}
		seen[secret] = struct{}{}
	}
}

func (v *validator) validateResources(path string, r ResourcesSpec) {
	if r.CPU != "" {
		if !quantityRE.MatchString(r.CPU) {
			v.add(path+".cpu", "must be a valid Kubernetes quantity")
		} else if !v.legacy && !positiveQuantity(r.CPU) {
			v.add(path+".cpu", "must be greater than 0")
		}
	}
	if r.Memory != "" {
		if !quantityRE.MatchString(r.Memory) {
			v.add(path+".memory", "must be a valid Kubernetes quantity")
		} else if !v.legacy && !positiveQuantity(r.Memory) {
			v.add(path+".memory", "must be greater than 0")
		}
	}
}

func (v *validator) validateTrigger(base string, t *TriggerSpec) {
	switch t.Type {
	case "http":
		if !strings.HasPrefix(t.Route, "/") {
			v.add(base+".route", "must start with /")
		}
		for i, method := range t.Methods {
			if !triggerMethodRE.MatchString(method) {
				v.add(fmt.Sprintf("%s.methods[%d]", base, i), "must be an uppercase HTTP method")
			}
		}
		v.rejectTriggerFields(base, t, "schedule", "queue", "topic", "crdt")
	case "cron":
		if t.Schedule == "" {
			v.add(base+".schedule", "is required for cron triggers")
		}
		v.rejectTriggerFields(base, t, "route", "methods", "queue", "topic", "crdt")
	case "once":
		v.rejectTriggerFields(base, t, "route", "methods", "schedule", "queue", "topic", "crdt")
	case "queue":
		if t.Queue == "" {
			v.add(base+".queue", "is required for queue triggers")
		}
		v.rejectTriggerFields(base, t, "route", "methods", "schedule", "topic", "crdt")
	case "topic":
		if t.Topic == "" {
			v.add(base+".topic", "is required for topic triggers")
		} else if !v.legacy {
			name := strings.TrimPrefix(t.Topic, "topics.")
			if _, ok := v.spec.Topics[name]; !ok {
				v.add(base+".topic", fmt.Sprintf("references unknown topic %q", t.Topic))
			}
		}
		v.rejectTriggerFields(base, t, "route", "methods", "schedule", "queue", "crdt")
	case "crdt":
		if t.CRDT == "" {
			v.add(base+".crdt", "is required for crdt triggers")
		} else {
			name := strings.TrimPrefix(t.CRDT, "crdts.")
			if _, ok := v.spec.CRDTs[name]; !ok {
				v.add(base+".crdt", fmt.Sprintf("references unknown CRDT %q", t.CRDT))
			}
		}
		v.rejectTriggerFields(base, t, "route", "methods", "schedule", "queue", "topic")
	default:
		if t.Type == "" {
			v.add(base+".type", "is required")
		} else {
			v.add(base+".type", "must be one of http, cron, once, queue, topic, crdt")
		}
	}
}

func (v *validator) rejectTriggerFields(base string, t *TriggerSpec, fields ...string) {
	for _, field := range fields {
		switch field {
		case "route":
			if t.Route != "" {
				v.add(base+".route", fmt.Sprintf("is not valid for %s triggers", t.Type))
			}
		case "methods":
			if len(t.Methods) > 0 {
				v.add(base+".methods", fmt.Sprintf("is not valid for %s triggers", t.Type))
			}
		case "schedule":
			if t.Schedule != "" {
				v.add(base+".schedule", fmt.Sprintf("is not valid for %s triggers", t.Type))
			}
		case "queue":
			if t.Queue != "" {
				v.add(base+".queue", fmt.Sprintf("is not valid for %s triggers", t.Type))
			}
		case "topic":
			if t.Topic != "" {
				v.add(base+".topic", fmt.Sprintf("is not valid for %s triggers", t.Type))
			}
		case "crdt":
			if t.CRDT != "" {
				v.add(base+".crdt", fmt.Sprintf("is not valid for %s triggers", t.Type))
			}
		}
	}
}

func (v *validator) validateBindings(base, workloadName string, bindings map[string]BindingSpec) {
	for _, key := range sortedKeys(bindings) {
		b := bindings[key]
		bindingBase := base + ".bindings." + key
		if !bindingKeyRE.MatchString(key) {
			v.add(bindingBase, "must match ^[A-Z][A-Z0-9_]*$")
		}
		hasResource := b.Resource != ""
		hasService := b.Service != ""

		switch {
		case hasResource && hasService:
			v.add(bindingBase, "exactly one of resource or service must be set")
			v.validateBindingResource(bindingBase+".resource", b.Resource)
			v.validateBindingService(bindingBase+".service", workloadName, b.Service)
			if b.Access != "r" && b.Access != "rw" && b.Access != "invoke" {
				v.add(bindingBase+".access", "must be one of r, rw, invoke")
			}
		case hasResource:
			v.validateBindingResource(bindingBase+".resource", b.Resource)
			if b.Access != "r" && b.Access != "rw" {
				v.add(bindingBase+".access", "must be r or rw for resource bindings")
			}
		case hasService:
			v.validateBindingService(bindingBase+".service", workloadName, b.Service)
			if b.Access != "invoke" {
				v.add(bindingBase+".access", "must be invoke for service bindings")
			}
		default:
			v.add(bindingBase, "exactly one of resource or service must be set")
			if b.Access != "r" && b.Access != "rw" && b.Access != "invoke" {
				v.add(bindingBase+".access", "must be one of r, rw, invoke")
			}
		}
	}
}

func (v *validator) validateBindingResource(path, resource string) {
	kind, name, ok := strings.Cut(resource, ".")
	if !ok || kind == "" || name == "" {
		v.add(path, "must use the form <kind>.<name>")
		return
	}
	switch kind {
	case "databases":
		if _, exists := v.spec.Databases[name]; !exists {
			v.add(path, fmt.Sprintf("references unknown database %q", name))
		}
	case "kv":
		if _, exists := v.spec.KeyValues[name]; !exists {
			v.add(path, fmt.Sprintf("references unknown key-value store %q", name))
		}
	case "buckets":
		if _, exists := v.spec.Buckets[name]; !exists {
			v.add(path, fmt.Sprintf("references unknown bucket %q", name))
		}
	case "crdts":
		if _, exists := v.spec.CRDTs[name]; !exists {
			v.add(path, fmt.Sprintf("references unknown CRDT %q", name))
		}
	case "topics":
		if _, exists := v.spec.Topics[name]; !exists {
			v.add(path, fmt.Sprintf("references unknown topic %q", name))
		}
	default:
		v.add(path, "resource kind must be one of databases, kv, buckets, crdts, topics")
	}
}

func (v *validator) validateBindingService(path, workloadName, service string) {
	if _, exists := v.spec.Workloads[service]; !exists {
		v.add(path, fmt.Sprintf("references unknown workload %q", service))
		return
	}
	if service == workloadName {
		v.add(path, "workload cannot bind to itself")
	}
}

func (v *validator) validateAllowRequestsFrom(base, workloadName string, sources []RequestSourceSpec) {
	for i, source := range sources {
		sourceBase := fmt.Sprintf("%s.allow_requests_from[%d]", base, i)
		if source.App == "" {
			v.add(sourceBase+".app", "is required")
		} else if _, exists := v.spec.Workloads[source.App]; !exists {
			v.add(sourceBase+".app", fmt.Sprintf("references unknown workload %q", source.App))
		} else if source.App == workloadName {
			v.add(sourceBase+".app", "workload cannot allow requests from itself")
		}
		if len(source.Methods) == 0 {
			v.add(sourceBase+".methods", "at least one method is required")
		}
		for j, method := range source.Methods {
			if !ValidInvokeMethod(method) {
				v.add(fmt.Sprintf("%s.methods[%d]", sourceBase, j), "must be * or an uppercase ASCII HTTP method")
			}
		}
		if len(source.Paths) == 0 {
			v.add(sourceBase+".paths", "at least one path is required")
		}
		for j, path := range source.Paths {
			if !ValidInvokePattern(path) {
				v.add(fmt.Sprintf("%s.paths[%d]", sourceBase, j), "must be a valid invoke path pattern")
			}
		}
	}
}

func (v *validator) validateVolumes(base string, volumes map[string]VolumeSpec) {
	for _, name := range sortedKeys(volumes) {
		vol := volumes[name]
		volumeBase := base + ".volumes." + name
		if !volumeNameRE.MatchString(name) {
			v.add(volumeBase, "must be a lowercase DNS label")
		}
		if vol.Type != "pvc" {
			v.add(volumeBase+".type", "must be pvc")
		}
		switch vol.Tier {
		case "standard", "fast":
		default:
			v.add(volumeBase+".tier", "must be one of standard, fast")
		}
		switch vol.Lifecycle {
		case "persistent", "ephemeral":
		default:
			v.add(volumeBase+".lifecycle", "must be one of persistent, ephemeral")
		}
		if vol.Size == "" || !quantityRE.MatchString(vol.Size) {
			v.add(volumeBase+".size", "must be a valid Kubernetes quantity")
		} else if !v.legacy && !positiveQuantity(vol.Size) {
			v.add(volumeBase+".size", "must be greater than 0")
		}
	}
}

// ValidateTransition rejects gateway TLS mode or ACME setting changes (the
// listener and certmagic runtime are configured at startup) and, unless
// forceDeleteProtected is true, removing a protected database or disabling
// its deletion protection. Custom-mode certificate and key rotation stays
// live and is therefore allowed.
func ValidateTransition(old, newSpec *Spec, forceDeleteProtected bool) ValidationErrors {
	if old == nil {
		return nil
	}
	var errs ValidationErrors
	if newSpec != nil {
		oldTLS := old.Gateway.TLS
		newTLS := newSpec.Gateway.TLS
		if normalizeTLSMode(oldTLS.Mode) != normalizeTLSMode(newTLS.Mode) {
			errs = append(errs, ValidationError{
				Path:    "gateway.tls.mode",
				Message: "gateway.tls.mode changes require a restart or redeploy",
			})
		}
		if oldTLS.Email != newTLS.Email {
			errs = append(errs, ValidationError{
				Path:    "gateway.tls.email",
				Message: "gateway.tls.email changes require a restart or redeploy",
			})
		}
		if !slices.Equal(oldTLS.Domains, newTLS.Domains) {
			errs = append(errs, ValidationError{
				Path:    "gateway.tls.domains",
				Message: "gateway.tls.domains changes require a restart or redeploy",
			})
		}
		if oldTLS.StorageDir != newTLS.StorageDir {
			errs = append(errs, ValidationError{
				Path:    "gateway.tls.storage_dir",
				Message: "gateway.tls.storage_dir changes require a restart or redeploy",
			})
		}
	}
	if forceDeleteProtected || len(old.Databases) == 0 {
		return errs
	}
	for _, name := range sortedKeys(old.Databases) {
		oldDB := old.Databases[name]
		if !oldDB.DeletionProtection {
			continue
		}
		var newDB DatabaseSpec
		exists := false
		if newSpec != nil {
			newDB, exists = newSpec.Databases[name]
		}
		if !exists {
			errs = append(errs, ValidationError{
				Path:    "databases." + name,
				Message: "cannot remove a database with deletion protection enabled",
			})
			continue
		}
		if !newDB.DeletionProtection {
			errs = append(errs, ValidationError{
				Path:    "databases." + name + ".deletion_protection",
				Message: "cannot disable deletion protection",
			})
		}
	}
	return errs
}

func normalizeTLSMode(mode string) string {
	if mode == "" {
		return "off"
	}
	return mode
}

func isIsolateRuntime(runtime string) bool {
	return runtime == "js-isolate" || runtime == "wasm-isolate"
}

func hasCanonicalExtensions(extensions []string) bool {
	if len(extensions) != 2 {
		return false
	}
	seenFTS := false
	seenVec := false
	for _, extension := range extensions {
		switch extension {
		case "fts5":
			if seenFTS {
				return false
			}
			seenFTS = true
		case "sqlite-vec":
			if seenVec {
				return false
			}
			seenVec = true
		default:
			return false
		}
	}
	return seenFTS && seenVec
}

func m1DatabaseErrors(base string, db *DatabaseSpec) ValidationErrors {
	if db == nil {
		return nil
	}
	var errs ValidationErrors
	if db.PITR {
		errs = append(errs, ValidationError{Path: base + ".pitr", Message: "PITR is not supported in M1"})
	}
	if db.Extensions != nil && !hasCanonicalExtensions(db.Extensions) {
		errs = append(errs, ValidationError{Path: base + ".extensions", Message: "only the default extensions (fts5, sqlite-vec) are supported in M1"})
	}
	return errs
}

func m1WorkloadErrors(base, name string, w *WorkloadSpec) ValidationErrors {
	if w == nil {
		return nil
	}
	var errs ValidationErrors
	add := func(suffix, message string) {
		errs = append(errs, ValidationError{Path: base + suffix, Message: message})
	}
	if len(name) > 54 {
		add("", "must be at most 54 characters")
	}
	if resourceNameRE.MatchString(name) && !volumeNameRE.MatchString(name) {
		add("", "must be a valid DNS-1123 label")
	}
	if w.Runtime == "oci-pod" {
		add(".runtime", "oci-pod runtime is not supported in M1")
	}
	if w.GPU {
		add(".gpu", "GPU is not supported in M1")
	}
	if w.Runtime == "wasm-isolate" && len(w.Bindings) > 0 {
		add(".bindings", "bindings are not supported for wasm-isolate in M1")
	}
	if isIsolateRuntime(w.Runtime) {
		if w.Replicas != 1 {
			add(".replicas", "isolate runtimes require replicas: 1 in M1")
		}
		if w.Runtime == "wasm-isolate" && w.Resources.CPU != "" {
			add(".resources.cpu", "CPU limits are not supported for wasm-isolate in M1")
		}
		if !w.Egress.IsDeny() {
			add(".egress", "isolate runtimes require egress: deny in M1")
		}
	}
	if w.Replicas > 1 {
		for _, volumeName := range sortedKeys(w.Volumes) {
			if w.Volumes[volumeName].Lifecycle == "ephemeral" {
				continue
			}
			add(".replicas", "replicas greater than 1 are not allowed with persistent volumes")
			break
		}
	}
	for i := range w.Triggers {
		switch w.Triggers[i].Type {
		case "cron", "once", "queue", "topic", "crdt":
			add(fmt.Sprintf(".triggers[%d].type", i), fmt.Sprintf("%s triggers are not supported in M1", w.Triggers[i].Type))
		}
	}
	for _, key := range sortedKeys(w.Bindings) {
		kind, _, _ := strings.Cut(w.Bindings[key].Resource, ".")
		switch kind {
		case "crdts":
			add(".bindings."+key+".resource", "crdts bindings are not supported in M1")
		case "topics":
			add(".bindings."+key+".resource", "topics bindings are not supported in M1")
		}
	}
	for i, entry := range w.Egress.Allowed {
		if strings.HasPrefix(entry, "*.") {
			add(fmt.Sprintf(".egress[%d]", i), "wildcard egress entries are not supported in M1")
		}
	}
	for _, volumeName := range sortedKeys(w.Volumes) {
		if reservedVolumeName(volumeName) {
			add(".volumes."+volumeName, "uses a reserved volume name")
		}
	}
	seenSecrets := make(map[string]struct{}, len(w.Secrets))
	for i, secret := range w.Secrets {
		path := fmt.Sprintf(".secrets[%d]", i)
		if reservedSecretEnvName(secret) {
			add(path, fmt.Sprintf("secret name %q is reserved for the runtime environment", secret))
		}
		if _, duplicate := seenSecrets[secret]; duplicate {
			continue
		}
		if _, exists := seenSecrets[secret+"_PREVIOUS"]; exists {
			add(path, fmt.Sprintf("secret name %q collides with the previous-generation name of another secret", secret))
		}
		if strings.HasSuffix(secret, "_PREVIOUS") {
			if base := strings.TrimSuffix(secret, "_PREVIOUS"); base != "" {
				if _, exists := seenSecrets[base]; exists {
					add(path, fmt.Sprintf("secret name %q collides with secret %q previous generation", secret, base))
				}
			}
		}
		seenSecrets[secret] = struct{}{}
	}
	return errs
}

func reservedVolumeName(name string) bool {
	return name == "artifact-tmp" || name == "motherbase-data"
}

func reservedSecretEnvName(name string) bool {
	switch name {
	case "PATH", "HOME", "TMPDIR", "PORT":
		return true
	}
	return strings.HasPrefix(name, "MOTHERBASE_")
}

// UnsupportedWorkloadFeatures returns M1-unsupported workload feature
// descriptions suitable for status messages.
func UnsupportedWorkloadFeatures(name string, w *WorkloadSpec) []string {
	base := "workloads." + name
	errs := m1WorkloadErrors(base, name, w)
	out := make([]string, 0, len(errs))
	for _, err := range errs {
		suffix := strings.TrimPrefix(err.Path, base)
		if suffix == "" {
			out = append(out, err.Message)
			continue
		}
		out = append(out, strings.TrimPrefix(suffix, ".")+": "+err.Message)
	}
	return out
}

// UnsupportedDatabaseFeatures returns M1-unsupported database feature
// descriptions suitable for status messages.
func UnsupportedDatabaseFeatures(name string, db *DatabaseSpec) []string {
	base := "databases." + name
	errs := m1DatabaseErrors(base, db)
	out := make([]string, 0, len(errs))
	for _, err := range errs {
		suffix := strings.TrimPrefix(err.Path, base)
		if suffix == "" {
			out = append(out, err.Message)
			continue
		}
		out = append(out, strings.TrimPrefix(suffix, ".")+": "+err.Message)
	}
	return out
}

func positiveQuantity(raw string) bool {
	if raw == "" || strings.HasPrefix(raw, "-") {
		return false
	}
	trimmed := strings.TrimPrefix(raw, "+")
	end := 0
	for end < len(trimmed) {
		c := trimmed[end]
		if (c >= '0' && c <= '9') || c == '.' {
			end++
			continue
		}
		break
	}
	if end == 0 {
		return false
	}
	value, err := strconv.ParseFloat(trimmed[:end], 64)
	return err == nil && value > 0
}

func validPasskeyOrigin(raw string) bool {
	if raw == "" || strings.ContainsAny(raw, " \t\r\n") {
		return false
	}
	parsed, err := url.Parse(raw)
	if err != nil || !parsed.IsAbs() || parsed.Host == "" || parsed.Hostname() == "" {
		return false
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return false
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return false
	}
	if parsed.Path != "" && parsed.Path != "/" {
		return false
	}
	return true
}

func validRPID(raw string) bool {
	if raw == "" || len(raw) > 253 || strings.ContainsAny(raw, " \t\r\n/\\:@") {
		return false
	}
	if isIPAddressLiteral(raw) {
		return false
	}
	if raw == "localhost" {
		return true
	}
	if !strings.Contains(raw, ".") {
		return false
	}
	for _, label := range strings.Split(raw, ".") {
		if !dnsLabelRE.MatchString(label) {
			return false
		}
	}
	return true
}

func isIPAddressLiteral(raw string) bool {
	if net.ParseIP(raw) != nil {
		return true
	}
	if strings.HasPrefix(raw, "[") && strings.HasSuffix(raw, "]") && len(raw) > 2 {
		return net.ParseIP(raw[1:len(raw)-1]) != nil
	}
	return false
}

type routeMatcher struct {
	exact    bool
	prefix   string
	boundary bool
}

func parseRouteMatcher(route string) routeMatcher {
	switch {
	case strings.HasSuffix(route, "/*"):
		return routeMatcher{prefix: strings.TrimSuffix(route, "/*"), boundary: true}
	case strings.HasSuffix(route, "*"):
		return routeMatcher{prefix: strings.TrimSuffix(route, "*")}
	default:
		return routeMatcher{exact: true, prefix: route}
	}
}

func (m routeMatcher) matches(path string) bool {
	if m.exact {
		return path == m.prefix
	}
	if m.prefix == "" {
		if m.boundary {
			return strings.HasPrefix(path, "/")
		}
		return true
	}
	if m.boundary {
		return path == m.prefix || strings.HasPrefix(path, m.prefix+"/")
	}
	return strings.HasPrefix(path, m.prefix)
}

func httpRoutesOverlap(a, b string) bool {
	ma := parseRouteMatcher(a)
	mb := parseRouteMatcher(b)
	switch {
	case ma.exact && mb.exact:
		return ma.prefix == mb.prefix
	case ma.exact:
		return mb.matches(ma.prefix)
	case mb.exact:
		return ma.matches(mb.prefix)
	}
	if len(ma.prefix) > len(mb.prefix) {
		ma, mb = mb, ma
	}
	if !strings.HasPrefix(mb.prefix, ma.prefix) {
		return false
	}
	if !ma.boundary || len(mb.prefix) == len(ma.prefix) {
		return true
	}
	return mb.prefix[len(ma.prefix)] == '/'
}

func generatedPVCName(workload, volume string) string {
	sum := sha256.Sum256([]byte(workload + "\x00" + volume))
	suffix := hex.EncodeToString(sum[:6])
	base := "mb-" + workload + "-" + volume + "-" + suffix
	if len(base) <= 63 {
		return base
	}
	sum = sha256.Sum256([]byte(base))
	suffix = hex.EncodeToString(sum[:6])
	maxPrefix := 63 - 1 - len(suffix)
	prefix := base[:maxPrefix]
	if prefix == "" {
		prefix = "mb"
	}
	return prefix + "-" + suffix
}

func validHTTPURL(raw string) bool {
	if raw == "" || strings.ContainsAny(raw, " \t\r\n") {
		return false
	}
	parsed, err := url.Parse(raw)
	if err != nil || !parsed.IsAbs() || parsed.Host == "" {
		return false
	}
	return parsed.Scheme == "http" || parsed.Scheme == "https"
}

func validOIDCRedirectURL(raw string) bool {
	if !validHTTPURL(raw) || strings.ContainsAny(raw, "?#") {
		return false
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.User != nil {
		return false
	}
	return parsed.Path == "/auth/oidc/callback" && parsed.EscapedPath() == "/auth/oidc/callback"
}

func validHTTPSURLOrLoopback(raw string) bool {
	if raw == "" || strings.ContainsAny(raw, " \t\r\n") {
		return false
	}
	parsed, err := url.Parse(raw)
	if err != nil || !parsed.IsAbs() || parsed.Host == "" {
		return false
	}
	switch parsed.Scheme {
	case "https":
		return true
	case "http":
		return isLoopbackHost(parsed.Hostname())
	default:
		return false
	}
}

func isLoopbackHost(host string) bool {
	return host == "127.0.0.1" || host == "::1" || strings.EqualFold(host, "localhost")
}

func validTrustedIPOrCIDR(raw string) bool {
	if raw == "" || strings.ContainsAny(raw, " \t\r\n") {
		return false
	}
	if ip := net.ParseIP(raw); ip != nil {
		return !ip.IsUnspecified()
	}
	_, network, err := net.ParseCIDR(raw)
	if err != nil {
		return false
	}
	ones, bits := network.Mask.Size()
	if bits == 0 || ones == 0 {
		return false
	}
	return true
}

func validExactIP(raw string) bool {
	if raw == "" || strings.ContainsAny(raw, " \t\r\n/") {
		return false
	}
	ip := net.ParseIP(raw)
	return ip != nil && !ip.IsUnspecified()
}

var (
	_, ipv4LinkLocalNet, _ = net.ParseCIDR("169.254.0.0/16")
	_, ipv6LinkLocalNet, _ = net.ParseCIDR("fe80::/10")
)

func cidrsOverlap(a, b *net.IPNet) bool {
	return a.Contains(b.IP) || b.Contains(a.IP)
}

func validEgressEntry(entry string) bool {
	if entry == "" || strings.ContainsAny(entry, " \t\r\n") {
		return false
	}
	if ip := net.ParseIP(entry); ip != nil {
		if ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
			return false
		}
		return true
	}
	if strings.Contains(entry, "/") {
		ip, network, err := net.ParseCIDR(entry)
		if err != nil {
			return false
		}
		ones, bits := network.Mask.Size()
		if bits == 0 || ones == 0 {
			return false
		}
		if ip.IsUnspecified() && ones == bits {
			return false
		}
		if cidrsOverlap(network, ipv4LinkLocalNet) || cidrsOverlap(network, ipv6LinkLocalNet) {
			return false
		}
		return true
	}
	host := strings.TrimPrefix(entry, "*.")
	if host == "" || len(host) > 253 {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if !dnsLabelRE.MatchString(label) {
			return false
		}
	}
	return true
}

func methodsOverlap(a, b []string) bool {
	if len(a) == 0 || len(b) == 0 {
		return true
	}
	seen := make(map[string]struct{}, len(a))
	for _, method := range a {
		seen[method] = struct{}{}
	}
	for _, method := range b {
		if _, ok := seen[method]; ok {
			return true
		}
	}
	return false
}

func sortedKeys[T any](m map[string]T) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
