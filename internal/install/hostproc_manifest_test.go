package install

import (
	"fmt"
	"os"
	"testing"
)

func renderDefaultDocs(t *testing.T) []map[string]any {
	t.Helper()
	normalized := Options{HostPort: 8080}
	if err := normalizeOptions(&normalized); err != nil {
		t.Fatal(err)
	}
	rendered, err := renderManifests(&normalized, credentials{
		MasterKey:      "REPLACE_ME",
		InternalSecret: "REPLACE_ME",
		BootstrapToken: "REPLACE_ME",
	})
	if err != nil {
		t.Fatal(err)
	}
	return parseDocs(t, rendered)
}

func assertControlHostProcWiring(t *testing.T, docs []map[string]any) {
	t.Helper()
	deployment := findDoc(t, docs, "Deployment", "motherbase-control")
	container := lookupMap(t, deployment, "spec", "template", "spec", "containers", "0")
	if name := lookupString(t, container, "name"); name != "control" {
		t.Fatalf("container name = %q, want control", name)
	}

	env := envByName(t, container)
	procRoot, ok := env["MOTHERBASE_HOST_PROC_ROOT"]
	if !ok {
		t.Fatal("control container env MOTHERBASE_HOST_PROC_ROOT is missing")
	}
	if value := lookupString(t, procRoot, "value"); value != "/host/proc" {
		t.Fatalf("MOTHERBASE_HOST_PROC_ROOT = %q, want /host/proc", value)
	}

	var mountName string
	for _, raw := range lookupSlice(t, container, "volumeMounts") {
		mount, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("volumeMount entry is not a map: %#v", raw)
		}
		if mount["mountPath"] != "/host/proc" {
			continue
		}
		name, _ := mount["name"].(string)
		if name == "" {
			t.Fatalf("/host/proc volumeMount has no name: %#v", mount)
		}
		if mount["readOnly"] != true {
			t.Fatalf("/host/proc volumeMount readOnly = %#v, want true", mount["readOnly"])
		}
		mountName = name
	}
	if mountName == "" {
		t.Fatal("control container has no volumeMount at /host/proc")
	}

	var hostPath map[string]any
	for _, raw := range lookupSlice(t, deployment, "spec", "template", "spec", "volumes") {
		volume, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("volume entry is not a map: %#v", raw)
		}
		name, _ := volume["name"].(string)
		if name == mountName {
			hostPath, ok = volume["hostPath"].(map[string]any)
			if !ok {
				t.Fatalf("volume %q has no hostPath: %#v", mountName, volume)
			}
			continue
		}
		if _, hasHostPath := volume["hostPath"]; hasHostPath {
			t.Fatalf("unexpected extra hostPath volume %q", name)
		}
	}
	if hostPath == nil {
		t.Fatalf("volume %q not found in pod volumes", mountName)
	}
	if path := lookupString(t, hostPath, "path"); path != "/proc" {
		t.Fatalf("hostPath path = %q, want /proc", path)
	}
	if hostPathType := lookupString(t, hostPath, "type"); hostPathType != "Directory" {
		t.Fatalf("hostPath type = %q, want Directory", hostPathType)
	}

	securityContext := lookupMap(t, container, "securityContext")
	if privileged, ok := securityContext["privileged"].(bool); ok && privileged {
		t.Fatal("control container must not run privileged")
	}
}

func assertIsolateRunnerHasNoHostProcWiring(t *testing.T, docs []map[string]any) {
	t.Helper()
	deployment := findDoc(t, docs, "Deployment", "motherbase-isolate-runner")
	for index := range lookupSlice(t, deployment, "spec", "template", "spec", "containers") {
		container := lookupMap(t, deployment, "spec", "template", "spec", "containers", fmt.Sprint(index))
		if _, ok := envByName(t, container)["MOTHERBASE_HOST_PROC_ROOT"]; ok {
			t.Fatalf("container %q must not set MOTHERBASE_HOST_PROC_ROOT", lookupString(t, container, "name"))
		}
		for _, raw := range lookupSlice(t, container, "volumeMounts") {
			mount, ok := raw.(map[string]any)
			if !ok {
				t.Fatalf("volumeMount entry is not a map: %#v", raw)
			}
			if mount["mountPath"] == "/host/proc" {
				t.Fatalf("container %q must not mount /host/proc", lookupString(t, container, "name"))
			}
		}
	}
	for _, raw := range lookupSlice(t, deployment, "spec", "template", "spec", "volumes") {
		volume, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("volume entry is not a map: %#v", raw)
		}
		if _, hasHostPath := volume["hostPath"]; hasHostPath {
			t.Fatalf("volume %q must not use hostPath in isolate-runner pod", volume["name"])
		}
	}
}

func TestRenderManifestControlMountsHostProcReadOnly(t *testing.T) {
	// Arrange
	docs := renderDefaultDocs(t)

	// Act / Assert
	assertControlHostProcWiring(t, docs)
	assertIsolateRunnerHasNoHostProcWiring(t, docs)
}

func TestBaseYAMLControlMountsHostProcReadOnly(t *testing.T) {
	// Arrange
	sampleBytes, err := os.ReadFile("../../deploy/k8s/base.yaml")
	if err != nil {
		t.Fatalf("read deploy sample: %v", err)
	}
	docs := parseDocs(t, sampleBytes)

	// Act / Assert
	assertControlHostProcWiring(t, docs)
	assertIsolateRunnerHasNoHostProcWiring(t, docs)
}
