package protocol

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestPaths(t *testing.T) {
	tests := []struct {
		name string
		want string
		got  string
	}{
		{name: "isolate", want: "/internal/runtime/isolate/app%2Fwith%20space", got: IsolateConfigPath("app/with space")},
		{name: "bootstrap", want: "/internal/runtime/pod/app%2Fwith%20space/bootstrap", got: PodBootstrapPath("app/with space")},
		{name: "refresh", want: "/internal/runtime/pod/app%2Fwith%20space/refresh", got: PodRefreshPath("app/with space")},
		{name: "binding env", want: "MOTHERBASE_BINDING_DB", got: BindingEnvName("DB")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.got != tt.want {
				t.Fatalf("got %q, want %q", tt.got, tt.want)
			}
		})
	}
}

func TestWireHeaderLiterals(t *testing.T) {
	// Arrange
	tests := []struct {
		name string
		got  string
		want string
	}{
		{name: "internal secret", got: InternalSecretHeader, want: "X-MotherBase-Internal-Secret"},
		{name: "workload token", got: WorkloadTokenHeader, want: "X-MotherBase-Workload-Token"},
		{name: "workload", got: WorkloadHeader, want: "X-MotherBase-Workload"},
		{name: "artifact digest", got: ArtifactDigestHeader, want: "X-MotherBase-Artifact-Digest"},
	}

	// Act + Assert
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.got != tt.want {
				t.Fatalf("got %q, want %q", tt.got, tt.want)
			}
		})
	}
}

func TestWireJSONRoundTrip(t *testing.T) {
	// Arrange
	isolate := IsolateRuntimeConfig{
		Workload:            "api-gateway",
		Runtime:             "js-isolate",
		ArtifactDigest:      "sha256:abc",
		ArtifactRelPath:     "artifacts/api.js",
		ArtifactFetchPath:   "/internal/artifacts/api-gateway/sha256:abc",
		ArtifactSizeBytes:   1234,
		Secrets:             map[string]string{"KEY": "value"},
		Env:                 map[string]string{"MODE": "prod"},
		BindingNames:        []string{"DB"},
		GatewayURL:          "http://127.0.0.1:8080",
		CapabilityToken:     "tok",
		CapabilityExpiresAt: "2026-12-20T00:00:00Z",
		TimeoutMs:           1500,
		MaxResponseBytes:    1024,
		MemoryLimitBytes:    65536,
		AllowEgress:         true,
	}
	const wantIsolate = `{"workload":"api-gateway","runtime":"js-isolate","artifact_digest":"sha256:abc","artifact_rel_path":"artifacts/api.js","artifact_fetch_path":"/internal/artifacts/api-gateway/sha256:abc","artifact_size_bytes":1234,"secrets":{"KEY":"value"},"env":{"MODE":"prod"},"binding_names":["DB"],"gateway_url":"http://127.0.0.1:8080","capability_token":"tok","capability_expires_at":"2026-12-20T00:00:00Z","timeout_ms":1500,"max_response_bytes":1024,"memory_limit_bytes":65536,"allow_egress":true}`
	pod := PodBootstrap{
		Workload:            "worker",
		Runtime:             "go-pod",
		ArtifactDigest:      "sha256:def",
		ArtifactRelPath:     "bin/worker",
		ArtifactFetchPath:   "/internal/artifacts/worker/sha256:def",
		ArtifactSizeBytes:   5678,
		Secrets:             map[string]string{"S": "v"},
		BindingNames:        []string{"KV"},
		GatewayURL:          "http://127.0.0.1:8080",
		CapabilityToken:     "ptok",
		CapabilityExpiresAt: "2026-12-20T00:00:00Z",
		RefreshAfterSeconds: 60,
	}
	const wantPod = `{"workload":"worker","runtime":"go-pod","artifact_digest":"sha256:def","artifact_rel_path":"bin/worker","artifact_fetch_path":"/internal/artifacts/worker/sha256:def","artifact_size_bytes":5678,"secrets":{"S":"v"},"binding_names":["KV"],"gateway_url":"http://127.0.0.1:8080","capability_token":"ptok","capability_expires_at":"2026-12-20T00:00:00Z","refresh_after_seconds":60}`
	batch := LogBatch{Workload: "worker", Entries: []LogLine{{Timestamp: "t", Stream: "stdout", Message: "hello"}}}
	const wantBatch = `{"workload":"worker","entries":[{"timestamp":"t","stream":"stdout","message":"hello"}]}`
	refresh := PodRefreshResponse{CapabilityToken: "new", CapabilityExpiresAt: "2026-12-20T01:00:00Z"}
	const wantRefresh = `{"capability_token":"new","capability_expires_at":"2026-12-20T01:00:00Z"}`

	// Act + Assert: struct -> golden bytes
	raw, err := json.Marshal(isolate)
	if err != nil {
		t.Fatalf("marshal isolate: %v", err)
	}
	if string(raw) != wantIsolate {
		t.Fatalf("isolate JSON = %s, want %s", raw, wantIsolate)
	}
	raw, err = json.Marshal(pod)
	if err != nil {
		t.Fatalf("marshal pod: %v", err)
	}
	if string(raw) != wantPod {
		t.Fatalf("pod JSON = %s, want %s", raw, wantPod)
	}
	raw, err = json.Marshal(batch)
	if err != nil {
		t.Fatalf("marshal logs: %v", err)
	}
	if string(raw) != wantBatch {
		t.Fatalf("log batch JSON = %s, want %s", raw, wantBatch)
	}
	raw, err = json.Marshal(refresh)
	if err != nil {
		t.Fatalf("marshal refresh: %v", err)
	}
	if string(raw) != wantRefresh {
		t.Fatalf("refresh JSON = %s, want %s", raw, wantRefresh)
	}

	// Act + Assert: golden bytes -> struct
	var isolateDecoded IsolateRuntimeConfig
	if err := json.Unmarshal([]byte(wantIsolate), &isolateDecoded); err != nil {
		t.Fatalf("unmarshal isolate: %v", err)
	}
	if !reflect.DeepEqual(isolateDecoded, isolate) {
		t.Fatalf("isolate decode mismatch: %+v", isolateDecoded)
	}
	var podDecoded PodBootstrap
	if err := json.Unmarshal([]byte(wantPod), &podDecoded); err != nil {
		t.Fatalf("unmarshal pod: %v", err)
	}
	if !reflect.DeepEqual(podDecoded, pod) {
		t.Fatalf("pod decode mismatch: %+v", podDecoded)
	}
	var batchDecoded LogBatch
	if err := json.Unmarshal([]byte(wantBatch), &batchDecoded); err != nil {
		t.Fatalf("unmarshal logs: %v", err)
	}
	if !reflect.DeepEqual(batchDecoded, batch) {
		t.Fatalf("log batch decode mismatch: %+v", batchDecoded)
	}
	var refreshDecoded PodRefreshResponse
	if err := json.Unmarshal([]byte(wantRefresh), &refreshDecoded); err != nil {
		t.Fatalf("unmarshal refresh: %v", err)
	}
	if refreshDecoded != refresh {
		t.Fatalf("refresh decode mismatch: %+v", refreshDecoded)
	}

	// Act + Assert: omitempty fields are absent when zero.
	zero, err := json.Marshal(IsolateRuntimeConfig{})
	if err != nil {
		t.Fatalf("marshal zero isolate: %v", err)
	}
	if strings.Contains(string(zero), "artifact_fetch_path") || strings.Contains(string(zero), "artifact_size_bytes") {
		t.Fatalf("zero isolate JSON contains omitempty fields: %s", zero)
	}
}
