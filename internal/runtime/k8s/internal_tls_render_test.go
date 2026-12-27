package k8s

import (
	"context"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/tai-kun/motherbase/internal/configspec"
)

const internalTLSWorkloadSpecYAML = `project:
  name: demo
  env: prod
workloads:
  worker:
    runtime: go-pod
    artifact: dist/worker.js
    visibility: public
    replicas: 1
`

func internalTLSRenderObjects(t *testing.T, opts *RenderOptions) []runtime.Object {
	t.Helper()
	spec, err := configspec.Parse([]byte(internalTLSWorkloadSpecYAML))
	if err != nil {
		t.Fatalf("configspec.Parse() error = %v", err)
	}
	// Mirrors production in-cluster wiring: app.ParseControlOptions derives
	// https://motherbase-control when running inside a cluster.
	if opts.ControlPlaneURL == "" {
		opts.ControlPlaneURL = "https://motherbase-control"
	}
	if opts.WorkloadTokens == nil {
		opts.WorkloadTokens = map[string]string{"worker": "internal-tls-test-token"}
	}
	objects, err := Render(context.Background(), spec, *opts)
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	return objects
}

func internalTLSFindDeployment(t *testing.T, objects []runtime.Object, name string) *appsv1.Deployment {
	t.Helper()
	for _, object := range objects {
		if deployment, ok := object.(*appsv1.Deployment); ok && deployment.Name == name {
			return deployment
		}
	}
	t.Fatalf("deployment %q not found in rendered objects", name)
	return nil
}

func internalTLSFindNetworkPolicy(t *testing.T, objects []runtime.Object, name string) *networkingv1.NetworkPolicy {
	t.Helper()
	for _, object := range objects {
		if policy, ok := object.(*networkingv1.NetworkPolicy); ok && policy.Name == name {
			return policy
		}
	}
	t.Fatalf("network policy %q not found in rendered objects", name)
	return nil
}

func internalTLSContainerEnv(t *testing.T, container *corev1.Container) map[string]string {
	t.Helper()
	values := make(map[string]string, len(container.Env))
	for i := range container.Env {
		values[container.Env[i].Name] = container.Env[i].Value
	}
	return values
}

func TestRenderWorkloadPodControlURLIsInternalHTTPS(t *testing.T) {
	// Arrange
	objects := internalTLSRenderObjects(t, &RenderOptions{})

	// Act
	deployment := internalTLSFindDeployment(t, objects, DeploymentName("worker"))
	env := internalTLSContainerEnv(t, &deployment.Spec.Template.Spec.Containers[0])

	// Assert
	if got := env[controlURLEnvName]; got != "https://motherbase-control" {
		t.Fatalf("workload pod %s = %q, want https://motherbase-control", controlURLEnvName, got)
	}
	caFile := env[controlCAFileEnvName]
	if caFile == "" {
		t.Fatalf("workload pod %s is missing when the control plane URL is https", controlCAFileEnvName)
	}
	// SSL_CERT_FILE is written by the pod wrapper at startup (combined
	// system+internal bundle); the manifest supplies the additive
	// NODE_EXTRA_CA_CERTS for Node children.
	if env[nodeExtraCACertsEnvName] != caFile {
		t.Fatalf("workload pod %s = %q, want the control CA file %q", nodeExtraCACertsEnvName, env[nodeExtraCACertsEnvName], caFile)
	}
}

func TestRenderWorkloadPodMountsInternalCAFromSecretVolume(t *testing.T) {
	// Arrange
	objects := internalTLSRenderObjects(t, &RenderOptions{})
	deployment := internalTLSFindDeployment(t, objects, DeploymentName("worker"))
	podSpec := &deployment.Spec.Template.Spec

	// Act
	var caVolume *corev1.Volume
	for i := range podSpec.Volumes {
		volume := &podSpec.Volumes[i]
		if volume.Secret != nil && volume.Secret.SecretName != TokenSecretName("worker") {
			caVolume = volume
		}
	}

	// Assert
	if caVolume == nil {
		t.Fatal("workload pod renders no Secret volume supplying the internal TLS CA certificate")
	}
	if caVolume.Secret.SecretName != "motherbase-internal-tls" {
		t.Fatalf("CA secret volume %q references Secret %q, want the installer Secret motherbase-internal-tls", caVolume.Name, caVolume.Secret.SecretName)
	}
	mounted := false
	for i := range podSpec.Containers[0].VolumeMounts {
		mount := &podSpec.Containers[0].VolumeMounts[i]
		if mount.Name != caVolume.Name {
			continue
		}
		if !mount.ReadOnly {
			t.Fatalf("CA secret volume %q is not mounted read-only", caVolume.Name)
		}
		if mount.MountPath == "" {
			t.Fatalf("CA secret volume %q has no mount path", caVolume.Name)
		}
		mounted = true
	}
	if !mounted {
		t.Fatalf("CA secret volume %q is not mounted into the workload container", caVolume.Name)
	}
	for i := range podSpec.Volumes {
		if podSpec.Volumes[i].HostPath != nil {
			t.Fatalf("workload pod volume %q uses hostPath; internal TLS material must come from a Secret volume", podSpec.Volumes[i].Name)
		}
	}
}

func TestRenderWorkloadNetworkPolicyEgressToControlIsTLSOnly(t *testing.T) {
	// Arrange
	objects := internalTLSRenderObjects(t, &RenderOptions{})
	policy := internalTLSFindNetworkPolicy(t, objects, NetworkPolicyName("worker"))

	// Act
	targeted := false
	foundTLS := false
	for i := range policy.Spec.Egress {
		rule := &policy.Spec.Egress[i]
		targetsControl := false
		for j := range rule.To {
			peer := &rule.To[j]
			if peer.PodSelector == nil {
				continue
			}
			if peer.PodSelector.MatchLabels[managedComponentLabel] == defaultControlPlaneComponent {
				targetsControl = true
			}
		}
		if !targetsControl {
			continue
		}
		targeted = true
		for k := range rule.Ports {
			port := &rule.Ports[k]
			if port.Port == nil {
				continue
			}
			value := port.Port.IntValue()
			// No internal flow reaches the control plane over plaintext 8080
			// when the internal TLS listener is enabled.
			if value == int(defaultControlPlanePort) {
				t.Fatalf("workload NetworkPolicy egress to control allows the plaintext port %d; workload traffic must use the internal TLS port only", value)
			}
			if value == int(defaultControlPlaneTLSPort) {
				foundTLS = true
			}
		}
	}

	// Assert
	if !targeted {
		t.Fatal("workload NetworkPolicy renders no egress rule restricted to the control plane pods")
	}
	if !foundTLS {
		t.Fatalf("workload NetworkPolicy egress to control does not allow the internal TLS port %d", defaultControlPlaneTLSPort)
	}
}

func TestRenderWorkloadNetworkPolicyEgressKeepsPlaintextPortWithoutTLS(t *testing.T) {
	// Arrange: plain-http control plane URL keeps the legacy plaintext egress
	// (the 8080 removal is scoped to TLS-enabled rendering).
	objects := internalTLSRenderObjects(t, &RenderOptions{ControlPlaneURL: "http://motherbase-control"})
	policy := internalTLSFindNetworkPolicy(t, objects, NetworkPolicyName("worker"))

	// Act
	foundPlaintext := false
	foundTLS := false
	for i := range policy.Spec.Egress {
		rule := &policy.Spec.Egress[i]
		targetsControl := false
		for j := range rule.To {
			peer := &rule.To[j]
			if peer.PodSelector == nil {
				continue
			}
			if peer.PodSelector.MatchLabels[managedComponentLabel] == defaultControlPlaneComponent {
				targetsControl = true
			}
		}
		if !targetsControl {
			continue
		}
		for k := range rule.Ports {
			port := &rule.Ports[k]
			if port.Port == nil {
				continue
			}
			switch port.Port.IntValue() {
			case int(defaultControlPlanePort):
				foundPlaintext = true
			case int(defaultControlPlaneTLSPort):
				foundTLS = true
			}
		}
	}

	// Assert
	if !foundPlaintext {
		t.Fatal("workload NetworkPolicy egress to control lost the TCP 8080 rule for non-TLS rendering")
	}
	if foundTLS {
		t.Fatalf("workload NetworkPolicy egress to control allows the TLS port %d although the control plane URL is plaintext", defaultControlPlaneTLSPort)
	}
}
