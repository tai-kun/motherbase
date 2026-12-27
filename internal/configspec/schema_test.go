package configspec

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func decodeSchema(t *testing.T) map[string]any {
	t.Helper()
	data, err := GenerateSchema()
	if err != nil {
		t.Fatalf("GenerateSchema() error = %v", err)
	}
	var schema map[string]any
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatalf("schema is not valid JSON: %v\n%s", err, data)
	}
	return schema
}

func objectAt(t *testing.T, value any, path ...string) map[string]any {
	t.Helper()
	current, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("value at %v is %T, want object", path, value)
	}
	for _, key := range path {
		next, ok := current[key]
		if !ok {
			t.Fatalf("missing key %q along %v in %#v", key, path, current)
		}
		current, ok = next.(map[string]any)
		if !ok {
			t.Fatalf("value at %q along %v is %T, want object", key, path, next)
		}
	}
	return current
}

func arrayAt(t *testing.T, value any, path ...string) []any {
	t.Helper()
	parent := objectAt(t, value, path[:len(path)-1]...)
	raw, ok := parent[path[len(path)-1]]
	if !ok {
		t.Fatalf("missing array key %q along %v", path[len(path)-1], path)
	}
	arr, ok := raw.([]any)
	if !ok {
		t.Fatalf("value %q along %v is %T, want array", path[len(path)-1], path, raw)
	}
	return arr
}

func containsAny(values []any, want ...string) bool {
	for _, w := range want {
		found := false
		for _, v := range values {
			if s, ok := v.(string); ok && s == w {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func TestGenerateSchemaStructure(t *testing.T) {
	// Act
	schema := decodeSchema(t)

	// Assert
	if schema["$schema"] != "https://json-schema.org/draft/2020-12/schema" {
		t.Fatalf("$schema = %v", schema["$schema"])
	}
	if schema["type"] != "object" {
		t.Fatalf("root type = %v", schema["type"])
	}
	if schema["additionalProperties"] != false {
		t.Fatalf("root additionalProperties = %v, want false", schema["additionalProperties"])
	}
	required := arrayAt(t, schema, "required")
	if !containsAny(required, "project") {
		t.Fatalf("root required = %v, want project", required)
	}

	props := objectAt(t, schema, "properties")
	for _, field := range []string{"project", "auth", "gateway", "databases", "kv", "buckets", "crdts", "topics", "workloads"} {
		section, ok := props[field].(map[string]any)
		if !ok {
			t.Fatalf("properties.%s missing or invalid: %#v", field, props[field])
		}
		if section["type"] != "object" {
			t.Errorf("properties.%s.type = %v, want object", field, section["type"])
		}
		if field == "project" || field == "auth" || field == "gateway" {
			if section["additionalProperties"] != false {
				t.Errorf("properties.%s.additionalProperties = %v, want false", field, section["additionalProperties"])
			}
		} else if _, ok := section["additionalProperties"].(map[string]any); !ok {
			t.Errorf("properties.%s.additionalProperties = %v, want map value schema", field, section["additionalProperties"])
		}
	}

	projectProps := objectAt(t, schema, "properties", "project", "properties")
	if _, ok := projectProps["name"]; !ok {
		t.Error("project.name missing")
	}
	if _, ok := projectProps["env"]; !ok {
		t.Error("project.env missing")
	}
	projectRequired := arrayAt(t, schema, "properties", "project", "required")
	if !containsAny(projectRequired, "name") {
		t.Errorf("project required = %v, want name", projectRequired)
	}

	database := objectAt(t, schema, "properties", "databases", "additionalProperties")
	dbProps := objectAt(t, database, "properties")
	for _, field := range []string{"type", "extensions", "pitr", "deletion_protection"} {
		if _, ok := dbProps[field]; !ok {
			t.Errorf("database.%s missing", field)
		}
	}
	if database["additionalProperties"] != false {
		t.Errorf("database additionalProperties = %v, want false", database["additionalProperties"])
	}
	typeEnum := arrayAt(t, database, "properties", "type", "enum")
	if !containsAny(typeEnum, "sqlite") {
		t.Errorf("database type enum = %v", typeEnum)
	}

	topic := objectAt(t, schema, "properties", "topics", "additionalProperties")
	if _, ok := objectAt(t, topic, "properties")["allow_publish_from"]; !ok {
		t.Error("topic allow_publish_from missing")
	}
	if _, ok := objectAt(t, topic, "properties")["allow_subscribe_from"]; !ok {
		t.Error("topic allow_subscribe_from missing")
	}
	for _, field := range []string{"crdts", "topics"} {
		section := objectAt(t, schema, "properties", field)
		if section["deprecated"] != true {
			t.Errorf("properties.%s.deprecated = %v, want true", field, section["deprecated"])
		}
		if description, _ := section["description"].(string); !strings.Contains(description, "Unsupported in M1") {
			t.Errorf("properties.%s.description = %q, want Unsupported in M1", field, description)
		}
	}
	if dbProps["pitr"].(map[string]any)["deprecated"] != true {
		t.Errorf("database.pitr.deprecated = %v, want true", dbProps["pitr"].(map[string]any)["deprecated"])
	}
	if description, _ := dbProps["pitr"].(map[string]any)["description"].(string); !strings.Contains(description, "Unsupported in M1") {
		t.Errorf("database.pitr.description = %q, want Unsupported in M1", description)
	}
	if description, _ := dbProps["extensions"].(map[string]any)["description"].(string); !strings.Contains(description, "Always enabled") {
		t.Errorf("database.extensions.description = %q, want always enabled note", description)
	}
}

func TestGenerateSchemaWorkloadAndEgress(t *testing.T) {
	// Act
	schema := decodeSchema(t)

	// Assert
	workload := objectAt(t, schema, "properties", "workloads", "additionalProperties")
	if workload["additionalProperties"] != false {
		t.Fatalf("workload additionalProperties = %v, want false", workload["additionalProperties"])
	}
	runtimeEnum := arrayAt(t, workload, "properties", "runtime", "enum")
	if len(runtimeEnum) != 4 {
		t.Errorf("runtime enum = %v, want 4 M1 runtimes", runtimeEnum)
	}
	for _, runtimeName := range []string{"js-isolate", "wasm-isolate", "go-pod", "js-pod"} {
		if !containsAny(runtimeEnum, runtimeName) {
			t.Errorf("runtime enum missing %q: %v", runtimeName, runtimeEnum)
		}
	}
	for _, runtimeName := range runtimeEnum {
		if runtimeName == "oci-pod" {
			t.Errorf("runtime enum must not include oci-pod: %v", runtimeEnum)
		}
	}
	visibilityEnum := arrayAt(t, workload, "properties", "visibility", "enum")
	if !containsAny(visibilityEnum, "public", "protected", "internal") {
		t.Errorf("visibility enum = %v", visibilityEnum)
	}
	trigger := objectAt(t, schema, "properties", "workloads", "additionalProperties", "properties", "triggers", "items")
	triggerEnum := arrayAt(t, trigger, "properties", "type", "enum")
	if len(triggerEnum) != 1 || !containsAny(triggerEnum, "http") {
		t.Errorf("trigger type enum = %v, want only http", triggerEnum)
	}
	binding := objectAt(t, schema, "properties", "workloads", "additionalProperties", "properties", "bindings", "additionalProperties")
	bindingEnum := arrayAt(t, binding, "properties", "access", "enum")
	if !containsAny(bindingEnum, "r", "rw", "invoke") {
		t.Errorf("binding access enum = %v", bindingEnum)
	}
	volume := objectAt(t, schema, "properties", "workloads", "additionalProperties", "properties", "volumes", "additionalProperties")
	if !containsAny(arrayAt(t, volume, "properties", "type", "enum"), "pvc") {
		t.Error("volume type enum missing pvc")
	}
	if !containsAny(arrayAt(t, volume, "properties", "tier", "enum"), "standard", "fast") {
		t.Error("volume tier enum missing values")
	}
	if !containsAny(arrayAt(t, volume, "properties", "lifecycle", "enum"), "persistent", "ephemeral") {
		t.Error("volume lifecycle enum missing values")
	}
	gpu := objectAt(t, workload, "properties", "gpu")
	if gpu["deprecated"] != true {
		t.Errorf("workload.gpu.deprecated = %v, want true", gpu["deprecated"])
	}
	if description, _ := gpu["description"].(string); !strings.Contains(description, "Unsupported in M1") {
		t.Errorf("workload.gpu.description = %q, want Unsupported in M1", description)
	}
	resources := objectAt(t, workload, "properties", "resources", "properties")
	if description, _ := resources["cpu"].(map[string]any)["description"].(string); !strings.Contains(description, "pod runtimes") {
		t.Errorf("resources.cpu.description = %q, want pod-only note", description)
	}

	egress := objectAt(t, schema, "properties", "workloads", "additionalProperties", "properties", "egress")
	oneOf := arrayAt(t, egress, "oneOf")
	if len(oneOf) != 2 {
		t.Fatalf("egress oneOf = %#v, want 2 branches", oneOf)
	}
	scalarBranch, ok := oneOf[0].(map[string]any)
	if !ok || scalarBranch["type"] != "string" {
		t.Fatalf("egress scalar branch = %#v", oneOf[0])
	}
	scalarEnum, ok := scalarBranch["enum"].([]any)
	if !ok || !reflect.DeepEqual(scalarEnum, []any{"deny", "allow"}) {
		t.Fatalf("egress scalar enum = %#v, want [deny allow]", scalarBranch["enum"])
	}
	arrayBranch, ok := oneOf[1].(map[string]any)
	if !ok || arrayBranch["type"] != "array" || objectAt(t, arrayBranch, "items")["type"] != "string" {
		t.Fatalf("egress array branch = %#v", oneOf[1])
	}
}

func TestGenerateSchemaAuthGateway(t *testing.T) {
	// Act
	schema := decodeSchema(t)

	// Assert
	authProps := objectAt(t, schema, "properties", "auth", "properties")
	authModeEnum := arrayAt(t, authProps, "mode", "enum")
	if !containsAny(authModeEnum, "builtin", "perimeter") {
		t.Errorf("auth mode enum = %v", authModeEnum)
	}
	builtinProps := objectAt(t, authProps, "builtin", "properties")
	for _, field := range []string{"password_enabled", "passkey", "oidc"} {
		if _, ok := builtinProps[field]; !ok {
			t.Errorf("auth.builtin.%s missing", field)
		}
	}
	oidcProps := objectAt(t, builtinProps, "oidc", "properties")
	if _, ok := oidcProps["client_secret_ref"]; !ok {
		t.Error("oidc.client_secret_ref missing")
	}

	gatewayProps := objectAt(t, schema, "properties", "gateway", "properties")
	for _, section := range []string{"tls", "cors", "security_headers", "rate_limit"} {
		if _, ok := gatewayProps[section]; !ok {
			t.Errorf("gateway.%s missing", section)
		}
	}
	tlsModeEnum := arrayAt(t, gatewayProps, "tls", "properties", "mode", "enum")
	if !containsAny(tlsModeEnum, "off", "custom", "acme") {
		t.Errorf("tls mode enum = %v", tlsModeEnum)
	}
	corsProps := objectAt(t, gatewayProps, "cors", "properties")
	for _, field := range []string{"allowed_origins", "allowed_methods", "allowed_headers", "allow_credentials", "max_age_seconds"} {
		if _, ok := corsProps[field]; !ok {
			t.Errorf("cors.%s missing", field)
		}
	}
}

func TestGenerateSchemaDeterministic(t *testing.T) {
	// Act
	first, err := GenerateSchema()
	if err != nil {
		t.Fatalf("GenerateSchema() error = %v", err)
	}
	second, err := GenerateSchema()
	if err != nil {
		t.Fatalf("GenerateSchema() second error = %v", err)
	}

	// Assert
	if !bytes.Equal(first, second) {
		t.Fatal("GenerateSchema() is not deterministic")
	}
	if !bytes.HasSuffix(first, []byte("\n")) {
		t.Fatal("schema should end with newline")
	}
}
