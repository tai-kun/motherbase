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

func assertNoHostPathVolumes(t *testing.T, docs []map[string]any) {
	t.Helper()
	for _, doc := range docs {
		kind, _ := doc["kind"].(string)
		if kind != "Pod" && kind != "Deployment" && kind != "StatefulSet" && kind != "DaemonSet" && kind != "ReplicaSet" && kind != "Job" && kind != "CronJob" {
			continue
		}
		name := lookupString(t, doc, "metadata", "name")
		volumes, err := podTemplateVolumes(doc)
		if err != nil {
			t.Fatalf("%s/%s: %v", kind, name, err)
		}
		for _, raw := range volumes {
			volume, ok := raw.(map[string]any)
			if !ok {
				t.Fatalf("%s/%s volume entry is not a map: %#v", kind, name, raw)
			}
			if _, hasHostPath := volume["hostPath"]; hasHostPath {
				t.Fatalf("%s/%s volume %q must not use hostPath (PodSecurity restricted)", kind, name, volume["name"])
			}
		}
	}
}

func podTemplateVolumes(doc map[string]any) ([]any, error) {
	podSpec, ok := doc["spec"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("spec is not a map: %#v", doc["spec"])
	}
	if template, ok := podSpec["template"].(map[string]any); ok {
		templateSpec, ok := template["spec"].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("template.spec is not a map: %#v", template["spec"])
		}
		podSpec = templateSpec
	}
	raw, ok := podSpec["volumes"].([]any)
	if !ok {
		return nil, fmt.Errorf("volumes is not a slice: %#v", podSpec["volumes"])
	}
	return raw, nil
}

func assertNoHostProcWiring(t *testing.T, docs []map[string]any) {
	t.Helper()
	for _, doc := range docs {
		kind, _ := doc["kind"].(string)
		if kind != "Pod" && kind != "Deployment" && kind != "StatefulSet" && kind != "DaemonSet" && kind != "ReplicaSet" && kind != "Job" && kind != "CronJob" {
			continue
		}
		name := lookupString(t, doc, "metadata", "name")
		containers := podTemplateContainers(t, doc)
		for index := range containers {
			container := containers[index]
			containerName := lookupString(t, container, "name")
			if _, ok := envByName(t, container)["MOTHERBASE_HOST_PROC_ROOT"]; ok {
				t.Fatalf("%s/%s container %q must not set MOTHERBASE_HOST_PROC_ROOT", kind, name, containerName)
			}
			for _, raw := range lookupSlice(t, container, "volumeMounts") {
				mount, ok := raw.(map[string]any)
				if !ok {
					t.Fatalf("%s/%s volumeMount entry is not a map: %#v", kind, name, raw)
				}
				if mount["mountPath"] == "/host/proc" {
					t.Fatalf("%s/%s container %q must not mount /host/proc", kind, name, containerName)
				}
			}
		}
	}
}

func podTemplateContainers(t *testing.T, doc map[string]any) []map[string]any {
	t.Helper()
	podSpec, ok := doc["spec"].(map[string]any)
	if !ok {
		t.Fatalf("spec is not a map: %#v", doc["spec"])
	}
	if template, ok := podSpec["template"].(map[string]any); ok {
		templateSpec, ok := template["spec"].(map[string]any)
		if !ok {
			t.Fatalf("template.spec is not a map: %#v", template["spec"])
		}
		podSpec = templateSpec
	}
	var containers []map[string]any
	for index := range lookupSlice(t, podSpec, "containers") {
		containers = append(containers, lookupMap(t, podSpec, "containers", fmt.Sprint(index)))
	}
	return containers
}

func assertControlVolumeContractsUnchanged(t *testing.T, docs []map[string]any) {
	t.Helper()
	deployment := findDoc(t, docs, "Deployment", "motherbase-control")
	container := lookupMap(t, deployment, "spec", "template", "spec", "containers", "0")

	mountPaths := map[string]bool{}
	for _, raw := range lookupSlice(t, container, "volumeMounts") {
		mount, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("volumeMount entry is not a map: %#v", raw)
		}
		mountPaths[lookupString(t, mount, "mountPath")] = true
	}
	for _, path := range []string{"/var/lib/motherbase", "/tmp", "/etc/motherbase/internal-tls"} {
		if !mountPaths[path] {
			t.Fatalf("control volumeMount %q is missing, volume contracts must stay unchanged", path)
		}
	}

	volumeNames := map[string]bool{}
	for _, raw := range lookupSlice(t, deployment, "spec", "template", "spec", "volumes") {
		volume, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("volume entry is not a map: %#v", raw)
		}
		volumeNames[lookupString(t, volume, "name")] = true
	}
	for _, name := range []string{"motherbase-data", "tmp", "internal-tls"} {
		if !volumeNames[name] {
			t.Fatalf("control volume %q is missing, volume contracts must stay unchanged", name)
		}
	}
}

func assertNamespacePodSecurityRestricted(t *testing.T, docs []map[string]any) {
	t.Helper()
	namespace := findDoc(t, docs, "Namespace", "motherbase")
	labels := lookupMap(t, namespace, "metadata", "labels")
	if enforce := lookupString(t, labels, "pod-security.kubernetes.io/enforce"); enforce != "restricted" {
		t.Fatalf("pod-security.kubernetes.io/enforce = %q, want restricted", enforce)
	}
	for _, key := range []string{"pod-security.kubernetes.io/audit", "pod-security.kubernetes.io/warn"} {
		value, _ := labels[key].(string)
		if value != "restricted" {
			t.Fatalf("%s = %q, want restricted", key, value)
		}
	}
}

func TestRenderManifestOmitsHostProcMount(t *testing.T) {
	// Arrange
	docs := renderDefaultDocs(t)

	// Act / Assert
	assertNoHostPathVolumes(t, docs)
	assertNoHostProcWiring(t, docs)
	assertControlVolumeContractsUnchanged(t, docs)
}

func TestBaseYAMLOmitsHostProcMount(t *testing.T) {
	// Arrange
	sampleBytes, err := os.ReadFile("../../deploy/k8s/base.yaml")
	if err != nil {
		t.Fatalf("read deploy sample: %v", err)
	}
	docs := parseDocs(t, sampleBytes)

	// Act / Assert
	assertNoHostPathVolumes(t, docs)
	assertNoHostProcWiring(t, docs)
	assertControlVolumeContractsUnchanged(t, docs)
}

func TestRenderManifestKeepsPodSecurityRestricted(t *testing.T) {
	// Arrange
	docs := renderDefaultDocs(t)

	// Act / Assert
	assertNamespacePodSecurityRestricted(t, docs)
}

func TestBaseYAMLKeepsPodSecurityRestricted(t *testing.T) {
	// Arrange
	sampleBytes, err := os.ReadFile("../../deploy/k8s/base.yaml")
	if err != nil {
		t.Fatalf("read deploy sample: %v", err)
	}
	docs := parseDocs(t, sampleBytes)

	// Act / Assert
	assertNamespacePodSecurityRestricted(t, docs)
}
