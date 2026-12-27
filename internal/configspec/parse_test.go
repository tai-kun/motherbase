package configspec

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"
)

const architectureSample = `
project:
  name: my-workspace
  env: prod

databases:
  main:
    type: sqlite
    extensions:
      - fts5
      - sqlite-vec
    pitr: true
    deletion_protection: true

crdts:
  notes:
    persist: true
    auth_hook: api-gateway
    on_update_topic: notes.updated

topics:
  notes.updated:
    allow_publish_from:
      - crdts.notes
      - api-gateway
    allow_subscribe_from:
      - search-indexer
      - notifier

workloads:
  api-gateway:
    runtime: js-isolate
    artifact: ./dist/api.js
    visibility: protected
    egress: deny
    secrets:
      - JWT_SIGNING_KEY
    triggers:
      - type: http
        route: /api/*
    bindings:
      DB:
        resource: databases.main
        access: rw
      NOTES:
        resource: crdts.notes
        access: rw
      WORKER:
        service: media-worker
        access: invoke

  media-worker:
    runtime: go-pod
    artifact: ./bin/media-worker
    gpu: true
    visibility: internal
    allow_requests_from:
      - app: api-gateway
        methods:
          - POST
        paths:
          - /encode/*
    triggers:
      - type: queue
        queue: encode-jobs
    volumes:
      scratch:
        type: pvc
        tier: fast
        lifecycle: ephemeral
`

const legacyVariantsSample = `
project:
  name: variants
databases:
  main:
    type: sqlite
    extensions: [fts5]
    pitr: true
crdts:
  notes: {}
topics:
  notes.updated: {}
workloads:
  web:
    runtime: js-isolate
    artifact: ./web.js
    egress: allow
  worker:
    runtime: go-pod
    artifact: ./worker
    gpu: true
    egress: ["*.example.com", "localhost", "10.0.0.0/8", "192.168.1.1", "::1"]
    triggers:
      - type: http
        route: /api
        methods: [GET]
      - type: cron
        schedule: "*/5 * * * *"
      - type: once
      - type: queue
        queue: jobs
      - type: topic
        topic: notes.updated
      - type: crdt
        crdt: notes
    bindings:
      DB: {resource: databases.main, access: rw}
      NOTES: {resource: crdts.notes, access: rw}
      EVENTS: {resource: topics.notes.updated, access: r}
    volumes:
      data: {}
    replicas: 2
    resources:
      cpu: 500m
      memory: 1.5Gi
  oci:
    runtime: oci-pod
    image: ghcr.io/example/app:latest
    egress: []
`

func TestParseArchitectureSample(t *testing.T) {
	// Act
	spec, err := ParseStored([]byte(architectureSample))

	// Assert
	if err != nil {
		t.Fatalf("ParseStored() error = %v", err)
	}
	if spec.Project.Name != "my-workspace" || spec.Project.Env != "prod" {
		t.Fatalf("project = %+v", spec.Project)
	}
	if spec.Auth.Mode != "builtin" || !spec.Auth.Builtin.PasswordEnabled {
		t.Fatalf("auth defaults = %+v", spec.Auth)
	}
	if spec.Auth.Builtin.Passkey.Enabled || spec.Auth.Builtin.OIDC.Enabled {
		t.Fatalf("optional auth providers should default disabled: %+v", spec.Auth.Builtin)
	}
	if spec.Gateway.TLS.Mode != "off" {
		t.Fatalf("tls mode = %q", spec.Gateway.TLS.Mode)
	}
	if !reflect.DeepEqual(spec.Gateway.CORS.AllowedOrigins, []string{"*"}) {
		t.Fatalf("cors origins = %#v", spec.Gateway.CORS.AllowedOrigins)
	}
	if !reflect.DeepEqual(spec.Gateway.CORS.AllowedMethods, []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"}) {
		t.Fatalf("cors methods = %#v", spec.Gateway.CORS.AllowedMethods)
	}
	if !reflect.DeepEqual(spec.Gateway.CORS.AllowedHeaders, []string{"Content-Type", "Authorization", "Connect-Protocol-Version", "Connect-Timeout-Ms", "Connect-Content-Encoding"}) {
		t.Fatalf("cors headers = %#v", spec.Gateway.CORS.AllowedHeaders)
	}
	if spec.Gateway.CORS.MaxAgeSeconds != 600 || spec.Gateway.CORS.AllowCredentials {
		t.Fatalf("cors = %+v", spec.Gateway.CORS)
	}
	if spec.Gateway.SecurityHeaders.FrameOptions != "DENY" ||
		spec.Gateway.SecurityHeaders.ReferrerPolicy != "strict-origin-when-cross-origin" ||
		!spec.Gateway.SecurityHeaders.HSTS {
		t.Fatalf("security headers = %+v", spec.Gateway.SecurityHeaders)
	}
	if !spec.Gateway.RateLimit.Enabled || spec.Gateway.RateLimit.RequestsPerSecond != 20 || spec.Gateway.RateLimit.Burst != 40 {
		t.Fatalf("rate limit = %+v", spec.Gateway.RateLimit)
	}

	mainDB := spec.Databases["main"]
	if mainDB.Type != "sqlite" || !mainDB.PITR || !mainDB.DeletionProtection {
		t.Fatalf("database = %+v", mainDB)
	}
	if !reflect.DeepEqual(mainDB.Extensions, []string{"fts5", "sqlite-vec"}) {
		t.Fatalf("extensions = %#v", mainDB.Extensions)
	}

	crdt := spec.CRDTs["notes"]
	if !crdt.Persist || crdt.AuthHook != "api-gateway" || crdt.OnUpdateTopic != "notes.updated" {
		t.Fatalf("crdt = %+v", crdt)
	}
	topic := spec.Topics["notes.updated"]
	if !reflect.DeepEqual(topic.AllowPublishFrom, []string{"crdts.notes", "api-gateway"}) ||
		!reflect.DeepEqual(topic.AllowSubscribeFrom, []string{"search-indexer", "notifier"}) {
		t.Fatalf("topic = %+v", topic)
	}

	api := spec.Workloads["api-gateway"]
	if api.Runtime != "js-isolate" || api.Artifact != "./dist/api.js" || api.Visibility != "protected" {
		t.Fatalf("api = %+v", api)
	}
	if !api.Egress.IsDeny() || api.Egress.Mode != EgressModeDeny || len(api.Egress.Allowed) != 0 {
		t.Fatalf("egress = %+v", api.Egress)
	}
	if !reflect.DeepEqual(api.Secrets, []string{"JWT_SIGNING_KEY"}) {
		t.Fatalf("secrets = %#v", api.Secrets)
	}
	if len(api.Triggers) != 1 || api.Triggers[0].Type != "http" || api.Triggers[0].Route != "/api/*" {
		t.Fatalf("triggers = %+v", api.Triggers)
	}
	if api.Replicas != 1 || api.GPU || len(api.Volumes) != 0 {
		t.Fatalf("api defaults = %+v", api)
	}
	if api.Bindings["DB"].Resource != "databases.main" || api.Bindings["DB"].Access != "rw" {
		t.Fatalf("DB binding = %+v", api.Bindings["DB"])
	}
	if api.Bindings["NOTES"].Resource != "crdts.notes" || api.Bindings["NOTES"].Access != "rw" {
		t.Fatalf("NOTES binding = %+v", api.Bindings["NOTES"])
	}
	if api.Bindings["WORKER"].Service != "media-worker" || api.Bindings["WORKER"].Access != "invoke" {
		t.Fatalf("WORKER binding = %+v", api.Bindings["WORKER"])
	}

	worker := spec.Workloads["media-worker"]
	if worker.Runtime != "go-pod" || !worker.GPU || worker.Visibility != "internal" {
		t.Fatalf("media-worker = %+v", worker)
	}
	if len(worker.AllowRequestsFrom) != 1 || worker.AllowRequestsFrom[0].App != "api-gateway" ||
		!reflect.DeepEqual(worker.AllowRequestsFrom[0].Methods, []string{"POST"}) ||
		!reflect.DeepEqual(worker.AllowRequestsFrom[0].Paths, []string{"/encode/*"}) {
		t.Fatalf("allow_requests_from = %+v", worker.AllowRequestsFrom)
	}
	if len(worker.Triggers) != 1 || worker.Triggers[0].Type != "queue" || worker.Triggers[0].Queue != "encode-jobs" {
		t.Fatalf("worker triggers = %+v", worker.Triggers)
	}
	scratch := worker.Volumes["scratch"]
	if scratch.Type != "pvc" || scratch.Tier != "fast" || scratch.Lifecycle != "ephemeral" || scratch.Size != "1Gi" {
		t.Fatalf("scratch volume = %+v", scratch)
	}

	// Act / Assert strict parse rejects the stored sample
	if strict, strictErr := Parse([]byte(architectureSample)); strictErr == nil {
		t.Fatalf("Parse() = %+v, want M1 rejection", strict)
	}

	// Act
	variants, err := ParseStored([]byte(legacyVariantsSample))

	// Assert
	if err != nil {
		t.Fatalf("ParseStored(variants) error = %v", err)
	}
	if !reflect.DeepEqual(variants.Databases["main"].Extensions, []string{"fts5"}) {
		t.Fatalf("variants extensions = %#v", variants.Databases["main"].Extensions)
	}
	workerVariant := variants.Workloads["worker"]
	if !workerVariant.GPU {
		t.Fatalf("variants worker gpu = %+v", workerVariant)
	}
	foundWildcard := false
	for _, entry := range workerVariant.Egress.Allowed {
		if entry == "*.example.com" {
			foundWildcard = true
			break
		}
	}
	if !foundWildcard {
		t.Fatalf("variants worker egress = %#v, want *.example.com", workerVariant.Egress.Allowed)
	}
	triggerTypes := make(map[string]bool, len(workerVariant.Triggers))
	for _, trigger := range workerVariant.Triggers {
		triggerTypes[trigger.Type] = true
	}
	for _, triggerType := range []string{"cron", "once", "topic", "crdt"} {
		if !triggerTypes[triggerType] {
			t.Fatalf("variants worker trigger types = %v, want %q", triggerTypes, triggerType)
		}
	}
	if variants.Workloads["oci"].Runtime != "oci-pod" {
		t.Fatalf("variants oci runtime = %q", variants.Workloads["oci"].Runtime)
	}
}

func TestParseJSONSubset(t *testing.T) {
	// Arrange
	data := []byte(`{"project":{"name":"json-app"},"databases":{"main":{"pitr":true}}}`)

	// Act
	spec, err := ParseStored(data)

	// Assert
	if err != nil {
		t.Fatalf("ParseStored() error = %v", err)
	}
	if spec.Project.Name != "json-app" || spec.Project.Env != "prod" || !spec.Databases["main"].PITR {
		t.Fatalf("spec = %+v", spec)
	}
}

func TestParseRejectsStrictErrors(t *testing.T) {
	tests := []struct {
		name    string
		data    string
		wantSub string
	}{
		{name: "empty input", data: "  \n# comment\n", wantSub: "empty"},
		{name: "unknown top-level field", data: "project:\n  name: app\nbogus: true\n", wantSub: "bogus"},
		{name: "unknown workload field", data: "project:\n  name: app\nworkloads:\n  api:\n    runtime: js-isolate\n    artifact: ./a.js\n    unknown_field: 1\n", wantSub: "unknown_field"},
		{name: "unknown database field", data: "project:\n  name: app\ndatabases:\n  main:\n    unknown: 1\n", wantSub: "unknown"},
		{name: "unknown kv field", data: "project:\n  name: app\nkv:\n  cache:\n    ttl: 5\n", wantSub: "ttl"},
		{name: "unknown auth field", data: "project:\n  name: app\nauth:\n  builtin:\n    mystery: true\n", wantSub: "mystery"},
		{name: "unknown gateway field", data: "project:\n  name: app\ngateway:\n  unknown: {}\n", wantSub: "unknown"},
		{name: "unknown trigger field", data: "project:\n  name: app\nworkloads:\n  api:\n    runtime: js-isolate\n    artifact: ./a.js\n    triggers:\n      - type: once\n        bogus: x\n", wantSub: "bogus"},
		{name: "duplicate top-level key", data: "project:\n  name: app\nproject:\n  name: other\n", wantSub: "duplicate"},
		{name: "duplicate nested key", data: "project:\n  name: app\n  name: other\n", wantSub: "duplicate"},
		{name: "duplicate flow key", data: `{"project":{"name":"a","name":"b"}}`, wantSub: "duplicate"},
		{name: "multiple documents", data: "project:\n  name: a\n---\nproject:\n  name: b\n", wantSub: "multiple YAML documents"},
		{name: "trailing empty document", data: "project:\n  name: a\n---\n", wantSub: "multiple YAML documents"},
		{name: "invalid syntax", data: "project: [", wantSub: "parse YAML"},
		{name: "sequence root", data: "- a\n- b\n", wantSub: "decode YAML"},
		{name: "wrong type for map", data: "project:\n  name: app\nworkloads: []\n", wantSub: "decode YAML"},
		{name: "duplicate key in sequence mapping", data: "project:\n  name: app\nworkloads:\n  api:\n    runtime: once\n    runtime: twice\n", wantSub: "duplicate"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			spec, err := Parse([]byte(tt.data))

			// Assert
			if err == nil {
				t.Fatalf("Parse() succeeded with %+v, want error containing %q", spec, tt.wantSub)
			}
			if !strings.Contains(err.Error(), tt.wantSub) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tt.wantSub)
			}
			if spec != nil {
				t.Fatalf("spec = %+v, want nil on error", spec)
			}
		})
	}
}

func TestParseReturnsValidationErrors(t *testing.T) {
	// Arrange
	data := []byte("project:\n  name: \"\"\n")

	// Act
	spec, err := Parse(data)

	// Assert
	if spec != nil {
		t.Fatalf("spec = %+v, want nil", spec)
	}
	var validationErrs ValidationErrors
	if !errors.As(err, &validationErrs) {
		t.Fatalf("error = %T %v, want ValidationErrors", err, err)
	}
	if len(validationErrs) == 0 {
		t.Fatal("expected validation errors")
	}
}

func TestCanonicalizeDefaultsAndImmutability(t *testing.T) {
	// Arrange
	input := &Spec{Project: ProjectSpec{Name: "app"}}

	// Act
	canonical := Canonicalize(input)

	// Assert
	if input.Auth.Mode != "" || input.Gateway.TLS.Mode != "" || input.Project.Env != "" ||
		input.Gateway.CORS.AllowedOrigins != nil || input.Auth.Builtin.PasswordEnabled {
		t.Fatalf("Canonicalize mutated input: %+v", input)
	}
	if canonical.Project.Env != "prod" || canonical.Auth.Mode != "builtin" || !canonical.Auth.Builtin.PasswordEnabled {
		t.Fatalf("project/auth defaults = %+v %+v", canonical.Project, canonical.Auth)
	}
	if canonical.Gateway.TLS.Mode != "off" ||
		!reflect.DeepEqual(canonical.Gateway.CORS.AllowedOrigins, []string{"*"}) ||
		canonical.Gateway.CORS.MaxAgeSeconds != 600 ||
		canonical.Gateway.SecurityHeaders.FrameOptions != "DENY" ||
		canonical.Gateway.SecurityHeaders.ReferrerPolicy != "strict-origin-when-cross-origin" ||
		!canonical.Gateway.SecurityHeaders.HSTS ||
		!canonical.Gateway.RateLimit.Enabled ||
		canonical.Gateway.RateLimit.RequestsPerSecond != 20 ||
		canonical.Gateway.RateLimit.Burst != 40 {
		t.Fatalf("gateway defaults = %+v", canonical.Gateway)
	}

	again := Canonicalize(canonical)
	if !reflect.DeepEqual(again, canonical) {
		t.Fatalf("Canonicalize is not idempotent:\n%#v\n%#v", canonical, again)
	}
}

func TestCanonicalizeNilAndClone(t *testing.T) {
	// Act
	canonical := Canonicalize(nil)

	// Assert
	if canonical == nil || canonical.Project.Env != "prod" || canonical.Auth.Mode != "builtin" {
		t.Fatalf("Canonicalize(nil) = %+v", canonical)
	}
	if (*Spec)(nil).Clone() != nil {
		t.Fatal("nil Clone should be nil")
	}

	// Arrange
	original := &Spec{
		Project: ProjectSpec{Name: "app"},
		Databases: map[string]DatabaseSpec{
			"main": {Extensions: []string{"fts5"}},
		},
		Auth: AuthSpec{
			Perimeter: PerimeterAuth{
				Tailscale:      Tailscale{TrustedCIDRs: []string{"100.64.0.0/10"}},
				TrustedProxies: []string{"10.0.0.1"},
			},
			Builtin: BuiltinAuth{
				Passkey: Passkey{Origins: []string{"https://app.example.com"}},
				OIDC:    OIDC{AllowedEmails: []string{"a@example.com"}},
			},
		},
		Gateway: GatewaySpec{
			TLS: TLSConfig{Domains: []string{"app.example.com"}},
			CORS: CORSConfig{
				AllowedOrigins: []string{"*"},
				AllowedMethods: []string{"GET"},
				AllowedHeaders: []string{"X-A"},
			},
		},
		Topics: map[string]TopicSpec{
			"events": {AllowPublishFrom: []string{"a"}, AllowSubscribeFrom: []string{"b"}},
		},
		Workloads: map[string]WorkloadSpec{
			"api": {
				Runtime: "js-isolate",
				Egress:  AllowEgressPolicy("a.com"),
				Secrets: []string{"SECRET_A"},
				Triggers: []TriggerSpec{
					{Type: "http", Route: "/x", Methods: []string{"GET"}},
				},
				Bindings: map[string]BindingSpec{"DB": {Resource: "databases.main", Access: "r"}},
				AllowRequestsFrom: []RequestSourceSpec{
					{App: "web", Methods: []string{"GET"}, Paths: []string{"/x"}},
				},
				Volumes: map[string]VolumeSpec{"data": {Type: "pvc"}},
			},
		},
	}

	// Act
	clone := original.Clone()

	// Assert
	if !reflect.DeepEqual(clone, original) {
		t.Fatalf("clone mismatch:\n%#v\n%#v", clone, original)
	}
	clone.Auth.Perimeter.Tailscale.TrustedCIDRs[0] = "changed"
	clone.Auth.Builtin.Passkey.Origins[0] = "changed"
	clone.Auth.Builtin.OIDC.AllowedEmails[0] = "changed"
	clone.Gateway.TLS.Domains[0] = "changed"
	clone.Gateway.CORS.AllowedOrigins[0] = "changed"
	clone.Gateway.CORS.AllowedMethods[0] = "changed"
	clone.Gateway.CORS.AllowedHeaders[0] = "changed"
	clone.Databases["main"].Extensions[0] = "changed"
	clone.Topics["events"].AllowPublishFrom[0] = "changed"
	clone.Topics["events"].AllowSubscribeFrom[0] = "changed"
	workload := clone.Workloads["api"]
	workload.Egress.Allowed[0] = "changed"
	workload.Secrets[0] = "changed"
	workload.Triggers[0].Methods[0] = "changed"
	workload.AllowRequestsFrom[0].Methods[0] = "changed"
	workload.AllowRequestsFrom[0].Paths[0] = "changed"
	clone.Workloads["api"] = workload
	delete(clone.Databases, "main")
	if original.Auth.Perimeter.Tailscale.TrustedCIDRs[0] != "100.64.0.0/10" ||
		original.Databases["main"].Extensions[0] != "fts5" ||
		original.Workloads["api"].Egress.Allowed[0] != "a.com" ||
		original.Workloads["api"].Triggers[0].Methods[0] != "GET" {
		t.Fatalf("clone mutation leaked into original: %+v", original)
	}
}

func TestCanonicalizeExplicitZeroAndFalseDefaults(t *testing.T) {
	// Arrange
	yamlData := `
project:
  name: app
  env: staging
auth:
  mode: builtin
  builtin:
    password_enabled: false
gateway:
  cors:
    allowed_origins: []
    max_age_seconds: 0
  security_headers:
    hsts: false
  rate_limit:
    enabled: false
    requests_per_second: 12.5
    burst: 5
databases:
  main:
    extensions: []
workloads:
  api:
    runtime: js-isolate
    artifact: ./api.js
    visibility: public
    replicas: 2
    egress: allow
`
	spec, err := ParseStored([]byte(yamlData))
	if err != nil {
		t.Fatalf("ParseStored() error = %v", err)
	}

	// Assert
	if spec.Auth.Builtin.PasswordEnabled {
		t.Fatal("explicit password_enabled false was overwritten")
	}
	if spec.Gateway.SecurityHeaders.HSTS {
		t.Fatal("explicit hsts false was overwritten")
	}
	if spec.Gateway.RateLimit.Enabled || spec.Gateway.RateLimit.RequestsPerSecond != 12.5 || spec.Gateway.RateLimit.Burst != 5 {
		t.Fatalf("rate limit = %+v", spec.Gateway.RateLimit)
	}
	if spec.Gateway.CORS.AllowedOrigins == nil || len(spec.Gateway.CORS.AllowedOrigins) != 0 {
		t.Fatalf("allowed origins = %#v, want non-nil empty", spec.Gateway.CORS.AllowedOrigins)
	}
	if spec.Gateway.CORS.MaxAgeSeconds != 0 {
		t.Fatalf("max age = %d, want 0", spec.Gateway.CORS.MaxAgeSeconds)
	}
	if spec.Databases["main"].Extensions == nil || len(spec.Databases["main"].Extensions) != 0 {
		t.Fatalf("extensions = %#v, want non-nil empty", spec.Databases["main"].Extensions)
	}
	api := spec.Workloads["api"]
	if api.Visibility != "public" || api.Replicas != 2 || !api.Egress.IsAllowAll() {
		t.Fatalf("workload = %+v", api)
	}

	// Act round trip explicit zero and false values
	encoded, err := EncodeYAML(spec)
	if err != nil {
		t.Fatalf("EncodeYAML() error = %v", err)
	}
	reparsed, err := ParseStored(encoded)
	if err != nil {
		t.Fatalf("ParseStored(encoded) error = %v\n%s", err, encoded)
	}

	// Assert
	if !reflect.DeepEqual(reparsed, Canonicalize(spec)) {
		t.Fatalf("explicit zero/false round trip mismatch:\nwant=%#v\ngot=%#v", Canonicalize(spec), reparsed)
	}
}

func TestCanonicalizeAuthRoleMappingsAndEmailVerification(t *testing.T) {
	// Arrange
	defaultSpec, err := Parse([]byte("project:\n  name: app\n"))
	if err != nil {
		t.Fatalf("Parse(default) error = %v", err)
	}
	if !defaultSpec.Auth.Builtin.OIDC.RequireEmailVerified {
		t.Fatal("require_email_verified should default to true")
	}

	yamlData := `
project:
  name: app
auth:
  mode: perimeter
  perimeter:
    cloudflare_access:
      team_domain: https://team.example.com
      audience: aud
    tailscale:
      trusted_cidrs: [100.64.0.0/10]
      header_trusted_proxies: [127.0.0.1]
    role_mappings:
      - subject: " sub-1 "
        email: " user@example.com "
        login: " user "
        role: " admin "
    default_role: operator
  builtin:
    oidc:
      enabled: true
      issuer_url: https://issuer.example.com
      client_id: cid
      client_secret_ref: OIDC_CLIENT_SECRET
      redirect_url: https://app.example.com/auth/oidc/callback
      require_email_verified: false
      role_mappings:
        - subject: sub-2
          role: viewer
`
	spec, err := Parse([]byte(yamlData))
	if err != nil {
		t.Fatalf("Parse(%s) error = %v", yamlData, err)
	}

	// Assert trimmed mapping fields and explicit false preservation.
	perimeterMapping := spec.Auth.Perimeter.RoleMappings[0]
	if perimeterMapping.Subject != "sub-1" || perimeterMapping.Email != "user@example.com" ||
		perimeterMapping.Login != "user" || perimeterMapping.Role != "admin" {
		t.Fatalf("perimeter role mapping = %+v", perimeterMapping)
	}
	if spec.Auth.Builtin.OIDC.RequireEmailVerified {
		t.Fatal("explicit require_email_verified false was overwritten")
	}

	// Act: round trip through YAML must preserve explicit false.
	encoded, err := EncodeYAML(spec)
	if err != nil {
		t.Fatalf("EncodeYAML() error = %v", err)
	}
	if !strings.Contains(string(encoded), "require_email_verified: false") {
		t.Fatalf("encoded YAML missing explicit false:\n%s", encoded)
	}
	reparsed, err := Parse(encoded)
	if err != nil {
		t.Fatalf("Parse(encoded) error = %v\n%s", err, encoded)
	}
	if !reflect.DeepEqual(reparsed, Canonicalize(spec)) {
		t.Fatalf("round trip mismatch:\nwant=%#v\ngot=%#v", Canonicalize(spec), reparsed)
	}

	// Act: clone must deep copy new slices.
	clone := spec.Clone()
	clone.Auth.Perimeter.RoleMappings[0].Role = "viewer"
	clone.Auth.Builtin.OIDC.RoleMappings[0].Role = "admin"
	clone.Auth.Perimeter.Tailscale.HeaderTrustedProxies[0] = "::1"
	if spec.Auth.Perimeter.RoleMappings[0].Role != "admin" || spec.Auth.Builtin.OIDC.RoleMappings[0].Role != "viewer" ||
		spec.Auth.Perimeter.Tailscale.HeaderTrustedProxies[0] != "127.0.0.1" {
		t.Fatal("clone mutation leaked into original auth slices")
	}

	// Act: explicit empty mapping is rejected.
	_, err = Parse([]byte("project:\n  name: app\nauth:\n  builtin:\n    oidc:\n      role_mappings:\n        - role: viewer\n"))

	// Assert
	if err == nil || !strings.Contains(err.Error(), "role_mappings[0]") {
		t.Fatalf("empty mapping error = %v, want role_mappings[0]", err)
	}
}

func TestCanonicalizeDedupeAndSortEgress(t *testing.T) {
	// Arrange
	input := &Spec{
		Project: ProjectSpec{Name: "app"},
		Databases: map[string]DatabaseSpec{
			"main": {Extensions: []string{"sqlite-vec", "fts5", "fts5"}},
		},
		Workloads: map[string]WorkloadSpec{
			"api": {
				Runtime:  "js-isolate",
				Artifact: "./a.js",
				Egress: EgressPolicy{
					Mode:    EgressModeAllowlist,
					Allowed: []string{"b.com", "a.com", "b.com", "10.0.0.0/8"},
				},
			},
		},
	}

	// Act
	canonical := Canonicalize(input)

	// Assert
	if !reflect.DeepEqual(canonical.Databases["main"].Extensions, []string{"sqlite-vec", "fts5"}) {
		t.Fatalf("extensions = %#v", canonical.Databases["main"].Extensions)
	}
	want := []string{"10.0.0.0/8", "a.com", "b.com"}
	if !reflect.DeepEqual(canonical.Workloads["api"].Egress.Allowed, want) {
		t.Fatalf("egress allowed = %#v, want %#v", canonical.Workloads["api"].Egress.Allowed, want)
	}
	if len(input.Workloads["api"].Egress.Allowed) != 4 {
		t.Fatalf("input mutated: %#v", input.Workloads["api"].Egress.Allowed)
	}
}

func TestEncodeYAMLDeterministicAndRoundTrip(t *testing.T) {
	// Arrange
	complexYAML := `
project:
  name: full-app
auth:
  mode: perimeter
  perimeter:
    cloudflare_access:
      team_domain: https://team.cloudflareaccess.com
      audience: aud-123
    tailscale:
      trusted_cidrs:
        - 100.64.0.0/10
        - 100.64.0.5
      header_trusted_proxies:
        - 127.0.0.1
    trusted_proxies:
      - 10.0.0.0/8
      - 192.168.1.1
  builtin:
    password_enabled: false
    passkey:
      enabled: true
      rp_id: app.example.com
      rp_name: App
      origins:
        - https://app.example.com
    oidc:
      enabled: true
      issuer_url: https://issuer.example.com
      client_id: client
      client_secret_ref: OIDC_CLIENT_SECRET
      redirect_url: https://app.example.com/auth/oidc/callback
      allowed_emails:
        - user@example.com
gateway:
  tls:
    mode: acme
    email: ops@example.com
    domains:
      - app.example.com
  cors:
    allowed_origins:
      - https://ui.example.com
    allowed_methods:
      - GET
    allowed_headers:
      - Content-Type
    allow_credentials: true
    max_age_seconds: 300
  security_headers:
    content_security_policy: default-src 'self'
    frame_options: SAMEORIGIN
    referrer_policy: no-referrer
    hsts: false
    permissions_policy: geolocation=()
  rate_limit:
    enabled: true
    requests_per_second: 5
    burst: 10
databases:
  main:
    type: sqlite
    extensions:
      - sqlite-vec
      - fts5
    pitr: true
    deletion_protection: true
kv:
  cache: {}
buckets:
  assets: {}
crdts:
  notes:
    persist: true
    auth_hook: api
    on_update_topic: events.notes
topics:
  events.notes:
    allow_publish_from: [crdts.notes]
    allow_subscribe_from: [api]
workloads:
  api:
    runtime: go-pod
    artifact: ./bin/api
    visibility: public
    egress:
      - z.example.com
      - 10.0.0.0/8
      - a.example.com
      - z.example.com
    secrets:
      - SECRET_A
      - SECRET_B
    triggers:
      - type: http
        route: /api/*
        methods:
          - GET
          - POST
      - type: cron
        schedule: "0 * * * *"
      - type: once
      - type: queue
        queue: jobs
      - type: topic
        topic: events.notes
      - type: crdt
        crdt: notes
    bindings:
      DB:
        resource: databases.main
        access: rw
      CACHE:
        resource: kv.cache
        access: r
      ASSETS:
        resource: buckets.assets
        access: rw
      DOCS:
        resource: crdts.notes
        access: rw
      EVENTS:
        resource: topics.events.notes
        access: r
    allow_requests_from:
      - app: web
        methods:
          - GET
          - "*"
        paths:
          - /api/*
    volumes:
      data:
        type: pvc
        tier: standard
        lifecycle: persistent
        size: 2Gi
    gpu: true
    replicas: 3
    resources:
      cpu: 500m
      memory: 256Mi
  web:
    runtime: oci-pod
    image: ghcr.io/example/web:1
    visibility: internal
    triggers:
      - type: http
        route: /web
`
	_ = complexYAML
	// The "web" workload references service? no, but "api" allow_requests_from references web which exists.
	spec, err := ParseStored([]byte(complexYAML))
	if err != nil {
		t.Fatalf("ParseStored() error = %v", err)
	}

	// Act
	encoded, err := EncodeYAML(spec)
	if err != nil {
		t.Fatalf("EncodeYAML() error = %v", err)
	}
	encodedAgain, err := EncodeYAML(spec)
	if err != nil {
		t.Fatalf("EncodeYAML() second error = %v", err)
	}
	reparsed, err := ParseStored(encoded)
	if err != nil {
		t.Fatalf("ParseStored(encoded) error = %v\n%s", err, encoded)
	}

	// Assert
	if !bytes.Equal(encoded, encodedAgain) {
		t.Fatal("EncodeYAML is not deterministic")
	}
	if !reflect.DeepEqual(reparsed, spec) {
		t.Fatalf("round trip mismatch:\nwant=%#v\ngot=%#v", spec, reparsed)
	}
	text := string(encoded)
	if strings.Contains(text, "&id") || strings.Contains(text, "*id") {
		t.Fatalf("encoded YAML contains anchors/aliases:\n%s", text)
	}
	if !strings.Contains(text, "\n  ") {
		t.Fatalf("encoded YAML does not appear to be 2-space indented:\n%s", text)
	}
	if !reflect.DeepEqual(reparsed.Workloads["api"].Egress.Allowed, []string{"10.0.0.0/8", "a.example.com", "z.example.com"}) {
		t.Fatalf("egress allowlist = %#v", reparsed.Workloads["api"].Egress.Allowed)
	}
}

func TestParsePreservesExplicitEmptyDefaultsAsErrors(t *testing.T) {
	tests := []struct {
		name    string
		data    string
		wantSub string
	}{
		{name: "empty env", data: "project:\n  name: app\n  env: \"\"\n", wantSub: "project.env"},
		{name: "empty auth mode", data: "project:\n  name: app\nauth:\n  mode: \"\"\n", wantSub: "auth.mode"},
		{name: "empty tls mode", data: "project:\n  name: app\ngateway:\n  tls:\n    mode: \"\"\n", wantSub: "gateway.tls.mode"},
		{name: "empty db type", data: "project:\n  name: app\ndatabases:\n  main:\n    type: \"\"\n", wantSub: "databases.main.type"},
		{name: "empty visibility", data: "project:\n  name: app\nworkloads:\n  api:\n    runtime: js-isolate\n    artifact: ./a.js\n    visibility: \"\"\n", wantSub: "visibility"},
		{name: "empty volume type", data: "project:\n  name: app\nworkloads:\n  api:\n    runtime: go-pod\n    artifact: ./a.js\n    volumes:\n      data:\n        type: \"\"\n", wantSub: "volumes.data.type"},
		{name: "zero replicas", data: "project:\n  name: app\nworkloads:\n  api:\n    runtime: js-isolate\n    artifact: ./a.js\n    replicas: 0\n", wantSub: "replicas"},
		{name: "zero rps", data: "project:\n  name: app\ngateway:\n  rate_limit:\n    requests_per_second: 0\n", wantSub: "requests_per_second"},
		{name: "zero burst", data: "project:\n  name: app\ngateway:\n  rate_limit:\n    burst: 0\n", wantSub: "burst"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			spec, err := Parse([]byte(tt.data))

			// Assert
			if err == nil {
				t.Fatalf("Parse() = %+v, want error containing %q", spec, tt.wantSub)
			}
			if !strings.Contains(err.Error(), tt.wantSub) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tt.wantSub)
			}
		})
	}

	// Arrange
	spec := Canonicalize(&Spec{Project: ProjectSpec{Name: "app"}})
	spec.Workloads = map[string]WorkloadSpec{
		"api": {
			Runtime:  "js-isolate",
			Artifact: "./a.js",
			Replicas: 0,
		},
	}
	spec.Gateway.RateLimit.RequestsPerSecond = 0
	spec.Gateway.RateLimit.Burst = 0

	// Act
	errs := Validate(spec)

	// Assert
	text := errs.Error()
	for _, want := range []string{"workloads.api.replicas", "gateway.rate_limit.requests_per_second", "gateway.rate_limit.burst"} {
		if !strings.Contains(text, want) {
			t.Fatalf("errors = %q, want substring %q", text, want)
		}
	}
}

func TestParseRejectsUnsupportedM1Features(t *testing.T) {
	longName := strings.Repeat("a", 55)
	tests := []struct {
		name    string
		yaml    string
		wantSub string
	}{
		{
			name:    "pitr true",
			yaml:    "project:\n  name: app\ndatabases:\n  main:\n    pitr: true\n",
			wantSub: "PITR is not supported in M1",
		},
		{
			name:    "non-default extensions",
			yaml:    "project:\n  name: app\ndatabases:\n  main:\n    extensions: [fts5]\n",
			wantSub: "only the default extensions",
		},
		{
			name:    "explicit empty extensions",
			yaml:    "project:\n  name: app\ndatabases:\n  main:\n    extensions: []\n",
			wantSub: "only the default extensions",
		},
		{
			name:    "crdts entry",
			yaml:    "project:\n  name: app\ncrdts:\n  notes: {}\n",
			wantSub: "crdts are not supported in M1",
		},
		{
			name:    "topics entry",
			yaml:    "project:\n  name: app\ntopics:\n  events: {}\n",
			wantSub: "topics are not supported in M1",
		},
		{
			name:    "crdts binding",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: js-isolate\n    artifact: ./a.js\n    bindings:\n      NOTES:\n        resource: crdts.notes\n        access: r\n",
			wantSub: "crdts bindings are not supported in M1",
		},
		{
			name:    "topics binding",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: js-isolate\n    artifact: ./a.js\n    bindings:\n      EVENTS:\n        resource: topics.events\n        access: r\n",
			wantSub: "topics bindings are not supported in M1",
		},
		{
			name:    "cron trigger",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: js-isolate\n    artifact: ./a.js\n    triggers:\n      - type: cron\n        schedule: \"* * * * *\"\n",
			wantSub: "cron triggers are not supported in M1",
		},
		{
			name:    "once trigger",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: js-isolate\n    artifact: ./a.js\n    triggers:\n      - type: once\n",
			wantSub: "once triggers are not supported in M1",
		},
		{
			name:    "queue trigger",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: js-isolate\n    artifact: ./a.js\n    triggers:\n      - type: queue\n        queue: jobs\n",
			wantSub: "queue triggers are not supported in M1",
		},
		{
			name:    "topic trigger",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: js-isolate\n    artifact: ./a.js\n    triggers:\n      - type: topic\n        topic: events\n",
			wantSub: "topic triggers are not supported in M1",
		},
		{
			name:    "crdt trigger",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: js-isolate\n    artifact: ./a.js\n    triggers:\n      - type: crdt\n        crdt: notes\n",
			wantSub: "crdt triggers are not supported in M1",
		},
		{
			name:    "wildcard egress",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: go-pod\n    artifact: ./a.js\n    egress: [\"*.example.com\"]\n",
			wantSub: "wildcard egress entries are not supported in M1",
		},
		{
			name:    "wasm isolate bindings",
			yaml:    "project:\n  name: app\nkv:\n  cache: {}\nworkloads:\n  api:\n    runtime: wasm-isolate\n    artifact: ./a.wasm\n    bindings:\n      CACHE:\n        resource: kv.cache\n        access: r\n",
			wantSub: "bindings are not supported for wasm-isolate in M1",
		},
		{
			name:    "gpu js isolate",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: js-isolate\n    artifact: ./a.js\n    gpu: true\n",
			wantSub: "GPU is not supported in M1",
		},
		{
			name:    "gpu wasm isolate",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: wasm-isolate\n    artifact: ./a.wasm\n    gpu: true\n",
			wantSub: "GPU is not supported in M1",
		},
		{
			name:    "gpu go pod",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: go-pod\n    artifact: ./a\n    gpu: true\n",
			wantSub: "GPU is not supported in M1",
		},
		{
			name:    "gpu js pod",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: js-pod\n    artifact: ./a.js\n    gpu: true\n",
			wantSub: "GPU is not supported in M1",
		},
		{
			name:    "oci runtime",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: oci-pod\n    image: nginx:latest\n",
			wantSub: "oci-pod runtime is not supported in M1",
		},
		{
			name:    "wasm isolate cpu limit",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: wasm-isolate\n    artifact: ./a.wasm\n    resources:\n      cpu: 100m\n",
			wantSub: "CPU limits are not supported for wasm-isolate in M1",
		},
		{
			name:    "isolate egress allow",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: js-isolate\n    artifact: ./a.js\n    egress: allow\n",
			wantSub: "isolate runtimes require egress: deny in M1",
		},
		{
			name:    "isolate egress allowlist",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: wasm-isolate\n    artifact: ./a.wasm\n    egress: [api.example.com]\n",
			wantSub: "isolate runtimes require egress: deny in M1",
		},
		{
			name:    "isolate replicas",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: js-isolate\n    artifact: ./a.js\n    replicas: 2\n",
			wantSub: "isolate runtimes require replicas: 1 in M1",
		},
		{
			name:    "replicas with persistent volume",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: go-pod\n    artifact: ./a\n    replicas: 2\n    volumes:\n      data:\n        type: pvc\n        lifecycle: persistent\n",
			wantSub: "replicas greater than 1 are not allowed with persistent volumes",
		},
		{
			name:    "replicas with default persistent volume",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: go-pod\n    artifact: ./a\n    replicas: 2\n    volumes:\n      data: {}\n",
			wantSub: "replicas greater than 1 are not allowed with persistent volumes",
		},
		{
			name:    "workload name too long",
			yaml:    "project:\n  name: app\nworkloads:\n  " + longName + ":\n    runtime: js-isolate\n    artifact: ./a.js\n",
			wantSub: "at most 54 characters",
		},
		{
			name:    "negative memory",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: go-pod\n    artifact: ./a\n    resources:\n      memory: -1Gi\n",
			wantSub: "must be greater than 0",
		},
		{
			name:    "zero volume size",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: go-pod\n    artifact: ./a\n    volumes:\n      data:\n        size: 0Gi\n",
			wantSub: "must be greater than 0",
		},
		{
			name:    "passkey origin with path",
			yaml:    "project:\n  name: app\nauth:\n  builtin:\n    passkey:\n      enabled: true\n      rp_id: app.example.com\n      rp_name: App\n      origins: [https://app.example.com/login]\n",
			wantSub: "without path, query, or userinfo",
		},
		{
			name:    "passkey origin with query",
			yaml:    "project:\n  name: app\nauth:\n  builtin:\n    passkey:\n      enabled: true\n      rp_id: app.example.com\n      rp_name: App\n      origins: [\"https://app.example.com?x=1\"]\n",
			wantSub: "without path, query, or userinfo",
		},
		{
			name:    "passkey origin with userinfo",
			yaml:    "project:\n  name: app\nauth:\n  builtin:\n    passkey:\n      enabled: true\n      rp_id: app.example.com\n      rp_name: App\n      origins: [\"https://user@app.example.com\"]\n",
			wantSub: "without path, query, or userinfo",
		},
		{
			name:    "passkey invalid rp id",
			yaml:    "project:\n  name: app\nauth:\n  builtin:\n    passkey:\n      enabled: true\n      rp_id: bad_rp\n      rp_name: App\n      origins: [https://app.example.com]\n",
			wantSub: "valid domain name",
		},
		{
			name:    "http route wildcard overlap",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: js-isolate\n    artifact: ./a.js\n    triggers:\n      - type: http\n        route: /api/*\n  web:\n    runtime: js-isolate\n    artifact: ./b.js\n    triggers:\n      - type: http\n        route: /api/users\n",
			wantSub: "overlaps",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			spec, err := Parse([]byte(tt.yaml))

			// Assert
			if err == nil {
				t.Fatalf("Parse() = %+v, want error containing %q", spec, tt.wantSub)
			}
			if !strings.Contains(err.Error(), tt.wantSub) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tt.wantSub)
			}
		})
	}
}

func TestParseAcceptsIsolateEmptyAllowlistAndDisabledRateLimit(t *testing.T) {
	// Arrange
	yamlData := `
project:
  name: app
gateway:
  rate_limit:
    enabled: false
    requests_per_second: 0
    burst: 0
workloads:
  api:
    runtime: js-isolate
    artifact: ./api.js
    egress: []
`
	// Act
	spec, err := Parse([]byte(yamlData))

	// Assert
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	workload := spec.Workloads["api"]
	if workload.Egress.Mode != EgressModeAllowlist || !workload.Egress.IsDeny() {
		t.Fatalf("egress = %+v, want empty allowlist treated as deny", workload.Egress)
	}
}
