package acceptance_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/tai-kun/motherbase/internal/configspec"
)

const cliPullRoundTripConfig = `project:
  name: demo
  env: prod
auth:
  mode: builtin
  builtin:
    password_enabled: true
gateway:
  rate_limit:
    enabled: false
databases:
  main:
    type: sqlite
    extensions: [fts5, sqlite-vec]
    deletion_protection: true
kv:
  cache: {}
buckets:
  assets: {}
workloads:
  hello:
    runtime: js-isolate
    artifact: hello.js
    visibility: public
    triggers:
      - type: http
        route: /hello/*
        methods: [GET]
  pod:
    runtime: go-pod
    artifact: pod.js
    visibility: protected
    replicas: 1
    bindings:
      DB:
        resource: databases.main
        access: rw
      CACHE:
        resource: kv.cache
        access: rw
      ASSETS:
        resource: buckets.assets
        access: rw
      TARGET:
        service: target
        access: invoke
    volumes:
      data:
        type: pvc
        tier: standard
        lifecycle: persistent
      scratch:
        type: pvc
        tier: fast
        lifecycle: ephemeral
    triggers:
      - type: http
        route: /pod/*
        methods: [GET]
  target:
    runtime: js-isolate
    artifact: target.js
    visibility: internal
    triggers:
      - type: http
        route: /target/*
        methods: [POST]
    allow_requests_from:
      - app: pod
        methods: [POST]
        paths: ["/encode/*"]
`

func lookupCLIPullYAML(t *testing.T, value any, path ...any) any {
	t.Helper()
	current := value
	for _, step := range path {
		switch key := step.(type) {
		case string:
			mapping, ok := current.(map[string]any)
			if !ok {
				t.Fatalf("path %v: %q parent is %T, want map", path, key, current)
			}
			next, ok := mapping[key]
			if !ok {
				t.Fatalf("path %v: missing key %q", path, key)
			}
			current = next
		case int:
			items, ok := current.([]any)
			if !ok || key < 0 || key >= len(items) {
				t.Fatalf("path %v: invalid index %d on %T", path, key, current)
			}
			current = items[key]
		default:
			t.Fatalf("path %v: unsupported step %T", path, step)
		}
	}
	return current
}

func assertCLIPullString(t *testing.T, doc any, want string, path ...any) {
	t.Helper()
	got := lookupCLIPullYAML(t, doc, path...)
	if got != want {
		t.Fatalf("path %v = %#v, want %q", path, got, want)
	}
}

func assertCLIPullBool(t *testing.T, doc any, want bool, path ...any) {
	t.Helper()
	got, ok := lookupCLIPullYAML(t, doc, path...).(bool)
	if !ok || got != want {
		t.Fatalf("path %v = %#v, want %v", path, got, want)
	}
}

func assertCLIPullContains(t *testing.T, doc any, want string, path ...any) {
	t.Helper()
	items, ok := lookupCLIPullYAML(t, doc, path...).([]any)
	if !ok {
		t.Fatalf("path %v is not a sequence", path)
	}
	for _, item := range items {
		if item == want {
			return
		}
	}
	t.Fatalf("path %v = %#v, missing %q", path, items, want)
}

func assertCLIPullPresent(t *testing.T, doc any, path ...any) {
	t.Helper()
	_ = lookupCLIPullYAML(t, doc, path...)
}

func assertCLIPullInt(t *testing.T, doc any, want int, path ...any) {
	t.Helper()
	got, ok := lookupCLIPullYAML(t, doc, path...).(int)
	if !ok || got != want {
		t.Fatalf("path %v = %#v, want %d", path, got, want)
	}
}

func assertCLIPullSourcePreserved(t *testing.T, path string, source, pulled any) {
	t.Helper()
	switch sourceVal := source.(type) {
	case map[string]any:
		pulledMap, ok := pulled.(map[string]any)
		if !ok {
			t.Fatalf("%s: source map became %T in pulled document", path, pulled)
		}
		for key, sourceField := range sourceVal {
			pulledField, ok := pulledMap[key]
			if !ok {
				t.Fatalf("%s.%s: field missing from pulled document", path, key)
			}
			assertCLIPullSourcePreserved(t, path+"."+key, sourceField, pulledField)
		}
	case []any:
		pulledSlice, ok := pulled.([]any)
		if !ok {
			t.Fatalf("%s: source sequence became %T in pulled document", path, pulled)
		}
		if len(pulledSlice) != len(sourceVal) {
			t.Fatalf("%s: pulled sequence length = %d, want %d", path, len(pulledSlice), len(sourceVal))
		}
		for index := range sourceVal {
			assertCLIPullSourcePreserved(t, fmt.Sprintf("%s[%d]", path, index), sourceVal[index], pulledSlice[index])
		}
	default:
		if !reflect.DeepEqual(source, pulled) {
			t.Fatalf("%s: pulled value = %#v, want source value %#v", path, pulled, source)
		}
	}
}

func TestAcceptanceCLIPullRoundTrip(t *testing.T) {
	// Arrange
	env := startEnv(t, &envConfig{})
	admin := env.setupAdmin()
	workDir := t.TempDir()
	configDir := filepath.Join(workDir, "point", "to")
	writeTestFile(t, filepath.Join(configDir, "hello.js"),
		"export default { fetch() { return new Response('hello-v1') } }\n")
	writeTestFile(t, filepath.Join(configDir, "pod.js"), "#!/bin/sh\necho pod-v1\n")
	writeTestFile(t, filepath.Join(configDir, "target.js"),
		"export default { fetch() { return new Response('target-v1') } }\n")
	configPath := filepath.Join(configDir, "motherbase.yaml")
	writeTestFile(t, configPath, cliPullRoundTripConfig)

	// Act: push
	code, stdout, stderr := runCLI(t, workDir,
		"--api-url", env.adminBaseURL, "--token", env.adminToken,
		"push", "-f", "point/to/motherbase.yaml", "-m", "v1")
	if code != 0 {
		t.Fatalf("mb push v1: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "revision: 1") {
		t.Fatalf("mb push stdout = %q, want revision: 1", stdout)
	}
	if current := getConfig(t, admin); current.GetRevision() != 1 {
		t.Fatalf("config revision after push = %d, want 1", current.GetRevision())
	}

	// Act: pull
	code, _, stderr = runCLI(t, workDir,
		"--api-url", env.adminBaseURL, "--token", env.adminToken,
		"pull", "-o", "pulled.yaml")
	if code != 0 {
		t.Fatalf("mb pull: code=%d stderr=%q", code, stderr)
	}

	// Assert: literal oracle via generic yaml.v3 decode
	originalYAML, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read original config: %v", err)
	}
	pulledYAML, err := os.ReadFile(filepath.Join(workDir, "pulled.yaml"))
	if err != nil {
		t.Fatalf("read pulled config: %v", err)
	}
	for _, secret := range []string{env.adminToken, env.internalSecret, env.bootstrapToken} {
		if secret != "" && strings.Contains(string(pulledYAML), secret) {
			t.Fatalf("pulled config leaked secret material %q", secret)
		}
	}
	var sourceDoc any
	if err := yaml.Unmarshal(originalYAML, &sourceDoc); err != nil {
		t.Fatalf("yaml.Unmarshal(source) error = %v", err)
	}
	var pulledDoc any
	if err := yaml.Unmarshal(pulledYAML, &pulledDoc); err != nil {
		t.Fatalf("yaml.Unmarshal(pulled) error = %v", err)
	}
	assertCLIPullString(t, pulledDoc, "demo", "project", "name")
	assertCLIPullString(t, pulledDoc, "prod", "project", "env")
	assertCLIPullString(t, pulledDoc, "builtin", "auth", "mode")
	assertCLIPullBool(t, pulledDoc, true, "auth", "builtin", "password_enabled")
	assertCLIPullBool(t, pulledDoc, false, "gateway", "rate_limit", "enabled")
	assertCLIPullString(t, pulledDoc, "sqlite", "databases", "main", "type")
	assertCLIPullBool(t, pulledDoc, true, "databases", "main", "deletion_protection")
	assertCLIPullContains(t, pulledDoc, "fts5", "databases", "main", "extensions")
	assertCLIPullContains(t, pulledDoc, "sqlite-vec", "databases", "main", "extensions")
	assertCLIPullPresent(t, pulledDoc, "kv", "cache")
	assertCLIPullPresent(t, pulledDoc, "buckets", "assets")
	assertCLIPullString(t, pulledDoc, "js-isolate", "workloads", "hello", "runtime")
	assertCLIPullString(t, pulledDoc, "public", "workloads", "hello", "visibility")
	assertCLIPullString(t, pulledDoc, "hello.js", "workloads", "hello", "artifact")
	assertCLIPullString(t, pulledDoc, "http", "workloads", "hello", "triggers", 0, "type")
	assertCLIPullString(t, pulledDoc, "/hello/*", "workloads", "hello", "triggers", 0, "route")
	assertCLIPullContains(t, pulledDoc, "GET", "workloads", "hello", "triggers", 0, "methods")
	assertCLIPullString(t, pulledDoc, "go-pod", "workloads", "pod", "runtime")
	assertCLIPullString(t, pulledDoc, "pod.js", "workloads", "pod", "artifact")
	assertCLIPullString(t, pulledDoc, "protected", "workloads", "pod", "visibility")
	assertCLIPullInt(t, pulledDoc, 1, "workloads", "pod", "replicas")
	assertCLIPullString(t, pulledDoc, "http", "workloads", "pod", "triggers", 0, "type")
	assertCLIPullString(t, pulledDoc, "/pod/*", "workloads", "pod", "triggers", 0, "route")
	assertCLIPullContains(t, pulledDoc, "GET", "workloads", "pod", "triggers", 0, "methods")
	assertCLIPullString(t, pulledDoc, "databases.main", "workloads", "pod", "bindings", "DB", "resource")
	assertCLIPullString(t, pulledDoc, "rw", "workloads", "pod", "bindings", "DB", "access")
	assertCLIPullString(t, pulledDoc, "kv.cache", "workloads", "pod", "bindings", "CACHE", "resource")
	assertCLIPullString(t, pulledDoc, "rw", "workloads", "pod", "bindings", "CACHE", "access")
	assertCLIPullString(t, pulledDoc, "buckets.assets", "workloads", "pod", "bindings", "ASSETS", "resource")
	assertCLIPullString(t, pulledDoc, "rw", "workloads", "pod", "bindings", "ASSETS", "access")
	assertCLIPullString(t, pulledDoc, "target", "workloads", "pod", "bindings", "TARGET", "service")
	assertCLIPullString(t, pulledDoc, "invoke", "workloads", "pod", "bindings", "TARGET", "access")
	assertCLIPullString(t, pulledDoc, "pvc", "workloads", "pod", "volumes", "data", "type")
	assertCLIPullString(t, pulledDoc, "standard", "workloads", "pod", "volumes", "data", "tier")
	assertCLIPullString(t, pulledDoc, "persistent", "workloads", "pod", "volumes", "data", "lifecycle")
	assertCLIPullString(t, pulledDoc, "pvc", "workloads", "pod", "volumes", "scratch", "type")
	assertCLIPullString(t, pulledDoc, "fast", "workloads", "pod", "volumes", "scratch", "tier")
	assertCLIPullString(t, pulledDoc, "ephemeral", "workloads", "pod", "volumes", "scratch", "lifecycle")
	assertCLIPullString(t, pulledDoc, "js-isolate", "workloads", "target", "runtime")
	assertCLIPullString(t, pulledDoc, "internal", "workloads", "target", "visibility")
	assertCLIPullString(t, pulledDoc, "target.js", "workloads", "target", "artifact")
	assertCLIPullString(t, pulledDoc, "http", "workloads", "target", "triggers", 0, "type")
	assertCLIPullString(t, pulledDoc, "/target/*", "workloads", "target", "triggers", 0, "route")
	assertCLIPullContains(t, pulledDoc, "POST", "workloads", "target", "triggers", 0, "methods")
	assertCLIPullString(t, pulledDoc, "pod", "workloads", "target", "allow_requests_from", 0, "app")
	assertCLIPullContains(t, pulledDoc, "POST", "workloads", "target", "allow_requests_from", 0, "methods")
	assertCLIPullContains(t, pulledDoc, "/encode/*", "workloads", "target", "allow_requests_from", 0, "paths")
	assertCLIPullSourcePreserved(t, "document", sourceDoc, pulledDoc)

	// Assert: canonical equality
	originalSpec, err := configspec.Parse(originalYAML)
	if err != nil {
		t.Fatalf("Parse(original) error = %v", err)
	}
	pulledSpec, err := configspec.Parse(pulledYAML)
	if err != nil {
		t.Fatalf("Parse(pulled) error = %v", err)
	}
	originalCanonical, err := configspec.EncodeYAML(originalSpec)
	if err != nil {
		t.Fatalf("EncodeYAML(original) error = %v", err)
	}
	pulledCanonical, err := configspec.EncodeYAML(pulledSpec)
	if err != nil {
		t.Fatalf("EncodeYAML(pulled) error = %v", err)
	}
	if !bytes.Equal(originalCanonical, pulledCanonical) {
		t.Fatalf("pulled config differs semantically from pushed config:\npushed:\n%s\npulled:\n%s", originalCanonical, pulledCanonical)
	}
}
