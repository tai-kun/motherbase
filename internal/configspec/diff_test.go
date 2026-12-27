package configspec

import (
	"strings"
	"testing"
)

func TestDiffUnchanged(t *testing.T) {
	// Arrange
	spec, err := ParseStored([]byte(architectureSample))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	// Act
	result := Diff(spec, spec.Clone())

	// Assert
	if len(result.Changes) != 0 || result.Text != "" {
		t.Fatalf("Diff() = %+v, want empty", result)
	}
	if empty := Diff(nil, &Spec{}); len(empty.Changes) != 0 || empty.Text != "" {
		t.Fatalf("Diff(nil, empty) = %+v", empty)
	}
}

func TestDiffSemanticFeatures(t *testing.T) {
	// Arrange
	oldYAML := `
project:
  name: app
  env: prod
auth:
  mode: builtin
  builtin:
    password_enabled: true
    passkey:
      enabled: false
    oidc:
      enabled: true
      issuer_url: https://old.example.com
      client_id: cid
      client_secret_ref: SECRET
      redirect_url: https://app.example.com/auth/oidc/callback
      allowed_emails: [a@example.com]
gateway:
  tls:
    mode: acme
    email: ops@example.com
    domains: [app.example.com]
  cors:
    allowed_origins: ["*"]
    allow_credentials: false
    max_age_seconds: 600
  security_headers:
    frame_options: DENY
    hsts: true
  rate_limit:
    enabled: true
    requests_per_second: 20
    burst: 40
databases:
  main:
    extensions: [fts5]
    pitr: false
    deletion_protection: true
  removable: {}
crdts:
  notes:
    persist: false
    auth_hook: api
    on_update_topic: events
topics:
  events:
    allow_publish_from: [api]
kv:
  cache: {}
workloads:
  api:
    runtime: js-isolate
    artifact: ./api.js
    visibility: protected
    egress: deny
    secrets: [SECRET_A]
    triggers:
      - type: http
        route: /api
    bindings:
      DB:
        resource: databases.main
        access: r
    allow_requests_from:
      - app: web
        methods: [GET]
        paths: [/x]
    replicas: 1
    resources:
      cpu: 100m
  web:
    runtime: oci-pod
    image: ghcr.io/example/web:1
`
	newYAML := strings.Replace(oldYAML, "name: app\n  env: prod", "name: app2\n  env: staging", 1)
	newYAML = strings.Replace(newYAML, "password_enabled: true", "password_enabled: false", 1)
	newYAML = strings.Replace(newYAML, "issuer_url: https://old.example.com", "issuer_url: https://new.example.com", 1)
	newYAML = strings.Replace(newYAML, "allowed_emails: [a@example.com]", "allowed_emails: [b@example.com]", 1)
	newYAML = strings.Replace(newYAML, "email: ops@example.com", "email: sec@example.com", 1)
	newYAML = strings.Replace(newYAML, "domains: [app.example.com]", "domains: [app2.example.com]", 1)
	newYAML = strings.Replace(newYAML, "allowed_origins: [\"*\"]", "allowed_origins: [https://ui.example.com]", 1)
	newYAML = strings.Replace(newYAML, "allow_credentials: false", "allow_credentials: true", 1)
	newYAML = strings.Replace(newYAML, "max_age_seconds: 600", "max_age_seconds: 300", 1)
	newYAML = strings.Replace(newYAML, "frame_options: DENY", "frame_options: SAMEORIGIN", 1)
	newYAML = strings.Replace(newYAML, "hsts: true", "hsts: false", 1)
	newYAML = strings.Replace(newYAML, "requests_per_second: 20", "requests_per_second: 10", 1)
	newYAML = strings.Replace(newYAML, "burst: 40", "burst: 20", 1)
	newYAML = strings.Replace(newYAML, "extensions: [fts5]", "extensions: [fts5, sqlite-vec]", 1)
	newYAML = strings.Replace(newYAML, "pitr: false", "pitr: true", 1)
	newYAML = strings.Replace(newYAML, "  removable: {}\n", "", 1)
	newYAML = strings.Replace(newYAML, "persist: false", "persist: true", 1)
	newYAML = strings.Replace(newYAML, "auth_hook: api", "auth_hook: other", 1)
	newYAML = strings.Replace(newYAML, "allow_publish_from: [api]", "allow_publish_from: [web]", 1)
	newYAML = strings.Replace(newYAML, "  cache: {}\n", "  cache2: {}\n", 1)
	newYAML = strings.Replace(newYAML, "artifact: ./api.js", "artifact: ./api2.js", 1)
	newYAML = strings.Replace(newYAML, "visibility: protected", "visibility: public", 1)
	newYAML = strings.Replace(newYAML, "egress: deny", "egress: [a.com]", 1)
	newYAML = strings.Replace(newYAML, "secrets: [SECRET_A]", "secrets: [SECRET_A, SECRET_B]", 1)
	newYAML = strings.Replace(newYAML, "route: /api", "route: /api/v2", 1)
	newYAML = strings.Replace(newYAML, "resource: databases.main", "resource: databases.added", 1)
	newYAML = strings.Replace(newYAML, "paths: [/x]", "paths: [/y]", 1)
	newYAML = strings.Replace(newYAML, "replicas: 1", "replicas: 2", 1)
	newYAML = strings.Replace(newYAML, "cpu: 100m", "cpu: 200m", 1)
	newYAML = strings.Replace(newYAML, "image: ghcr.io/example/web:1", "image: ghcr.io/example/web:2", 1)
	newYAML += `
  extra:
    runtime: go-pod
    artifact: ./extra
`
	newYAML = strings.Replace(newYAML, "databases:\n", "databases:\n  added: {}\n", 1)

	oldSpec, err := ParseStored([]byte(oldYAML))
	if err != nil {
		t.Fatalf("Parse(old) error = %v", err)
	}
	newSpec, err := ParseStored([]byte(newYAML))
	if err != nil {
		t.Fatalf("Parse(new) error = %v", err)
	}

	// Act
	result := Diff(oldSpec, newSpec)

	// Assert
	byPath := make(map[string]Change, len(result.Changes))
	for _, change := range result.Changes {
		byPath[change.Path] = change
	}
	wantPaths := []string{
		"project.name",
		"project.env",
		"auth.builtin.password_enabled",
		"auth.builtin.oidc.issuer_url",
		"auth.builtin.oidc.allowed_emails",
		"gateway.tls.email",
		"gateway.tls.domains",
		"gateway.cors.allowed_origins",
		"gateway.cors.allow_credentials",
		"gateway.cors.max_age_seconds",
		"gateway.security_headers.frame_options",
		"gateway.security_headers.hsts",
		"gateway.rate_limit.requests_per_second",
		"gateway.rate_limit.burst",
		"databases.main.extensions",
		"databases.main.pitr",
		"databases.removable",
		"databases.added",
		"crdts.notes.persist",
		"crdts.notes.auth_hook",
		"topics.events.allow_publish_from",
		"kv.cache",
		"kv.cache2",
		"workloads.api.artifact",
		"workloads.api.visibility",
		"workloads.api.egress",
		"workloads.api.secrets",
		"workloads.api.triggers",
		"workloads.api.bindings.DB.resource",
		"workloads.api.allow_requests_from",
		"workloads.api.replicas",
		"workloads.api.resources.cpu",
		"workloads.web.image",
		"workloads.extra",
	}
	for _, path := range wantPaths {
		if _, ok := byPath[path]; !ok {
			t.Errorf("missing diff path %q in changes: %+v", path, result.Changes)
		}
	}
	if byPath["databases.removable"].Kind != ChangeKindRemoved {
		t.Errorf("databases.removable kind = %q", byPath["databases.removable"].Kind)
	}
	if byPath["databases.added"].Kind != ChangeKindAdded {
		t.Errorf("databases.added kind = %q", byPath["databases.added"].Kind)
	}
	if byPath["kv.cache"].Kind != ChangeKindRemoved || byPath["kv.cache2"].Kind != ChangeKindAdded {
		t.Errorf("kv diff kinds = %+v %+v", byPath["kv.cache"], byPath["kv.cache2"])
	}
	if byPath["workloads.extra"].Kind != ChangeKindAdded {
		t.Errorf("workloads.extra kind = %q", byPath["workloads.extra"].Kind)
	}
	if byPath["project.name"].Before != "app" || byPath["project.name"].After != "app2" {
		t.Errorf("project.name change = %+v", byPath["project.name"])
	}
	if byPath["workloads.api.egress"].Before != "deny" ||
		byPath["workloads.api.egress"].After != `["a.com"]` {
		t.Errorf("egress change = %+v", byPath["workloads.api.egress"])
	}
	if byPath["auth.builtin.password_enabled"].Before != "true" ||
		byPath["auth.builtin.password_enabled"].After != "false" {
		t.Errorf("password change = %+v", byPath["auth.builtin.password_enabled"])
	}
	if !strings.Contains(result.Text, "project.name: app -> app2") {
		t.Errorf("Text missing project change: %s", result.Text)
	}
	if strings.HasSuffix(result.Text, "\n") {
		t.Errorf("Text should not end with newline: %q", result.Text)
	}
	for i := 1; i < len(result.Changes); i++ {
		prev, cur := result.Changes[i-1].Path, result.Changes[i].Path
		if prev > cur {
			t.Errorf("changes not sorted: %q before %q", prev, cur)
		}
	}

	// Act
	allowlist := &Spec{Project: ProjectSpec{Name: "app"}, Workloads: map[string]WorkloadSpec{
		"api": {Runtime: "js-isolate", Artifact: "./a.js", Egress: AllowEgressPolicy("a.com")},
	}}
	allowAll := allowlist.Clone()
	allowWorkload := allowAll.Workloads["api"]
	allowWorkload.Egress = AllowAllEgressPolicy()
	allowAll.Workloads["api"] = allowWorkload
	toAllow := Diff(allowlist, allowAll)

	// Assert
	if len(toAllow.Changes) != 1 {
		t.Fatalf("allowlist->allow changes = %+v, want 1", toAllow.Changes)
	}
	transition := toAllow.Changes[0]
	if transition.Path != "workloads.api.egress" ||
		transition.Before != `["a.com"]` ||
		transition.After != "allow" {
		t.Fatalf("allowlist->allow change = %+v", transition)
	}
}

func TestDiffMapAddRemoveAndOtherFields(t *testing.T) {
	// Arrange
	oldSpec, err := ParseStored([]byte(`
project:
  name: app
auth:
  mode: builtin
  perimeter:
    tailscale:
      trusted_cidrs: [100.64.0.0/10]
  builtin:
    passkey:
      rp_id: a
gateway:
  tls:
    mode: custom
    cert_file: a.crt
    key_file: a.key
    storage_dir: /a
  cors:
    allowed_methods: [GET]
    allowed_headers: [X-A]
  security_headers:
    content_security_policy: old
    referrer_policy: old
    permissions_policy: old
topics:
  events:
    allow_subscribe_from: [api]
crdts:
  notes:
    on_update_topic: old
workloads:
  api:
    runtime: go-pod
    artifact: ./api.js
    bindings:
      A: {resource: topics.events, access: rw}
    volumes:
      data: {tier: standard, lifecycle: persistent, size: 1Gi}
    resources:
      memory: 1Gi
`))
	if err != nil {
		t.Fatalf("Parse(old) error = %v", err)
	}
	newSpec, err := ParseStored([]byte(`
project:
  name: app
auth:
  mode: perimeter
  perimeter:
    trusted_proxies: [10.0.0.1]
    tailscale:
      trusted_cidrs: [100.64.0.0/10, 100.64.1.0/24]
      header_trusted_proxies: [127.0.0.1]
  builtin:
    passkey:
      rp_id: b
gateway:
  tls:
    mode: acme
    email: ops@example.com
    domains: [app.example.com]
    cert_file: b.crt
    key_file: b.key
    storage_dir: /b
  cors:
    allowed_methods: [GET, POST]
    allowed_headers: [X-B]
  security_headers:
    content_security_policy: new
    referrer_policy: new
    permissions_policy: new
topics:
  events:
    allow_subscribe_from: [web]
crdts:
  notes:
    on_update_topic: new
workloads:
  api:
    runtime: go-pod
    artifact: ./api.js
    bindings:
      A: {resource: topics.events, access: r}
      B: {resource: topics.events, access: rw}
    volumes:
      data: {tier: fast, lifecycle: ephemeral, size: 2Gi}
    resources:
      memory: 2Gi
`))
	if err != nil {
		t.Fatalf("Parse(new) error = %v", err)
	}

	// Act
	result := Diff(oldSpec, newSpec)

	// Assert
	byPath := make(map[string]Change)
	for _, change := range result.Changes {
		byPath[change.Path] = change
	}
	want := map[string]string{
		"auth.mode":                                        ChangeKindChanged,
		"auth.perimeter.tailscale.trusted_cidrs":           ChangeKindChanged,
		"auth.perimeter.trusted_proxies":                   ChangeKindChanged,
		"auth.builtin.passkey.rp_id":                       ChangeKindChanged,
		"gateway.tls.mode":                                 ChangeKindChanged,
		"gateway.tls.cert_file":                            ChangeKindChanged,
		"gateway.tls.key_file":                             ChangeKindChanged,
		"gateway.tls.storage_dir":                          ChangeKindChanged,
		"gateway.cors.allowed_methods":                     ChangeKindChanged,
		"gateway.cors.allowed_headers":                     ChangeKindChanged,
		"gateway.security_headers.content_security_policy": ChangeKindChanged,
		"gateway.security_headers.referrer_policy":         ChangeKindChanged,
		"gateway.security_headers.permissions_policy":      ChangeKindChanged,
		"topics.events.allow_subscribe_from":               ChangeKindChanged,
		"crdts.notes.on_update_topic":                      ChangeKindChanged,
		"workloads.api.bindings.A.access":                  ChangeKindChanged,
		"workloads.api.bindings.B":                         ChangeKindAdded,
		"workloads.api.volumes.data.tier":                  ChangeKindChanged,
		"workloads.api.volumes.data.lifecycle":             ChangeKindChanged,
		"workloads.api.volumes.data.size":                  ChangeKindChanged,
		"workloads.api.resources.memory":                   ChangeKindChanged,
	}
	for path, kind := range want {
		change, ok := byPath[path]
		if !ok {
			t.Errorf("missing %q in %+v", path, result.Changes)
			continue
		}
		if change.Kind != kind {
			t.Errorf("%s kind = %q, want %q", path, change.Kind, kind)
		}
	}

	// Act reverse diff for removed entries
	reverse := Diff(newSpec, oldSpec)
	byPath = make(map[string]Change)
	for _, change := range reverse.Changes {
		byPath[change.Path] = change
	}
	if byPath["workloads.api.bindings.B"].Kind != ChangeKindRemoved {
		t.Fatalf("removed binding = %+v", byPath["workloads.api.bindings.B"])
	}
	if byPath["auth.perimeter.trusted_proxies"].Kind != ChangeKindChanged ||
		byPath["auth.perimeter.trusted_proxies"].After != "[]" {
		t.Fatalf("removed trusted proxies = %+v", byPath["auth.perimeter.trusted_proxies"])
	}
}

func TestDiffCanonicalEquivalence(t *testing.T) {
	// Arrange
	oldSpec, err := ParseStored([]byte("project:\n  name: app\nworkloads:\n  api:\n    runtime: js-isolate\n    artifact: ./a.js\n    egress: [b.com, a.com]\n"))
	if err != nil {
		t.Fatalf("Parse(old) error = %v", err)
	}
	newSpec, err := ParseStored([]byte("project:\n  name: app\n  env: prod\nworkloads:\n  api:\n    runtime: js-isolate\n    artifact: ./a.js\n    egress: [a.com, b.com, a.com]\n"))
	if err != nil {
		t.Fatalf("Parse(new) error = %v", err)
	}

	// Act
	result := Diff(oldSpec, newSpec)

	// Assert
	if len(result.Changes) != 0 {
		t.Fatalf("canonical equivalent specs differ: %+v", result)
	}
}
