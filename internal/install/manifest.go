package install

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

type credentials struct {
	MasterKey      string
	InternalSecret string
	BootstrapToken string
}

const (
	placeholderSecretValue = "<generated-at-install>"
	hostProcVolumeName     = "host-proc"
	hostProcMountPath      = "/host/proc"
	hostProcEnvName        = "MOTHERBASE_HOST_PROC_ROOT"
)

func placeholderCredentials() credentials {
	return credentials{
		MasterKey:      placeholderSecretValue,
		InternalSecret: placeholderSecretValue,
		BootstrapToken: placeholderSecretValue,
	}
}

func generateCredentials() (credentials, error) {
	masterKeyRaw := make([]byte, 32)
	if _, err := rand.Read(masterKeyRaw); err != nil {
		return credentials{}, fmt.Errorf("generate master key: %w", err)
	}
	internalRaw := make([]byte, 32)
	if _, err := rand.Read(internalRaw); err != nil {
		return credentials{}, fmt.Errorf("generate internal secret: %w", err)
	}
	bootstrapRaw := make([]byte, 32)
	if _, err := rand.Read(bootstrapRaw); err != nil {
		return credentials{}, fmt.Errorf("generate bootstrap token: %w", err)
	}
	return credentials{
		MasterKey:      base64.StdEncoding.EncodeToString(masterKeyRaw),
		InternalSecret: base64.RawURLEncoding.EncodeToString(internalRaw),
		BootstrapToken: "mbadmin_" + base64.RawURLEncoding.EncodeToString(bootstrapRaw),
	}, nil
}

//nolint:gocritic // Options is a required public API parameter by value.
func renderManifestsWithGenerated(opts Options) ([]byte, credentials, error) {
	normalized := opts
	if err := normalizeOptions(&normalized); err != nil {
		return nil, credentials{}, err
	}
	var creds credentials
	var err error
	if normalized.DryRun {
		creds = placeholderCredentials()
	} else {
		creds, err = generateCredentials()
		if err != nil {
			return nil, credentials{}, err
		}
	}
	manifests, err := renderManifests(&normalized, creds)
	if err != nil {
		return nil, credentials{}, err
	}
	return manifests, creds, nil
}

func renderManifests(opts *Options, creds credentials) ([]byte, error) {
	docs := []map[string]any{
		namespaceDoc(opts),
		storageClassDoc(),
		serviceAccountDoc(opts),
		roleDoc(opts),
		roleBindingDoc(opts),
		secretDoc(opts, creds),
		pvcDoc(opts),
		controlNetworkPolicyDoc(opts),
		isolateNetworkPolicyDoc(opts),
		controlDeploymentDoc(opts),
		controlServiceDoc(opts),
		ingressDoc(opts),
		isolateDeploymentDoc(opts),
		isolateServiceDoc(opts),
	}
	return marshalDocuments(docs)
}

func storageClassDoc() map[string]any {
	return map[string]any{
		"apiVersion":        "storage.k8s.io/v1",
		"kind":              "StorageClass",
		"metadata":          map[string]any{"name": "motherbase-fast", "labels": baseLabels()},
		"provisioner":       "rancher.io/local-path",
		"reclaimPolicy":     "Delete",
		"volumeBindingMode": "WaitForFirstConsumer",
	}
}

func marshalDocuments(docs []map[string]any) ([]byte, error) {
	var out strings.Builder
	for i, doc := range docs {
		data, err := yaml.Marshal(doc)
		if err != nil {
			return nil, fmt.Errorf("render manifest: %w", err)
		}
		if i > 0 {
			out.WriteString("---\n")
		}
		out.Write(data)
	}
	return []byte(out.String()), nil
}

func baseLabels() map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":       "motherbase",
		"app.kubernetes.io/managed-by": "motherbase",
	}
}

func componentLabels(component string) map[string]string {
	labels := baseLabels()
	labels["app.kubernetes.io/component"] = component
	return labels
}

func metadata(name, namespace string, labels map[string]string) map[string]any {
	m := map[string]any{
		"name":   name,
		"labels": labels,
	}
	if namespace != "" {
		m["namespace"] = namespace
	}
	return m
}

func namespaceDoc(opts *Options) map[string]any {
	labels := baseLabels()
	labels["pod-security.kubernetes.io/enforce"] = "restricted"
	labels["pod-security.kubernetes.io/audit"] = "restricted"
	labels["pod-security.kubernetes.io/warn"] = "restricted"
	return map[string]any{
		"apiVersion": "v1",
		"kind":       "Namespace",
		"metadata":   metadata(opts.Namespace, "", labels),
	}
}

func serviceAccountDoc(opts *Options) map[string]any {
	return map[string]any{
		"apiVersion": "v1",
		"kind":       "ServiceAccount",
		"metadata":   metadata("motherbase-control", opts.Namespace, componentLabels("control")),
	}
}

func roleDoc(opts *Options) map[string]any {
	verbs := []string{"get", "list", "create", "update", "delete"}
	rules := []map[string]any{
		{
			"apiGroups": []string{"apps"},
			"resources": []string{"deployments"},
			"verbs":     verbs,
		},
		{
			"apiGroups": []string{""},
			"resources": []string{"services", "persistentvolumeclaims", "secrets"},
			"verbs":     verbs,
		},
		{
			"apiGroups": []string{"networking.k8s.io"},
			"resources": []string{"networkpolicies"},
			"verbs":     verbs,
		},
	}
	return map[string]any{
		"apiVersion": "rbac.authorization.k8s.io/v1",
		"kind":       "Role",
		"metadata":   metadata("motherbase-control", opts.Namespace, componentLabels("control")),
		"rules":      rules,
	}
}

func roleBindingDoc(opts *Options) map[string]any {
	return map[string]any{
		"apiVersion": "rbac.authorization.k8s.io/v1",
		"kind":       "RoleBinding",
		"metadata":   metadata("motherbase-control", opts.Namespace, componentLabels("control")),
		"roleRef": map[string]any{
			"apiGroup": "rbac.authorization.k8s.io",
			"kind":     "Role",
			"name":     "motherbase-control",
		},
		"subjects": []map[string]any{
			{
				"kind":      "ServiceAccount",
				"name":      "motherbase-control",
				"namespace": opts.Namespace,
			},
		},
	}
}

func secretDoc(opts *Options, creds credentials) map[string]any {
	doc := map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"type":       "Opaque",
		"metadata":   metadata("motherbase-secrets", opts.Namespace, componentLabels("control")),
	}
	encode := func(value string) string {
		return base64.StdEncoding.EncodeToString([]byte(value))
	}
	doc["data"] = map[string]string{
		"master-key":      encode(creds.MasterKey),
		"internal-secret": encode(creds.InternalSecret),
		"bootstrap-token": encode(creds.BootstrapToken),
	}
	if creds.MasterKey == placeholderSecretValue && creds.InternalSecret == placeholderSecretValue && creds.BootstrapToken == placeholderSecretValue {
		doc["stringData"] = map[string]string{
			"master-key":      creds.MasterKey,
			"internal-secret": creds.InternalSecret,
			"bootstrap-token": creds.BootstrapToken,
		}
	}
	return doc
}

func pvcDoc(opts *Options) map[string]any {
	return map[string]any{
		"apiVersion": "v1",
		"kind":       "PersistentVolumeClaim",
		"metadata":   metadata("motherbase-data", opts.Namespace, baseLabels()),
		"spec": map[string]any{
			"accessModes": []string{"ReadWriteOnce"},
			"resources": map[string]any{
				"requests": map[string]string{"storage": "5Gi"},
			},
		},
	}
}

func envValue(name, value string) map[string]any {
	return map[string]any{"name": name, "value": value}
}

func envSecret(name, key string) map[string]any {
	return map[string]any{
		"name": name,
		"valueFrom": map[string]any{
			"secretKeyRef": map[string]any{
				"name": "motherbase-secrets",
				"key":  key,
			},
		},
	}
}

func probe(path string, port int) map[string]any {
	return map[string]any{
		"httpGet": map[string]any{
			"path":   path,
			"port":   port,
			"scheme": "HTTP",
		},
		"initialDelaySeconds": 2,
		"periodSeconds":       5,
		"timeoutSeconds":      3,
		"failureThreshold":    6,
	}
}

func readinessProbe(port int) map[string]any {
	return probe("/readyz", port)
}

func livenessProbe(port int) map[string]any {
	return probe("/healthz", port)
}

func podSecurityContext(uid int) map[string]any {
	return map[string]any{
		"runAsNonRoot":   true,
		"runAsUser":      uid,
		"runAsGroup":     uid,
		"fsGroup":        uid,
		"seccompProfile": map[string]any{"type": "RuntimeDefault"},
	}
}

func containerSecurityContext(uid int) map[string]any {
	return map[string]any{
		"runAsNonRoot":             true,
		"runAsUser":                uid,
		"runAsGroup":               uid,
		"allowPrivilegeEscalation": false,
		"readOnlyRootFilesystem":   true,
		"capabilities":             map[string]any{"drop": []string{"ALL"}},
	}
}

func resourceRequirements(cpuRequest, memoryRequest, cpuLimit, memoryLimit string) map[string]any {
	return map[string]any{
		"requests": map[string]string{"cpu": cpuRequest, "memory": memoryRequest},
		"limits":   map[string]string{"cpu": cpuLimit, "memory": memoryLimit},
	}
}

func deploymentDoc(opts *Options, name, component, strategy string, podSpec map[string]any) map[string]any {
	labels := componentLabels(component)
	selector := map[string]string{
		"app.kubernetes.io/name":      "motherbase",
		"app.kubernetes.io/component": component,
	}
	selectorMap := map[string]any{}
	for key, value := range selector {
		selectorMap[key] = value
	}
	spec := map[string]any{
		"replicas": 1,
		"selector": map[string]any{"matchLabels": selectorMap},
		"template": map[string]any{
			"metadata": map[string]any{"labels": labels},
			"spec":     podSpec,
		},
	}
	if strategy != "" {
		spec["strategy"] = map[string]any{"type": strategy}
	}
	return map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata":   metadata(name, opts.Namespace, labels),
		"spec":       spec,
	}
}

func publicURL(opts *Options) string {
	if opts.Runtime != "k3d" {
		return "http://localhost"
	}
	host := opts.BindAddress
	switch host {
	case "", "127.0.0.1", "::1", "0.0.0.0", "::":
		host = "localhost"
	default:
		if strings.Contains(host, ":") {
			host = "[" + host + "]"
		}
	}
	if opts.HostPort == 0 {
		return fmt.Sprintf("http://%s:<host-port>", host)
	}
	return fmt.Sprintf("http://%s:%d", host, opts.HostPort)
}

func controlPublicURL(opts *Options) string {
	return publicURL(opts)
}

func workloadURL(opts *Options) string {
	if opts.Runtime != "k3d" {
		return "http://mb.localhost"
	}
	switch opts.BindAddress {
	case "", "127.0.0.1", "::1", "0.0.0.0", "::", "localhost":
		if opts.HostPort == 0 {
			return "http://mb.localhost:<host-port>"
		}
		return fmt.Sprintf("http://mb.localhost:%d", opts.HostPort)
	default:
		return publicURL(opts)
	}
}

func ingressDoc(opts *Options) map[string]any {
	rule := func(host string) map[string]any {
		return map[string]any{
			"host": host,
			"http": map[string]any{
				"paths": []map[string]any{
					{
						"path":     "/",
						"pathType": "Prefix",
						"backend": map[string]any{
							"service": map[string]any{
								"name": "motherbase-control",
								"port": map[string]any{"number": 80},
							},
						},
					},
				},
			},
		}
	}
	return map[string]any{
		"apiVersion": "networking.k8s.io/v1",
		"kind":       "Ingress",
		"metadata":   metadata("motherbase", opts.Namespace, baseLabels()),
		"spec": map[string]any{
			"rules": []map[string]any{
				rule("localhost"),
				rule("mb.localhost"),
			},
		},
	}
}

func controlDeploymentDoc(opts *Options) map[string]any {
	container := map[string]any{
		"name":            "control",
		"image":           opts.Image,
		"imagePullPolicy": "IfNotPresent",
		"command":         []string{"/usr/local/bin/motherbase", "control"},
		"env": []map[string]any{
			envValue("MOTHERBASE_DATA_DIR", "/var/lib/motherbase"),
			envValue("MOTHERBASE_LISTEN", ":8080"),
			envValue("MOTHERBASE_NAMESPACE", opts.Namespace),
			envValue("MOTHERBASE_IMAGE", opts.Image),
			envValue("MOTHERBASE_PUBLIC_URL", controlPublicURL(opts)),
			envValue(hostProcEnvName, hostProcMountPath),
			envValue("TMPDIR", "/tmp"),
			envSecret("MOTHERBASE_MASTER_KEY", "master-key"),
			envSecret("MOTHERBASE_INTERNAL_SECRET", "internal-secret"),
			envSecret("MOTHERBASE_BOOTSTRAP_TOKEN", "bootstrap-token"),
		},
		"ports": []map[string]any{
			{"name": "http", "containerPort": 8080, "protocol": "TCP"},
		},
		"readinessProbe": readinessProbe(8080),
		"livenessProbe":  livenessProbe(8080),
		"volumeMounts": []map[string]any{
			{"name": "motherbase-data", "mountPath": "/var/lib/motherbase"},
			{"name": "tmp", "mountPath": "/tmp"},
			{"name": hostProcVolumeName, "mountPath": hostProcMountPath, "readOnly": true},
		},
		"securityContext": containerSecurityContext(1000),
		"resources":       resourceRequirements("500m", "512Mi", "1", "1Gi"),
	}
	podSpec := map[string]any{
		"terminationGracePeriodSeconds": 30,
		"securityContext":               podSecurityContext(1000),
		"serviceAccountName":            "motherbase-control",
		"containers":                    []map[string]any{container},
		"volumes": []map[string]any{
			{
				"name": "motherbase-data",
				"persistentVolumeClaim": map[string]any{
					"claimName": "motherbase-data",
				},
			},
			{
				"name":     "tmp",
				"emptyDir": map[string]any{"sizeLimit": "256Mi"},
			},
			{
				"name": hostProcVolumeName,
				"hostPath": map[string]any{
					"path": "/proc",
					"type": "Directory",
				},
			},
		},
	}
	return deploymentDoc(opts, "motherbase-control", "control", "Recreate", podSpec)
}

func isolateDeploymentDoc(opts *Options) map[string]any {
	container := map[string]any{
		"name":            "isolate-runner",
		"image":           opts.Image,
		"imagePullPolicy": "IfNotPresent",
		"command":         []string{"/usr/local/bin/motherbase", "isolate-runner"},
		"env": []map[string]any{
			envValue("MOTHERBASE_DATA_DIR", "/var/lib/motherbase-runtime"),
			envValue("MOTHERBASE_LISTEN", ":8082"),
			envValue("MOTHERBASE_PROBE_LISTEN", ":8083"),
			envValue("MOTHERBASE_CONTROL_URL", "http://motherbase-control"),
			envValue("MOTHERBASE_RUNTIME_DIR", "/var/lib/motherbase-runtime"),
			envSecret("MOTHERBASE_INTERNAL_SECRET", "internal-secret"),
		},
		"ports": []map[string]any{
			{"name": "http", "containerPort": 8082, "protocol": "TCP"},
		},
		"readinessProbe": readinessProbe(8083),
		"livenessProbe":  livenessProbe(8083),
		"volumeMounts": []map[string]any{
			{"name": "isolate-runtime", "mountPath": "/var/lib/motherbase-runtime"},
		},
		"securityContext": containerSecurityContext(1000),
		"resources":       resourceRequirements("500m", "512Mi", "2", "2Gi"),
	}
	podSpec := map[string]any{
		"automountServiceAccountToken":  false,
		"terminationGracePeriodSeconds": 45,
		"securityContext":               podSecurityContext(1000),
		"containers":                    []map[string]any{container},
		"volumes": []map[string]any{
			{
				"name":     "isolate-runtime",
				"emptyDir": map[string]any{"sizeLimit": "2Gi"},
			},
		},
	}
	return deploymentDoc(opts, "motherbase-isolate-runner", "isolate-runner", "", podSpec)
}

func serviceDoc(opts *Options, name, component, serviceType string, port, targetPort int) map[string]any {
	labels := componentLabels(component)
	return map[string]any{
		"apiVersion": "v1",
		"kind":       "Service",
		"metadata":   metadata(name, opts.Namespace, labels),
		"spec": map[string]any{
			"type": serviceType,
			"selector": map[string]string{
				"app.kubernetes.io/name":      "motherbase",
				"app.kubernetes.io/component": component,
			},
			"ports": []map[string]any{
				{
					"name":       "http",
					"port":       port,
					"targetPort": targetPort,
					"protocol":   "TCP",
				},
			},
		},
	}
}

func controlServiceDoc(opts *Options) map[string]any {
	return serviceDoc(opts, "motherbase-control", "control", "LoadBalancer", 80, 8080)
}

func isolateServiceDoc(opts *Options) map[string]any {
	return serviceDoc(opts, "motherbase-isolate-runner", "isolate-runner", "ClusterIP", 8082, 8082)
}

func networkPort(protocol string, port int) map[string]any {
	return map[string]any{"protocol": protocol, "port": port}
}

func podSelectorDoc(component string) map[string]any {
	return map[string]any{
		"matchLabels": map[string]string{
			"app.kubernetes.io/name":      "motherbase",
			"app.kubernetes.io/component": component,
		},
	}
}

func controlNetworkPolicyDoc(opts *Options) map[string]any {
	return map[string]any{
		"apiVersion": "networking.k8s.io/v1",
		"kind":       "NetworkPolicy",
		"metadata":   metadata("motherbase-control", opts.Namespace, componentLabels("control")),
		"spec": map[string]any{
			"podSelector": podSelectorDoc("control"),
			"policyTypes": []string{"Ingress", "Egress"},
			"ingress": []map[string]any{
				{
					"ports": []map[string]any{networkPort("TCP", 8080)},
				},
			},
			"egress": []map[string]any{
				{
					"to": []map[string]any{
						{
							"namespaceSelector": map[string]any{
								"matchLabels": map[string]string{"kubernetes.io/metadata.name": "kube-system"},
							},
						},
					},
					"ports": []map[string]any{networkPort("UDP", 53), networkPort("TCP", 53)},
				},
				{
					"ports": []map[string]any{
						networkPort("TCP", 443),
						networkPort("TCP", 6443),
						networkPort("TCP", 8080),
						networkPort("TCP", 8082),
					},
				},
			},
		},
	}
}

func isolateNetworkPolicyDoc(opts *Options) map[string]any {
	return map[string]any{
		"apiVersion": "networking.k8s.io/v1",
		"kind":       "NetworkPolicy",
		"metadata":   metadata("motherbase-isolate-runner", opts.Namespace, componentLabels("isolate-runner")),
		"spec": map[string]any{
			"podSelector": podSelectorDoc("isolate-runner"),
			"policyTypes": []string{"Ingress", "Egress"},
			"ingress": []map[string]any{
				{
					"from": []map[string]any{
						{
							"namespaceSelector": map[string]any{
								"matchLabels": map[string]string{"kubernetes.io/metadata.name": opts.Namespace},
							},
							"podSelector": podSelectorDoc("control"),
						},
					},
					"ports": []map[string]any{networkPort("TCP", 8082)},
				},
				{
					"ports": []map[string]any{networkPort("TCP", 8083)},
				},
			},
			"egress": []map[string]any{
				{
					"to": []map[string]any{
						{
							"namespaceSelector": map[string]any{
								"matchLabels": map[string]string{"kubernetes.io/metadata.name": "kube-system"},
							},
						},
					},
					"ports": []map[string]any{networkPort("UDP", 53), networkPort("TCP", 53)},
				},
				{
					"to": []map[string]any{
						{
							"namespaceSelector": map[string]any{
								"matchLabels": map[string]string{"kubernetes.io/metadata.name": opts.Namespace},
							},
							"podSelector": podSelectorDoc("control"),
						},
					},
					"ports": []map[string]any{networkPort("TCP", 8080)},
				},
			},
		},
	}
}
