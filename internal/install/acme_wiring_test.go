package install

import (
	"bytes"
	"context"
	"reflect"
	"strings"
	"testing"
)

// REQ-05 (M1-07) contracts: mb init must support deploying gateway.tls.mode
// acme — publishing host port 443 alongside the HTTP-01 challenge path,
// rendering Service/NetworkPolicy wiring that terminates public HTTPS on the
// gateway instead of the internal-communication TLS listener, delivering the
// gateway TLS configuration to the control plane, and failing closed when the
// ACME account is incomplete. Real ACME issuance (Let's Encrypt) is out of
// scope here and validated in a later stage against a live environment.

var acmeOptionFlatNames = map[string][]string{
	"Mode":       {"TLSMode", "GatewayTLSMode", "ACMEMode"},
	"Email":      {"TLSEmail", "GatewayTLSEmail", "ACMEEmail"},
	"Domains":    {"TLSDomains", "GatewayTLSDomains", "ACMEDomains"},
	"StorageDir": {"TLSStorageDir", "GatewayTLSStorageDir", "ACMEStorageDir"},
}

var acmeOptionContainerNames = []string{"TLS", "GatewayTLS", "ACME"}

func acmeSearchOption(root reflect.Value, field string) (reflect.Value, bool) {
	for _, name := range acmeOptionFlatNames[field] {
		if value := root.FieldByName(name); value.IsValid() && value.CanSet() {
			return value, true
		}
	}
	for _, container := range acmeOptionContainerNames {
		node := root.FieldByName(container)
		if !node.IsValid() || !node.CanSet() {
			continue
		}
		if node.Kind() == reflect.Pointer {
			if node.IsNil() {
				node.Set(reflect.New(node.Type().Elem()))
			}
			node = node.Elem()
		}
		if node.Kind() != reflect.Struct {
			continue
		}
		if value := node.FieldByName(field); value.IsValid() && value.CanSet() {
			return value, true
		}
	}
	return reflect.Value{}, false
}

func acmeFindOption(t *testing.T, opts *Options, field string) reflect.Value {
	t.Helper()
	value, ok := acmeSearchOption(reflect.ValueOf(opts).Elem(), field)
	if !ok {
		t.Fatalf("install.Options has no gateway TLS %s option (probed flat names %v and struct containers %v); mb init cannot accept gateway.tls settings, so TLS ACME deployment wiring is impossible (REQ-05 M1-07)", field, acmeOptionFlatNames[field], acmeOptionContainerNames)
	}
	return value
}

func acmeSetTLSOption(t *testing.T, opts *Options, field string, value any) {
	t.Helper()
	dst := acmeFindOption(t, opts, field)
	switch typed := value.(type) {
	case string:
		if dst.Kind() != reflect.String {
			t.Fatalf("gateway TLS %s option has kind %s, want string", field, dst.Kind())
		}
		dst.SetString(typed)
	case []string:
		if dst.Kind() != reflect.Slice {
			t.Fatalf("gateway TLS %s option has kind %s, want string slice", field, dst.Kind())
		}
		slice := reflect.MakeSlice(dst.Type(), len(typed), len(typed))
		for index, item := range typed {
			slice.Index(index).SetString(item)
		}
		dst.Set(slice)
	default:
		t.Fatalf("unsupported gateway TLS %s option value %#v", field, value)
	}
}

func acmeACMEOptions(t *testing.T, opts *Options) {
	t.Helper()
	acmeSetTLSOption(t, opts, "Mode", "acme")
	acmeSetTLSOption(t, opts, "Email", "ops@example.com")
	acmeSetTLSOption(t, opts, "Domains", []string{"app.example.com"})
}

func TestACMEOptionsExposeTLSConfiguration(t *testing.T) {
	// Arrange
	opts := &Options{}

	// Act / Assert
	for _, field := range []string{"Mode", "Email", "Domains"} {
		acmeFindOption(t, opts, field)
	}
}

func acmeLoadBalancerMappings(t *testing.T, args []string) []map[string]string {
	t.Helper()
	var mappings []map[string]string
	for index := 0; index < len(args); index++ {
		arg := args[index]
		if arg == "-p" || arg == "--publish" {
			if index+1 >= len(args) {
				continue
			}
			index++
			arg = args[index]
		}
		if !strings.Contains(arg, "@") || strings.Count(arg, ":") < 2 {
			continue
		}
		published, _, found := strings.Cut(arg, "@")
		if !found {
			continue
		}
		parts := strings.Split(published, ":")
		if len(parts) != 3 {
			continue
		}
		mappings = append(mappings, map[string]string{
			"host":          parts[0],
			"hostPort":      parts[1],
			"containerPort": parts[2],
		})
	}
	return mappings
}

func TestInstallerK3dFreshClusterPublishes443ForACME(t *testing.T) {
	// Arrange
	runner := &fakeRunner{outputHook: freshClusterOutputHook(t, "")}
	var out, errOut bytes.Buffer
	installer := New(runner, &out, &errOut)
	installer.checkHostPortFn = func(address string) error { return nil }
	opts := Options{
		ClusterName: "mb-acme",
		Namespace:   "mb-acme",
		Image:       "motherbase:test",
		HostPort:    9090,
	}
	acmeACMEOptions(t, &opts)

	// Act
	err := installer.Run(context.Background(), opts)

	// Assert
	if err != nil {
		t.Fatalf("Run() error = %v, stderr = %s", err, errOut.String())
	}
	create := findRunCall(runner.runCalls(), "k3d", "cluster", "create", "mb-acme")
	if create == nil {
		t.Fatalf("missing cluster create call: %#v", runner.runCalls())
	}
	mappings := acmeLoadBalancerMappings(t, create.args)
	has80 := false
	has443 := false
	for _, mapping := range mappings {
		if mapping["containerPort"] == "80" {
			has80 = true
		}
		if mapping["containerPort"] == "443" && mapping["hostPort"] == "443" {
			has443 = true
		}
	}
	if !has80 {
		t.Fatalf("k3d cluster create args = %#v publish no HTTP 80 mapping; the ACME HTTP-01 challenge path /.well-known/acme-challenge/ cannot reach the gateway", create.args)
	}
	if !has443 {
		t.Fatalf("k3d cluster create args = %#v publish no host 443 -> load balancer 443 mapping; mb init must publish 443 so ACME HTTPS traffic reaches the gateway (REQ-05 M1-07)", create.args)
	}
}

func acmeServiceTargetPorts(t *testing.T, docs []map[string]any, servicePort int) []int {
	t.Helper()
	var targets []int
	for _, doc := range docs {
		if tlsStringNode(t, doc, "kind") != "Service" {
			continue
		}
		for index := range tlsSliceNode(t, doc, "spec", "ports") {
			port := tlsMapNode(t, doc, "spec", "ports", index)
			if tlsIntNode(t, port, "port") != servicePort {
				continue
			}
			targets = append(targets, tlsIntNode(t, port, "targetPort"))
		}
	}
	return targets
}

func acmeContainerPorts(t *testing.T, container map[string]any) map[int]string {
	t.Helper()
	ports := map[int]string{}
	for index := range tlsSliceNode(t, container, "ports") {
		port := tlsMapNode(t, container, "ports", index)
		ports[tlsIntNode(t, port, "containerPort")] = tlsStringNode(t, port, "name")
	}
	return ports
}

func assertControlNetworkPolicyAdmits(t *testing.T, docs []map[string]any, port int) {
	t.Helper()
	policy := tlsFindDoc(t, docs, "NetworkPolicy", "motherbase-control")
	for index := range tlsSliceNode(t, policy, "spec", "ingress") {
		rule := tlsMapNode(t, policy, "spec", "ingress", index)
		if !tlsRuleMentionsPort(rule, port) {
			continue
		}
		if _, restricted := rule["from"]; restricted {
			t.Fatalf("control NetworkPolicy ingress rule for port %d restricts sources (%v); the load balancer publishes the gateway from outside the namespace so the rule must admit cluster-external traffic", port, rule["from"])
		}
		return
	}
	t.Fatalf("control NetworkPolicy has no ingress rule for gateway port %d; the load balancer cannot reach the gateway listener", port)
}

func acmeConfigSeedInDocs(t *testing.T, docs []map[string]any) bool {
	t.Helper()
	for _, doc := range docs {
		kind := tlsStringNode(t, doc, "kind")
		if kind != "ConfigMap" && kind != "Secret" {
			continue
		}
		for _, field := range []string{"data", "stringData"} {
			entries, ok := doc[field].(map[string]any)
			if !ok {
				continue
			}
			for _, raw := range entries {
				value, ok := raw.(string)
				if !ok {
					continue
				}
				if strings.Contains(value, "app.example.com") &&
					strings.Contains(value, "ops@example.com") &&
					(strings.Contains(value, "acme") || strings.Contains(value, "tls")) {
					return true
				}
			}
		}
	}
	return false
}

func assertACMEControlPlaneConfigSeed(t *testing.T, docs []map[string]any) {
	t.Helper()
	control := tlsFindDoc(t, docs, "Deployment", "motherbase-control")
	container := tlsMapNode(t, control, "spec", "template", "spec", "containers", 0)
	env := tlsEnvValues(t, container)
	modeEnv := ""
	emailEnv := ""
	domainsEnv := ""
	for name := range env {
		lower := strings.ToLower(name)
		if strings.Contains(lower, "internal") {
			continue
		}
		if modeEnv == "" && strings.Contains(lower, "mode") &&
			(strings.Contains(lower, "tls") || strings.Contains(lower, "acme")) {
			modeEnv = name
		}
		if emailEnv == "" && strings.Contains(lower, "email") {
			emailEnv = name
		}
		if domainsEnv == "" && strings.Contains(lower, "domain") {
			domainsEnv = name
		}
	}
	if modeEnv == "" || emailEnv == "" || domainsEnv == "" {
		if acmeConfigSeedInDocs(t, docs) {
			return
		}
		t.Fatalf("rendered manifests carry no gateway TLS configuration for the control plane (env mode=%q email=%q domains=%q and no ConfigMap/Secret seed); gateway.tls.mode=acme cannot reach the control plane (REQ-05 M1-07)", modeEnv, emailEnv, domainsEnv)
		return
	}
	if got := strings.ToLower(strings.TrimSpace(env[modeEnv])); got != "acme" {
		t.Fatalf("env %s = %q, want acme", modeEnv, env[modeEnv])
	}
	if got := env[emailEnv]; got != "ops@example.com" {
		t.Fatalf("env %s = %q, want the ACME account email ops@example.com", emailEnv, got)
	}
	if got := env[domainsEnv]; !strings.Contains(got, "app.example.com") {
		t.Fatalf("env %s = %q, want the ACME domain app.example.com", domainsEnv, got)
	}
}

func assertACMEStoragePersistenceSubstrate(t *testing.T, container map[string]any) {
	t.Helper()
	found := false
	for index := range tlsSliceNode(t, container, "volumeMounts") {
		mount := tlsMapNode(t, container, "volumeMounts", index)
		if tlsStringNode(t, mount, "name") == "motherbase-data" &&
			tlsStringNode(t, mount, "mountPath") == "/var/lib/motherbase" {
			found = true
		}
	}
	if !found {
		t.Fatal("control container does not mount the motherbase-data PVC at /var/lib/motherbase; ACME certificate storage under the data directory would not persist across restarts (REQ-05 M1-07)")
	}
	env := tlsEnvValues(t, container)
	for name, value := range env {
		lower := strings.ToLower(name)
		if strings.Contains(lower, "internal") {
			continue
		}
		isACMEStorage := strings.Contains(lower, "acme") ||
			(strings.Contains(lower, "tls") && strings.Contains(lower, "storage"))
		if !isACMEStorage {
			continue
		}
		if !strings.HasPrefix(value, "/var/lib/motherbase") {
			t.Fatalf("env %s = %q points outside the data PVC mount /var/lib/motherbase; ACME certificate storage must persist across restarts", name, value)
		}
	}
}

func assertACMEWiringContract(t *testing.T, docs []map[string]any) {
	t.Helper()
	control := tlsFindDoc(t, docs, "Deployment", "motherbase-control")
	container := tlsMapNode(t, control, "spec", "template", "spec", "containers", 0)
	containerPorts := acmeContainerPorts(t, container)

	httpsTargets := acmeServiceTargetPorts(t, docs, 443)
	gatewayTLSFound := false
	for _, target := range httpsTargets {
		if target == internalTLSListenPort {
			continue
		}
		if _, declared := containerPorts[target]; !declared {
			t.Fatalf("Service port 443 targets container port %d that the control container does not declare (ports %v)", target, containerPorts)
		}
		gatewayTLSFound = true
		assertControlNetworkPolicyAdmits(t, docs, target)
	}
	if !gatewayTLSFound {
		t.Fatalf("no Service publishes port 443 to a gateway TLS listener (target ports %v, internal TLS listener port %d); mb init cannot expose gateway.tls.mode=acme on the standard HTTPS port (REQ-05 M1-07)", httpsTargets, internalTLSListenPort)
	}

	httpTargets := acmeServiceTargetPorts(t, docs, 80)
	challengeRouteFound := false
	for _, target := range httpTargets {
		if _, declared := containerPorts[target]; !declared {
			t.Fatalf("Service port 80 targets container port %d that the control container does not declare (ports %v)", target, containerPorts)
		}
		challengeRouteFound = true
		assertControlNetworkPolicyAdmits(t, docs, target)
	}
	if !challengeRouteFound {
		t.Fatal("no Service publishes port 80 to a control container port; the ACME HTTP-01 challenge path /.well-known/acme-challenge/ cannot reach the gateway")
	}

	assertACMEControlPlaneConfigSeed(t, docs)
	assertACMEStoragePersistenceSubstrate(t, container)
}

func TestRenderManifestsACMEWiring(t *testing.T) {
	// Arrange
	normalized := Options{HostPort: 8080}
	if err := normalizeOptions(&normalized); err != nil {
		t.Fatalf("normalizeOptions() error = %v", err)
	}
	acmeACMEOptions(t, &normalized)
	creds := credentials{
		MasterKey:      "REPLACE_ME",
		InternalSecret: "REPLACE_ME",
		BootstrapToken: "REPLACE_ME",
	}

	// Act
	rendered, err := renderManifests(&normalized, creds)
	if err != nil {
		t.Fatalf("renderManifests() error = %v", err)
	}
	docs := parseDocs(t, rendered)

	// Assert
	assertACMEWiringContract(t, docs)
}

func TestInstallerDryRunACMEPrintsWiring(t *testing.T) {
	// Arrange
	opts := Options{DryRun: true}
	acmeACMEOptions(t, &opts)
	var out, errOut bytes.Buffer
	installer := New(nil, &out, &errOut)

	// Act
	err := installer.Run(context.Background(), opts)

	// Assert
	if err != nil {
		t.Fatalf("Run() error = %v, stderr = %s", err, errOut.String())
	}
	docs := parseDocs(t, out.Bytes())
	assertACMEWiringContract(t, docs)
}

func TestInstallerACMEFailClosedWithoutACMECredentials(t *testing.T) {
	tests := []struct {
		name    string
		missing string
	}{
		{name: "missing email", missing: "Email"},
		{name: "missing domains", missing: "Domains"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			opts := Options{DryRun: true}
			acmeSetTLSOption(t, &opts, "Mode", "acme")
			if tt.missing != "Email" {
				acmeSetTLSOption(t, &opts, "Email", "ops@example.com")
			}
			if tt.missing != "Domains" {
				acmeSetTLSOption(t, &opts, "Domains", []string{"app.example.com"})
			}
			var out, errOut bytes.Buffer
			installer := New(nil, &out, &errOut)

			// Act
			err := installer.Run(context.Background(), opts)

			// Assert
			stderr := strings.ToLower(errOut.String())
			warned := strings.Contains(stderr, "email") || strings.Contains(stderr, "domain")
			if err == nil && !warned {
				t.Fatalf("installer.Run() succeeded with gateway.tls.mode=acme and %s unset (stdout=%q stderr=%q); mb init must fail closed with an error or warning (REQ-05 M1-07)", tt.missing, out.String(), errOut.String())
			}
		})
	}
}

func TestInstallerK3dACMESummaryReportsHTTPSURL(t *testing.T) {
	// Arrange
	runner := &fakeRunner{outputHook: freshClusterOutputHook(t, "")}
	var out, errOut bytes.Buffer
	installer := New(runner, &out, &errOut)
	installer.checkHostPortFn = func(address string) error { return nil }
	opts := Options{
		ClusterName: "mb-acme",
		Namespace:   "mb-acme",
		Image:       "motherbase:test",
		HostPort:    9090,
	}
	acmeACMEOptions(t, &opts)

	// Act
	err := installer.Run(context.Background(), opts)

	// Assert
	if err != nil {
		t.Fatalf("Run() error = %v, stderr = %s", err, errOut.String())
	}
	sawURL := false
	for _, line := range strings.Split(out.String(), "\n") {
		if !strings.HasPrefix(line, "URL: ") {
			continue
		}
		sawURL = true
		if !strings.HasPrefix(line, "URL: https://") {
			t.Fatalf("install summary line %q does not use the https scheme; the public URL must be https when gateway.tls.mode is acme", line)
		}
	}
	if !sawURL {
		t.Fatalf("install summary printed no URL line: %q", out.String())
	}
}
