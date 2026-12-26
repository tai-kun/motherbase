package configspec

import (
	"sort"
	"strings"
)

// Clone returns a deep copy of the spec, preserving unset slice and map state.
func (s *Spec) Clone() *Spec {
	if s == nil {
		return nil
	}
	c := *s

	c.Auth.Perimeter.Tailscale.TrustedCIDRs = cloneSlice(s.Auth.Perimeter.Tailscale.TrustedCIDRs)
	c.Auth.Perimeter.Tailscale.HeaderTrustedProxies = cloneSlice(s.Auth.Perimeter.Tailscale.HeaderTrustedProxies)
	c.Auth.Perimeter.TrustedProxies = cloneSlice(s.Auth.Perimeter.TrustedProxies)
	c.Auth.Perimeter.RoleMappings = cloneSlice(s.Auth.Perimeter.RoleMappings)
	c.Auth.Builtin.Passkey.Origins = cloneSlice(s.Auth.Builtin.Passkey.Origins)
	c.Auth.Builtin.OIDC.AllowedEmails = cloneSlice(s.Auth.Builtin.OIDC.AllowedEmails)
	c.Auth.Builtin.OIDC.RoleMappings = cloneSlice(s.Auth.Builtin.OIDC.RoleMappings)

	c.Gateway.TLS.Domains = cloneSlice(s.Gateway.TLS.Domains)
	c.Gateway.CORS.AllowedOrigins = cloneSlice(s.Gateway.CORS.AllowedOrigins)
	c.Gateway.CORS.AllowedMethods = cloneSlice(s.Gateway.CORS.AllowedMethods)
	c.Gateway.CORS.AllowedHeaders = cloneSlice(s.Gateway.CORS.AllowedHeaders)

	c.Databases = cloneMap(s.Databases)
	for name, db := range c.Databases {
		db.Extensions = cloneSlice(db.Extensions)
		c.Databases[name] = db
	}

	c.KeyValues = cloneMap(s.KeyValues)
	c.Buckets = cloneMap(s.Buckets)
	c.CRDTs = cloneMap(s.CRDTs)

	c.Topics = cloneMap(s.Topics)
	for name, topic := range c.Topics {
		topic.AllowPublishFrom = cloneSlice(topic.AllowPublishFrom)
		topic.AllowSubscribeFrom = cloneSlice(topic.AllowSubscribeFrom)
		c.Topics[name] = topic
	}

	c.Workloads = cloneWorkloads(s.Workloads)
	return &c
}

func cloneWorkloads(in map[string]WorkloadSpec) map[string]WorkloadSpec {
	if in == nil {
		return nil
	}
	out := make(map[string]WorkloadSpec, len(in))
	for name := range in {
		w := in[name]
		out[name] = cloneWorkload(&w)
	}
	return out
}

func cloneWorkload(w *WorkloadSpec) WorkloadSpec {
	c := *w
	c.Egress.Allowed = cloneSlice(w.Egress.Allowed)
	c.Secrets = cloneSlice(w.Secrets)
	if w.Triggers != nil {
		c.Triggers = make([]TriggerSpec, len(w.Triggers))
		for i := range w.Triggers {
			trigger := w.Triggers[i]
			trigger.Methods = cloneSlice(trigger.Methods)
			c.Triggers[i] = trigger
		}
	}
	c.Bindings = cloneMap(w.Bindings)
	if w.AllowRequestsFrom != nil {
		c.AllowRequestsFrom = make([]RequestSourceSpec, len(w.AllowRequestsFrom))
		for i := range w.AllowRequestsFrom {
			source := w.AllowRequestsFrom[i]
			source.Methods = cloneSlice(source.Methods)
			source.Paths = cloneSlice(source.Paths)
			c.AllowRequestsFrom[i] = source
		}
	}
	c.Volumes = cloneMap(w.Volumes)
	return c
}

func cloneSlice[T any](in []T) []T {
	if in == nil {
		return nil
	}
	out := make([]T, len(in))
	copy(out, in)
	return out
}

func cloneMap[T any](in map[string]T) map[string]T {
	if in == nil {
		return nil
	}
	out := make(map[string]T, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// Canonicalize returns a deep copy of the spec with all defaults applied and
// canonical collection ordering and empty-value normalization.
func Canonicalize(s *Spec) *Spec {
	c := s.Clone()
	if c == nil {
		c = &Spec{}
	}
	normalizeProject(&c.Project)
	normalizeAuth(&c.Auth)
	normalizeGateway(&c.Gateway)
	normalizeDatabases(c.Databases)
	normalizeTopics(c.Topics)
	normalizeWorkloads(c.Workloads)

	c.Databases = nilIfEmptyMap(c.Databases)
	c.KeyValues = nilIfEmptyMap(c.KeyValues)
	c.Buckets = nilIfEmptyMap(c.Buckets)
	c.CRDTs = nilIfEmptyMap(c.CRDTs)
	c.Topics = nilIfEmptyMap(c.Topics)
	c.Workloads = nilIfEmptyMap(c.Workloads)
	return c
}

func normalizeProject(p *ProjectSpec) {
	if p.Env == "" && !p.envSet {
		p.Env = "prod"
	}
	p.envSet = p.Env == ""
}

func normalizeAuth(a *AuthSpec) {
	if a.Mode == "" && !a.modeSet {
		a.Mode = "builtin"
	}
	a.modeSet = a.Mode == ""

	if !a.Builtin.PasswordEnabled && !a.Builtin.passwordEnabledSet {
		a.Builtin.PasswordEnabled = true
	}
	a.Builtin.passwordEnabledSet = !a.Builtin.PasswordEnabled
	a.Builtin.Passkey.Origins = nilIfEmpty(a.Builtin.Passkey.Origins)
	a.Builtin.OIDC.AllowedEmails = nilIfEmpty(a.Builtin.OIDC.AllowedEmails)
	if !a.Builtin.OIDC.RequireEmailVerified && !a.Builtin.OIDC.requireEmailVerifiedSet {
		a.Builtin.OIDC.RequireEmailVerified = true
	}
	a.Builtin.OIDC.requireEmailVerifiedSet = !a.Builtin.OIDC.RequireEmailVerified
	a.Builtin.OIDC.RoleMappings = normalizeRoleMappings(a.Builtin.OIDC.RoleMappings)

	a.Perimeter.Tailscale.TrustedCIDRs = nilIfEmpty(a.Perimeter.Tailscale.TrustedCIDRs)
	a.Perimeter.Tailscale.HeaderTrustedProxies = nilIfEmpty(a.Perimeter.Tailscale.HeaderTrustedProxies)
	a.Perimeter.TrustedProxies = nilIfEmpty(a.Perimeter.TrustedProxies)
	a.Perimeter.RoleMappings = normalizeRoleMappings(a.Perimeter.RoleMappings)
}

func normalizeRoleMappings(mappings []RoleMapping) []RoleMapping {
	if len(mappings) == 0 {
		return nil
	}
	out := make([]RoleMapping, len(mappings))
	for i, mapping := range mappings {
		mapping.Subject = strings.TrimSpace(mapping.Subject)
		mapping.Email = strings.TrimSpace(mapping.Email)
		mapping.Login = strings.TrimSpace(mapping.Login)
		mapping.Role = strings.TrimSpace(mapping.Role)
		out[i] = mapping
	}
	return out
}

func normalizeGateway(g *GatewaySpec) {
	g.AdminHost = strings.ToLower(strings.TrimSpace(g.AdminHost))
	if g.TLS.Mode == "" && !g.TLS.modeSet {
		g.TLS.Mode = "off"
	}
	g.TLS.modeSet = g.TLS.Mode == ""
	g.TLS.Domains = nilIfEmpty(g.TLS.Domains)

	if g.CORS.AllowedOrigins == nil {
		g.CORS.AllowedOrigins = []string{"*"}
	}
	if g.CORS.AllowedMethods == nil {
		g.CORS.AllowedMethods = []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"}
	}
	if g.CORS.AllowedHeaders == nil {
		g.CORS.AllowedHeaders = []string{"Content-Type", "Authorization", "Connect-Protocol-Version", "Connect-Timeout-Ms", "Connect-Content-Encoding"}
	}
	if g.CORS.MaxAgeSeconds == 0 && !g.CORS.maxAgeSecondsSet {
		g.CORS.MaxAgeSeconds = 600
	}
	g.CORS.maxAgeSecondsSet = g.CORS.MaxAgeSeconds == 0

	if g.SecurityHeaders.FrameOptions == "" && !g.SecurityHeaders.frameOptionsSet {
		g.SecurityHeaders.FrameOptions = "DENY"
	}
	g.SecurityHeaders.frameOptionsSet = g.SecurityHeaders.FrameOptions == ""
	if g.SecurityHeaders.ReferrerPolicy == "" && !g.SecurityHeaders.referrerPolicySet {
		g.SecurityHeaders.ReferrerPolicy = "strict-origin-when-cross-origin"
	}
	g.SecurityHeaders.referrerPolicySet = g.SecurityHeaders.ReferrerPolicy == ""
	if !g.SecurityHeaders.HSTS && !g.SecurityHeaders.hstsSet {
		g.SecurityHeaders.HSTS = true
	}
	g.SecurityHeaders.hstsSet = !g.SecurityHeaders.HSTS

	if !g.RateLimit.Enabled && !g.RateLimit.enabledSet {
		g.RateLimit.Enabled = true
	}
	g.RateLimit.enabledSet = !g.RateLimit.Enabled
	if g.RateLimit.RequestsPerSecond == 0 && !g.RateLimit.requestsPerSecondSet {
		g.RateLimit.RequestsPerSecond = 20
	}
	g.RateLimit.requestsPerSecondSet = g.RateLimit.RequestsPerSecond == 0
	if g.RateLimit.Burst == 0 && !g.RateLimit.burstSet {
		g.RateLimit.Burst = 40
	}
	g.RateLimit.burstSet = g.RateLimit.Burst == 0
}

func normalizeDatabases(databases map[string]DatabaseSpec) {
	for name, db := range databases {
		if db.Type == "" && !db.typeSet {
			db.Type = "sqlite"
		}
		db.typeSet = db.Type == ""
		if db.Extensions == nil {
			db.Extensions = []string{"fts5", "sqlite-vec"}
		} else {
			db.Extensions = dedupeStrings(db.Extensions)
		}
		databases[name] = db
	}
}

func normalizeTopics(topics map[string]TopicSpec) {
	for name, topic := range topics {
		topic.AllowPublishFrom = nilIfEmpty(topic.AllowPublishFrom)
		topic.AllowSubscribeFrom = nilIfEmpty(topic.AllowSubscribeFrom)
		topics[name] = topic
	}
}

func normalizeWorkloads(workloads map[string]WorkloadSpec) {
	for name := range workloads {
		w := workloads[name]
		if w.Visibility == "" && !w.visibilitySet {
			w.Visibility = "protected"
		}
		w.visibilitySet = w.Visibility == ""

		if w.Replicas == 0 && !w.replicasSet {
			w.Replicas = 1
		}
		w.replicasSet = w.Replicas == 0

		w.Egress = normalizeEgress(w.Egress)
		w.Secrets = nilIfEmpty(w.Secrets)
		w.Triggers = normalizeTriggers(w.Triggers)
		w.AllowRequestsFrom = normalizeRequestSources(w.AllowRequestsFrom)
		w.Bindings = nilIfEmptyMap(w.Bindings)
		normalizeVolumes(w.Volumes)
		w.Volumes = nilIfEmptyMap(w.Volumes)
		workloads[name] = w
	}
}

func normalizeEgress(e EgressPolicy) EgressPolicy {
	if e.Mode == "" {
		e.Mode = EgressModeDeny
	}
	switch e.Mode {
	case EgressModeDeny, EgressModeAllow:
		e.Allowed = nil
	case EgressModeAllowlist:
		e.Allowed = dedupeSortedStrings(e.Allowed)
	}
	return e
}

func normalizeTriggers(triggers []TriggerSpec) []TriggerSpec {
	if len(triggers) == 0 {
		return nil
	}
	for i := range triggers {
		triggers[i].Methods = nilIfEmpty(triggers[i].Methods)
	}
	return triggers
}

func normalizeRequestSources(sources []RequestSourceSpec) []RequestSourceSpec {
	if len(sources) == 0 {
		return nil
	}
	for i := range sources {
		sources[i].Methods = nilIfEmpty(sources[i].Methods)
		sources[i].Paths = nilIfEmpty(sources[i].Paths)
	}
	return sources
}

func normalizeVolumes(volumes map[string]VolumeSpec) {
	for name, vol := range volumes {
		if vol.Type == "" && !vol.typeSet {
			vol.Type = "pvc"
		}
		vol.typeSet = vol.Type == ""
		if vol.Tier == "" && !vol.tierSet {
			vol.Tier = "standard"
		}
		vol.tierSet = vol.Tier == ""
		if vol.Lifecycle == "" && !vol.lifecycleSet {
			vol.Lifecycle = "persistent"
		}
		vol.lifecycleSet = vol.Lifecycle == ""
		if vol.Size == "" && !vol.sizeSet {
			vol.Size = "1Gi"
		}
		vol.sizeSet = vol.Size == ""
		volumes[name] = vol
	}
}

func nilIfEmpty(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	return in
}

func nilIfEmptyMap[T any](in map[string]T) map[string]T {
	if len(in) == 0 {
		return nil
	}
	return in
}

func dedupeStrings(in []string) []string {
	if len(in) == 0 {
		return in
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

func dedupeSortedStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	sort.Strings(out)
	n := 1
	for i := 1; i < len(out); i++ {
		if out[i] != out[n-1] {
			out[n] = out[i]
			n++
		}
	}
	return out[:n]
}
