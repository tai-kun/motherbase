package configspec

import (
	"reflect"
	"strings"
	"testing"
)

func validYAML() string {
	return `
project:
  name: app
databases:
  main: {}
kv:
  cache: {}
buckets:
  assets: {}
workloads:
  web:
    runtime: js-isolate
    artifact: ./web.js
  api:
    runtime: js-isolate
    artifact: ./api.js
`
}

func TestValidateValidSpec(t *testing.T) {
	// Arrange
	spec, err := Parse([]byte(validYAML()))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	// Act
	errs := Validate(spec)

	// Assert
	if len(errs) != 0 {
		t.Fatalf("Validate() = %v, want none", errs)
	}
	if errs.Error() != "" {
		t.Fatalf("empty ValidationErrors.Error() = %q", errs.Error())
	}
}

func TestValidateNilSpec(t *testing.T) {
	// Act
	errs := Validate(nil)

	// Assert
	if len(errs) != 1 || errs[0].Path != "spec" {
		t.Fatalf("Validate(nil) = %+v", errs)
	}
}

func TestValidateErrorFormatting(t *testing.T) {
	// Arrange
	errs := ValidationErrors{
		{Path: "b.path", Message: "second"},
		{Path: "", Message: "no path"},
		{Path: "a.path", Message: "zeta"},
		{Path: "a.path", Message: "alpha"},
	}

	// Act
	got := errs.Error()

	// Assert
	want := "no path\na.path: alpha\na.path: zeta\nb.path: second"
	if got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
}

func TestValidationFamilies(t *testing.T) {
	tests := []struct {
		name    string
		yaml    string
		wantSub string
	}{
		{
			name:    "project name required",
			yaml:    "project:\n  env: prod\n",
			wantSub: "project.name",
		},
		{
			name:    "project env required",
			yaml:    "project:\n  name: app\n  env: \"\"\n",
			wantSub: "project.env",
		},
		{
			name:    "invalid workload name",
			yaml:    validYAML() + "\n  Bad_Name:\n    runtime: js-isolate\n    artifact: ./x.js\n",
			wantSub: "workloads.Bad_Name",
		},
		{
			name:    "invalid database name",
			yaml:    "project:\n  name: app\ndatabases:\n  Bad: {}\n",
			wantSub: "databases.Bad",
		},
		{
			name:    "invalid kv name",
			yaml:    "project:\n  name: app\nkv:\n  1bad: {}\n",
			wantSub: "kv.1bad",
		},
		{
			name:    "invalid bucket name",
			yaml:    "project:\n  name: app\nbuckets:\n  Bad_Bucket: {}\n",
			wantSub: "buckets.Bad_Bucket",
		},
		{
			name:    "invalid crdt name",
			yaml:    "project:\n  name: app\ncrdts:\n  Bad_Crdt: {}\n",
			wantSub: "crdts.Bad_Crdt",
		},
		{
			name:    "invalid topic name",
			yaml:    "project:\n  name: app\ntopics:\n  Bad.Topic: {}\n",
			wantSub: "topics.Bad.Topic",
		},
		{
			name:    "database type invalid",
			yaml:    "project:\n  name: app\ndatabases:\n  main:\n    type: postgres\n",
			wantSub: "databases.main.type",
		},
		{
			name:    "database extension invalid",
			yaml:    "project:\n  name: app\ndatabases:\n  main:\n    extensions: [fts5, bad-ext]\n",
			wantSub: "databases.main.extensions[1]",
		},
		{
			name:    "secret invalid name",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: js-isolate\n    artifact: ./a.js\n    secrets: [lowercase]\n",
			wantSub: "secrets[0]",
		},
		{
			name:    "secret duplicate",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: js-isolate\n    artifact: ./a.js\n    secrets: [SECRET_A, SECRET_A]\n",
			wantSub: "duplicate secret",
		},
		{
			name:    "workload name trailing hyphen",
			yaml:    "project:\n  name: app\nworkloads:\n  api-:\n    runtime: js-isolate\n    artifact: ./a.js\n",
			wantSub: "workloads.api-",
		},
		{
			name:    "reserved artifact-tmp volume name",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: go-pod\n    artifact: ./a.js\n    volumes:\n      artifact-tmp: {}\n",
			wantSub: "volumes.artifact-tmp",
		},
		{
			name:    "reserved motherbase-data volume name",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: go-pod\n    artifact: ./a.js\n    volumes:\n      motherbase-data: {}\n",
			wantSub: "volumes.motherbase-data",
		},
		{
			name:    "reserved PATH secret",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: js-isolate\n    artifact: ./a.js\n    secrets: [PATH]\n",
			wantSub: "secrets[0]",
		},
		{
			name:    "reserved HOME secret",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: js-isolate\n    artifact: ./a.js\n    secrets: [HOME]\n",
			wantSub: "secrets[0]",
		},
		{
			name:    "reserved TMPDIR secret",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: js-isolate\n    artifact: ./a.js\n    secrets: [TMPDIR]\n",
			wantSub: "secrets[0]",
		},
		{
			name:    "reserved PORT secret",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: js-isolate\n    artifact: ./a.js\n    secrets: [PORT]\n",
			wantSub: "secrets[0]",
		},
		{
			name:    "reserved MOTHERBASE prefix secret",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: js-isolate\n    artifact: ./a.js\n    secrets: [MOTHERBASE_CUSTOM]\n",
			wantSub: "secrets[0]",
		},
		{
			name:    "secret previous generation collision",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: js-isolate\n    artifact: ./a.js\n    secrets: [API_KEY, API_KEY_PREVIOUS]\n",
			wantSub: "secrets[1]",
		},
		{
			name:    "secret previous generation collision reverse order",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: js-isolate\n    artifact: ./a.js\n    secrets: [API_KEY_PREVIOUS, API_KEY]\n",
			wantSub: "secrets[1]",
		},
		{
			name:    "runtime required",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    artifact: ./a.js\n",
			wantSub: "workloads.api.runtime",
		},
		{
			name:    "runtime invalid",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: lambda\n    artifact: ./a.js\n",
			wantSub: "workloads.api.runtime",
		},
		{
			name:    "artifact required",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: js-isolate\n",
			wantSub: "workloads.api.artifact",
		},
		{
			name:    "image forbidden",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: js-isolate\n    artifact: ./a.js\n    image: nginx\n",
			wantSub: "workloads.api.image",
		},
		{
			name:    "oci image required",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: oci-pod\n",
			wantSub: "workloads.api.image",
		},
		{
			name:    "oci artifact forbidden",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: oci-pod\n    image: nginx\n    artifact: ./a\n",
			wantSub: "workloads.api.artifact",
		},
		{
			name:    "isolate gpu forbidden",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: wasm-isolate\n    artifact: ./a.wasm\n    gpu: true\n",
			wantSub: "workloads.api.gpu",
		},
		{
			name:    "isolate volumes forbidden",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: js-isolate\n    artifact: ./a.js\n    volumes:\n      data: {}\n",
			wantSub: "workloads.api.volumes",
		},
		{
			name:    "visibility invalid",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: js-isolate\n    artifact: ./a.js\n    visibility: secret\n",
			wantSub: "workloads.api.visibility",
		},
		{
			name:    "replicas zero",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: js-isolate\n    artifact: ./a.js\n    replicas: 0\n",
			wantSub: "workloads.api.replicas",
		},
		{
			name:    "replicas negative",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: js-isolate\n    artifact: ./a.js\n    replicas: -1\n",
			wantSub: "workloads.api.replicas",
		},
		{
			name:    "egress invalid entry space",
			yaml:    validYAML() + "    egress: [\"good.com\", \"bad host\"]\n",
			wantSub: "workloads.api.egress[0]",
		},
		{
			name:    "egress invalid entry empty",
			yaml:    validYAML() + "    egress: [\"\"]\n",
			wantSub: "workloads.api.egress[0]",
		},
		{
			name:    "egress invalid cidr",
			yaml:    validYAML() + "    egress: [\"10.0.0.0/99\"]\n",
			wantSub: "workloads.api.egress[0]",
		},
		{
			name:    "egress invalid scheme",
			yaml:    validYAML() + "    egress: [\"https://example.com\"]\n",
			wantSub: "workloads.api.egress[0]",
		},
		{
			name:    "egress invalid dns label",
			yaml:    validYAML() + "    egress: [\"-bad.example.com\"]\n",
			wantSub: "workloads.api.egress[0]",
		},
		{
			name:    "trigger type required",
			yaml:    validYAML() + "    triggers:\n      - route: /x\n",
			wantSub: "triggers[0].type",
		},
		{
			name:    "trigger type invalid",
			yaml:    validYAML() + "    triggers:\n      - type: crony\n",
			wantSub: "triggers[0].type",
		},
		{
			name:    "http route required",
			yaml:    validYAML() + "    triggers:\n      - type: http\n",
			wantSub: "triggers[0].route",
		},
		{
			name:    "http route slash",
			yaml:    validYAML() + "    triggers:\n      - type: http\n        route: api\n",
			wantSub: "triggers[0].route",
		},
		{
			name:    "http method lowercase",
			yaml:    validYAML() + "    triggers:\n      - type: http\n        route: /api\n        methods: [get]\n",
			wantSub: "triggers[0].methods[0]",
		},
		{
			name:    "http unexpected queue",
			yaml:    validYAML() + "    triggers:\n      - type: http\n        route: /api\n        queue: q\n",
			wantSub: "triggers[0].queue",
		},
		{
			name:    "cron schedule required",
			yaml:    validYAML() + "    triggers:\n      - type: cron\n",
			wantSub: "triggers[0].schedule",
		},
		{
			name:    "cron unexpected route",
			yaml:    validYAML() + "    triggers:\n      - type: cron\n        schedule: \"0 * * * *\"\n        route: /x\n",
			wantSub: "triggers[0].route",
		},
		{
			name:    "once unexpected schedule",
			yaml:    validYAML() + "    triggers:\n      - type: once\n        schedule: \"0 * * * *\"\n",
			wantSub: "triggers[0].schedule",
		},
		{
			name:    "queue required",
			yaml:    validYAML() + "    triggers:\n      - type: queue\n",
			wantSub: "triggers[0].queue",
		},
		{
			name:    "queue unexpected topic",
			yaml:    validYAML() + "    triggers:\n      - type: queue\n        queue: jobs\n        topic: events\n",
			wantSub: "triggers[0].topic",
		},
		{
			name:    "topic required",
			yaml:    validYAML() + "    triggers:\n      - type: topic\n",
			wantSub: "triggers[0].topic",
		},
		{
			name:    "crdt required",
			yaml:    validYAML() + "    triggers:\n      - type: crdt\n",
			wantSub: "triggers[0].crdt",
		},
		{
			name:    "crdt unknown",
			yaml:    validYAML() + "    triggers:\n      - type: crdt\n        crdt: missing\n",
			wantSub: "triggers[0].crdt",
		},
		{
			name:    "crdt unexpected queue",
			yaml:    validYAML() + "    triggers:\n      - type: crdt\n        crdt: notes\n        queue: jobs\n",
			wantSub: "triggers[0].queue",
		},
		{
			name:    "http overlap same route all methods",
			yaml:    validYAML() + "    triggers:\n      - type: http\n        route: /api\n      - type: http\n        route: /api\n",
			wantSub: "overlaps",
		},
		{
			name: "http overlap overlapping methods",
			yaml: `
project:
  name: app
workloads:
  api:
    runtime: js-isolate
    artifact: ./api.js
    triggers:
      - type: http
        route: /api
        methods: [GET, POST]
  other:
    runtime: js-isolate
    artifact: ./other.js
    triggers:
      - type: http
        route: /api
        methods: [POST]
`,
			wantSub: "overlaps",
		},
		{
			name:    "http overlap wildcard methods",
			yaml:    validYAML() + "    triggers:\n      - type: http\n        route: /api\n        methods: [GET, POST]\n      - type: http\n        route: /api\n        methods: [POST]\n",
			wantSub: "overlaps",
		},
		{
			name:    "binding key invalid",
			yaml:    validYAML() + "    bindings:\n      db:\n        resource: databases.main\n        access: r\n",
			wantSub: "bindings.db",
		},
		{
			name:    "binding neither resource nor service",
			yaml:    validYAML() + "    bindings:\n      DB:\n        access: r\n",
			wantSub: "exactly one",
		},
		{
			name:    "binding both resource and service",
			yaml:    validYAML() + "    bindings:\n      DB:\n        resource: databases.main\n        service: web\n        access: r\n",
			wantSub: "exactly one",
		},
		{
			name:    "binding resource malformed",
			yaml:    validYAML() + "    bindings:\n      DB:\n        resource: databases\n        access: r\n",
			wantSub: "bindings.DB.resource",
		},
		{
			name:    "binding resource unknown kind",
			yaml:    validYAML() + "    bindings:\n      DB:\n        resource: redis.main\n        access: r\n",
			wantSub: "resource kind",
		},
		{
			name:    "binding resource unknown database",
			yaml:    validYAML() + "    bindings:\n      DB:\n        resource: databases.missing\n        access: r\n",
			wantSub: "unknown database",
		},
		{
			name:    "binding resource unknown kv",
			yaml:    validYAML() + "    bindings:\n      DB:\n        resource: kv.missing\n        access: r\n",
			wantSub: "unknown key-value",
		},
		{
			name:    "binding resource unknown bucket",
			yaml:    validYAML() + "    bindings:\n      DB:\n        resource: buckets.missing\n        access: r\n",
			wantSub: "unknown bucket",
		},
		{
			name:    "binding resource unknown crdt",
			yaml:    validYAML() + "    bindings:\n      DB:\n        resource: crdts.missing\n        access: r\n",
			wantSub: "unknown CRDT",
		},
		{
			name:    "binding resource unknown topic",
			yaml:    validYAML() + "    bindings:\n      DB:\n        resource: topics.missing\n        access: r\n",
			wantSub: "unknown topic",
		},
		{
			name:    "binding resource wrong access",
			yaml:    validYAML() + "    bindings:\n      DB:\n        resource: databases.main\n        access: invoke\n",
			wantSub: "bindings.DB.access",
		},
		{
			name:    "binding service unknown",
			yaml:    validYAML() + "    bindings:\n      SVC:\n        service: missing\n        access: invoke\n",
			wantSub: "unknown workload",
		},
		{
			name:    "binding service self",
			yaml:    validYAML() + "    bindings:\n      SVC:\n        service: api\n        access: invoke\n",
			wantSub: "cannot bind to itself",
		},
		{
			name:    "binding service wrong access",
			yaml:    validYAML() + "    bindings:\n      SVC:\n        service: web\n        access: r\n",
			wantSub: "bindings.SVC.access",
		},
		{
			name:    "allow requests app unknown",
			yaml:    validYAML() + "    allow_requests_from:\n      - app: missing\n        methods: [GET]\n        paths: [/x]\n",
			wantSub: "unknown workload",
		},
		{
			name:    "allow requests app self",
			yaml:    validYAML() + "    allow_requests_from:\n      - app: api\n        methods: [GET]\n        paths: [/x]\n",
			wantSub: "cannot allow requests from itself",
		},
		{
			name:    "allow requests methods empty",
			yaml:    validYAML() + "    allow_requests_from:\n      - app: web\n        paths: [/x]\n",
			wantSub: "allow_requests_from[0].methods",
		},
		{
			name:    "allow requests method invalid",
			yaml:    validYAML() + "    allow_requests_from:\n      - app: web\n        methods: [get]\n        paths: [/x]\n",
			wantSub: "allow_requests_from[0].methods[0]",
		},
		{
			name:    "allow requests paths empty",
			yaml:    validYAML() + "    allow_requests_from:\n      - app: web\n        methods: [GET]\n",
			wantSub: "allow_requests_from[0].paths",
		},
		{
			name:    "allow requests path slash",
			yaml:    validYAML() + "    allow_requests_from:\n      - app: web\n        methods: [GET]\n        paths: [x]\n",
			wantSub: "allow_requests_from[0].paths[0]",
		},
		{
			name:    "volume name invalid",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: go-pod\n    artifact: ./a.js\n    volumes:\n      Bad_Volume: {}\n",
			wantSub: "volumes.Bad_Volume",
		},
		{
			name:    "volume type invalid",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: go-pod\n    artifact: ./a.js\n    volumes:\n      data:\n        type: emptyDir\n",
			wantSub: "volumes.data.type",
		},
		{
			name:    "volume tier invalid",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: go-pod\n    artifact: ./a.js\n    volumes:\n      data:\n        tier: turbo\n",
			wantSub: "volumes.data.tier",
		},
		{
			name:    "volume lifecycle invalid",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: go-pod\n    artifact: ./a.js\n    volumes:\n      data:\n        lifecycle: forever\n",
			wantSub: "volumes.data.lifecycle",
		},
		{
			name:    "volume size invalid",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: go-pod\n    artifact: ./a.js\n    volumes:\n      data:\n        size: huge\n",
			wantSub: "volumes.data.size",
		},
		{
			name:    "volume size explicit empty",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: go-pod\n    artifact: ./a.js\n    volumes:\n      data:\n        size: \"\"\n",
			wantSub: "volumes.data.size",
		},
		{
			name:    "resources cpu invalid",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: go-pod\n    artifact: ./a.js\n    resources:\n      cpu: lots\n",
			wantSub: "resources.cpu",
		},
		{
			name:    "resources memory invalid",
			yaml:    "project:\n  name: app\nworkloads:\n  api:\n    runtime: go-pod\n    artifact: ./a.js\n    resources:\n      memory: 10XB\n",
			wantSub: "resources.memory",
		},
		{
			name:    "auth mode invalid",
			yaml:    "project:\n  name: app\nauth:\n  mode: magic\n",
			wantSub: "auth.mode",
		},
		{
			name:    "perimeter no providers",
			yaml:    "project:\n  name: app\nauth:\n  mode: perimeter\n",
			wantSub: "auth.perimeter",
		},
		{
			name:    "cloudflare missing audience",
			yaml:    "project:\n  name: app\nauth:\n  mode: perimeter\n  perimeter:\n    cloudflare_access:\n      team_domain: https://team.example.com\n",
			wantSub: "cloudflare_access.audience",
		},
		{
			name:    "cloudflare missing team domain",
			yaml:    "project:\n  name: app\nauth:\n  mode: perimeter\n  perimeter:\n    cloudflare_access:\n      audience: aud\n",
			wantSub: "cloudflare_access.team_domain",
		},
		{
			name:    "tailscale invalid cidr",
			yaml:    "project:\n  name: app\nauth:\n  mode: perimeter\n  perimeter:\n    tailscale:\n      trusted_cidrs: [not-a-cidr]\n",
			wantSub: "trusted_cidrs[0]",
		},
		{
			name:    "trusted proxies invalid",
			yaml:    "project:\n  name: app\nauth:\n  perimeter:\n    trusted_proxies: [bad-proxy]\n",
			wantSub: "trusted_proxies[0]",
		},
		{
			name:    "passkey missing fields",
			yaml:    "project:\n  name: app\nauth:\n  builtin:\n    passkey:\n      enabled: true\n",
			wantSub: "passkey.rp_id",
		},
		{
			name:    "passkey missing origins",
			yaml:    "project:\n  name: app\nauth:\n  builtin:\n    passkey:\n      enabled: true\n      rp_id: app.example.com\n      rp_name: App\n",
			wantSub: "passkey.origins",
		},
		{
			name:    "passkey invalid origin",
			yaml:    "project:\n  name: app\nauth:\n  builtin:\n    passkey:\n      enabled: true\n      rp_id: app.example.com\n      rp_name: App\n      origins: [/relative]\n",
			wantSub: "passkey.origins[0]",
		},
		{
			name:    "passkey non-http origin",
			yaml:    "project:\n  name: app\nauth:\n  builtin:\n    passkey:\n      enabled: true\n      rp_id: app.example.com\n      rp_name: App\n      origins: [ftp://app.example.com]\n",
			wantSub: "passkey.origins[0]",
		},
		{
			name:    "oidc missing fields",
			yaml:    "project:\n  name: app\nauth:\n  builtin:\n    oidc:\n      enabled: true\n",
			wantSub: "oidc.issuer_url",
		},
		{
			name:    "oidc invalid issuer",
			yaml:    "project:\n  name: app\nauth:\n  builtin:\n    oidc:\n      enabled: true\n      issuer_url: /issuer\n      client_id: cid\n      client_secret_ref: SECRET\n      redirect_url: https://app.example.com/auth/oidc/callback\n",
			wantSub: "oidc.issuer_url",
		},
		{
			name:    "oidc invalid redirect",
			yaml:    "project:\n  name: app\nauth:\n  builtin:\n    oidc:\n      enabled: true\n      issuer_url: https://issuer.example.com\n      client_id: cid\n      client_secret_ref: SECRET\n      redirect_url: callback\n",
			wantSub: "oidc.redirect_url",
		},
		{
			name:    "oidc invalid secret ref",
			yaml:    "project:\n  name: app\nauth:\n  builtin:\n    oidc:\n      enabled: true\n      issuer_url: https://issuer.example.com\n      client_id: cid\n      client_secret_ref: lower\n      redirect_url: https://app.example.com/auth/oidc/callback\n",
			wantSub: "oidc.client_secret_ref",
		},
		{
			name:    "oidc invalid allowed email",
			yaml:    "project:\n  name: app\nauth:\n  builtin:\n    oidc:\n      allowed_emails: [not-an-email]\n",
			wantSub: "allowed_emails[0]",
		},
		{
			name:    "tls mode invalid",
			yaml:    "project:\n  name: app\ngateway:\n  tls:\n    mode: bogus\n",
			wantSub: "gateway.tls.mode",
		},
		{
			name:    "tls custom missing files",
			yaml:    "project:\n  name: app\ngateway:\n  tls:\n    mode: custom\n",
			wantSub: "gateway.tls.cert_file",
		},
		{
			name:    "tls custom missing key",
			yaml:    "project:\n  name: app\ngateway:\n  tls:\n    mode: custom\n    cert_file: cert.pem\n",
			wantSub: "gateway.tls.key_file",
		},
		{
			name:    "acme missing email",
			yaml:    "project:\n  name: app\ngateway:\n  tls:\n    mode: acme\n    domains: [app.example.com]\n",
			wantSub: "gateway.tls.email",
		},
		{
			name:    "acme missing domains",
			yaml:    "project:\n  name: app\ngateway:\n  tls:\n    mode: acme\n    email: ops@example.com\n",
			wantSub: "gateway.tls.domains",
		},
		{
			name:    "acme invalid domain",
			yaml:    "project:\n  name: app\ngateway:\n  tls:\n    mode: acme\n    email: ops@example.com\n    domains: [\"bad domain\"]\n",
			wantSub: "gateway.tls.domains[0]",
		},
		{
			name:    "cors credentials wildcard",
			yaml:    "project:\n  name: app\ngateway:\n  cors:\n    allow_credentials: true\n",
			wantSub: "gateway.cors.allowed_origins",
		},
		{
			name:    "rate limit negative rps",
			yaml:    "project:\n  name: app\ngateway:\n  rate_limit:\n    requests_per_second: -1\n",
			wantSub: "gateway.rate_limit.requests_per_second",
		},
		{
			name:    "rate limit negative burst",
			yaml:    "project:\n  name: app\ngateway:\n  rate_limit:\n    burst: -1\n",
			wantSub: "gateway.rate_limit.burst",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			spec, err := Parse([]byte(tt.yaml))

			// Assert
			if err == nil {
				t.Fatalf("Parse() = %+v, want validation error containing %q", spec, tt.wantSub)
			}
			if !strings.Contains(err.Error(), tt.wantSub) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tt.wantSub)
			}
		})
	}
}

func TestValidateAcceptsValidVariants(t *testing.T) {
	// Arrange
	yamlData := `
project:
  name: variants
databases:
  main:
    type: sqlite
    extensions: [fts5, sqlite-vec]
kv:
  cache: {}
buckets:
  assets: {}
auth:
  mode: perimeter
  perimeter:
    cloudflare_access:
      team_domain: https://team.cloudflareaccess.com
      audience: aud
    tailscale:
      trusted_cidrs: [100.64.0.0/10, 100.64.0.5]
      header_trusted_proxies: [127.0.0.1, "::1"]
    trusted_proxies: [10.0.0.0/8, 127.0.0.1, "::1", "fd00::/8"]
  builtin:
    passkey:
      enabled: true
      rp_id: app.example.com
      rp_name: App
      origins: [https://app.example.com, http://localhost:3000]
    oidc:
      enabled: true
      issuer_url: https://issuer.example.com
      client_id: cid
      client_secret_ref: OIDC_CLIENT_SECRET
      redirect_url: https://app.example.com/auth/oidc/callback
      allowed_emails: [user@example.com, admin+tag@sub.example.co.jp]
gateway:
  tls:
    mode: custom
    cert_file: /certs/tls.crt
    key_file: /certs/tls.key
  cors:
    allowed_origins: [https://ui.example.com]
    allow_credentials: true
  rate_limit:
    enabled: true
    requests_per_second: 0.5
    burst: 2
workloads:
  web:
    runtime: js-isolate
    artifact: ./web.js
    egress: deny
  worker:
    runtime: go-pod
    artifact: ./worker
    secrets: [API_KEY_PREVIOUS]
    egress: ["api.example.com", "localhost", "10.0.0.0/8", "192.168.1.1", "::1"]
    triggers:
      - type: http
        route: /api
        methods: [GET]
      - type: http
        route: /api
        methods: [POST]
    bindings:
      DB: {resource: databases.main, access: rw}
      CACHE: {resource: kv.cache, access: r}
      ASSETS: {resource: buckets.assets, access: rw}
      WEB: {service: web, access: invoke}
    allow_requests_from:
      - app: web
        methods: [GET, POST, "*"]
        paths: ["/api/*", "/"]
    volumes:
      fast: {tier: fast, lifecycle: ephemeral, size: 5Gi}
    replicas: 2
    resources:
      cpu: 500m
      memory: 1.5Gi
`
	spec, err := Parse([]byte(yamlData))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	// Act
	errs := Validate(spec)

	// Assert
	if len(errs) != 0 {
		t.Fatalf("Validate() = %v, want none", errs)
	}
}

func TestValidatePasskeyRPID(t *testing.T) {
	base, err := Parse([]byte(validYAML()))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	tests := []struct {
		name    string
		rpID    string
		wantErr string
	}{
		{name: "domain", rpID: "example.com"},
		{name: "subdomain", rpID: "app.example.com"},
		{name: "localhost", rpID: "localhost"},
		{name: "ipv4", rpID: "127.0.0.1", wantErr: "IP address"},
		{name: "ipv6", rpID: "::1", wantErr: "IP address"},
		{name: "bracketed ipv6", rpID: "[::1]", wantErr: "IP address"},
		{name: "invalid domain", rpID: "bad_rp", wantErr: "valid domain name"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			spec := *base
			spec.Auth.Builtin.Passkey = Passkey{
				Enabled: true,
				RPID:    tt.rpID,
				RPName:  "App",
				Origins: []string{"https://app.example.com"},
			}

			// Act
			errs := Validate(&spec)

			// Assert
			if tt.wantErr == "" {
				if len(errs) != 0 {
					t.Fatalf("Validate() = %v, want none", errs)
				}
				return
			}
			if !strings.Contains(errs.Error(), "auth.builtin.passkey.rp_id") ||
				!strings.Contains(errs.Error(), tt.wantErr) {
				t.Fatalf("Validate() = %v, want error containing %q", errs, tt.wantErr)
			}
		})
	}
}

func TestValidateTransitionDeletionProtection(t *testing.T) {
	// Arrange
	protected := &Spec{
		Project: ProjectSpec{Name: "app", Env: "prod"},
		Databases: map[string]DatabaseSpec{
			"main": {Type: "sqlite", DeletionProtection: true},
			"logs": {Type: "sqlite"},
		},
	}
	same := protected.Clone()

	// Act / Assert unchanged
	if errs := ValidateTransition(protected, same, false); len(errs) != 0 {
		t.Fatalf("unchanged transition errors = %v", errs)
	}

	// Act / Assert removal rejected
	removed := protected.Clone()
	delete(removed.Databases, "main")
	errs := ValidateTransition(protected, removed, false)
	if len(errs) != 1 || errs[0].Path != "databases.main" {
		t.Fatalf("remove transition errors = %+v", errs)
	}

	// Act / Assert force bypasses removal
	if errs := ValidateTransition(protected, removed, true); len(errs) != 0 {
		t.Fatalf("force remove transition errors = %v", errs)
	}

	// Act / Assert disabling protection rejected
	disabled := protected.Clone()
	db := disabled.Databases["main"]
	db.DeletionProtection = false
	disabled.Databases["main"] = db
	errs = ValidateTransition(protected, disabled, false)
	if len(errs) != 1 || errs[0].Path != "databases.main.deletion_protection" {
		t.Fatalf("disable transition errors = %+v", errs)
	}
	if errs := ValidateTransition(protected, disabled, true); len(errs) != 0 {
		t.Fatalf("force disable transition errors = %v", errs)
	}

	// Act / Assert unprotected removal allowed
	unprotectedRemoved := protected.Clone()
	delete(unprotectedRemoved.Databases, "logs")
	delete(unprotectedRemoved.Databases, "main")
	if errs := ValidateTransition(&Spec{Databases: map[string]DatabaseSpec{"logs": {Type: "sqlite"}}}, unprotectedRemoved, false); len(errs) != 0 {
		t.Fatalf("unprotected removal errors = %v", errs)
	}

	// Act / Assert nil handling
	if errs := ValidateTransition(nil, disabled, false); len(errs) != 0 {
		t.Fatalf("nil old errors = %v", errs)
	}
	errs = ValidateTransition(protected, nil, false)
	if len(errs) != 1 || errs[0].Path != "databases.main" {
		t.Fatalf("nil new errors = %+v", errs)
	}
	if errs := ValidateTransition(protected, nil, true); len(errs) != 0 {
		t.Fatalf("nil new force errors = %v", errs)
	}
}

func TestValidateTransitionSorted(t *testing.T) {
	// Arrange
	old := &Spec{Databases: map[string]DatabaseSpec{
		"zeta":  {DeletionProtection: true},
		"alpha": {DeletionProtection: true},
	}}

	// Act
	errs := ValidateTransition(old, &Spec{}, false)

	// Assert
	if len(errs) != 2 || errs[0].Path != "databases.alpha" || errs[1].Path != "databases.zeta" {
		t.Fatalf("errors = %+v", errs)
	}
	if !reflect.DeepEqual(old.Databases["alpha"].DeletionProtection, true) {
		t.Fatal("old spec mutated")
	}
}

func TestValidateAuthAndInvokeHardening(t *testing.T) {
	tests := []struct {
		name    string
		auth    string
		work    string
		wantSub string
	}{
		{
			name:    "trusted cidrs ipv4 all addresses",
			auth:    "  perimeter:\n    tailscale:\n      trusted_cidrs: [0.0.0.0/0]\n      header_trusted_proxies: [127.0.0.1]\n",
			wantSub: "trusted_cidrs[0]",
		},
		{
			name:    "trusted cidrs ipv6 all addresses",
			auth:    "  perimeter:\n    tailscale:\n      trusted_cidrs: [\"::/0\"]\n      header_trusted_proxies: [127.0.0.1]\n",
			wantSub: "trusted_cidrs[0]",
		},
		{
			name:    "trusted cidrs bare unspecified v4",
			auth:    "  perimeter:\n    tailscale:\n      trusted_cidrs: [0.0.0.0]\n      header_trusted_proxies: [127.0.0.1]\n",
			wantSub: "trusted_cidrs[0]",
		},
		{
			name:    "trusted proxies bare unspecified v6",
			auth:    "  perimeter:\n    trusted_proxies: [\"::\"]\n",
			wantSub: "trusted_proxies[0]",
		},
		{
			name:    "trusted proxies all addresses",
			auth:    "  perimeter:\n    trusted_proxies: [0.0.0.0/0]\n",
			wantSub: "trusted_proxies[0]",
		},
		{
			name:    "cloudflare team domain http",
			auth:    "  mode: perimeter\n  perimeter:\n    cloudflare_access:\n      team_domain: http://team.example.com\n      audience: aud\n",
			wantSub: "cloudflare_access.team_domain",
		},
		{
			name:    "cloudflare team domain invalid scheme",
			auth:    "  mode: perimeter\n  perimeter:\n    cloudflare_access:\n      team_domain: ftp://team.example.com\n      audience: aud\n",
			wantSub: "cloudflare_access.team_domain",
		},
		{
			name:    "oidc issuer http",
			auth:    "  builtin:\n    oidc:\n      enabled: true\n      issuer_url: http://issuer.example.com\n      client_id: cid\n      client_secret_ref: SECRET\n      redirect_url: https://app.example.com/auth/oidc/callback\n",
			wantSub: "oidc.issuer_url",
		},
		{
			name:    "oidc role mapping invalid role",
			auth:    "  builtin:\n    oidc:\n      role_mappings:\n        - email: user@example.com\n          role: owner\n",
			wantSub: "oidc.role_mappings[0].role",
		},
		{
			name:    "oidc role mapping empty",
			auth:    "  builtin:\n    oidc:\n      role_mappings:\n        - role: viewer\n",
			wantSub: "oidc.role_mappings[0]",
		},
		{
			name:    "oidc role mapping duplicate",
			auth:    "  builtin:\n    oidc:\n      role_mappings:\n        - subject: sub-1\n          role: admin\n        - subject: sub-1\n          role: admin\n",
			wantSub: "oidc.role_mappings[1]",
		},
		{
			name:    "oidc role mapping conflict",
			auth:    "  builtin:\n    oidc:\n      role_mappings:\n        - email: user@example.com\n          role: admin\n        - email: USER@example.com\n          role: viewer\n",
			wantSub: "oidc.role_mappings[1].role",
		},
		{
			name:    "perimeter role mapping invalid role",
			auth:    "  mode: perimeter\n  perimeter:\n    cloudflare_access:\n      team_domain: https://team.example.com\n      audience: aud\n    role_mappings:\n      - login: user@example.com\n        role: root\n",
			wantSub: "perimeter.role_mappings[0].role",
		},
		{
			name:    "perimeter default role invalid",
			auth:    "  mode: perimeter\n  perimeter:\n    cloudflare_access:\n      team_domain: https://team.example.com\n      audience: aud\n    default_role: root\n",
			wantSub: "perimeter.default_role",
		},
		{
			name:    "tailscale missing header trusted proxies",
			auth:    "  mode: perimeter\n  perimeter:\n    tailscale:\n      trusted_cidrs: [100.64.0.0/10]\n",
			wantSub: "header_trusted_proxies",
		},
		{
			name:    "tailscale header trusted proxies cidr",
			auth:    "  mode: perimeter\n  perimeter:\n    tailscale:\n      trusted_cidrs: [100.64.0.0/10]\n      header_trusted_proxies: [127.0.0.0/8]\n",
			wantSub: "header_trusted_proxies[0]",
		},
		{
			name:    "tailscale header trusted proxies wildcard",
			auth:    "  mode: perimeter\n  perimeter:\n    tailscale:\n      trusted_cidrs: [100.64.0.0/10]\n      header_trusted_proxies: [\"*\"]\n",
			wantSub: "header_trusted_proxies[0]",
		},
		{
			name:    "tailscale header trusted proxies unspecified",
			auth:    "  mode: perimeter\n  perimeter:\n    tailscale:\n      trusted_cidrs: [100.64.0.0/10]\n      header_trusted_proxies: [0.0.0.0]\n",
			wantSub: "header_trusted_proxies[0]",
		},
		{
			name:    "allow requests method partial wildcard",
			auth:    "",
			work:    "    allow_requests_from:\n      - app: web\n        methods: [P*ST]\n        paths: [/api/*]\n",
			wantSub: "allow_requests_from[0].methods[0]",
		},
		{
			name:    "allow requests path non-terminal wildcard",
			auth:    "",
			work:    "    allow_requests_from:\n      - app: web\n        methods: [GET]\n        paths: [/api/*/x]\n",
			wantSub: "allow_requests_from[0].paths[0]",
		},
		{
			name:    "allow requests path regex metachar",
			auth:    "",
			work:    "    allow_requests_from:\n      - app: web\n        methods: [GET]\n        paths: [/api/.+]\n",
			wantSub: "allow_requests_from[0].paths[0]",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			yamlData := "project:\n  name: app\n"
			if tt.auth != "" {
				yamlData += "auth:\n" + tt.auth
			}
			yamlData += "workloads:\n  web:\n    runtime: js-isolate\n    artifact: ./web.js\n  api:\n    runtime: js-isolate\n    artifact: ./api.js\n"
			if tt.work != "" {
				yamlData += "  worker:\n    runtime: js-isolate\n    artifact: ./worker.js\n" + tt.work
			}

			// Act
			spec, err := Parse([]byte(yamlData))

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

func TestValidateAcceptsLoopbackHTTPAndRoleMappings(t *testing.T) {
	// Arrange
	yamlData := `
project:
  name: app
auth:
  mode: perimeter
  perimeter:
    cloudflare_access:
      team_domain: http://127.0.0.1:8080
      audience: aud
    tailscale:
      trusted_cidrs: [100.64.0.0/10]
      header_trusted_proxies: [127.0.0.1, "::1"]
    role_mappings:
      - subject: sub-1
        email: user@example.com
        login: user
        role: operator
      - subject: sub-2
        role: viewer
    default_role: viewer
  builtin:
    oidc:
      enabled: true
      issuer_url: http://localhost:9000/issuer
      client_id: cid
      client_secret_ref: OIDC_CLIENT_SECRET
      redirect_url: http://[::1]:8080/auth/oidc/callback
      require_email_verified: false
      role_mappings:
        - email: admin@example.com
          role: admin
workloads:
  web:
    runtime: js-isolate
    artifact: ./web.js
  api:
    runtime: js-isolate
    artifact: ./api.js
    allow_requests_from:
      - app: web
        methods: ["*", "GET", "POST"]
        paths: ["/", "/api/:id", "/api/*"]
`
	// Act
	spec, err := Parse([]byte(yamlData))

	// Assert
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if spec.Auth.Perimeter.DefaultRole != "viewer" || len(spec.Auth.Perimeter.RoleMappings) != 2 {
		t.Fatalf("perimeter auth = %+v", spec.Auth.Perimeter)
	}
	if spec.Auth.Builtin.OIDC.RequireEmailVerified {
		t.Fatal("explicit require_email_verified false was overwritten")
	}
	if len(spec.Auth.Builtin.OIDC.RoleMappings) != 1 {
		t.Fatalf("oidc role mappings = %+v", spec.Auth.Builtin.OIDC.RoleMappings)
	}

	// Act / Assert alternate loopback issuer hosts
	for _, issuer := range []string{"http://127.0.0.1:9000", "http://[::1]:9000"} {
		variant := strings.Replace(yamlData, "http://localhost:9000/issuer", issuer, 1)
		if variant == yamlData {
			t.Fatal("loopback issuer replacement did not apply")
		}
		if parsed, parseErr := Parse([]byte(variant)); parseErr != nil {
			t.Fatalf("Parse(issuer=%s) error = %v", issuer, parseErr)
		} else if parsed.Auth.Builtin.OIDC.IssuerURL != issuer {
			t.Fatalf("issuer_url = %q, want %q", parsed.Auth.Builtin.OIDC.IssuerURL, issuer)
		}
	}
}

func TestValidateTransitionTLSModeChanges(t *testing.T) {
	tests := []struct {
		name    string
		oldMode string
		newMode string
		force   bool
		wantErr bool
	}{
		{name: "off to custom rejected", oldMode: "off", newMode: "custom", wantErr: true},
		{name: "off to acme rejected", oldMode: "off", newMode: "acme", wantErr: true},
		{name: "custom to off rejected", oldMode: "custom", newMode: "off", wantErr: true},
		{name: "custom to acme rejected", oldMode: "custom", newMode: "acme", wantErr: true},
		{name: "acme to off rejected", oldMode: "acme", newMode: "off", wantErr: true},
		{name: "acme to custom rejected", oldMode: "acme", newMode: "custom", wantErr: true},
		{name: "off to off allowed", oldMode: "off", newMode: "off"},
		{name: "custom to custom allowed", oldMode: "custom", newMode: "custom"},
		{name: "acme to acme allowed", oldMode: "acme", newMode: "acme"},
		{name: "empty normalizes to off", oldMode: "", newMode: "off"},
		{name: "same mode allowed with force delete protected", oldMode: "custom", newMode: "custom", force: true},
		{name: "mode change still rejected with force delete protected", oldMode: "acme", newMode: "custom", force: true, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			oldSpec := &Spec{Project: ProjectSpec{Name: "app", Env: "prod"}, Gateway: GatewaySpec{TLS: TLSConfig{Mode: tt.oldMode}}}
			newSpec := oldSpec.Clone()
			newSpec.Gateway.TLS.Mode = tt.newMode

			// Act
			errs := ValidateTransition(oldSpec, newSpec, tt.force)

			// Assert
			if tt.wantErr {
				if len(errs) != 1 || errs[0].Path != "gateway.tls.mode" || !strings.Contains(errs[0].Message, "restart") {
					t.Fatalf("errors = %+v, want gateway.tls.mode restart error", errs)
				}
				return
			}
			if len(errs) != 0 {
				t.Fatalf("errors = %+v, want none", errs)
			}
		})
	}
}

func TestLegacyValidationLoadsReservedNamesAsUnsupported(t *testing.T) {
	// Arrange
	const yamlData = `project:
  name: app
workloads:
  api-:
    runtime: go-pod
    artifact: ./api
    secrets: [PATH, API_KEY, API_KEY_PREVIOUS]
    volumes:
      artifact-tmp: {}
`

	// Act
	spec, err := ParseStored([]byte(yamlData))

	// Assert
	if err != nil {
		t.Fatalf("ParseStored() error = %v", err)
	}
	workload := spec.Workloads["api-"]
	reasons := strings.Join(UnsupportedWorkloadFeatures("api-", &workload), "\n")
	for _, want := range []string{"DNS-1123", "reserved volume", "reserved for the runtime environment", "collides"} {
		if !strings.Contains(reasons, want) {
			t.Fatalf("UnsupportedWorkloadFeatures() = %q, want substring %q", reasons, want)
		}
	}
	if strict, strictErr := Parse([]byte(yamlData)); strictErr == nil {
		t.Fatalf("Parse() = %+v, want strict rejection", strict)
	} else if !strings.Contains(strictErr.Error(), "DNS-1123") {
		t.Fatalf("strict Parse() error = %q, want DNS-1123 rejection", strictErr.Error())
	}
}

func TestValidateTransitionAllowsCustomCertRotation(t *testing.T) {
	// Arrange
	oldSpec := &Spec{Project: ProjectSpec{Name: "app", Env: "prod"}, Gateway: GatewaySpec{TLS: TLSConfig{
		Mode: "custom", CertFile: "/certs/cert.pem", KeyFile: "/certs/key.pem",
	}}}
	newSpec := oldSpec.Clone()
	newSpec.Gateway.TLS.CertFile = "/certs/cert-v2.pem"
	newSpec.Gateway.TLS.KeyFile = "/certs/key-v2.pem"

	// Act
	errs := ValidateTransition(oldSpec, newSpec, false)

	// Assert
	if len(errs) != 0 {
		t.Fatalf("ValidateTransition() = %v, want none for same-mode cert rotation", errs)
	}
}

func TestValidateTransitionRejectsACMESettingChanges(t *testing.T) {
	tests := []struct {
		name     string
		mutate   func(*TLSConfig)
		wantPath string
	}{
		{
			name:     "email change",
			mutate:   func(tls *TLSConfig) { tls.Email = "sec@example.com" },
			wantPath: "gateway.tls.email",
		},
		{
			name:     "domains change",
			mutate:   func(tls *TLSConfig) { tls.Domains = []string{"other.example.com"} },
			wantPath: "gateway.tls.domains",
		},
		{
			name:     "domains order change",
			mutate:   func(tls *TLSConfig) { tls.Domains = []string{"www.example.com", "example.com"} },
			wantPath: "gateway.tls.domains",
		},
		{
			name:     "storage dir change",
			mutate:   func(tls *TLSConfig) { tls.StorageDir = "/custom/acme" },
			wantPath: "gateway.tls.storage_dir",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			oldSpec := &Spec{Project: ProjectSpec{Name: "app", Env: "prod"}, Gateway: GatewaySpec{TLS: TLSConfig{
				Mode:       "acme",
				Email:      "ops@example.com",
				Domains:    []string{"example.com", "www.example.com"},
				StorageDir: "/data/acme",
			}}}
			newSpec := oldSpec.Clone()
			tt.mutate(&newSpec.Gateway.TLS)

			// Act
			errs := ValidateTransition(oldSpec, newSpec, false)

			// Assert
			if len(errs) != 1 || errs[0].Path != tt.wantPath || !strings.Contains(errs[0].Message, "restart") {
				t.Fatalf("errors = %+v, want %s restart error", errs, tt.wantPath)
			}
		})
	}

	t.Run("unchanged acme settings allowed", func(t *testing.T) {
		// Arrange
		oldSpec := &Spec{Project: ProjectSpec{Name: "app", Env: "prod"}, Gateway: GatewaySpec{TLS: TLSConfig{
			Mode:       "acme",
			Email:      "ops@example.com",
			Domains:    []string{"example.com"},
			StorageDir: "/data/acme",
		}}}
		newSpec := oldSpec.Clone()
		newSpec.Gateway.TLS.Domains = []string{"example.com"}

		// Act
		errs := ValidateTransition(oldSpec, newSpec, false)

		// Assert
		if len(errs) != 0 {
			t.Fatalf("ValidateTransition() = %v, want none", errs)
		}
	})
}

func TestValidateOIDCRedirectURL(t *testing.T) {
	build := func(enabled bool, redirectURL string) string {
		enabledValue := "false"
		if enabled {
			enabledValue = "true"
		}
		return "project:\n  name: app\nauth:\n  builtin:\n    oidc:\n      enabled: " + enabledValue +
			"\n      issuer_url: https://issuer.example.com\n      client_id: cid\n      client_secret_ref: OIDC_CLIENT_SECRET\n      redirect_url: " + redirectURL + "\n"
	}
	valid := []string{
		"https://app.example.com/auth/oidc/callback",
		"https://app.example.com:8443/auth/oidc/callback",
		"http://localhost:8080/auth/oidc/callback",
		"http://127.0.0.1:3000/auth/oidc/callback",
		"http://[::1]:8080/auth/oidc/callback",
	}
	for _, redirectURL := range valid {
		t.Run("valid "+redirectURL, func(t *testing.T) {
			// Act
			spec, err := Parse([]byte(build(true, redirectURL)))

			// Assert
			if err != nil {
				t.Fatalf("Parse(%q) error = %v", redirectURL, err)
			}
			if spec.Auth.Builtin.OIDC.RedirectURL != redirectURL {
				t.Fatalf("redirect_url = %q, want %q", spec.Auth.Builtin.OIDC.RedirectURL, redirectURL)
			}
		})
	}
	invalid := []string{
		"auth/oidc/callback",
		"/auth/oidc/callback",
		"https://app.example.com/cb",
		"https://app.example.com/callback",
		"https://app.example.com/auth/oidc/callback/",
		"https://app.example.com/api/auth/oidc/callback",
		"https://app.example.com/auth/oidc/callback/extra",
		"https://app.example.com/auth/oidc/callback?foo=1",
		"https://app.example.com/auth/oidc/callback?",
		"https://app.example.com/auth/oidc/callback#frag",
		"https://user@app.example.com/auth/oidc/callback",
		"ftp://app.example.com/auth/oidc/callback",
		"https:///auth/oidc/callback",
		"http://app.example.com/auth/oidc/callback ok",
	}
	for _, redirectURL := range invalid {
		t.Run("invalid "+redirectURL, func(t *testing.T) {
			// Act
			spec, err := Parse([]byte(build(true, redirectURL)))

			// Assert
			if err == nil {
				t.Fatalf("Parse(%q) = %+v, want error", redirectURL, spec)
			}
			if !strings.Contains(err.Error(), "auth.builtin.oidc.redirect_url") {
				t.Fatalf("error = %q, want auth.builtin.oidc.redirect_url", err.Error())
			}
		})
	}
	t.Run("disabled ignores redirect URL", func(t *testing.T) {
		// Act
		spec, err := Parse([]byte(build(false, "not-a-url")))

		// Assert
		if err != nil {
			t.Fatalf("Parse(disabled) error = %v", err)
		}
		if spec.Auth.Builtin.OIDC.Enabled {
			t.Fatal("OIDC should remain disabled")
		}
	})
}
