package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"gopkg.in/yaml.v3"

	"github.com/tai-kun/motherbase/gen/go/motherbase/v1"
)

func TestRunSchemaStdoutAndFile(t *testing.T) {
	// Arrange
	var out, errOut bytes.Buffer

	// Act
	code := Run(context.Background(), []string{"schema"}, &out, &errOut)

	// Assert
	if code != 0 {
		t.Fatalf("schema exit code = %d, stderr = %s", code, errOut.String())
	}
	if errOut.Len() != 0 {
		t.Fatalf("schema stderr = %q", errOut.String())
	}
	var doc map[string]any
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatalf("schema is not valid JSON: %v", err)
	}
	properties, ok := doc["properties"].(map[string]any)
	if !ok || properties["project"] == nil {
		t.Fatalf("schema missing project property: %#v", doc["properties"])
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "schema.json")
	var fileOut, fileErr bytes.Buffer
	code = Run(context.Background(), []string{"schema", "-o", path}, &fileOut, &fileErr)
	if code != 0 {
		t.Fatalf("schema -o exit code = %d, stderr = %s", code, fileErr.String())
	}
	written, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read schema file: %v", err)
	}
	if !bytes.Equal(written, out.Bytes()) {
		t.Fatalf("schema file differs from stdout output")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat schema file: %v", err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Fatalf("schema file mode = %o, want 0644", info.Mode().Perm())
	}
	if !strings.Contains(fileOut.String(), path) {
		t.Fatalf("schema -o output = %q, want path", fileOut.String())
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "schema.json" {
		t.Fatalf("unexpected files left in dir: %v", entries)
	}
}

func TestRunDiffPrintsChangesAndExitCode(t *testing.T) {
	// Arrange
	backend := &fakeBackend{
		diffResp: &motherbasev1.DiffConfigResponse{
			Valid: true,
			Changes: []*motherbasev1.ConfigChange{
				{Kind: "add", Path: "workloads.api", Summary: "add workloads.api"},
				{Kind: "change", Path: "workloads.api.visibility", Summary: "workloads.api.visibility: internal -> public"},
				{Kind: "remove", Path: "workloads.old", Summary: "remove workloads.old"},
			},
			Diff: "add workloads.api\nworkloads.api.visibility: internal -> public\n",
		},
	}
	server := newTestServer(t, backend)
	dir := t.TempDir()
	configPath := filepath.Join(dir, "motherbase.yaml")
	raw := []byte("project:\n  name: demo\n  env: dev\n")
	if err := os.WriteFile(configPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}

	// Act
	code, out, errOut := runCLI(t, server, nil, "diff", "-f", configPath, "--exit-code")

	// Assert
	if code != 1 {
		t.Fatalf("diff --exit-code exit code = %d, stderr = %s", code, errOut)
	}
	if errOut != "" {
		t.Fatalf("diff stderr = %q, want empty", errOut)
	}
	for _, want := range []string{
		"+ add workloads.api",
		"~ workloads.api.visibility: internal -> public",
		"- remove workloads.old",
		"workloads.api.visibility: internal -> public",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("diff output missing %q:\n%s", want, out)
		}
	}
	if backend.diffReq.GetYaml() != string(raw) {
		t.Fatalf("DiffConfig yaml = %q, want %q", backend.diffReq.GetYaml(), raw)
	}
	for _, header := range backend.recordedAuthHeaders() {
		if header != "Bearer test-token" {
			t.Fatalf("authorization header = %q", header)
		}
	}
	if len(backend.recordedAuthHeaders()) == 0 {
		t.Fatalf("no request reached server")
	}

	code, out, errOut = runCLI(t, server, nil, "diff", "-f", configPath)
	if code != 0 || errOut != "" || !strings.Contains(out, "workloads.api") {
		t.Fatalf("diff without --exit-code: code=%d out=%q err=%q", code, out, errOut)
	}

	noChangesBackend := &fakeBackend{diffResp: &motherbasev1.DiffConfigResponse{Valid: true}}
	noChangesServer := newTestServer(t, noChangesBackend)
	code, out, errOut = runCLI(t, noChangesServer, nil, "diff", "-f", configPath, "--exit-code")
	if code != 0 || strings.TrimSpace(out) != "no changes" {
		t.Fatalf("diff --exit-code no changes: code=%d out=%q err=%q", code, out, errOut)
	}
	if errOut != "" {
		t.Fatalf("diff --exit-code no changes stderr = %q, want empty", errOut)
	}
}

func TestRunDiffReportsServerValidationErrors(t *testing.T) {
	// Arrange
	backend := &fakeBackend{
		diffResp: &motherbasev1.DiffConfigResponse{
			Valid:  false,
			Errors: []string{"workloads.api.artifact: is required", "project.name: must not be empty"},
		},
	}
	server := newTestServer(t, backend)
	dir := t.TempDir()
	configPath := filepath.Join(dir, "motherbase.yaml")
	if err := os.WriteFile(configPath, []byte("project:\n  name: demo\n  env: dev\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Act
	code, out, errOut := runCLI(t, server, nil, "diff", "-f", configPath)

	// Assert
	if code != 1 {
		t.Fatalf("diff invalid exit code = %d", code)
	}
	if out != "" {
		t.Fatalf("diff invalid stdout = %q, want empty", out)
	}
	if !strings.Contains(errOut, "error: workloads.api.artifact: is required") ||
		!strings.Contains(errOut, "error: project.name: must not be empty") {
		t.Fatalf("diff invalid stderr = %q", errOut)
	}
}

func TestRunPushUploadsArtifactsThenPushes(t *testing.T) {
	// Arrange
	backend := &fakeBackend{
		uploads: map[string]string{
			"api":  "sha256:api-digest",
			"calc": "sha256:calc-digest",
		},
		pushResp: &motherbasev1.PushConfigResponse{
			Config:  &motherbasev1.ConfigRevision{Revision: 7},
			Changed: true,
			Changes: []*motherbasev1.ConfigChange{
				{Kind: "change", Path: "workloads.api.visibility", Summary: "workloads.api.visibility: internal -> public"},
			},
			Diff: "~ workloads.api.visibility: internal -> public\n",
		},
	}
	server := newTestServer(t, backend)
	dir := t.TempDir()
	configPath := filepath.Join(dir, "motherbase.yaml")
	raw := testConfigYAML()
	if err := os.WriteFile(configPath, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "api.js"), []byte("console.log('api')"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "calc.wasm"), []byte{0x00, 0x61, 0x73, 0x6d}, 0o644); err != nil {
		t.Fatal(err)
	}

	// Act
	code, out, errOut := runCLI(t, server, nil, "push", "-f", configPath, "-m", "initial", "--base-revision", "3", "--force")

	// Assert
	if code != 0 {
		t.Fatalf("push exit code = %d, stderr = %s", code, errOut)
	}
	if got := backend.recordedMethods(); len(got) != 3 || got[0] != "UploadArtifact" || got[1] != "UploadArtifact" || got[2] != "PushConfig" {
		t.Fatalf("call order = %v", got)
	}
	if len(backend.uploadReq) != 2 {
		t.Fatalf("upload requests = %#v", backend.uploadReq)
	}
	if backend.uploadReq[0].GetWorkload() != "api" || backend.uploadReq[0].GetFilename() != "api.js" ||
		backend.uploadReq[0].GetMediaType() != "text/javascript" || string(backend.uploadReq[0].GetContent()) != "console.log('api')" {
		t.Fatalf("api upload = %#v", backend.uploadReq[0])
	}
	if backend.uploadReq[1].GetWorkload() != "calc" || backend.uploadReq[1].GetFilename() != "calc.wasm" ||
		backend.uploadReq[1].GetMediaType() != "application/wasm" || !bytes.Equal(backend.uploadReq[1].GetContent(), []byte{0x00, 0x61, 0x73, 0x6d}) {
		t.Fatalf("calc upload = %#v", backend.uploadReq[1])
	}
	if backend.pushReq.GetYaml() != raw {
		t.Fatalf("PushConfig yaml = %q, want raw config", backend.pushReq.GetYaml())
	}
	if backend.pushReq.GetMessage() != "initial" || backend.pushReq.GetBaseRevision() != 3 || !backend.pushReq.GetForce() ||
		backend.pushReq.GetForceDeleteProtected() {
		t.Fatalf("PushConfig request = %#v", backend.pushReq)
	}
	assertDigests := map[string]string{"api": "sha256:api-digest", "calc": "sha256:calc-digest"}
	if len(backend.pushReq.GetArtifactDigests()) != len(assertDigests) {
		t.Fatalf("artifact digests = %v", backend.pushReq.GetArtifactDigests())
	}
	for workload, digest := range assertDigests {
		if backend.pushReq.GetArtifactDigests()[workload] != digest {
			t.Fatalf("digest for %s = %q, want %q", workload, backend.pushReq.GetArtifactDigests()[workload], digest)
		}
	}
	if !strings.Contains(out, "revision: 7") || !strings.Contains(out, "changed: true") ||
		!strings.Contains(out, "~ workloads.api.visibility: internal -> public") {
		t.Fatalf("push stdout = %q", out)
	}
	if !strings.Contains(errOut, "uploaded artifact api") || !strings.Contains(errOut, "uploaded artifact calc") {
		t.Fatalf("push stderr = %q", errOut)
	}
}

func TestRunPushNoArtifactsAndDryRun(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "motherbase.yaml")
	raw := testConfigYAML()
	if err := os.WriteFile(configPath, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Run("no artifacts skips missing files", func(t *testing.T) {
		backend := &fakeBackend{
			pushResp: &motherbasev1.PushConfigResponse{
				Config:  &motherbasev1.ConfigRevision{Revision: 2},
				Changed: false,
			},
		}
		server := newTestServer(t, backend)

		code, out, errOut := runCLI(t, server, nil, "push", "-f", configPath, "--no-artifacts")

		if code != 0 {
			t.Fatalf("push --no-artifacts exit = %d, stderr = %s", code, errOut)
		}
		if got := backend.recordedMethods(); len(got) != 1 || got[0] != "PushConfig" {
			t.Fatalf("methods = %v", got)
		}
		if len(backend.pushReq.GetArtifactDigests()) != 0 || backend.pushReq.GetYaml() != raw {
			t.Fatalf("PushConfig request = %#v", backend.pushReq)
		}
		if backend.pushReq.GetForce() || backend.pushReq.GetForceDeleteProtected() {
			t.Fatalf("PushConfig force flags = %+v", backend.pushReq)
		}
		if !strings.Contains(out, "revision: 2") || !strings.Contains(out, "changed: false") {
			t.Fatalf("push stdout = %q", out)
		}
	})

	t.Run("force delete protected is wired separately", func(t *testing.T) {
		backend := &fakeBackend{
			pushResp: &motherbasev1.PushConfigResponse{
				Config:  &motherbasev1.ConfigRevision{Revision: 3},
				Changed: true,
			},
		}
		server := newTestServer(t, backend)

		code, _, errOut := runCLI(t, server, nil, "push", "-f", configPath, "--no-artifacts", "--force-delete-protected")

		if code != 0 {
			t.Fatalf("push --force-delete-protected exit = %d, stderr = %s", code, errOut)
		}
		if !backend.pushReq.GetForceDeleteProtected() || backend.pushReq.GetForce() {
			t.Fatalf("PushConfig force flags = %+v", backend.pushReq)
		}
	})

	t.Run("dry run calls diff only", func(t *testing.T) {
		backend := &fakeBackend{
			diffResp: &motherbasev1.DiffConfigResponse{
				Valid: true,
				Changes: []*motherbasev1.ConfigChange{
					{Kind: "added", Path: "workloads.api", Summary: "workloads.api"},
				},
				Diff: "+ workloads.api\n",
			},
		}
		server := newTestServer(t, backend)

		code, out, errOut := runCLI(t, server, nil, "push", "--file", configPath, "--dry-run")

		if code != 0 {
			t.Fatalf("push --dry-run exit = %d, stderr = %s", code, errOut)
		}
		if got := backend.recordedMethods(); len(got) != 1 || got[0] != "DiffConfig" {
			t.Fatalf("methods = %v", got)
		}
		if backend.diffReq.GetYaml() != raw {
			t.Fatalf("DiffConfig yaml = %q", backend.diffReq.GetYaml())
		}
		if !strings.Contains(out, "+ workloads.api") {
			t.Fatalf("dry-run stdout = %q", out)
		}
	})

	t.Run("dry run invalid returns one", func(t *testing.T) {
		backend := &fakeBackend{
			diffResp: &motherbasev1.DiffConfigResponse{Valid: false, Errors: []string{"project.name: must not be empty"}},
		}
		server := newTestServer(t, backend)

		code, out, errOut := runCLI(t, server, nil, "push", "-f", configPath, "--dry-run")

		if code != 1 || out != "" || !strings.Contains(errOut, "error: project.name: must not be empty") {
			t.Fatalf("dry-run invalid: code=%d out=%q err=%q", code, out, errOut)
		}
		if got := backend.recordedMethods(); len(got) != 1 || got[0] != "DiffConfig" {
			t.Fatalf("methods = %v", got)
		}
	})
}

func TestRunPushValidationAndMissingArtifactFailBeforeUpload(t *testing.T) {
	dir := t.TempDir()
	t.Run("local validation error", func(t *testing.T) {
		backend := &fakeBackend{}
		server := newTestServer(t, backend)
		configPath := filepath.Join(dir, "invalid.yaml")
		if err := os.WriteFile(configPath, []byte("project:\n  name: \"\"\n  env: dev\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		code, out, errOut := runCLI(t, server, nil, "push", "-f", configPath)

		if code != 1 {
			t.Fatalf("invalid push exit = %d", code)
		}
		if out != "" {
			t.Fatalf("invalid push stdout = %q", out)
		}
		if !strings.Contains(errOut, "project.name") {
			t.Fatalf("invalid push stderr = %q, want validation path", errOut)
		}
		if got := backend.recordedMethods(); len(got) != 0 {
			t.Fatalf("server should not be called: %v", got)
		}
	})

	t.Run("missing artifact", func(t *testing.T) {
		backend := &fakeBackend{}
		server := newTestServer(t, backend)
		configPath := filepath.Join(dir, "missing.yaml")
		if err := os.WriteFile(configPath, []byte(testConfigYAML()), 0o644); err != nil {
			t.Fatal(err)
		}

		code, out, errOut := runCLI(t, server, nil, "push", "-f", configPath)

		if code != 1 || out != "" {
			t.Fatalf("missing artifact: code=%d out=%q", code, out)
		}
		if !strings.Contains(errOut, "read artifact for workload") || !strings.Contains(errOut, "api") {
			t.Fatalf("missing artifact stderr = %q", errOut)
		}
		if got := backend.recordedMethods(); len(got) != 0 {
			t.Fatalf("server should not be called before reading artifacts: %v", got)
		}
	})
}

func TestRunPullWritesAtomicallyAndStdout(t *testing.T) {
	// Arrange
	backend := &fakeBackend{
		getResp: &motherbasev1.GetConfigResponse{
			Config: &motherbasev1.ConfigRevision{Revision: 4, Yaml: "project:\n  name: demo\n  env: dev"},
		},
	}
	server := newTestServer(t, backend)
	dir := t.TempDir()
	outputPath := filepath.Join(dir, "out.yaml")
	if err := os.WriteFile(outputPath, []byte("old content"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Act
	code, out, errOut := runCLI(t, server, nil, "pull", "-o", outputPath)

	// Assert
	if code != 0 || out != "" {
		t.Fatalf("pull: code=%d out=%q err=%q", code, out, errOut)
	}
	written, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(written) != "project:\n  name: demo\n  env: dev\n" {
		t.Fatalf("pull file = %q", written)
	}
	info, err := os.Stat(outputPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Fatalf("pull file mode = %o, want 0644", info.Mode().Perm())
	}
	if !strings.Contains(errOut, outputPath) {
		t.Fatalf("pull stderr = %q, want path", errOut)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "out.yaml" {
		t.Fatalf("temp files left behind: %v", entries)
	}

	// Act
	stdoutPath := filepath.Join(dir, "ignored.yaml")
	code, out, errOut = runCLI(t, server, nil, "pull", "--stdout", "-o", stdoutPath)

	// Assert
	if code != 0 || errOut != "" {
		t.Fatalf("pull --stdout: code=%d err=%q", code, errOut)
	}
	if out != "project:\n  name: demo\n  env: dev\n" {
		t.Fatalf("pull --stdout output = %q", out)
	}
	if _, err := os.Stat(stdoutPath); !os.IsNotExist(err) {
		t.Fatalf("pull --stdout should not write file: %v", err)
	}
}

func TestRunStatusTableAndJSON(t *testing.T) {
	// Arrange
	digest := "sha256:" + strings.Repeat("a", 64)
	backend := &fakeBackend{
		listWorkloadsResp: &motherbasev1.ListWorkloadsResponse{
			Workloads: []*motherbasev1.WorkloadStatus{
				{
					Name:             "api",
					Runtime:          "js-isolate",
					Visibility:       "public",
					Status:           "deployed",
					ActiveGeneration: 3,
					ActiveDigest:     digest,
					Endpoint:         "https://api.example.com",
					Message:          "ready",
				},
				{
					Name:    "worker",
					Runtime: "go-pod",
					Status:  "pending",
					Message: "starting",
				},
			},
		},
	}
	server := newTestServer(t, backend)

	// Act
	code, out, errOut := runCLI(t, server, nil, "status")

	// Assert
	if code != 0 || errOut != "" {
		t.Fatalf("status: code=%d err=%q", code, errOut)
	}
	for _, want := range []string{"NAME", "RUNTIME", "VISIBILITY", "STATUS", "GENERATION", "DIGEST", "ENDPOINT", "MESSAGE", "api", "js-isolate", "deployed", "3", strings.Repeat("a", 12), "https://api.example.com", "worker", "pending"} {
		if !strings.Contains(out, want) {
			t.Fatalf("status output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, digest) {
		t.Fatalf("status output should shorten digest:\n%s", out)
	}

	// Act
	code, out, errOut = runCLI(t, server, nil, "status", "--json")

	// Assert
	if code != 0 || errOut != "" {
		t.Fatalf("status --json: code=%d err=%q", code, errOut)
	}
	var parsed struct {
		Workloads []map[string]any `json:"workloads"`
	}
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("status JSON invalid: %v\n%s", err, out)
	}
	if len(parsed.Workloads) != 2 || parsed.Workloads[0]["name"] != "api" || parsed.Workloads[0]["active_generation"] != float64(3) {
		t.Fatalf("status JSON workloads = %#v", parsed.Workloads)
	}
}

func TestRunArtifactsListAndRollback(t *testing.T) {
	// Arrange
	backend := &fakeBackend{
		listArtifactsResp: &motherbasev1.ListArtifactsResponse{
			Artifacts: []*motherbasev1.Artifact{
				{Workload: "api", Digest: "sha256:abcdef0123456789", Generation: 2, Filename: "api.js", SizeBytes: 123, CreatedAt: "2026-01-02T03:04:05Z", Active: true},
			},
		},
		rollbackResp: &motherbasev1.RollbackWorkloadResponse{
			Workload: &motherbasev1.WorkloadStatus{
				Name:             "api",
				ActiveGeneration: 2,
				ActiveDigest:     "sha256:abcdef0123456789",
				Status:           "deployed",
				Message:          "rolled back",
			},
		},
	}
	server := newTestServer(t, backend)

	// Act
	code, out, errOut := runCLI(t, server, nil, "artifacts", "list", "api")

	// Assert
	if code != 0 || errOut != "" {
		t.Fatalf("artifacts list: code=%d err=%q", code, errOut)
	}
	for _, want := range []string{"GENERATION", "DIGEST", "FILENAME", "SIZE", "CREATED", "ACTIVE", "sha256:abcdef0123456789", "api.js", "123", "2026-01-02T03:04:05Z", "true"} {
		if !strings.Contains(out, want) {
			t.Fatalf("artifacts list output missing %q:\n%s", want, out)
		}
	}

	// Act
	code, out, errOut = runCLI(t, server, nil, "rollback", "api", "--generation", "2")

	// Assert
	if code != 0 || errOut != "" {
		t.Fatalf("rollback: code=%d err=%q", code, errOut)
	}
	if backend.rollbackReq.GetName() != "api" || backend.rollbackReq.GetGeneration() != 2 {
		t.Fatalf("rollback request = %#v", backend.rollbackReq)
	}
	for _, want := range []string{"workload: api", "generation: 2", "digest: sha256:abcdef0123456789", "status: deployed", "message: rolled back"} {
		if !strings.Contains(out, want) {
			t.Fatalf("rollback output missing %q:\n%s", want, out)
		}
	}
}

func TestRunSecretSetNeverPrintsValue(t *testing.T) {
	// Arrange
	backend := &fakeBackend{
		setSecretResp: &motherbasev1.SetSecretResponse{
			Secret: &motherbasev1.SecretMetadata{
				Name:            "JWT_KEY",
				Generation:      2,
				ActiveVersion:   2,
				PreviousVersion: 1,
				UpdatedAt:       "2026-01-02T03:04:05Z",
			},
		},
	}
	server := newTestServer(t, backend)
	const secretValue = "super-secret-value-123"

	// Act
	code, out, errOut := runCLI(t, server, nil, "secret", "set", "JWT_KEY", "--value", secretValue)

	// Assert
	if code != 0 {
		t.Fatalf("secret set exit = %d, stderr = %s", code, errOut)
	}
	if backend.setSecretReq.GetName() != "JWT_KEY" || backend.setSecretReq.GetValue() != secretValue {
		t.Fatalf("set secret request = %#v", backend.setSecretReq)
	}
	if strings.Contains(out, secretValue) || strings.Contains(errOut, secretValue) {
		t.Fatalf("secret value leaked: out=%q err=%q", out, errOut)
	}
	for _, want := range []string{"name: JWT_KEY", "generation: 2", "active_version: 2", "previous_version: 1", "updated_at: 2026-01-02T03:04:05Z"} {
		if !strings.Contains(out, want) {
			t.Fatalf("secret set output missing %q:\n%s", want, out)
		}
	}
}

func TestRunSecretSetStdinAndValidation(t *testing.T) {
	// Arrange
	backend := &fakeBackend{}
	server := newTestServer(t, backend)

	// Act
	code, out, errOut := runCLI(t, server, strings.NewReader("stdin-secret\n"), "secret", "set", "STDIN_KEY", "--stdin")

	// Assert
	if code != 0 {
		t.Fatalf("secret set --stdin exit = %d, stderr = %s", code, errOut)
	}
	if backend.setSecretReq.GetValue() != "stdin-secret\n" {
		t.Fatalf("stdin secret value = %q", backend.setSecretReq.GetValue())
	}
	if strings.Contains(out, "stdin-secret") || strings.Contains(errOut, "stdin-secret") {
		t.Fatalf("stdin secret leaked: out=%q err=%q", out, errOut)
	}

	backend2 := &fakeBackend{}
	server2 := newTestServer(t, backend2)
	code, _, errOut = runCLI(t, server2, nil, "secret", "set", "X")
	if code != 1 || !strings.Contains(errOut, "--value") || !strings.Contains(errOut, "--stdin") {
		t.Fatalf("secret set without value: code=%d err=%q", code, errOut)
	}
	code, _, errOut = runCLI(t, server2, strings.NewReader("v"), "secret", "set", "X", "--value", "v", "--stdin")
	if code != 1 || !strings.Contains(errOut, "not both") {
		t.Fatalf("secret set both: code=%d err=%q", code, errOut)
	}
	if len(backend2.recordedMethods()) != 0 {
		t.Fatalf("no RPC expected on validation error: %v", backend2.recordedMethods())
	}
}

func TestRunSecretListAndRemove(t *testing.T) {
	// Arrange
	backend := &fakeBackend{
		listSecretsResp: &motherbasev1.ListSecretsResponse{
			Secrets: []*motherbasev1.SecretMetadata{
				{Name: "A", ActiveVersion: 2, PreviousVersion: 1, UpdatedAt: "2026-01-01T00:00:00Z"},
				{Name: "B", ActiveVersion: 1},
			},
		},
	}
	server := newTestServer(t, backend)

	// Act
	code, out, errOut := runCLI(t, server, nil, "secret", "list")

	// Assert
	if code != 0 || errOut != "" {
		t.Fatalf("secret list: code=%d err=%q", code, errOut)
	}
	for _, want := range []string{"NAME", "ACTIVE", "PREVIOUS", "UPDATED", "A", "2", "1", "2026-01-01T00:00:00Z", "B"} {
		if !strings.Contains(out, want) {
			t.Fatalf("secret list output missing %q:\n%s", want, out)
		}
	}

	// Act
	code, out, errOut = runCLI(t, server, nil, "secret", "remove", "A")

	// Assert
	if code != 0 || errOut != "" {
		t.Fatalf("secret remove: code=%d err=%q", code, errOut)
	}
	if backend.deleteSecretReq.GetName() != "A" || !strings.Contains(out, "A") {
		t.Fatalf("secret remove request=%#v out=%q", backend.deleteSecretReq, out)
	}
}

func TestRunTokenCommands(t *testing.T) {
	// Arrange
	const secret = "mb_secret_abc123"
	backend := &fakeBackend{
		createTokenResp: &motherbasev1.CreateAPITokenResponse{
			Token: &motherbasev1.APIToken{
				Id:     "tok-9",
				Name:   "ci",
				Role:   motherbasev1.Role_ROLE_ADMIN,
				Prefix: "mb_abc",
			},
			Secret: secret,
		},
		listTokensResp: &motherbasev1.ListAPITokensResponse{
			Tokens: []*motherbasev1.APIToken{
				{Id: "tok-9", Name: "ci", Role: motherbasev1.Role_ROLE_ADMIN, Prefix: "mb_abc", CreatedAt: "2026-01-01T00:00:00Z"},
			},
		},
	}
	server := newTestServer(t, backend)

	// Act
	code, out, errOut := runCLI(t, server, nil, "token", "create", "ci", "--role", "admin")

	// Assert
	if code != 0 {
		t.Fatalf("token create exit = %d, stderr = %s", code, errOut)
	}
	if backend.createTokenReq.GetName() != "ci" || backend.createTokenReq.GetRole() != motherbasev1.Role_ROLE_ADMIN {
		t.Fatalf("create token request = %#v", backend.createTokenReq)
	}
	for _, want := range []string{"id: tok-9", "name: ci", "role: admin", "token: " + secret} {
		if !strings.Contains(out, want) {
			t.Fatalf("token create output missing %q:\n%s", want, out)
		}
	}
	if !strings.Contains(errOut, "warning:") || !strings.Contains(errOut, "only once") {
		t.Fatalf("token create warning = %q", errOut)
	}
	if strings.Contains(errOut, secret) {
		t.Fatalf("token secret leaked to stderr: %q", errOut)
	}

	// Act
	code, out, errOut = runCLI(t, server, nil, "token", "create", "ops")

	// Assert
	if code != 0 || roleLabel(backend.createTokenReq.GetRole()) != "viewer" {
		t.Fatalf("default role: code=%d role=%v err=%q out=%q", code, backend.createTokenReq.GetRole(), errOut, out)
	}

	// Act
	code, out, errOut = runCLI(t, server, nil, "token", "list")

	// Assert
	if code != 0 || errOut != "" {
		t.Fatalf("token list: code=%d err=%q", code, errOut)
	}
	for _, want := range []string{"ID", "NAME", "ROLE", "PREFIX", "CREATED", "tok-9", "ci", "admin", "mb_abc"} {
		if !strings.Contains(out, want) {
			t.Fatalf("token list output missing %q:\n%s", want, out)
		}
	}

	// Act
	code, out, errOut = runCLI(t, server, nil, "token", "revoke", "tok-9")

	// Assert
	if code != 0 || errOut != "" {
		t.Fatalf("token revoke: code=%d err=%q", code, errOut)
	}
	if backend.revokeTokenReq.GetId() != "tok-9" || !strings.Contains(out, "tok-9") {
		t.Fatalf("token revoke request=%#v out=%q", backend.revokeTokenReq, out)
	}
}

func TestRunTokenCreateBootstrapFlow(t *testing.T) {
	t.Run("bootstrap token file and password env", func(t *testing.T) {
		// Arrange
		const secret = "mb_bootstrap_created_secret"
		backend := &fakeBackend{
			createTokenResp: &motherbasev1.CreateAPITokenResponse{
				Token: &motherbasev1.APIToken{
					Id:     "tok-bootstrap",
					Name:   "ci",
					Role:   motherbasev1.Role_ROLE_OPERATOR,
					Prefix: "mb_bootstrap",
				},
				Secret: secret,
			},
		}
		server := newBootstrapTestServer(t, backend)
		tokenPath := filepath.Join(t.TempDir(), "bootstrap-token")
		if err := os.WriteFile(tokenPath, []byte("bootstrap-secret\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		const adminPassword = "admin-password-123"
		t.Setenv("MB_ADMIN_PASSWORD", adminPassword)
		t.Setenv("MOTHERBASE_TOKEN", "")
		t.Setenv("MOTHERBASE_BOOTSTRAP_TOKEN", "")
		t.Setenv("MOTHERBASE_BOOTSTRAP_TOKEN_FILE", "")
		var out, errOut bytes.Buffer

		// Act
		code := Run(context.Background(), []string{
			"--api-url", server.URL,
			"token", "create", "ci",
			"--role", "operator",
			"--bootstrap-token-file", tokenPath,
			"--admin-username", "admin",
			"--admin-password-env", "MB_ADMIN_PASSWORD",
		}, &out, &errOut)

		// Assert
		if code != 0 {
			t.Fatalf("bootstrap token create code = %d stderr = %s", code, errOut.String())
		}
		if got := backend.recordedMethods(); len(got) != 2 || got[0] != "SetupAdmin" || got[1] != "CreateAPIToken" {
			t.Fatalf("call order = %v", got)
		}
		if backend.setupAdminReq.GetBootstrapToken() != "bootstrap-secret" ||
			backend.setupAdminReq.GetUsername() != "admin" ||
			backend.setupAdminReq.GetPassword() != adminPassword {
			t.Fatalf("SetupAdmin request = %#v", backend.setupAdminReq)
		}
		if backend.createTokenReq.GetName() != "ci" || backend.createTokenReq.GetRole() != motherbasev1.Role_ROLE_OPERATOR {
			t.Fatalf("CreateAPIToken request = %#v", backend.createTokenReq)
		}
		if !strings.Contains(out.String(), "token: "+secret) {
			t.Fatalf("stdout missing secret: %s", out.String())
		}
		if strings.Contains(out.String(), adminPassword) || strings.Contains(errOut.String(), adminPassword) ||
			strings.Contains(out.String(), "bootstrap-secret") || strings.Contains(errOut.String(), "bootstrap-secret") {
			t.Fatalf("bootstrap credentials leaked: out=%q err=%q", out.String(), errOut.String())
		}
		if strings.Contains(errOut.String(), secret) {
			t.Fatalf("token secret leaked to stderr: %q", errOut.String())
		}
	})

	t.Run("password flag and default role is viewer", func(t *testing.T) {
		backend := &fakeBackend{}
		server := newBootstrapTestServer(t, backend)
		t.Setenv("MOTHERBASE_BOOTSTRAP_TOKEN", "bootstrap-env-token")
		t.Setenv("MOTHERBASE_TOKEN", "")
		t.Setenv("MOTHERBASE_BOOTSTRAP_TOKEN_FILE", "")
		var out, errOut bytes.Buffer

		code := Run(context.Background(), []string{
			"--api-url", server.URL,
			"token", "create", "ops-token",
			"--admin-username", "admin",
			"--admin-password", "admin-password-456",
		}, &out, &errOut)
		if code != 0 {
			t.Fatalf("bootstrap env token create code = %d stderr = %s", code, errOut.String())
		}
		if backend.setupAdminReq.GetBootstrapToken() != "bootstrap-env-token" {
			t.Fatalf("SetupAdmin bootstrap token = %q", backend.setupAdminReq.GetBootstrapToken())
		}
		if backend.createTokenReq.GetRole() != motherbasev1.Role_ROLE_VIEWER {
			t.Fatalf("default role = %v, want viewer", backend.createTokenReq.GetRole())
		}
		if strings.Contains(out.String(), "admin-password-456") || strings.Contains(errOut.String(), "admin-password-456") {
			t.Fatalf("password leaked: out=%q err=%q", out.String(), errOut.String())
		}
		if strings.Contains(out.String(), "bootstrap-env-token") || strings.Contains(errOut.String(), "bootstrap-env-token") {
			t.Fatalf("bootstrap token leaked: out=%q err=%q", out.String(), errOut.String())
		}
	})

	t.Run("missing bootstrap credentials fails before RPC", func(t *testing.T) {
		backend := &fakeBackend{}
		server := newBootstrapTestServer(t, backend)
		t.Setenv("MOTHERBASE_TOKEN", "")
		t.Setenv("MOTHERBASE_BOOTSTRAP_TOKEN", "")
		t.Setenv("MOTHERBASE_BOOTSTRAP_TOKEN_FILE", "")
		var out, errOut bytes.Buffer
		code := Run(context.Background(), []string{
			"--api-url", server.URL,
			"token", "create", "ci",
			"--admin-username", "admin",
			"--admin-password", "admin-password-789",
		}, &out, &errOut)
		if code != 1 || !strings.Contains(errOut.String(), "bootstrap token is required") {
			t.Fatalf("missing bootstrap token: code=%d out=%q err=%q", code, out.String(), errOut.String())
		}
		if len(backend.recordedMethods()) != 0 {
			t.Fatalf("unexpected RPCs: %v", backend.recordedMethods())
		}
		if strings.Contains(out.String(), "admin-password-789") || strings.Contains(errOut.String(), "admin-password-789") {
			t.Fatalf("password leaked: out=%q err=%q", out.String(), errOut.String())
		}
	})

	t.Run("missing bootstrap file fails before RPC", func(t *testing.T) {
		backend := &fakeBackend{}
		server := newBootstrapTestServer(t, backend)
		t.Setenv("MOTHERBASE_TOKEN", "")
		var out, errOut bytes.Buffer
		code := Run(context.Background(), []string{
			"--api-url", server.URL,
			"token", "create", "ci",
			"--bootstrap-token-file", filepath.Join(t.TempDir(), "missing-token"),
			"--admin-username", "admin",
			"--admin-password", "admin-password-000",
		}, &out, &errOut)
		if code != 1 || !strings.Contains(errOut.String(), "read bootstrap token file") {
			t.Fatalf("missing bootstrap file: code=%d out=%q err=%q", code, out.String(), errOut.String())
		}
		if len(backend.recordedMethods()) != 0 {
			t.Fatalf("unexpected RPCs: %v", backend.recordedMethods())
		}
	})
}

func TestRunAuthTokenRequiredAndEnvAndHeaders(t *testing.T) {
	// Arrange
	backend := &fakeBackend{}
	server := newTestServer(t, backend)
	t.Setenv("MOTHERBASE_TOKEN", "")
	t.Setenv("MOTHERBASE_API_URL", "")
	t.Setenv("MOTHERBASE_URL", server.URL)

	// Act
	code, out, errOut := runCLIWithOptions(t, []string{"--api-url", server.URL, "pull"}, options{})

	// Assert
	if code != 1 || out != "" || !strings.Contains(errOut, "error: token is required") || !strings.Contains(errOut, "MOTHERBASE_TOKEN") {
		t.Fatalf("missing token: code=%d out=%q err=%q", code, out, errOut)
	}
	if len(backend.recordedAuthHeaders()) != 0 {
		t.Fatalf("missing token should not send a request: %v", backend.recordedAuthHeaders())
	}

	// Act
	t.Setenv("MOTHERBASE_TOKEN", "test-token")
	code, out, errOut = runCLIWithOptions(t, []string{"pull", "--stdout"}, options{})

	// Assert
	if code != 0 || errOut != "" || !strings.Contains(out, "project:") {
		t.Fatalf("env auth pull: code=%d out=%q err=%q", code, out, errOut)
	}
	headers := backend.recordedAuthHeaders()
	if len(headers) == 0 || headers[len(headers)-1] != "Bearer test-token" {
		t.Fatalf("auth headers = %v", headers)
	}

	// Act
	backend2 := &fakeBackend{}
	server2 := newTestServer(t, backend2)
	code, _, errOut = runCLIWithOptions(t, []string{"--api-url", server2.URL + "/", "--token", "test-token", "status"}, options{})

	// Assert
	if code != 0 || errOut != "" {
		t.Fatalf("trailing slash status: code=%d err=%q", code, errOut)
	}

	// Act
	backend3 := &fakeBackend{}
	server3 := newTestServer(t, backend3)
	t.Setenv("MOTHERBASE_TOKEN", "test-token")
	t.Setenv("MOTHERBASE_API_URL", server3.URL)
	t.Setenv("MOTHERBASE_URL", "http://127.0.0.1:1")
	code, out, errOut = runCLIWithOptions(t, []string{"pull", "--stdout"}, options{})

	// Assert
	if code != 0 || errOut != "" || !strings.Contains(out, "project:") {
		t.Fatalf("MOTHERBASE_API_URL pull: code=%d out=%q err=%q", code, out, errOut)
	}
	if len(backend3.recordedAuthHeaders()) == 0 {
		t.Fatalf("MOTHERBASE_API_URL request did not reach server")
	}
}

func TestRunVersionHelpAndErrors(t *testing.T) {
	// Act
	code, out, errOut := runCLIWithOptions(t, []string{"version"}, options{})

	// Assert
	if code != 0 || errOut != "" || out != "mb dev\n" {
		t.Fatalf("version: code=%d out=%q err=%q", code, out, errOut)
	}

	// Act
	code, out, errOut = runCLIWithOptions(t, []string{"--help"}, options{})

	// Assert
	if code != 0 || errOut != "" || !strings.Contains(out, "Usage: mb") || !strings.Contains(out, "push") {
		t.Fatalf("help: code=%d out=%q err=%q", code, out, errOut)
	}

	// Act
	code, out, errOut = runCLIWithOptions(t, []string{"push", "--help"}, options{})

	// Assert
	if code != 0 || !strings.Contains(out, "--force-delete-protected") || !strings.Contains(out, "--force") {
		t.Fatalf("push help: code=%d out=%q err=%q", code, out, errOut)
	}

	// Act
	code, out, errOut = runCLIWithOptions(t, nil, options{})

	// Assert
	if code != 0 || !strings.Contains(out, "Usage: mb") {
		t.Fatalf("no args: code=%d out=%q err=%q", code, out, errOut)
	}

	// Act
	code, out, errOut = runCLIWithOptions(t, []string{"nonexistent"}, options{})

	// Assert
	if code != 1 || out != "" || !strings.HasPrefix(errOut, "error: ") {
		t.Fatalf("unknown command: code=%d out=%q err=%q", code, out, errOut)
	}
}

func TestRunInitDefaultPortAndBindAddress(t *testing.T) {
	// Act
	code, out, errOut := runCLIWithOptions(t, []string{"init", "--dry-run"}, options{})

	// Assert
	if code != 0 || errOut != "" {
		t.Fatalf("init --dry-run: code=%d err=%q", code, errOut)
	}
	if strings.Contains(out, "localhost:8080") || strings.Contains(out, "127.0.0.1:8080") {
		t.Fatalf("default init dry-run should not hardcode port 8080:\n%s", out)
	}
	if !strings.Contains(out, "http://localhost:<host-port>") {
		t.Fatalf("default init dry-run should use auto port placeholder:\n%s", out)
	}

	// Act: custom flags are forwarded to the installer
	code, out, errOut = runCLIWithOptions(t, []string{
		"init", "--dry-run",
		"--name", "custom",
		"--namespace", "custom-ns",
		"--image", "custom:img",
		"--bind-address", "192.168.1.20",
		"--host-port", "18080",
	}, options{})

	// Assert
	if code != 0 || errOut != "" {
		t.Fatalf("init custom dry-run: code=%d err=%q", code, errOut)
	}
	decoder := yaml.NewDecoder(strings.NewReader(out))
	var docs []map[string]any
	for {
		var doc map[string]any
		err := decoder.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("decode init YAML: %v\n%s", err, out)
		}
		docs = append(docs, doc)
	}
	if len(docs) == 0 {
		t.Fatal("init dry-run produced no YAML documents")
	}
	namespaceName := ""
	deployments := map[string]map[string]any{}
	for _, doc := range docs {
		metadata, _ := doc["metadata"].(map[string]any)
		if metadata == nil {
			continue
		}
		if doc["kind"] == "Namespace" {
			namespaceName, _ = metadata["name"].(string)
		}
		if namespace, _ := metadata["namespace"].(string); namespace != "" && namespace != "custom-ns" {
			t.Fatalf("manifest %v metadata.namespace = %q, want custom-ns", metadata["name"], namespace)
		}
		if doc["kind"] == "Deployment" {
			name, _ := metadata["name"].(string)
			deployments[name] = doc
		}
	}
	if namespaceName != "custom-ns" {
		t.Fatalf("Namespace metadata.name = %q, want custom-ns", namespaceName)
	}
	for _, name := range []string{"motherbase-control", "motherbase-isolate-runner"} {
		doc := deployments[name]
		if doc == nil {
			t.Fatalf("missing Deployment %s", name)
		}
		spec, _ := doc["spec"].(map[string]any)
		template, _ := spec["template"].(map[string]any)
		podSpec, _ := template["spec"].(map[string]any)
		containers, _ := podSpec["containers"].([]any)
		if len(containers) == 0 {
			t.Fatalf("Deployment %s has no containers", name)
		}
		container, _ := containers[0].(map[string]any)
		if image, _ := container["image"].(string); image != "custom:img" {
			t.Fatalf("Deployment %s image = %q, want custom:img", name, image)
		}
		if name != "motherbase-control" {
			continue
		}
		envEntries, _ := container["env"].([]any)
		envValues := map[string]string{}
		for _, entry := range envEntries {
			env, _ := entry.(map[string]any)
			envName, _ := env["name"].(string)
			envValue, _ := env["value"].(string)
			if envName != "" && envValue != "" {
				envValues[envName] = envValue
			}
		}
		if envValues["MOTHERBASE_PUBLIC_URL"] != "http://192.168.1.20:18080" {
			t.Fatalf("MOTHERBASE_PUBLIC_URL = %q, want http://192.168.1.20:18080", envValues["MOTHERBASE_PUBLIC_URL"])
		}
		if envValues["MOTHERBASE_IMAGE"] != "custom:img" {
			t.Fatalf("MOTHERBASE_IMAGE = %q, want custom:img", envValues["MOTHERBASE_IMAGE"])
		}
		if envValues["MOTHERBASE_NAMESPACE"] != "custom-ns" {
			t.Fatalf("MOTHERBASE_NAMESPACE = %q, want custom-ns", envValues["MOTHERBASE_NAMESPACE"])
		}
	}

	// Act: invalid cluster name
	code, out, errOut = runCLIWithOptions(t, []string{"init", "--dry-run", "--name", "   "}, options{})

	// Assert
	if code != 1 || out != "" || !strings.Contains(errOut, "cluster name must not be empty") {
		t.Fatalf("init invalid cluster name: code=%d out=%q err=%q", code, out, errOut)
	}

	// Act: k3s runtime
	code, out, errOut = runCLIWithOptions(t, []string{"init", "--dry-run", "--runtime", "k3s"}, options{})

	// Assert
	if code != 0 || errOut != "" || !strings.Contains(out, "value: http://localhost\n") || strings.Contains(out, "<host-port>") {
		t.Fatalf("init --runtime k3s: code=%d err=%q", code, errOut)
	}

	// Act: invalid bind address
	code, _, errOut = runCLIWithOptions(t, []string{"init", "--dry-run", "--bind-address", "bad host"}, options{})

	// Assert
	if code != 1 || !strings.Contains(errOut, "bind address") {
		t.Fatalf("init invalid bind address: code=%d err=%q", code, errOut)
	}
}

func TestRunInitInvalidRuntime(t *testing.T) {
	// Act
	code, out, errOut := runCLIWithOptions(t, []string{"init", "--runtime", "docker"}, options{})

	// Assert
	if code != 1 || out != "" || !strings.HasPrefix(errOut, "error: ") {
		t.Fatalf("init invalid runtime: code=%d out=%q err=%q", code, out, errOut)
	}
}

func TestRunErrorFormatFromConnect(t *testing.T) {
	// Arrange
	backend := &fakeBackend{
		getErr: connectError(connect.CodeUnauthenticated, "invalid token"),
	}
	server := newTestServer(t, backend)

	// Act
	code, out, errOut := runCLI(t, server, nil, "pull", "--stdout")

	// Assert
	if code != 1 || out != "" || !strings.Contains(errOut, "error: unauthenticated: invalid token") {
		t.Fatalf("connect error: code=%d out=%q err=%q", code, out, errOut)
	}

	// Arrange: push revision conflict
	pushBackend := &fakeBackend{
		pushErr: connectError(connect.CodeFailedPrecondition, "revision conflict"),
	}
	pushServer := newTestServer(t, pushBackend)
	configPath := filepath.Join(t.TempDir(), "motherbase.yaml")
	if err := os.WriteFile(configPath, []byte(testConfigYAML()), 0o644); err != nil {
		t.Fatal(err)
	}

	// Act
	code, out, errOut = runCLI(t, pushServer, nil, "push", "-f", configPath, "--no-artifacts")

	// Assert
	if code != 1 || out != "" || !strings.Contains(errOut, "error: failed_precondition: revision conflict") {
		t.Fatalf("push connect error: code=%d out=%q err=%q", code, out, errOut)
	}
}
