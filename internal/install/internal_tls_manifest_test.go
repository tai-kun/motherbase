package install

import (
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func tlsParseManifestDocs(t *testing.T, data []byte) []map[string]any {
	t.Helper()
	decoder := yaml.NewDecoder(strings.NewReader(string(data)))
	var docs []map[string]any
	for {
		var doc map[string]any
		err := decoder.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("parse manifest document: %v", err)
		}
		if doc == nil {
			continue
		}
		docs = append(docs, doc)
	}
	if len(docs) == 0 {
		t.Fatal("manifest input contains no documents")
	}
	return docs
}

func tlsRenderedManifestDocs(t *testing.T) []map[string]any {
	t.Helper()
	normalized := Options{HostPort: 8080}
	if err := normalizeOptions(&normalized); err != nil {
		t.Fatalf("normalizeOptions() error = %v", err)
	}
	rendered, err := renderManifests(&normalized, credentials{
		MasterKey:      "REPLACE_ME",
		InternalSecret: "REPLACE_ME",
		BootstrapToken: "REPLACE_ME",
	})
	if err != nil {
		t.Fatalf("renderManifests() error = %v", err)
	}
	return tlsParseManifestDocs(t, rendered)
}

func tlsSampleManifestDocs(t *testing.T) []map[string]any {
	t.Helper()
	data, err := os.ReadFile("../../deploy/k8s/base.yaml")
	if err != nil {
		t.Fatalf("read deploy/k8s/base.yaml: %v", err)
	}
	return tlsParseManifestDocs(t, data)
}

func tlsNode(t *testing.T, root any, path ...any) any {
	t.Helper()
	current := root
	for index, step := range path {
		switch key := step.(type) {
		case string:
			object, ok := current.(map[string]any)
			if !ok {
				t.Fatalf("manifest node at path %v step %d (%v) is not a map: %T", path, index, step, current)
			}
			value, ok := object[key]
			if !ok {
				t.Fatalf("manifest key %q missing at path %v", key, path)
			}
			current = value
		case int:
			items, ok := current.([]any)
			if !ok {
				t.Fatalf("manifest node at path %v step %d (%v) is not a list: %T", path, index, step, current)
			}
			if key < 0 || key >= len(items) {
				t.Fatalf("manifest index %d out of range at path %v", key, path)
			}
			current = items[key]
		default:
			t.Fatalf("unsupported manifest path step %#v in path %v", step, path)
		}
	}
	return current
}

func tlsMapNode(t *testing.T, root any, path ...any) map[string]any {
	t.Helper()
	node, ok := tlsNode(t, root, path...).(map[string]any)
	if !ok {
		t.Fatalf("manifest node %v is not a map", path)
	}
	return node
}

func tlsStringNode(t *testing.T, root any, path ...any) string {
	t.Helper()
	value, ok := tlsNode(t, root, path...).(string)
	if !ok {
		t.Fatalf("manifest node %v is not a string", path)
	}
	return value
}

func tlsIntNode(t *testing.T, root any, path ...any) int {
	t.Helper()
	switch value := tlsNode(t, root, path...).(type) {
	case int:
		return value
	case int64:
		return int(value)
	case float64:
		return int(value)
	default:
		t.Fatalf("manifest node %v is not a number", path)
		return 0
	}
}

func tlsSliceNode(t *testing.T, root any, path ...any) []any {
	t.Helper()
	items, ok := tlsNode(t, root, path...).([]any)
	if !ok {
		t.Fatalf("manifest node %v is not a list", path)
	}
	return items
}

func tlsFindDoc(t *testing.T, docs []map[string]any, kind, name string) map[string]any {
	t.Helper()
	for _, doc := range docs {
		if tlsStringNode(t, doc, "kind") == kind && tlsStringNode(t, doc, "metadata", "name") == name {
			return doc
		}
	}
	t.Fatalf("manifest %s %q not found", kind, name)
	return nil
}

func tlsEnvValues(t *testing.T, container map[string]any) map[string]string {
	t.Helper()
	values := map[string]string{}
	for index := range tlsSliceNode(t, container, "env") {
		entry := tlsMapNode(t, container, "env", index)
		name := tlsStringNode(t, entry, "name")
		if value, ok := entry["value"].(string); ok {
			values[name] = value
		}
	}
	return values
}

func tlsInternalListenerPort(t *testing.T, container map[string]any) int {
	t.Helper()
	for index := range tlsSliceNode(t, container, "ports") {
		port := tlsMapNode(t, container, "ports", index)
		name, _ := port["name"].(string)
		lower := strings.ToLower(name)
		if strings.Contains(lower, "https") || strings.Contains(lower, "tls") {
			return tlsIntNode(t, port, "containerPort")
		}
	}
	t.Fatal("control container declares no internal TLS listener port (port name must contain https or tls)")
	return 0
}

func tlsCertMaterialSecretNames(t *testing.T, docs []map[string]any) (all, caOnly map[string]bool) {
	t.Helper()
	all = map[string]bool{}
	caOnly = map[string]bool{}
	for _, doc := range docs {
		if tlsStringNode(t, doc, "kind") != "Secret" {
			continue
		}
		name := tlsStringNode(t, doc, "metadata", "name")
		for _, field := range []string{"data", "stringData"} {
			entries, ok := doc[field].(map[string]any)
			if !ok {
				continue
			}
			for key := range entries {
				lower := strings.ToLower(key)
				isMaterial := strings.Contains(lower, "cert") ||
					strings.Contains(lower, "crt") ||
					strings.Contains(lower, "tls") ||
					strings.Contains(lower, "ca")
				if !isMaterial {
					continue
				}
				all[name] = true
				if strings.Contains(lower, "ca") {
					caOnly[name] = true
				}
			}
		}
	}
	if len(all) == 0 {
		t.Fatal("no manifest Secret distributes internal TLS certificate material (secret key name must contain cert, crt, tls or ca)")
	}
	if len(caOnly) == 0 {
		t.Fatal("no manifest Secret distributes the internal TLS CA certificate (secret key name must contain ca)")
	}
	return all, caOnly
}

func tlsPodVolumes(t *testing.T, deployment map[string]any) map[string]map[string]any {
	t.Helper()
	volumes := map[string]map[string]any{}
	for index := range tlsSliceNode(t, deployment, "spec", "template", "spec", "volumes") {
		volume := tlsMapNode(t, deployment, "spec", "template", "spec", "volumes", index)
		volumes[tlsStringNode(t, volume, "name")] = volume
	}
	return volumes
}

func tlsMountSourcesSecretNamed(t *testing.T, container map[string]any, podVolumes map[string]map[string]any, allowed map[string]bool) bool {
	t.Helper()
	mounts, ok := container["volumeMounts"].([]any)
	if !ok {
		return false
	}
	for _, raw := range mounts {
		mount, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("volumeMount entry is not a map: %#v", raw)
		}
		volume, ok := podVolumes[tlsStringNode(t, mount, "name")]
		if !ok {
			continue
		}
		secret, ok := volume["secret"].(map[string]any)
		if !ok {
			continue
		}
		if !allowed[tlsStringNode(t, secret, "secretName")] {
			continue
		}
		if mount["readOnly"] != true {
			t.Fatalf("TLS certificate Secret volume %q is not mounted read-only: %#v", volume["name"], mount)
		}
		return true
	}
	return false
}

func tlsAssertNoHostPathSecretLeak(t *testing.T, deployment map[string]any, allowedVolume string) {
	t.Helper()
	for name, volume := range tlsPodVolumes(t, deployment) {
		if _, ok := volume["hostPath"]; !ok {
			continue
		}
		if name == allowedVolume {
			continue
		}
		t.Fatalf("pod volume %q uses hostPath; internal TLS certificate material must be distributed through a Secret volume", name)
	}
}

func tlsControlServiceHTTPSPort(t *testing.T, docs []map[string]any, wantTarget int) {
	t.Helper()
	service := tlsFindDoc(t, docs, "Service", "motherbase-control")
	for index := range tlsSliceNode(t, service, "spec", "ports") {
		port := tlsMapNode(t, service, "spec", "ports", index)
		name, _ := port["name"].(string)
		if !strings.Contains(strings.ToLower(name), "https") {
			continue
		}
		if got := tlsIntNode(t, port, "port"); got != 443 {
			t.Fatalf("control Service https port = %d, want 443 so https://motherbase-control reaches the TLS listener", got)
		}
		if got := tlsIntNode(t, port, "targetPort"); got != wantTarget {
			t.Fatalf("control Service https targetPort = %d, want internal TLS listener port %d", got, wantTarget)
		}
		return
	}
	t.Fatal("control Service exposes no https port; MOTHERBASE_CONTROL_URL https://motherbase-control has no TLS listener to match")
}

func tlsRuleMentionsPort(rule map[string]any, port int) bool {
	ports, ok := rule["ports"].([]any)
	if !ok {
		return false
	}
	for _, raw := range ports {
		entry, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		switch value := entry["port"].(type) {
		case int:
			if value == port {
				return true
			}
		case int64:
			if int(value) == port {
				return true
			}
		case float64:
			if int(value) == port {
				return true
			}
		}
	}
	return false
}

func tlsPeerSelectsComponent(t *testing.T, peer map[string]any, components ...string) bool {
	t.Helper()
	selector, ok := peer["podSelector"].(map[string]any)
	if !ok {
		return false
	}
	matchLabels, ok := selector["matchLabels"].(map[string]any)
	if !ok {
		return false
	}
	if component, ok := matchLabels["app.kubernetes.io/component"].(string); ok {
		for _, want := range components {
			if component == want {
				return true
			}
		}
	}
	_, hasWorkloadLabel := matchLabels["motherbase.dev/workload"]
	return hasWorkloadLabel
}

func assertControlNetworkPolicyRestrictsTLSIngress(t *testing.T, docs []map[string]any, tlsPort int) {
	t.Helper()
	policy := tlsFindDoc(t, docs, "NetworkPolicy", "motherbase-control")
	seen := false
	for index := range tlsSliceNode(t, policy, "spec", "ingress") {
		rule := tlsMapNode(t, policy, "spec", "ingress", index)
		if !tlsRuleMentionsPort(rule, tlsPort) {
			continue
		}
		seen = true
		peers, ok := rule["from"].([]any)
		if !ok || len(peers) == 0 {
			t.Fatalf("control NetworkPolicy ingress rule admits internal TLS port %d from any source; must be restricted to isolate-runner and workload pods", tlsPort)
		}
		restricted := false
		for peerIndex := range peers {
			peer := tlsMapNode(t, rule, "from", peerIndex)
			if _, ok := peer["podSelector"]; !ok {
				t.Fatalf("control NetworkPolicy TLS ingress peer %#v is not restricted by a podSelector", peer)
			}
			if tlsPeerSelectsComponent(t, peer, "isolate-runner", "workload") {
				restricted = true
			}
		}
		if !restricted {
			t.Fatalf("control NetworkPolicy TLS port %d ingress does not admit isolate-runner or workload pods only", tlsPort)
		}
	}
	if !seen {
		t.Fatalf("control NetworkPolicy has no ingress rule for the internal TLS port %d", tlsPort)
	}
}

func assertIsolateNetworkPolicyEgressUsesTLS(t *testing.T, docs []map[string]any, tlsPort int) {
	t.Helper()
	policy := tlsFindDoc(t, docs, "NetworkPolicy", "motherbase-isolate-runner")
	foundTLS := false
	for index := range tlsSliceNode(t, policy, "spec", "egress") {
		rule := tlsMapNode(t, policy, "spec", "egress", index)
		peers, ok := rule["to"].([]any)
		if !ok {
			continue
		}
		targetsControl := false
		for peerIndex := range peers {
			peer := tlsMapNode(t, rule, "to", peerIndex)
			if tlsPeerSelectsComponent(t, peer, "control") {
				targetsControl = true
			}
		}
		if !targetsControl {
			continue
		}
		// No internal flow reaches the control plane over plaintext 8080
		// (kubelet probes and the load balancer use ingress, not runner egress).
		if tlsRuleMentionsPort(rule, 8080) {
			t.Fatal("isolate-runner NetworkPolicy egress to control still allows the plaintext port 8080; runner traffic must use the internal TLS port only")
		}
		if tlsRuleMentionsPort(rule, tlsPort) {
			foundTLS = true
		}
	}
	if !foundTLS {
		t.Fatalf("isolate-runner NetworkPolicy egress to control does not allow the internal TLS port %d", tlsPort)
	}
}

func assertInternalTLSListenerContract(t *testing.T, docs []map[string]any) {
	t.Helper()
	deployment := tlsFindDoc(t, docs, "Deployment", "motherbase-control")
	container := tlsMapNode(t, deployment, "spec", "template", "spec", "containers", 0)
	if name := tlsStringNode(t, container, "name"); name != "control" {
		t.Fatalf("control container name = %q, want control", name)
	}
	tlsPort := tlsInternalListenerPort(t, container)
	if tlsPort == 8080 {
		t.Fatalf("internal TLS listener port = %d, want a new internal port separate from the plaintext 8080 listener", tlsPort)
	}
	tlsControlServiceHTTPSPort(t, docs, tlsPort)
	materialSecrets, _ := tlsCertMaterialSecretNames(t, docs)
	podVolumes := tlsPodVolumes(t, deployment)
	if !tlsMountSourcesSecretNamed(t, container, podVolumes, materialSecrets) {
		t.Fatal("control container does not mount its TLS certificate material from a Secret volume")
	}
	tlsAssertNoHostPathSecretLeak(t, deployment, "host-proc")
}

func assertInternalTLSConsumerTrustContract(t *testing.T, docs []map[string]any) {
	t.Helper()
	_, caSecrets := tlsCertMaterialSecretNames(t, docs)
	isolate := tlsFindDoc(t, docs, "Deployment", "motherbase-isolate-runner")
	container := tlsMapNode(t, isolate, "spec", "template", "spec", "containers", 0)
	env := tlsEnvValues(t, container)
	if got := env["MOTHERBASE_CONTROL_URL"]; got != "https://motherbase-control" {
		t.Fatalf("isolate-runner MOTHERBASE_CONTROL_URL = %q, want https://motherbase-control", got)
	}
	if !tlsMountSourcesSecretNamed(t, container, tlsPodVolumes(t, isolate), caSecrets) {
		t.Fatal("isolate-runner does not mount the internal TLS CA certificate from a Secret volume")
	}
	tlsAssertNoHostPathSecretLeak(t, isolate, "")
}

func assertInternalTLSNetworkPolicyContract(t *testing.T, docs []map[string]any) {
	t.Helper()
	deployment := tlsFindDoc(t, docs, "Deployment", "motherbase-control")
	container := tlsMapNode(t, deployment, "spec", "template", "spec", "containers", 0)
	tlsPort := tlsInternalListenerPort(t, container)
	assertControlNetworkPolicyRestrictsTLSIngress(t, docs, tlsPort)
	assertIsolateNetworkPolicyEgressUsesTLS(t, docs, tlsPort)
}

func TestRenderManifestsInternalTLSListener(t *testing.T) {
	// Arrange
	docs := tlsRenderedManifestDocs(t)

	// Act / Assert
	assertInternalTLSListenerContract(t, docs)
}

func TestRenderManifestsInternalTLSConsumerTrust(t *testing.T) {
	// Arrange
	docs := tlsRenderedManifestDocs(t)

	// Act / Assert
	assertInternalTLSConsumerTrustContract(t, docs)
}

func TestRenderManifestsInternalTLSNetworkPolicyIsolation(t *testing.T) {
	// Arrange
	docs := tlsRenderedManifestDocs(t)

	// Act / Assert
	assertInternalTLSNetworkPolicyContract(t, docs)
}

func TestBaseYAMLInternalTLSListener(t *testing.T) {
	// Arrange
	docs := tlsSampleManifestDocs(t)

	// Act / Assert
	assertInternalTLSListenerContract(t, docs)
}

func TestBaseYAMLInternalTLSConsumerTrust(t *testing.T) {
	// Arrange
	docs := tlsSampleManifestDocs(t)

	// Act / Assert
	assertInternalTLSConsumerTrustContract(t, docs)
}

func TestBaseYAMLInternalTLSNetworkPolicyIsolation(t *testing.T) {
	// Arrange
	docs := tlsSampleManifestDocs(t)

	// Act / Assert
	assertInternalTLSNetworkPolicyContract(t, docs)
}
