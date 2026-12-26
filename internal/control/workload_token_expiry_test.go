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

func workloadTokenRequest(t *testing.T, method, url, token string) (int, []byte) {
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
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	return resp.StatusCode, body
}

func setupTokenExpiryEnv(t *testing.T) (*testEnv, string) {
	t.Helper()
	env := newTestEnv(t)
	env.setupAdmin()
	artifact, err := env.upload(env.admin, "worker", "worker.js", "text/javascript", []byte("worker"))
	if err != nil {
		t.Fatalf("upload worker artifact error = %v", err)
	}
	env.mustPush(tokenExpiryWorkloadConfigYAML, map[string]string{"worker": artifact.GetDigest()})
	return env, workloadBootstrapTokenFromManifest(t, env, "worker")
}

func TestWorkloadBootstrapTokenHasLifetimeAndFailsClosed(t *testing.T) {
	// Arrange
	env, token := setupTokenExpiryEnv(t)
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
	env.clock.Advance(48 * time.Hour)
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
	got := ""
	found := false
	for i := range deployment.Spec.Template.Spec.Containers {
		container := &deployment.Spec.Template.Spec.Containers[i]
		for j := range container.Env {
			if container.Env[j].Name == "MOTHERBASE_CONTROL_URL" {
				got = container.Env[j].Value
				found = true
			}
		}
	}

	// Assert
	if !found {
		t.Fatal("rendered workload pod does not set MOTHERBASE_CONTROL_URL")
	}
	if got != "https://motherbase-control" {
		t.Fatalf("rendered workload pod MOTHERBASE_CONTROL_URL = %q, want https://motherbase-control", got)
	}
}
