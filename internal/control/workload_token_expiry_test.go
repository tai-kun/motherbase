package control

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/tai-kun/motherbase/internal/runtime/k8s"
	"github.com/tai-kun/motherbase/internal/runtime/protocol"
)

const tokenExpiryWorkloadConfigYAML = `project:
  name: demo
  env: prod
gateway:
  rate_limit:
    enabled: false
workloads:
  worker:
    runtime: go-pod
    artifact: dist/worker.js
    visibility: public
    replicas: 1
`

func workloadBootstrapTokenFromManifest(t *testing.T, env *testEnv, workload string) string {
	t.Helper()
	name := k8s.TokenSecretName(workload)
	secret, err := env.kube.CoreV1().Secrets(env.srv.opts.Namespace).Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get workload bootstrap token Secret %q: %v", name, err)
	}
	token := string(secret.Data["token"])
	if token == "" {
		token = secret.StringData["token"]
	}
	if token == "" {
		t.Fatalf("workload bootstrap token Secret %q has an empty token", name)
	}
	return token
}

// Set moves the fake clock to an absolute time. The workload bootstrap token
// lifetime is anchored at the config revision UpdatedAt recorded by the store
// with the real wall clock (not injectable), so expiry tests align the fake
// clock to real time and advance it past the fixed TTL.
func (c *testClock) Set(now time.Time) {
	c.mu.Lock()
	c.now = now
	c.mu.Unlock()
}

func workloadTokenRequest(t *testing.T, method, url, token string) (status int, body []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, url, http.NoBody)
	if err != nil {
		t.Fatalf("NewRequest(%s %s) error = %v", method, url, err)
	}
	req.Header.Set(protocol.WorkloadTokenHeader, token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s error = %v", method, url, err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	body, err = io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	return resp.StatusCode, body
}

func setupTokenExpiryEnv(t *testing.T) (env *testEnv, token string) {
	t.Helper()
	env = newTestEnv(t, func(o *Options) {
		// In-cluster contract: the control plane URL served to workloads is
		// the internal HTTPS service name (see app.ParseControlOptions).
		o.ControlPlaneURL = "https://motherbase-control"
	})
	env.setupAdmin()
	artifact, err := env.upload(env.admin, "worker", "worker.js", "text/javascript", []byte("worker"))
	if err != nil {
		t.Fatalf("upload worker artifact error = %v", err)
	}
	env.mustPush(tokenExpiryWorkloadConfigYAML, map[string]string{"worker": artifact.GetDigest()})
	token = workloadBootstrapTokenFromManifest(t, env, "worker")
	return env, token
}

func TestWorkloadBootstrapTokenHasLifetimeAndFailsClosed(t *testing.T) {
	// Arrange
	env, token := setupTokenExpiryEnv(t)
	// Align the fake clock with the real wall clock used by the store when
	// recording the config revision the token was minted under.
	env.clock.Set(time.Now().UTC())
	bootstrapURL := env.baseURL + protocol.PodBootstrapPath("worker")
	refreshURL := env.baseURL + protocol.PodRefreshPath("worker")

	// Act / Assert: a freshly issued bootstrap token acquires a capability.
	status, body := workloadTokenRequest(t, http.MethodGet, bootstrapURL, token)
	if status != http.StatusOK {
		t.Fatalf("pod bootstrap with fresh token status = %d body=%s", status, body)
	}
	var bootstrap protocol.PodBootstrap
	if err := json.Unmarshal(body, &bootstrap); err != nil {
		t.Fatalf("decode pod bootstrap: %v", err)
	}
	if !strings.HasPrefix(bootstrap.CapabilityToken, "mbcap.") {
		t.Fatalf("pod bootstrap capability token = %q", bootstrap.CapabilityToken)
	}
	status, body = workloadTokenRequest(t, http.MethodPost, refreshURL, token)
	if status != http.StatusOK {
		t.Fatalf("pod refresh with fresh token status = %d body=%s", status, body)
	}

	// A token stays valid within its fixed lifetime (24h at M1), verified
	// against the real server clock (boundary fake via the injectable Now).
	env.clock.Advance(time.Hour)
	status, body = workloadTokenRequest(t, http.MethodGet, bootstrapURL, token)
	if status != http.StatusOK {
		t.Fatalf("pod bootstrap within token lifetime status = %d body=%s", status, body)
	}

	// Beyond the fixed lifetime the same token must be rejected for
	// capability acquisition: fail-closed, no quiet default allow.
	env.clock.Advance(25 * time.Hour)
	status, body = workloadTokenRequest(t, http.MethodGet, bootstrapURL, token)
	if status != http.StatusUnauthorized {
		t.Fatalf("pod bootstrap with expired token status = %d body=%s, want %d", status, body, http.StatusUnauthorized)
	}
	status, body = workloadTokenRequest(t, http.MethodPost, refreshURL, token)
	if status != http.StatusUnauthorized {
		t.Fatalf("pod refresh with expired token status = %d body=%s, want %d", status, body, http.StatusUnauthorized)
	}
}

func TestRenderedWorkloadPodUsesInternalTLSControlURL(t *testing.T) {
	// Arrange
	env, _ := setupTokenExpiryEnv(t)

	// Act
	deployment, err := env.kube.AppsV1().Deployments(env.srv.opts.Namespace).Get(
		context.Background(), k8s.DeploymentName("worker"), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get rendered worker deployment: %v", err)
	}
	controlURL := ""
	caFile := ""
	for i := range deployment.Spec.Template.Spec.Containers {
		container := &deployment.Spec.Template.Spec.Containers[i]
		for j := range container.Env {
			switch container.Env[j].Name {
			case "MOTHERBASE_CONTROL_URL":
				controlURL = container.Env[j].Value
			case "MOTHERBASE_CONTROL_CA_FILE":
				caFile = container.Env[j].Value
			}
		}
	}

	// Assert
	if controlURL == "" {
		t.Fatal("rendered workload pod does not set MOTHERBASE_CONTROL_URL")
	}
	if controlURL != "https://motherbase-control" {
		t.Fatalf("rendered workload pod MOTHERBASE_CONTROL_URL = %q, want https://motherbase-control", controlURL)
	}
	if caFile == "" {
		t.Fatal("rendered workload pod does not set MOTHERBASE_CONTROL_CA_FILE")
	}
	caVolumeFound := false
	for i := range deployment.Spec.Template.Spec.Volumes {
		volume := &deployment.Spec.Template.Spec.Volumes[i]
		if volume.Secret == nil || volume.Secret.SecretName != "motherbase-internal-tls" {
			continue
		}
		for _, item := range volume.Secret.Items {
			if item.Key == "ca.crt" {
				caVolumeFound = true
			}
		}
	}
	if !caVolumeFound {
		t.Fatal("rendered workload pod mounts no motherbase-internal-tls CA volume (key ca.crt)")
	}
}
