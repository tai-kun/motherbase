package install

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"gopkg.in/yaml.v3"
)

type recordedCall struct {
	name   string
	args   []string
	stdin  string
	output bool
}

type fakeRunner struct {
	calls      []recordedCall
	pathCalls  []string
	pathHook   func(name string) (string, error)
	outputHook func(name string, args []string) ([]byte, error)
	runHook    func(index int, name string, args []string, stdin []byte) error
}

func (f *fakeRunner) Run(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, name string, args ...string) error {
	var data []byte
	if stdin != nil {
		var err error
		data, err = io.ReadAll(stdin)
		if err != nil {
			return err
		}
	}
	index := len(f.calls)
	f.calls = append(f.calls, recordedCall{
		name:  name,
		args:  append([]string(nil), args...),
		stdin: string(data),
	})
	if f.runHook != nil {
		return f.runHook(index, name, args, data)
	}
	return nil
}

func (f *fakeRunner) Output(ctx context.Context, name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, recordedCall{
		name:   name,
		args:   append([]string(nil), args...),
		output: true,
	})
	if f.outputHook != nil {
		return f.outputHook(name, args)
	}
	return nil, errors.New("not found")
}

func (f *fakeRunner) LookPath(name string) (string, error) {
	f.pathCalls = append(f.pathCalls, name)
	if f.pathHook != nil {
		return f.pathHook(name)
	}
	return "/usr/bin/" + name, nil
}

func (f *fakeRunner) runCalls() []recordedCall {
	var result []recordedCall
	for _, call := range f.calls {
		if !call.output {
			result = append(result, call)
		}
	}
	return result
}

type clusterFixture struct {
	name           string
	hostIP         string
	hostPort       string
	owned          bool
	traefikEnabled bool
	noLoadBalancer bool
	omitPort       bool
}

func makeClusterJSON(t *testing.T, fixture clusterFixture) []byte {
	t.Helper()
	labels := map[string]string{"k3d.cluster": fixture.name}
	if fixture.owned {
		labels["motherbase.io/owned"] = "true"
	}
	serverCmd := []string{"server"}
	if !fixture.traefikEnabled {
		serverCmd = append(serverCmd, "--disable=traefik")
	}
	nodes := []map[string]any{
		{
			"name":          "k3d-" + fixture.name + "-server-0",
			"role":          "server",
			"Cmd":           serverCmd,
			"runtimeLabels": labels,
		},
	}
	if !fixture.noLoadBalancer {
		loadBalancer := map[string]any{
			"name":          "k3d-" + fixture.name + "-serverlb",
			"role":          "loadbalancer",
			"runtimeLabels": labels,
		}
		if !fixture.omitPort {
			loadBalancer["portMappings"] = map[string]any{
				"80/tcp": []map[string]any{
					{"HostIp": fixture.hostIP, "HostPort": fixture.hostPort},
				},
			}
		}
		nodes = append(nodes, loadBalancer)
	}
	data, err := json.Marshal([]map[string]any{{"name": fixture.name, "nodes": nodes}})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func findRunCall(runs []recordedCall, name string, argsContain ...string) *recordedCall {
	for index := range runs {
		call := &runs[index]
		if call.name != name {
			continue
		}
		matched := true
		for _, token := range argsContain {
			found := false
			for _, arg := range call.args {
				if arg == token {
					found = true
					break
				}
			}
			if !found {
				matched = false
				break
			}
		}
		if matched {
			return call
		}
	}
	return nil
}

func parseDocs(t *testing.T, data []byte) []map[string]any {
	t.Helper()
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	var docs []map[string]any
	for {
		var doc map[string]any
		err := decoder.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("decode YAML: %v\n%s", err, data)
		}
		if len(doc) == 0 {
			continue
		}
		docs = append(docs, doc)
	}
	return docs
}

func lookup(value any, path ...string) any {
	current := value
	for _, key := range path {
		switch typed := current.(type) {
		case map[string]any:
			current = typed[key]
		case []any:
			index, err := strconv.Atoi(key)
			if err != nil || index < 0 || index >= len(typed) {
				return nil
			}
			current = typed[index]
		default:
			return nil
		}
	}
	return current
}

func lookupString(t *testing.T, value any, path ...string) string {
	t.Helper()
	got, ok := lookup(value, path...).(string)
	if !ok {
		t.Fatalf("path %v is not a string: %#v", path, lookup(value, path...))
	}
	return got
}

func lookupInt(t *testing.T, value any, path ...string) int {
	t.Helper()
	got, ok := lookup(value, path...).(int)
	if !ok {
		t.Fatalf("path %v is not an int: %#v", path, lookup(value, path...))
	}
	return got
}

func lookupMap(t *testing.T, value any, path ...string) map[string]any {
	t.Helper()
	got, ok := lookup(value, path...).(map[string]any)
	if !ok {
		t.Fatalf("path %v is not a map: %#v", path, lookup(value, path...))
	}
	return got
}

func lookupSlice(t *testing.T, value any, path ...string) []any {
	t.Helper()
	got, ok := lookup(value, path...).([]any)
	if !ok {
		t.Fatalf("path %v is not a slice: %#v", path, lookup(value, path...))
	}
	return got
}

func findDoc(t *testing.T, docs []map[string]any, kind, name string) map[string]any {
	t.Helper()
	for _, doc := range docs {
		if doc["kind"] == kind && lookupString(t, doc, "metadata", "name") == name {
			return doc
		}
	}
	t.Fatalf("document %s/%s not found", kind, name)
	return nil
}

func envByName(t *testing.T, container map[string]any) map[string]map[string]any {
	t.Helper()
	result := map[string]map[string]any{}
	for _, raw := range lookupSlice(t, container, "env") {
		env, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("env entry is not a map: %#v", raw)
		}
		name, _ := env["name"].(string)
		result[name] = env
	}
	return result
}

func hasString(items []any, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

func TestRenderManifestsResources(t *testing.T) {
	// Act
	manifests, creds, err := renderManifestsWithGenerated(Options{Namespace: "custom-ns", Image: "motherbase:test"})

	// Assert
	if err != nil {
		t.Fatalf("renderManifestsWithGenerated() error = %v", err)
	}
	docs := parseDocs(t, manifests)

	role := findDoc(t, docs, "Role", "motherbase-control")
	rules := lookupSlice(t, role, "rules")
	if len(rules) != 3 {
		t.Fatalf("role rules = %#v, want exactly 3 minimal rules", rules)
	}
	foundDeployments := false
	foundServices := false
	foundNetworkPolicies := false
	for _, rawRule := range rules {
		rule, ok := rawRule.(map[string]any)
		if !ok {
			t.Fatalf("rule is not a map: %#v", rawRule)
		}
		apiGroups := lookupSlice(t, rule, "apiGroups")
		resources := lookupSlice(t, rule, "resources")
		verbs := lookupSlice(t, rule, "verbs")
		for _, forbidden := range []string{"replicasets", "configmaps", "events"} {
			if hasString(resources, forbidden) {
				t.Fatalf("role rule grants unused resource %q: %#v", forbidden, rule)
			}
		}
		for _, forbiddenVerb := range []string{"watch", "patch"} {
			if hasString(verbs, forbiddenVerb) {
				t.Fatalf("role rule grants unused verb %q: %#v", forbiddenVerb, rule)
			}
		}
		wantVerbs := []string{"get", "list", "create", "update", "delete"}
		if len(verbs) != len(wantVerbs) {
			t.Fatalf("role verbs = %#v, want %v", verbs, wantVerbs)
		}
		for _, verb := range wantVerbs {
			if !hasString(verbs, verb) {
				t.Fatalf("role rule missing verb %q", verb)
			}
		}
		if hasString(apiGroups, "apps") && hasString(resources, "deployments") {
			foundDeployments = true
		}
		if hasString(apiGroups, "") && hasString(resources, "services") &&
			hasString(resources, "persistentvolumeclaims") && hasString(resources, "secrets") {
			foundServices = true
		}
		if hasString(apiGroups, "networking.k8s.io") && hasString(resources, "networkpolicies") {
			foundNetworkPolicies = true
		}
	}
	if !foundDeployments || !foundServices || !foundNetworkPolicies {
		t.Fatalf("role rules incomplete: %#v", rules)
	}

	secret := findDoc(t, docs, "Secret", "motherbase-secrets")
	data := lookupMap(t, secret, "data")
	for key, want := range map[string]string{
		"master-key":      creds.MasterKey,
		"internal-secret": creds.InternalSecret,
		"bootstrap-token": creds.BootstrapToken,
	} {
		encoded, ok := data[key].(string)
		if !ok {
			t.Fatalf("secret data %q missing", key)
		}
		decoded, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			t.Fatalf("decode secret %q: %v", key, err)
		}
		if string(decoded) != want {
			t.Fatalf("secret %q = %q, want %q", key, decoded, want)
		}
	}

	control := findDoc(t, docs, "Deployment", "motherbase-control")
	if lookupString(t, control, "metadata", "namespace") != "custom-ns" {
		t.Fatalf("control namespace = %v", lookup(control, "metadata", "namespace"))
	}
	if lookupString(t, control, "spec", "strategy", "type") != "Recreate" {
		t.Fatalf("control strategy = %#v, want Recreate", lookup(control, "spec", "strategy"))
	}
	controlContainer := lookupSlice(t, control, "spec", "template", "spec", "containers")[0].(map[string]any)
	controlEnv := envByName(t, controlContainer)
	if lookupString(t, controlContainer, "image") != "motherbase:test" {
		t.Fatalf("control image = %q, want motherbase:test", lookup(controlContainer, "image"))
	}
	if lookupString(t, controlEnv["MOTHERBASE_NAMESPACE"], "value") != "custom-ns" ||
		lookupString(t, controlEnv["MOTHERBASE_IMAGE"], "value") != "motherbase:test" ||
		lookupString(t, controlEnv["MOTHERBASE_PUBLIC_URL"], "value") != "http://localhost:<host-port>" {
		t.Fatalf("control env namespace/image/public URL = %#v", controlEnv)
	}
	for name, key := range map[string]string{
		"MOTHERBASE_MASTER_KEY":      "master-key",
		"MOTHERBASE_INTERNAL_SECRET": "internal-secret",
		"MOTHERBASE_BOOTSTRAP_TOKEN": "bootstrap-token",
	} {
		if lookupString(t, controlEnv[name], "valueFrom", "secretKeyRef", "name") != "motherbase-secrets" ||
			lookupString(t, controlEnv[name], "valueFrom", "secretKeyRef", "key") != key {
			t.Fatalf("control env %s = %#v", name, controlEnv[name])
		}
	}
	if lookup(controlContainer, "securityContext", "runAsNonRoot") != true ||
		lookup(controlContainer, "securityContext", "allowPrivilegeEscalation") != false ||
		lookup(controlContainer, "securityContext", "readOnlyRootFilesystem") != true ||
		!reflect.DeepEqual(lookup(controlContainer, "securityContext", "capabilities", "drop"), []any{"ALL"}) {
		t.Fatalf("control security context = %#v", lookup(controlContainer, "securityContext"))
	}
	controlPodSecurity := lookupMap(t, control, "spec", "template", "spec", "securityContext")
	if lookupString(t, controlPodSecurity, "seccompProfile", "type") != "RuntimeDefault" {
		t.Fatalf("control pod security = %#v", controlPodSecurity)
	}

	isolate := findDoc(t, docs, "Deployment", "motherbase-isolate-runner")
	isolatePodSpec := lookupMap(t, isolate, "spec", "template", "spec")
	if isolatePodSpec["automountServiceAccountToken"] != false {
		t.Fatalf("isolate automountServiceAccountToken = %#v, want false", isolatePodSpec["automountServiceAccountToken"])
	}
	isolateContainer := lookupSlice(t, isolate, "spec", "template", "spec", "containers")[0].(map[string]any)
	if lookupString(t, isolateContainer, "image") != "motherbase:test" {
		t.Fatalf("isolate image = %q, want motherbase:test", lookup(isolateContainer, "image"))
	}
	isolateEnv := envByName(t, isolateContainer)
	if lookupString(t, isolateEnv["MOTHERBASE_INTERNAL_SECRET"], "valueFrom", "secretKeyRef", "key") != "internal-secret" {
		t.Fatalf("isolate secret env = %#v", isolateEnv["MOTHERBASE_INTERNAL_SECRET"])
	}
	if lookup(isolateContainer, "securityContext", "runAsNonRoot") != true ||
		lookup(isolateContainer, "securityContext", "allowPrivilegeEscalation") != false ||
		lookup(isolateContainer, "securityContext", "readOnlyRootFilesystem") != true ||
		!reflect.DeepEqual(lookup(isolateContainer, "securityContext", "capabilities", "drop"), []any{"ALL"}) {
		t.Fatalf("isolate security context = %#v", lookup(isolateContainer, "securityContext"))
	}

	controlNP := findDoc(t, docs, "NetworkPolicy", "motherbase-control")
	controlIngress := lookupSlice(t, controlNP, "spec", "ingress")
	if len(controlIngress) != 2 ||
		lookup(controlIngress[0], "from") != nil ||
		len(lookupSlice(t, controlIngress[0], "ports")) != 1 ||
		lookupString(t, controlIngress[0], "ports", "0", "protocol") != "TCP" ||
		lookupInt(t, controlIngress[0], "ports", "0", "port") != 8080 {
		t.Fatalf("control ingress rules = %#v, want all sources on TCP 8080 plus a restricted TCP 8443 rule", controlIngress)
	}
	restrictedTLSIngress, ok := controlIngress[1].(map[string]any)
	if !ok {
		t.Fatalf("control ingress[1] is not a map: %#v", controlIngress[1])
	}
	if len(lookupSlice(t, restrictedTLSIngress, "from")) != 2 ||
		lookupString(t, restrictedTLSIngress, "from", "0", "namespaceSelector", "matchLabels", "kubernetes.io/metadata.name") != "custom-ns" ||
		lookupString(t, restrictedTLSIngress, "from", "0", "podSelector", "matchLabels", "app.kubernetes.io/component") != "isolate-runner" ||
		lookupString(t, restrictedTLSIngress, "from", "1", "namespaceSelector", "matchLabels", "kubernetes.io/metadata.name") != "custom-ns" ||
		lookupString(t, restrictedTLSIngress, "from", "1", "podSelector", "matchLabels", "app.kubernetes.io/component") != "workload" ||
		len(lookupSlice(t, restrictedTLSIngress, "ports")) != 1 ||
		lookupString(t, restrictedTLSIngress, "ports", "0", "protocol") != "TCP" ||
		lookupInt(t, restrictedTLSIngress, "ports", "0", "port") != 8443 {
		t.Fatalf("control TLS ingress rule = %#v, want isolate-runner and workload pods only on TCP 8443", restrictedTLSIngress)
	}
	controlEgress := lookupSlice(t, controlNP, "spec", "egress")
	if len(controlEgress) != 2 {
		t.Fatalf("control egress rules = %#v", controlEgress)
	}
	if lookupString(t, controlEgress[0], "to", "0", "namespaceSelector", "matchLabels", "kubernetes.io/metadata.name") != "kube-system" ||
		lookupString(t, controlEgress[0], "ports", "0", "protocol") != "UDP" ||
		lookupInt(t, controlEgress[0], "ports", "0", "port") != 53 ||
		lookupString(t, controlEgress[0], "ports", "1", "protocol") != "TCP" ||
		lookupInt(t, controlEgress[0], "ports", "1", "port") != 53 {
		t.Fatalf("control DNS egress rule = %#v", controlEgress[0])
	}
	controlPorts := map[int]bool{}
	for _, raw := range lookupSlice(t, controlEgress[1], "ports") {
		port, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("control egress port entry = %#v", raw)
		}
		controlPorts[lookupInt(t, port, "port")] = true
	}
	for _, port := range []int{443, 6443, 8080, 8082} {
		if !controlPorts[port] {
			t.Fatalf("control egress ports = %#v, missing TCP %d", controlPorts, port)
		}
	}
	if lookup(controlEgress[1], "to") != nil {
		t.Fatalf("control egress rule restricted destinations unexpectedly: %#v", controlEgress[1])
	}

	isolateNP := findDoc(t, docs, "NetworkPolicy", "motherbase-isolate-runner")
	isolateIngress := lookupSlice(t, isolateNP, "spec", "ingress")
	if len(isolateIngress) != 2 {
		t.Fatalf("isolate ingress rules = %#v, want control on 8082 and probe on 8083", isolateIngress)
	}
	isolateControlIngress, ok := isolateIngress[0].(map[string]any)
	if !ok {
		t.Fatalf("isolate ingress[0] is not a map: %#v", isolateIngress[0])
	}
	if lookupString(t, isolateControlIngress, "from", "0", "namespaceSelector", "matchLabels", "kubernetes.io/metadata.name") != "custom-ns" ||
		lookupString(t, isolateControlIngress, "from", "0", "podSelector", "matchLabels", "app.kubernetes.io/component") != "control" ||
		lookupString(t, isolateControlIngress, "from", "0", "podSelector", "matchLabels", "app.kubernetes.io/name") != "motherbase" ||
		len(lookupSlice(t, isolateControlIngress, "from")) != 1 ||
		lookupString(t, isolateControlIngress, "ports", "0", "protocol") != "TCP" ||
		lookupInt(t, isolateControlIngress, "ports", "0", "port") != 8082 {
		t.Fatalf("isolate control ingress rule = %#v, want control pods only on 8082", isolateControlIngress)
	}
	isolateProbeIngress, ok := isolateIngress[1].(map[string]any)
	if !ok {
		t.Fatalf("isolate ingress[1] is not a map: %#v", isolateIngress[1])
	}
	if lookup(isolateProbeIngress, "from") != nil ||
		lookupString(t, isolateProbeIngress, "ports", "0", "protocol") != "TCP" ||
		lookupInt(t, isolateProbeIngress, "ports", "0", "port") != 8083 {
		t.Fatalf("isolate probe ingress rule = %#v, want any source on TCP 8083", isolateProbeIngress)
	}
	isolateEgress := lookupSlice(t, isolateNP, "spec", "egress")
	if len(isolateEgress) != 2 {
		t.Fatalf("isolate egress rules = %#v", isolateEgress)
	}
	if lookupString(t, isolateEgress[0], "to", "0", "namespaceSelector", "matchLabels", "kubernetes.io/metadata.name") != "kube-system" ||
		lookupInt(t, isolateEgress[0], "ports", "0", "port") != 53 ||
		lookupInt(t, isolateEgress[0], "ports", "1", "port") != 53 {
		t.Fatalf("isolate DNS egress rule = %#v", isolateEgress[0])
	}
	if lookupString(t, isolateEgress[1], "to", "0", "namespaceSelector", "matchLabels", "kubernetes.io/metadata.name") != "custom-ns" ||
		lookupString(t, isolateEgress[1], "to", "0", "podSelector", "matchLabels", "app.kubernetes.io/component") != "control" ||
		len(lookupSlice(t, isolateEgress[1], "ports")) != 1 ||
		lookupString(t, isolateEgress[1], "ports", "0", "protocol") != "TCP" ||
		lookupInt(t, isolateEgress[1], "ports", "0", "port") != 8443 {
		t.Fatalf("isolate control egress rule = %#v, want control pods only on the internal TLS port 8443", isolateEgress[1])
	}
}

func TestRenderManifestsCredentialsUniqueAndWellFormed(t *testing.T) {
	// Act
	manifestsA, credsA, err := renderManifestsWithGenerated(Options{})
	if err != nil {
		t.Fatalf("renderManifestsWithGenerated() error = %v", err)
	}
	manifestsB, credsB, err := renderManifestsWithGenerated(Options{})
	if err != nil {
		t.Fatalf("renderManifestsWithGenerated() second error = %v", err)
	}

	// Assert
	if credsA == credsB {
		t.Fatalf("credentials should differ between renders: %+v", credsA)
	}
	if bytes.Equal(manifestsA, manifestsB) {
		t.Fatalf("manifests should differ when secrets differ")
	}
	masterKey, err := base64.StdEncoding.DecodeString(credsA.MasterKey)
	if err != nil || len(masterKey) != 32 {
		t.Fatalf("master key = %q, err = %v", credsA.MasterKey, err)
	}
	internal, err := base64.RawURLEncoding.DecodeString(credsA.InternalSecret)
	if err != nil || len(internal) != 32 {
		t.Fatalf("internal secret = %q, err = %v", credsA.InternalSecret, err)
	}
	if !strings.HasPrefix(credsA.BootstrapToken, "mbadmin_") {
		t.Fatalf("bootstrap token = %q", credsA.BootstrapToken)
	}
	bootstrap, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(credsA.BootstrapToken, "mbadmin_"))
	if err != nil || len(bootstrap) != 32 {
		t.Fatalf("bootstrap token payload = %q, err = %v", credsA.BootstrapToken, err)
	}
}

func TestRenderManifestsValidation(t *testing.T) {
	tests := []struct {
		name string
		opts Options
	}{
		{name: "runtime", opts: Options{Runtime: "docker"}},
		{name: "namespace", opts: Options{Namespace: "Bad_NS"}},
		{name: "host port low", opts: Options{HostPort: -1}},
		{name: "host port high", opts: Options{HostPort: 70000}},
		{name: "bind address hostname", opts: Options{BindAddress: "example.com"}},
		{name: "k3s custom host port", opts: Options{Runtime: "k3s", HostPort: 8080}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			_, _, err := renderManifestsWithGenerated(tt.opts)

			// Assert
			if err == nil {
				t.Fatalf("renderManifestsWithGenerated(%+v) expected error", tt.opts)
			}
		})
	}
}

func TestRenderManifestsControlPublicURLByRuntime(t *testing.T) {
	tests := []struct {
		name string
		opts Options
		want string
	}{
		{name: "k3d default auto port", opts: Options{}, want: "http://localhost:<host-port>"},
		{name: "k3d custom port", opts: Options{HostPort: 9090}, want: "http://localhost:9090"},
		{name: "k3d explicit non-loopback bind", opts: Options{BindAddress: "192.168.1.20", HostPort: 9090}, want: "http://192.168.1.20:9090"},
		{name: "k3d localhost bind", opts: Options{BindAddress: "localhost"}, want: "http://localhost:<host-port>"},
		{name: "k3d ipv6 loopback bind", opts: Options{BindAddress: "::1"}, want: "http://localhost:<host-port>"},
		{name: "k3s", opts: Options{Runtime: "k3s"}, want: "http://localhost"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			manifests, _, err := renderManifestsWithGenerated(tt.opts)

			// Assert
			if err != nil {
				t.Fatalf("renderManifestsWithGenerated() error = %v", err)
			}
			docs := parseDocs(t, manifests)
			control := findDoc(t, docs, "Deployment", "motherbase-control")
			container := lookupSlice(t, control, "spec", "template", "spec", "containers")[0].(map[string]any)
			controlEnv := envByName(t, container)
			if got := lookupString(t, controlEnv["MOTHERBASE_PUBLIC_URL"], "value"); got != tt.want {
				t.Fatalf("MOTHERBASE_PUBLIC_URL = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestInstallerK3dFreshCluster(t *testing.T) {
	tests := []struct {
		name            string
		skipImageImport bool
	}{
		{name: "imports image"},
		{name: "skips image import", skipImageImport: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			runner := &fakeRunner{
				outputHook: func(name string, args []string) ([]byte, error) {
					if name == "k3d" && len(args) >= 2 && args[0] == "cluster" && args[1] == "get" {
						return nil, errors.New("No nodes found for given cluster")
					}
					if name == "k3d" && len(args) >= 3 && args[0] == "kubeconfig" && args[1] == "get" {
						return []byte("apiVersion: v1\nkind: Config\n"), nil
					}
					if name == "kubectl" {
						return nil, nil
					}
					return nil, errors.New("unexpected output call")
				},
			}
			var out, errOut bytes.Buffer
			installer := New(runner, &out, &errOut)
			checkedAddress := ""
			installer.checkHostPortFn = func(address string) error {
				checkedAddress = address
				return nil
			}

			// Act
			err := installer.Run(context.Background(), Options{
				ClusterName:     "mb-test",
				Namespace:       "mb-test",
				Image:           "motherbase:test",
				HostPort:        9090,
				SkipImageImport: tt.skipImageImport,
			})

			// Assert
			if err != nil {
				t.Fatalf("Run() error = %v, stderr = %s", err, errOut.String())
			}
			if checkedAddress != "127.0.0.1:9090" {
				t.Fatalf("preflight address = %q, want 127.0.0.1:9090", checkedAddress)
			}
			runs := runner.runCalls()
			create := findRunCall(runs, "k3d", "cluster", "create", "mb-test")
			if create == nil {
				t.Fatalf("missing cluster create call: %#v", runs)
			}
			for _, token := range []string{
				"-p", "127.0.0.1:9090:80@loadbalancer",
				"--k3s-arg", "--disable=traefik@server:0",
				"--runtime-label", "motherbase.io/owned=true@all",
				"--kubeconfig-update-default=false",
				"--kubeconfig-switch-context=false",
			} {
				if !slices.Contains(create.args, token) {
					t.Fatalf("create args = %#v, missing %q", create.args, token)
				}
			}
			importCall := findRunCall(runs, "k3d", "image", "import", "motherbase:test", "-c", "mb-test")
			if tt.skipImageImport {
				if importCall != nil {
					t.Fatalf("unexpected image import call: %#v", importCall)
				}
			} else if importCall == nil {
				t.Fatalf("missing image import call: %#v", runs)
			}
			apply := findRunCall(runs, "kubectl", "apply", "-f", "-")
			if apply == nil {
				t.Fatalf("missing apply call: %#v", runs)
			}
			kubeconfigIndex := slices.Index(apply.args, "--kubeconfig")
			if kubeconfigIndex < 0 || kubeconfigIndex+1 >= len(apply.args) {
				t.Fatalf("apply args missing kubeconfig: %#v", apply.args)
			}
			kubeconfigPath := apply.args[kubeconfigIndex+1]
			if !strings.Contains(apply.stdin, "kind: Namespace") || !strings.Contains(apply.stdin, "namespace: mb-test") {
				t.Fatalf("apply stdin missing manifests: %s", apply.stdin)
			}
			if _, err := os.Stat(kubeconfigPath); !os.IsNotExist(err) {
				t.Fatalf("temporary kubeconfig %s was not removed: %v", kubeconfigPath, err)
			}
			controlRollout := findRunCall(runs, "kubectl", "rollout", "status", "deployment/motherbase-control")
			if controlRollout == nil || !slices.Contains(controlRollout.args, kubeconfigPath) {
				t.Fatalf("missing control rollout call: %#v", runs)
			}
			if findRunCall(runs, "kubectl", "rollout", "status", "deployment/motherbase-isolate-runner") == nil {
				t.Fatalf("missing isolate rollout call: %#v", runs)
			}
			if !strings.Contains(out.String(), "http://localhost:9090") ||
				!strings.Contains(out.String(), "MOTHERBASE_API_URL=http://localhost:9090") {
				t.Fatalf("output missing URL: %s", out.String())
			}
			requireWorkloadURLOutput(t, out.String())
			docs := parseDocs(t, []byte(apply.stdin))
			secret := findDoc(t, docs, "Secret", "motherbase-secrets")
			encodedToken := lookupString(t, secret, "data", "bootstrap-token")
			decodedToken, err := base64.StdEncoding.DecodeString(encodedToken)
			if err != nil {
				t.Fatalf("decode token: %v", err)
			}
			if !strings.Contains(out.String(), "Bootstrap token: "+string(decodedToken)) {
				t.Fatalf("output missing bootstrap token: %s", out.String())
			}
			for _, call := range runner.calls {
				if call.name == "kubectl" && call.output {
					if !slices.Contains(call.args, "namespace") && !slices.Contains(call.args, "secret") {
						t.Fatalf("unexpected kubectl output call = %#v", call.args)
					}
					if !slices.Contains(call.args, "--ignore-not-found") {
						t.Fatalf("kubectl output call must use --ignore-not-found: %#v", call.args)
					}
				}
			}
		})
	}
}

func TestInstallerK3dExistingClusterReusesCredentials(t *testing.T) {
	// Arrange
	existing := credentials{
		MasterKey:      "existing-master-key",
		InternalSecret: "existing-internal-secret",
		BootstrapToken: "mbadmin_existingtoken",
	}
	secretJSON, err := json.Marshal(map[string]any{
		"metadata": map[string]any{
			"labels": map[string]string{"app.kubernetes.io/managed-by": "motherbase"},
		},
		"data": map[string]string{
			"master-key":      base64.StdEncoding.EncodeToString([]byte(existing.MasterKey)),
			"internal-secret": base64.StdEncoding.EncodeToString([]byte(existing.InternalSecret)),
			"bootstrap-token": base64.StdEncoding.EncodeToString([]byte(existing.BootstrapToken)),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	namespaceJSON := []byte(`{"metadata":{"labels":{"app.kubernetes.io/managed-by":"motherbase"}}}`)
	clusterJSON := makeClusterJSON(t, clusterFixture{
		name:     "existing",
		hostIP:   "127.0.0.1",
		hostPort: "19091",
		owned:    true,
	})
	var unexpectedOutputCalls []string
	runner := &fakeRunner{
		outputHook: func(name string, args []string) ([]byte, error) {
			if name == "k3d" && len(args) >= 2 && args[0] == "cluster" && args[1] == "get" {
				return clusterJSON, nil
			}
			if name == "kubectl" && len(args) >= 4 && args[2] == "get" && args[3] == "namespace" {
				return namespaceJSON, nil
			}
			if name == "kubectl" && len(args) >= 6 && args[4] == "get" && args[5] == "secret" {
				return secretJSON, nil
			}
			unexpectedOutputCalls = append(unexpectedOutputCalls, fmt.Sprintf("%s %v", name, args))
			return nil, fmt.Errorf("unexpected output call %s %v", name, args)
		},
	}
	var out, errOut bytes.Buffer
	installer := New(runner, &out, &errOut)
	installer.checkHostPortFn = func(string) error {
		return errors.New("existing cluster reuse should not preflight the occupied host port")
	}
	installer.allocateHostPortFn = func(string) (int, error) {
		return 0, errors.New("existing cluster reuse should not allocate a port")
	}

	// Act
	err = installer.Run(context.Background(), Options{
		ClusterName: "existing",
		Namespace:   "custom-ns",
		Kubeconfig:  "/tmp/custom-kubeconfig",
	})

	// Assert
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if len(unexpectedOutputCalls) != 0 {
		t.Fatalf("unexpected output calls = %v", unexpectedOutputCalls)
	}
	if !strings.Contains(out.String(), "http://localhost:19091") {
		t.Fatalf("output missing derived URL: %s", out.String())
	}
	requireWorkloadURLOutput(t, out.String())
	runs := runner.runCalls()
	for _, call := range runs {
		if call.name == "k3d" && len(call.args) > 1 && call.args[0] == "cluster" && call.args[1] == "create" {
			t.Fatalf("existing cluster should not be created: %#v", call)
		}
	}
	if findRunCall(runs, "k3d", "image", "import", "-c", "existing") == nil {
		t.Fatalf("missing image import call: %#v", runs)
	}
	apply := findRunCall(runs, "kubectl", "--kubeconfig", "/tmp/custom-kubeconfig", "apply", "-f", "-")
	if apply == nil {
		t.Fatalf("missing apply call: %#v", runs)
	}
	if !strings.Contains(apply.stdin, "value: http://localhost:19091") {
		t.Fatalf("manifests do not use derived host port:\n%s", apply.stdin)
	}
	docs := parseDocs(t, []byte(apply.stdin))
	secret := findDoc(t, docs, "Secret", "motherbase-secrets")
	for key, want := range map[string]string{
		"master-key":      existing.MasterKey,
		"internal-secret": existing.InternalSecret,
		"bootstrap-token": existing.BootstrapToken,
	} {
		decoded, err := base64.StdEncoding.DecodeString(lookupString(t, secret, "data", key))
		if err != nil {
			t.Fatalf("decode %s: %v", key, err)
		}
		if string(decoded) != want {
			t.Fatalf("secret %s = %q, want %q", key, decoded, want)
		}
	}
	if !strings.Contains(out.String(), existing.BootstrapToken) {
		t.Fatalf("output missing reused bootstrap token: %s", out.String())
	}
	if findRunCall(runs, "kubectl", "rollout", "status", "deployment/motherbase-control") == nil ||
		findRunCall(runs, "kubectl", "rollout", "status", "deployment/motherbase-isolate-runner") == nil {
		t.Fatalf("missing rollout calls: %#v", runs)
	}
}

func TestInstallerK3dMissingBinary(t *testing.T) {
	tests := []struct {
		name      string
		opts      Options
		missing   string
		wantError []string
	}{
		{
			name:      "k3d missing",
			opts:      Options{},
			missing:   "k3d",
			wantError: []string{"k3d"},
		},
		{
			name:      "k3s missing without install flag",
			opts:      Options{Runtime: "k3s"},
			missing:   "k3s",
			wantError: []string{"k3s", "install-k3s"},
		},
		{
			name:      "k3s missing kubectl",
			opts:      Options{Runtime: "k3s"},
			missing:   "kubectl",
			wantError: []string{"kubectl"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			runner := &fakeRunner{
				pathHook: func(name string) (string, error) {
					if name == tt.missing {
						return "", errors.New("not found")
					}
					return "/usr/bin/" + name, nil
				},
			}
			installer := New(runner, io.Discard, io.Discard)

			// Act
			err := installer.Run(context.Background(), tt.opts)

			// Assert
			if err == nil {
				t.Fatalf("Run() error = nil, want substrings %v", tt.wantError)
			}
			for _, want := range tt.wantError {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("Run() error = %v, want substring %q", err, want)
				}
			}
			if len(runner.runCalls()) != 0 {
				t.Fatalf("unexpected run calls: %#v", runner.runCalls())
			}
		})
	}
}

func TestInstallerK3sInstallFlagIsDisabledAndPreflightsPorts(t *testing.T) {
	tests := []struct {
		name        string
		checkPort   func(address string) error
		opts        Options
		wantChecked []string
		wantError   []string
	}{
		{
			name:        "disabled and preflights ports",
			checkPort:   func(string) error { return nil },
			opts:        Options{Runtime: "k3s", Namespace: "prod", Kubeconfig: "/tmp/k3s-kubeconfig", InstallK3S: true},
			wantChecked: []string{"0.0.0.0:80", "0.0.0.0:443"},
			wantError:   []string{"disabled", "checksum-verified", "v1.35.5+k3s1"},
		},
		{
			name: "occupied port 80",
			checkPort: func(address string) error {
				if address == "0.0.0.0:80" {
					return syscall.EADDRINUSE
				}
				return nil
			},
			opts:      Options{Runtime: "k3s", InstallK3S: true},
			wantError: []string{"port 80", "unavailable"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			runner := &fakeRunner{
				pathHook: func(name string) (string, error) {
					if name == "k3s" {
						return "", errors.New("not found")
					}
					return "/usr/bin/" + name, nil
				},
			}
			var checked []string
			installer := New(runner, io.Discard, io.Discard)
			installer.checkHostPortFn = func(address string) error {
				checked = append(checked, address)
				return tt.checkPort(address)
			}

			// Act
			err := installer.Run(context.Background(), tt.opts)

			// Assert
			if err == nil {
				t.Fatalf("Run() error = nil, want substrings %v", tt.wantError)
			}
			for _, want := range tt.wantError {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("Run() error = %v, want substring %q", err, want)
				}
			}
			if tt.wantChecked != nil && !reflect.DeepEqual(checked, tt.wantChecked) {
				t.Fatalf("preflight ports = %v, want %v", checked, tt.wantChecked)
			}
			for _, call := range runner.runCalls() {
				if call.name == "sh" {
					t.Fatalf("unpinned shell install must not run: %#v", call)
				}
			}
			if len(runner.runCalls()) != 0 {
				t.Fatalf("unexpected run calls: %#v", runner.runCalls())
			}
		})
	}
}

func TestInstallerK3sPreinstalledFlowAndKubeconfigResolution(t *testing.T) {
	tests := []struct {
		name          string
		prepare       func(t *testing.T) (kubeconfig string, hookReadable bool)
		opts          Options
		wantNamespace string
	}{
		{
			name: "default path",
			prepare: func(t *testing.T) (string, bool) {
				t.Setenv("KUBECONFIG", "")
				return "/etc/rancher/k3s/k3s.yaml", true
			},
			opts:          Options{Runtime: "k3s", Namespace: "prod"},
			wantNamespace: "prod",
		},
		{
			name: "env path",
			prepare: func(t *testing.T) (string, bool) {
				kubeconfigPath := filepath.Join(t.TempDir(), "kubeconfig")
				if err := os.WriteFile(kubeconfigPath, []byte("apiVersion: v1\nkind: Config\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				t.Setenv("KUBECONFIG", kubeconfigPath)
				return kubeconfigPath, false
			},
			opts:          Options{Runtime: "k3s"},
			wantNamespace: "motherbase",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			wantKubeconfig, hookReadable := tt.prepare(t)
			runner := &fakeRunner{
				outputHook: func(name string, args []string) ([]byte, error) {
					if name == "kubectl" {
						return nil, nil
					}
					return nil, errors.New("unexpected output call")
				},
			}
			var out bytes.Buffer
			installer := New(runner, &out, io.Discard)
			if hookReadable {
				installer.kubeconfigReadableFn = func(string) error { return nil }
			}

			// Act
			err := installer.Run(context.Background(), tt.opts)

			// Assert
			if err != nil {
				t.Fatalf("Run() error = %v", err)
			}
			runs := runner.runCalls()
			apply := findRunCall(runs, "kubectl", "apply", "-f", "-")
			if apply == nil {
				t.Fatalf("missing apply call: %#v", runs)
			}
			kubeconfigIndex := slices.Index(apply.args, "--kubeconfig")
			if kubeconfigIndex < 0 || kubeconfigIndex+1 >= len(apply.args) || apply.args[kubeconfigIndex+1] != wantKubeconfig {
				t.Fatalf("apply args = %#v, want --kubeconfig %s", apply.args, wantKubeconfig)
			}
			if !strings.Contains(apply.stdin, "namespace: "+tt.wantNamespace) || !strings.Contains(apply.stdin, "kind: StorageClass") {
				t.Fatalf("apply stdin missing manifests: %s", apply.stdin)
			}
			if findRunCall(runs, "kubectl", "rollout", "status", "deployment/motherbase-control") == nil ||
				findRunCall(runs, "kubectl", "rollout", "status", "deployment/motherbase-isolate-runner") == nil {
				t.Fatalf("missing rollout calls: %#v", runs)
			}
			if !strings.Contains(out.String(), "Service motherbase-control") ||
				!strings.Contains(out.String(), "namespace "+tt.wantNamespace) ||
				!strings.Contains(out.String(), "port 80") ||
				!strings.Contains(out.String(), "Bootstrap token: mbadmin_") {
				t.Fatalf("output missing service summary: %s", out.String())
			}
			requireWorkloadURLOutput(t, out.String())
		})
	}
}

func TestInstallerK3sPreflightRejectsTraefikAndUnreadableKubeconfig(t *testing.T) {
	t.Run("traefik enabled", func(t *testing.T) {
		// Arrange
		kubeconfigPath := filepath.Join(t.TempDir(), "kubeconfig")
		if err := os.WriteFile(kubeconfigPath, []byte("apiVersion: v1\nkind: Config\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		runner := &fakeRunner{
			outputHook: func(name string, args []string) ([]byte, error) {
				if name == "kubectl" && slices.Contains(args, "traefik") {
					return []byte(`{"kind":"Service","metadata":{"name":"traefik"}}`), nil
				}
				return nil, errors.New("unexpected output call")
			},
		}
		installer := New(runner, io.Discard, io.Discard)

		// Act
		err := installer.Run(context.Background(), Options{Runtime: "k3s", Kubeconfig: kubeconfigPath})

		// Assert
		if err == nil || !strings.Contains(err.Error(), "Traefik") {
			t.Fatalf("Run() error = %v, want Traefik error", err)
		}
		if len(runner.runCalls()) != 0 {
			t.Fatalf("unexpected run calls: %#v", runner.runCalls())
		}
	})

	t.Run("unreadable kubeconfig", func(t *testing.T) {
		// Arrange
		missingPath := filepath.Join(t.TempDir(), "missing-kubeconfig")
		runner := &fakeRunner{}

		// Act
		err := New(runner, io.Discard, io.Discard).Run(context.Background(), Options{Runtime: "k3s", Kubeconfig: missingPath})

		// Assert
		if err == nil || !strings.Contains(err.Error(), missingPath) || !strings.Contains(err.Error(), "not readable") {
			t.Fatalf("Run() error = %v, want actionable readability error", err)
		}
		if len(runner.calls) != 0 {
			t.Fatalf("unexpected calls: %#v", runner.calls)
		}
	})
}

func TestInstallerDryRunMakesNoRunnerCalls(t *testing.T) {
	// Arrange
	runner := &fakeRunner{}
	var out, errOut bytes.Buffer
	installer := New(runner, &out, &errOut)

	// Act
	err := installer.Run(context.Background(), Options{DryRun: true})

	// Assert
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if len(runner.calls) != 0 || len(runner.pathCalls) != 0 {
		t.Fatalf("dry-run should not call runner: calls=%#v paths=%#v", runner.calls, runner.pathCalls)
	}
	if errOut.Len() != 0 {
		t.Fatalf("dry-run stderr = %q, want empty", errOut.String())
	}
	if strings.Contains(out.String(), "mbadmin_") {
		t.Fatalf("dry-run output contains generated bootstrap token material")
	}
	if !strings.Contains(out.String(), placeholderSecretValue) {
		t.Fatalf("dry-run output missing clear secret placeholder")
	}
	docs := parseDocs(t, out.Bytes())
	if len(docs) != 15 {
		t.Fatalf("dry-run document count = %d, want 15", len(docs))
	}
	internalTLS := findDoc(t, docs, "Secret", "motherbase-internal-tls")
	if lookupString(t, internalTLS, "type") != "kubernetes.io/tls" {
		t.Fatalf("dry-run internal TLS secret type = %#v, want kubernetes.io/tls", lookup(internalTLS, "type"))
	}
	for _, key := range []string{"tls.crt", "tls.key", "ca.crt"} {
		if got := lookupString(t, internalTLS, "stringData", key); got != placeholderSecretValue {
			t.Fatalf("dry-run internal TLS secret stringData %s = %q, want placeholder %q", key, got, placeholderSecretValue)
		}
	}
	ingress := findDoc(t, docs, "Ingress", "motherbase")
	hosts := map[string]bool{}
	for _, rule := range lookupSlice(t, ingress, "spec", "rules") {
		if host, ok := rule.(map[string]any)["host"].(string); ok {
			hosts[host] = true
		}
	}
	if !hosts["localhost"] || !hosts["mb.localhost"] {
		t.Fatalf("dry-run Ingress rules = %v, want admin host localhost and workload host mb.localhost", hosts)
	}
	secret := findDoc(t, docs, "Secret", "motherbase-secrets")
	for _, key := range []string{"master-key", "internal-secret", "bootstrap-token"} {
		if got := lookupString(t, secret, "stringData", key); got != placeholderSecretValue {
			t.Fatalf("dry-run secret stringData %s = %q, want placeholder %q", key, got, placeholderSecretValue)
		}
		decoded, decodeErr := base64.StdEncoding.DecodeString(lookupString(t, secret, "data", key))
		if decodeErr != nil || string(decoded) != placeholderSecretValue {
			t.Fatalf("dry-run secret data %s = %q, %v; want base64 placeholder", key, decoded, decodeErr)
		}
	}
	if !strings.Contains(out.String(), "kind: StorageClass") || !strings.Contains(out.String(), "name: motherbase-fast") {
		t.Fatalf("dry-run output missing fast StorageClass")
	}
	_, placeholder, err := renderManifestsWithGenerated(Options{DryRun: true})
	if err != nil {
		t.Fatalf("renderManifestsWithGenerated(DryRun) error = %v", err)
	}
	wantPlaceholder := credentials{
		MasterKey:      placeholderSecretValue,
		InternalSecret: placeholderSecretValue,
		BootstrapToken: placeholderSecretValue,
	}
	if placeholder != wantPlaceholder {
		t.Fatalf("dry-run credentials = %+v, want placeholders", placeholder)
	}

	var secondOut, secondErr bytes.Buffer
	second := New(&fakeRunner{}, &secondOut, &secondErr)
	if err := second.Run(context.Background(), Options{DryRun: true}); err != nil {
		t.Fatalf("second dry-run error = %v", err)
	}
	if out.String() != secondOut.String() {
		t.Fatalf("dry-run output must be deterministic placeholders, not generated secrets")
	}
}

func TestDeployBaseManifestMatchesRenderDefaults(t *testing.T) {
	// Arrange
	sampleBytes, err := os.ReadFile("../../deploy/k8s/base.yaml")
	if err != nil {
		t.Fatalf("read deploy sample: %v", err)
	}
	if !strings.Contains(string(sampleBytes), "REPLACE_ME") {
		t.Fatalf("deploy sample should contain placeholder secrets")
	}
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

	// Act
	sampleDocs := parseDocs(t, sampleBytes)
	renderedDocs := parseDocs(t, rendered)
	findDoc(t, renderedDocs, "StorageClass", "motherbase-fast")

	// Assert
	sampleSecret := findDoc(t, sampleDocs, "Secret", "motherbase-secrets")
	sampleStringData := lookupMap(t, sampleSecret, "stringData")
	encodedPlaceholder := base64.StdEncoding.EncodeToString([]byte("REPLACE_ME"))
	normalizedData := make(map[string]any, len(sampleStringData))
	for key, raw := range sampleStringData {
		if raw != "REPLACE_ME" {
			t.Fatalf("sample stringData %q = %#v, want REPLACE_ME", key, raw)
		}
		normalizedData[key] = encodedPlaceholder
	}
	delete(sampleSecret, "stringData")
	sampleSecret["data"] = normalizedData
	if !reflect.DeepEqual(sampleDocs, renderedDocs) {
		t.Fatalf("deploy/k8s/base.yaml does not match renderManifestsWithGenerated defaults:\nsample=%#v\nrendered=%#v", sampleDocs, renderedDocs)
	}
}

func freshClusterOutputHook(t *testing.T, dockerOutput string) func(string, []string) ([]byte, error) {
	t.Helper()
	return func(name string, args []string) ([]byte, error) {
		if name == "k3d" && len(args) >= 2 && args[0] == "cluster" && args[1] == "get" {
			return nil, errors.New("No nodes found for given cluster")
		}
		if name == "k3d" && len(args) >= 2 && args[0] == "kubeconfig" && args[1] == "get" {
			return []byte("apiVersion: v1\nkind: Config\n"), nil
		}
		if name == "docker" && len(args) >= 1 && args[0] == "ps" {
			return []byte(dockerOutput), nil
		}
		if name == "kubectl" {
			return nil, nil
		}
		return nil, fmt.Errorf("unexpected output call %s %v", name, args)
	}
}

func TestInstallerK3dExplicitPortOccupiedFailsBeforeCreate(t *testing.T) {
	// Arrange
	runner := &fakeRunner{
		outputHook: freshClusterOutputHook(t, "k3d-cutius-dev-serverlb\t0.0.0.0:8080->80/tcp, [::]:8080->80/tcp\n"),
	}
	installer := New(runner, io.Discard, io.Discard)
	checkedAddress := ""
	installer.checkHostPortFn = func(address string) error {
		checkedAddress = address
		return syscall.EADDRINUSE
	}

	// Act
	err := installer.Run(context.Background(), Options{ClusterName: "mb-test", HostPort: 8080})

	// Assert
	if err == nil {
		t.Fatal("Run() expected port conflict error")
	}
	if checkedAddress != "127.0.0.1:8080" {
		t.Fatalf("checked address = %q, want 127.0.0.1:8080", checkedAddress)
	}
	for _, want := range []string{"8080", "k3d-cutius-dev-serverlb", "--host-port"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q missing %q", err.Error(), want)
		}
	}
	if len(runner.runCalls()) != 0 {
		t.Fatalf("must not create a cluster on occupied port: %#v", runner.runCalls())
	}
	dockerCallFound := false
	for _, call := range runner.calls {
		if call.output && call.name == "docker" && slices.Contains(call.args, "ps") {
			dockerCallFound = true
		}
	}
	if !dockerCallFound {
		t.Fatalf("expected docker ps inspection to identify the occupant")
	}
}

func TestInstallerK3dDefaultAutoSelectsFreeLoopbackPort(t *testing.T) {
	// Arrange
	runner := &fakeRunner{outputHook: freshClusterOutputHook(t, "")}
	var out bytes.Buffer
	installer := New(runner, &out, io.Discard)
	installer.allocateHostPortFn = func(address string) (int, error) {
		if address != "127.0.0.1:0" {
			t.Fatalf("allocation address = %q, want 127.0.0.1:0", address)
		}
		return 19443, nil
	}
	installer.checkHostPortFn = func(address string) error {
		t.Fatalf("explicit port preflight should not run for auto-selected port: %s", address)
		return nil
	}

	// Act
	err := installer.Run(context.Background(), Options{ClusterName: "mb-test"})

	// Assert
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	runs := runner.runCalls()
	create := findRunCall(runs, "k3d", "cluster", "create", "mb-test")
	if create == nil {
		t.Fatalf("missing create call: %#v", runs)
	}
	if !slices.Contains(create.args, "127.0.0.1:19443:80@loadbalancer") {
		t.Fatalf("create args do not use auto-selected loopback port: %#v", create.args)
	}
	if slices.Contains(create.args, "8080") {
		t.Fatalf("create args still contain hardcoded 8080: %#v", create.args)
	}
	apply := findRunCall(runs, "kubectl", "apply", "-f", "-")
	if apply == nil || !strings.Contains(apply.stdin, "value: http://localhost:19443") {
		t.Fatalf("apply manifests do not use auto-selected port: %#v", apply)
	}
	if !strings.Contains(out.String(), "http://localhost:19443") {
		t.Fatalf("output missing auto-selected URL: %s", out.String())
	}
	requireWorkloadURLOutput(t, out.String())
}

func TestInstallerK3dBindAddressNormalizationAndMapping(t *testing.T) {
	tests := []struct {
		name        string
		bindAddress string
		wantChecked string
		wantMapping string
	}{
		{name: "explicit IPv4 bind", bindAddress: "0.0.0.0", wantChecked: "0.0.0.0:9090", wantMapping: "0.0.0.0:9090:80@loadbalancer"},
		{name: "IPv6 loopback bind", bindAddress: "::1", wantChecked: "[::1]:9090", wantMapping: "[::1]:9090:80@loadbalancer"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			runner := &fakeRunner{outputHook: freshClusterOutputHook(t, "")}
			installer := New(runner, io.Discard, io.Discard)
			checkedAddress := ""
			installer.checkHostPortFn = func(address string) error {
				checkedAddress = address
				return nil
			}

			// Act
			err := installer.Run(context.Background(), Options{ClusterName: "mb-test", BindAddress: tt.bindAddress, HostPort: 9090})

			// Assert
			if err != nil {
				t.Fatalf("Run() error = %v", err)
			}
			if checkedAddress != tt.wantChecked {
				t.Fatalf("checked address = %q, want %q", checkedAddress, tt.wantChecked)
			}
			runs := runner.runCalls()
			create := findRunCall(runs, "k3d", "cluster", "create", "mb-test")
			if create == nil {
				t.Fatalf("missing create call: %#v", runs)
			}
			if !slices.Contains(create.args, tt.wantMapping) {
				t.Fatalf("create args = %#v, missing mapping %q", create.args, tt.wantMapping)
			}
		})
	}
}

func TestInstallerK3dExistingClusterValidation(t *testing.T) {
	tests := []struct {
		name       string
		fixture    clusterFixture
		rawCluster []byte
		clusterErr error
		opts       Options
		wantErr    string
		accept     bool
		wantURL    string
	}{
		{
			name:    "foreign cluster without ownership label",
			fixture: clusterFixture{name: "existing", hostIP: "127.0.0.1", hostPort: "19090"},
			wantErr: "not owned by MotherBase",
		},
		{
			name: "Traefik enabled",
			fixture: clusterFixture{
				name: "existing", hostIP: "127.0.0.1", hostPort: "19090", owned: true, traefikEnabled: true,
			},
			wantErr: "Traefik",
		},
		{
			name: "missing load balancer",
			fixture: clusterFixture{
				name: "existing", hostIP: "127.0.0.1", hostPort: "19090", owned: true, noLoadBalancer: true,
			},
			wantErr: "load balancer",
		},
		{
			name: "missing host port mapping",
			fixture: clusterFixture{
				name: "existing", hostIP: "127.0.0.1", hostPort: "19090", owned: true, omitPort: true,
			},
			wantErr: "80/tcp",
		},
		{
			name: "requested port mismatch",
			fixture: clusterFixture{
				name: "existing", hostIP: "127.0.0.1", hostPort: "19090", owned: true,
			},
			opts:    Options{HostPort: 8888},
			wantErr: "--host-port",
		},
		{
			name: "bind address mismatch",
			fixture: clusterFixture{
				name: "existing", hostIP: "0.0.0.0", hostPort: "19090", owned: true,
			},
			wantErr: "--bind-address",
		},
		{
			name:       "invalid metadata JSON",
			rawCluster: []byte("not-json"),
			wantErr:    "parse cluster metadata",
		},
		{
			name:       "cluster inspect error is not treated as missing",
			clusterErr: errors.New("docker daemon unavailable"),
			wantErr:    "docker daemon unavailable",
		},
		{
			name: "explicit matching port reused",
			fixture: clusterFixture{
				name: "existing", hostIP: "127.0.0.1", hostPort: "19090", owned: true,
			},
			opts:    Options{HostPort: 19090, SkipImageImport: true},
			accept:  true,
			wantURL: "value: http://localhost:19090",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			clusterJSON := tt.rawCluster
			if clusterJSON == nil && tt.fixture.name != "" {
				clusterJSON = makeClusterJSON(t, tt.fixture)
			}
			runner := &fakeRunner{
				outputHook: func(name string, args []string) ([]byte, error) {
					if name == "k3d" && len(args) >= 2 && args[0] == "cluster" && args[1] == "get" {
						return clusterJSON, tt.clusterErr
					}
					if tt.accept && name == "kubectl" {
						return nil, nil
					}
					return nil, fmt.Errorf("unexpected output call %s %v", name, args)
				},
			}
			opts := tt.opts
			opts.ClusterName = "existing"
			opts.Kubeconfig = "/tmp/kubeconfig"
			installer := New(runner, io.Discard, io.Discard)
			if tt.accept {
				installer.checkHostPortFn = func(string) error {
					return errors.New("reused cluster port preflight must not run")
				}
			}

			// Act
			err := installer.Run(context.Background(), opts)

			// Assert
			if tt.accept {
				if err != nil {
					t.Fatalf("Run() error = %v", err)
				}
				runs := runner.runCalls()
				for _, call := range runs {
					if call.name == "k3d" {
						t.Fatalf("reused cluster should not issue k3d run calls: %#v", call)
					}
				}
				apply := findRunCall(runs, "kubectl", "apply", "-f", "-")
				if apply == nil {
					t.Fatalf("missing apply call: %#v", runs)
				}
				if !strings.Contains(apply.stdin, tt.wantURL) {
					t.Fatalf("apply stdin missing %q:\n%s", tt.wantURL, apply.stdin)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Run() error = %v, want substring %q", err, tt.wantErr)
			}
			if len(runner.runCalls()) != 0 {
				t.Fatalf("rejected cluster must not be modified: %#v", runner.runCalls())
			}
		})
	}
}

func TestInstallerK3dTransactionalCleanupOnFailure(t *testing.T) {
	tests := []struct {
		name      string
		failStage string
		wantErr   string
	}{
		{name: "image import fails", failStage: "import", wantErr: "import image"},
		{name: "apply fails", failStage: "apply", wantErr: "apply manifests"},
		{name: "rollout fails", failStage: "rollout", wantErr: "wait for deployment"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			runner := &fakeRunner{outputHook: freshClusterOutputHook(t, "")}
			var errOut bytes.Buffer
			installer := New(runner, io.Discard, &errOut)
			installer.checkHostPortFn = func(string) error { return nil }
			var tempKubeconfig string
			runner.runHook = func(_ int, name string, args []string, _ []byte) error {
				if name == "k3d" && len(args) > 1 && args[0] == "image" && args[1] == "import" && tt.failStage == "import" {
					return errors.New("import boom")
				}
				if name == "kubectl" && slices.Contains(args, "apply") {
					tempKubeconfig = args[1]
					if tt.failStage == "apply" {
						return errors.New("apply boom")
					}
				}
				if name == "kubectl" && slices.Contains(args, "rollout") && tt.failStage == "rollout" {
					return errors.New("rollout boom")
				}
				return nil
			}

			// Act
			err := installer.Run(context.Background(), Options{ClusterName: "mb-new", HostPort: 19090})

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Run() error = %v, want %q", err, tt.wantErr)
			}
			runs := runner.runCalls()
			deleteCall := findRunCall(runs, "k3d", "cluster", "delete")
			if deleteCall == nil || !slices.Contains(deleteCall.args, "mb-new") {
				t.Fatalf("newly created cluster was not deleted on failure: %#v", runs)
			}
			if tempKubeconfig != "" {
				if _, statErr := os.Stat(tempKubeconfig); !os.IsNotExist(statErr) {
					t.Fatalf("temporary kubeconfig %s not cleaned up: %v", tempKubeconfig, statErr)
				}
			}
		})
	}
}

func TestInstallerK3dCleanupFailureDoesNotMaskOriginalError(t *testing.T) {
	// Arrange
	runner := &fakeRunner{outputHook: freshClusterOutputHook(t, "")}
	var errOut bytes.Buffer
	installer := New(runner, io.Discard, &errOut)
	installer.checkHostPortFn = func(string) error { return nil }
	runner.runHook = func(_ int, name string, args []string, _ []byte) error {
		if name == "k3d" && len(args) > 1 && args[0] == "image" {
			return errors.New("import original")
		}
		if name == "k3d" && len(args) > 1 && args[0] == "cluster" && args[1] == "delete" {
			return errors.New("delete also failed")
		}
		return nil
	}

	// Act
	err := installer.Run(context.Background(), Options{ClusterName: "mb-new", HostPort: 19090})

	// Assert
	if err == nil || !strings.Contains(err.Error(), "import original") {
		t.Fatalf("Run() error = %v, want original import error", err)
	}
	if strings.Contains(err.Error(), "delete also failed") {
		t.Fatalf("cleanup error masked original error: %v", err)
	}
	if !strings.Contains(errOut.String(), "delete also failed") {
		t.Fatalf("cleanup failure not reported to stderr: %s", errOut.String())
	}
}

func TestInstallerK3dReusedClusterFailureDoesNotDelete(t *testing.T) {
	// Arrange
	clusterJSON := makeClusterJSON(t, clusterFixture{
		name: "existing", hostIP: "127.0.0.1", hostPort: "19090", owned: true,
	})
	runner := &fakeRunner{
		outputHook: func(name string, args []string) ([]byte, error) {
			if name == "k3d" && len(args) >= 2 && args[0] == "cluster" && args[1] == "get" {
				return clusterJSON, nil
			}
			if name == "kubectl" {
				return nil, nil
			}
			return nil, fmt.Errorf("unexpected output call %s %v", name, args)
		},
	}
	runner.runHook = func(_ int, name string, args []string, _ []byte) error {
		if name == "kubectl" && slices.Contains(args, "apply") {
			return errors.New("apply failed")
		}
		return nil
	}
	installer := New(runner, io.Discard, io.Discard)

	// Act
	err := installer.Run(context.Background(), Options{
		ClusterName:     "existing",
		Kubeconfig:      "/tmp/kubeconfig",
		SkipImageImport: true,
	})

	// Assert
	if err == nil || !strings.Contains(err.Error(), "apply failed") {
		t.Fatalf("Run() error = %v", err)
	}
	if findRunCall(runner.runCalls(), "k3d", "cluster", "delete") != nil {
		t.Fatalf("reused cluster must never be deleted: %#v", runner.runCalls())
	}
}

func TestInstallerK3dCancelCleansTempKubeconfig(t *testing.T) {
	// Arrange
	ctx, cancel := context.WithCancel(context.Background())
	runner := &fakeRunner{outputHook: freshClusterOutputHook(t, "")}
	installer := New(runner, io.Discard, io.Discard)
	installer.checkHostPortFn = func(string) error { return nil }
	var tempKubeconfig string
	runner.runHook = func(_ int, name string, args []string, _ []byte) error {
		if name == "kubectl" && slices.Contains(args, "apply") {
			tempKubeconfig = args[1]
			cancel()
			return ctx.Err()
		}
		return nil
	}

	// Act
	err := installer.Run(ctx, Options{ClusterName: "mb-new", HostPort: 19090})

	// Assert
	if !errors.Is(err, context.Canceled) && (err == nil || !strings.Contains(err.Error(), "context canceled")) {
		t.Fatalf("Run() error = %v, want context canceled", err)
	}
	if tempKubeconfig == "" {
		t.Fatal("apply was not reached")
	}
	if _, statErr := os.Stat(tempKubeconfig); !os.IsNotExist(statErr) {
		t.Fatalf("temporary kubeconfig %s not cleaned after cancellation: %v", tempKubeconfig, statErr)
	}
}

func TestInstallerResolveCredentialsFailClosed(t *testing.T) {
	secretJSON := func(data map[string]string, managedBy string) []byte {
		labels := map[string]string{}
		if managedBy != "" {
			labels["app.kubernetes.io/managed-by"] = managedBy
		}
		value, err := json.Marshal(map[string]any{
			"metadata": map[string]any{"labels": labels},
			"data":     data,
		})
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	validData := func() map[string]string {
		return map[string]string{
			"master-key":      base64.StdEncoding.EncodeToString([]byte("master")),
			"internal-secret": base64.StdEncoding.EncodeToString([]byte("internal")),
			"bootstrap-token": base64.StdEncoding.EncodeToString([]byte("mbadmin_existing")),
		}
	}
	tests := []struct {
		name         string
		namespaceOut []byte
		namespaceErr error
		secretOut    []byte
		secretErr    error
		wantErr      string
	}{
		{name: "namespace kubectl error", namespaceErr: errors.New("rbac forbidden"), wantErr: "rbac forbidden"},
		{name: "namespace invalid JSON", namespaceOut: []byte("{bad"), wantErr: "parse namespace"},
		{name: "foreign namespace", namespaceOut: []byte(`{"metadata":{"labels":{"app.kubernetes.io/managed-by":"other"}}}`), wantErr: "not managed by MotherBase"},
		{name: "secret kubectl error", secretErr: errors.New("connection refused"), wantErr: "connection refused"},
		{name: "secret invalid JSON", secretOut: []byte("{bad"), wantErr: "parse existing secret"},
		{
			name: "secret invalid base64",
			secretOut: secretJSON(map[string]string{
				"master-key":      "%%%notbase64",
				"internal-secret": base64.StdEncoding.EncodeToString([]byte("internal")),
				"bootstrap-token": base64.StdEncoding.EncodeToString([]byte("mbadmin_existing")),
			}, "motherbase"),
			wantErr: "invalid base64",
		},
		{
			name: "secret missing bootstrap-token",
			secretOut: secretJSON(map[string]string{
				"master-key":      base64.StdEncoding.EncodeToString([]byte("master")),
				"internal-secret": base64.StdEncoding.EncodeToString([]byte("internal")),
			}, "motherbase"),
			wantErr: "missing required key",
		},
		{
			name: "secret missing master-key",
			secretOut: secretJSON(map[string]string{
				"internal-secret": base64.StdEncoding.EncodeToString([]byte("internal")),
				"bootstrap-token": base64.StdEncoding.EncodeToString([]byte("mbadmin_existing")),
			}, "motherbase"),
			wantErr: "master-key",
		},
		{
			name: "secret empty internal-secret",
			secretOut: secretJSON(map[string]string{
				"master-key":      base64.StdEncoding.EncodeToString([]byte("master")),
				"internal-secret": "",
				"bootstrap-token": base64.StdEncoding.EncodeToString([]byte("mbadmin_existing")),
			}, "motherbase"),
			wantErr: "internal-secret",
		},
		{
			name:      "secret foreign owner",
			secretOut: secretJSON(validData(), "other"),
			wantErr:   "not managed by MotherBase",
		},
		{
			name:      "secret missing owner label",
			secretOut: secretJSON(validData(), ""),
			wantErr:   "not managed by MotherBase",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			clusterJSON := makeClusterJSON(t, clusterFixture{
				name: "existing", hostIP: "127.0.0.1", hostPort: "19090", owned: true,
			})
			runner := &fakeRunner{
				outputHook: func(name string, args []string) ([]byte, error) {
					if name == "k3d" && len(args) >= 2 && args[0] == "cluster" && args[1] == "get" {
						return clusterJSON, nil
					}
					if name == "kubectl" && slices.Contains(args, "namespace") {
						return tt.namespaceOut, tt.namespaceErr
					}
					if name == "kubectl" && slices.Contains(args, "secret") {
						return tt.secretOut, tt.secretErr
					}
					return nil, fmt.Errorf("unexpected output call %s %v", name, args)
				},
			}
			installer := New(runner, io.Discard, io.Discard)

			// Act
			err := installer.Run(context.Background(), Options{
				ClusterName:     "existing",
				Namespace:       "custom-ns",
				Kubeconfig:      "/tmp/kubeconfig",
				SkipImageImport: true,
			})

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Run() error = %v, want substring %q", err, tt.wantErr)
			}
			secretGetFound := false
			for _, call := range runner.calls {
				if call.output && call.name == "kubectl" && slices.Contains(call.args, "secret") {
					secretGetFound = true
					if !slices.Contains(call.args, "--ignore-not-found") {
						t.Fatalf("secret get must use --ignore-not-found: %#v", call.args)
					}
				}
			}
			if tt.secretOut != nil || tt.secretErr != nil || tt.namespaceOut != nil || tt.namespaceErr != nil {
				if (tt.namespaceOut == nil && tt.namespaceErr == nil) && !secretGetFound {
					t.Fatalf("expected secret get call")
				}
			}
			for _, call := range runner.runCalls() {
				if call.name == "kubectl" && slices.Contains(call.args, "apply") {
					t.Fatalf("manifests must not be applied on credential resolution error: %#v", call)
				}
				if call.name == "k3d" && slices.Contains(call.args, "delete") {
					t.Fatalf("reused cluster must not be deleted on credential error: %#v", call)
				}
			}
		})
	}
}

var installWorkloadURLOutputRE = regexp.MustCompile(`(?i)workload[^\n]*\bhttps?://\S+`)

// requireWorkloadURLOutput enforces the contract that `mb init` prints both the
// admin URL and a workload URL.
func requireWorkloadURLOutput(t *testing.T, out string) {
	t.Helper()
	if !installWorkloadURLOutputRE.MatchString(out) {
		t.Fatalf("install summary does not output a workload URL: %s", out)
	}
}

func TestNormalizeOptionsRejectsInvalidClusterName(t *testing.T) {
	// Arrange
	invalid := []string{
		"   ",
		"-leading",
		"trailing-",
		"UpperCase",
		"has_underscore",
		"has space",
		"a.b",
	}
	for _, name := range invalid {
		t.Run("reject/"+name, func(t *testing.T) {
			opts := Options{ClusterName: name, HostPort: 8080}

			// Act
			err := normalizeOptions(&opts)

			// Assert
			if err == nil {
				t.Fatalf("normalizeOptions(ClusterName=%q) error = nil, want error", name)
			}
		})
	}

	valid := []string{"a", "mb-test", "cluster-1"}
	for _, name := range valid {
		t.Run("accept/"+name, func(t *testing.T) {
			opts := Options{ClusterName: name, HostPort: 8080}

			// Act
			err := normalizeOptions(&opts)

			// Assert
			if err != nil {
				t.Fatalf("normalizeOptions(ClusterName=%q) error = %v, want nil", name, err)
			}
		})
	}
}
