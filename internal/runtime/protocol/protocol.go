// Package protocol defines the JSON wire contract between the MotherBase control plane and workload runtimes.
package protocol

import (
	"net/url"
)

const (
	// InternalSecretHeader authenticates control-plane-to-runner requests.
	InternalSecretHeader = "X-MotherBase-Internal-Secret" //nolint:gosec // HTTP header name constant, not a credential.
	// WorkloadTokenHeader authenticates runner-to-control-plane requests for a workload.
	WorkloadTokenHeader = "X-MotherBase-Workload-Token" //nolint:gosec // HTTP header name constant, not a credential.
	// WorkloadHeader identifies the target workload on invocation requests.
	WorkloadHeader = "X-MotherBase-Workload"
	// ArtifactDigestHeader identifies the deployed artifact digest on invocation requests.
	ArtifactDigestHeader = "X-MotherBase-Artifact-Digest"
	// LogsPath is the control-plane endpoint receiving workload log batches.
	LogsPath = "/internal/runtime/logs"
	// PodChildPortEnv is the environment variable that tells a pod workload which TCP port to listen on.
	PodChildPortEnv = "PORT"
)

// IsolateConfigPath returns the control-plane path for fetching an isolate runtime configuration.
func IsolateConfigPath(workload string) string {
	return "/internal/runtime/isolate/" + url.PathEscape(workload)
}

// PodBootstrapPath returns the control-plane path for fetching pod bootstrap configuration.
func PodBootstrapPath(workload string) string {
	return "/internal/runtime/pod/" + url.PathEscape(workload) + "/bootstrap"
}

// PodRefreshPath returns the control-plane path for refreshing a pod capability token.
func PodRefreshPath(workload string) string {
	return "/internal/runtime/pod/" + url.PathEscape(workload) + "/refresh"
}

// IsolateRuntimeConfig is returned by GET IsolateConfigPath (with InternalSecretHeader and optional ?digest= query).
type IsolateRuntimeConfig struct {
	Workload            string            `json:"workload"`
	Runtime             string            `json:"runtime"`
	ArtifactDigest      string            `json:"artifact_digest"`
	ArtifactRelPath     string            `json:"artifact_rel_path"`
	ArtifactFetchPath   string            `json:"artifact_fetch_path,omitempty"`
	ArtifactSizeBytes   int64             `json:"artifact_size_bytes,omitempty"`
	Secrets             map[string]string `json:"secrets"`
	Env                 map[string]string `json:"env"`
	BindingNames        []string          `json:"binding_names"`
	GatewayURL          string            `json:"gateway_url"`
	CapabilityToken     string            `json:"capability_token"`
	CapabilityExpiresAt string            `json:"capability_expires_at"`
	TimeoutMs           int64             `json:"timeout_ms"`
	CPUMs               int64             `json:"cpu_ms,omitempty"`
	MaxResponseBytes    int64             `json:"max_response_bytes"`
	MemoryLimitBytes    int64             `json:"memory_limit_bytes"`
	AllowEgress         bool              `json:"allow_egress"`
}

// PodBootstrap is returned by GET PodBootstrapPath (with WorkloadTokenHeader).
type PodBootstrap struct {
	Workload            string            `json:"workload"`
	Runtime             string            `json:"runtime"`
	ArtifactDigest      string            `json:"artifact_digest"`
	ArtifactRelPath     string            `json:"artifact_rel_path"`
	ArtifactFetchPath   string            `json:"artifact_fetch_path,omitempty"`
	ArtifactSizeBytes   int64             `json:"artifact_size_bytes,omitempty"`
	Secrets             map[string]string `json:"secrets"`
	BindingNames        []string          `json:"binding_names"`
	GatewayURL          string            `json:"gateway_url"`
	CapabilityToken     string            `json:"capability_token"`
	CapabilityExpiresAt string            `json:"capability_expires_at"`
	RefreshAfterSeconds int64             `json:"refresh_after_seconds"`
}

// PodRefreshResponse is returned by POST PodRefreshPath (with WorkloadTokenHeader).
type PodRefreshResponse struct {
	CapabilityToken     string `json:"capability_token"`
	CapabilityExpiresAt string `json:"capability_expires_at"`
}

// LogLine is a single stdout or stderr line emitted by a workload.
type LogLine struct {
	Timestamp string `json:"timestamp"`
	Stream    string `json:"stream"`
	Message   string `json:"message"`
}

// LogBatch is posted to LogsPath (with WorkloadTokenHeader) as a JSON body.
type LogBatch struct {
	Workload string    `json:"workload"`
	Entries  []LogLine `json:"entries"`
}

// BindingEnvName returns the environment variable name exposing a binding, "MOTHERBASE_BINDING_" + name.
//
// Binding URL contract: the local binding proxy base is
// http://127.0.0.1:<port>/bindings/<NAME> (the isolate proxy inserts a nonce segment:
// http://127.0.0.1:<port>/bindings/<nonce>/<NAME>), where <NAME> is the binding name and the
// environment variable is BindingEnvName(name). Applications call
// <bindingURL>/motherbase.v1.SQLiteService/Query (Connect JSON) through the local proxy; the
// proxy strips client authorization and X-MotherBase-* headers, adds
// "Authorization: Bearer <capability token>", and forwards to the configured GatewayURL.
func BindingEnvName(name string) string {
	return "MOTHERBASE_BINDING_" + name
}
