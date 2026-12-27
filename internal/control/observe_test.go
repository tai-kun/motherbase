package control

import (
	"context"
	"errors"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/tai-kun/motherbase/internal/configspec"
	"github.com/tai-kun/motherbase/internal/runtime/k8s"
)

func TestWorkloadStatusRefreshOnRead(t *testing.T) {
	env := newTestEnv(t)
	env.setupAdmin()
	ctx := context.Background()
	artifact, err := env.upload(env.admin, "worker", "worker.js", "text/javascript", []byte("worker"))
	if err != nil {
		t.Fatalf("upload worker error = %v", err)
	}
	const yaml = `project:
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
    replicas: 2
    triggers:
      - type: http
        route: /worker/*
        methods: [GET]
`
	if _, err := env.push(env.admin, yaml, map[string]string{"worker": artifact.GetDigest()}, 0, false); err != nil {
		t.Fatalf("PushConfig(worker) error = %v", err)
	}
	initial := env.listWorkloads()["worker"]
	if initial.GetStatus() != "pending" || initial.GetReadyReplicas() != 0 || initial.GetDesiredReplicas() != 2 {
		t.Fatalf("initial worker status = %+v", initial)
	}

	deployment, err := env.kube.AppsV1().Deployments("motherbase").Get(ctx, k8s.DeploymentName("worker"), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get worker deployment: %v", err)
	}
	deployment.Generation = 1
	deployment.Status.ObservedGeneration = 1
	deployment.Status.UpdatedReplicas = 2
	deployment.Status.ReadyReplicas = 2
	if _, err := env.kube.AppsV1().Deployments("motherbase").Update(ctx, deployment, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("update worker deployment ready status: %v", err)
	}

	refreshed := env.listWorkloads()["worker"]
	if refreshed.GetStatus() != "deployed" || refreshed.GetMessage() != "" ||
		refreshed.GetReadyReplicas() != 2 || refreshed.GetDesiredReplicas() != 2 ||
		refreshed.GetEndpoint() != "/worker/*" ||
		refreshed.GetActiveDigest() != artifact.GetDigest() || refreshed.GetActiveGeneration() != artifact.GetGeneration() {
		t.Fatalf("refreshed worker status = %+v", refreshed)
	}
	got, err := env.lookupWorkload(ctx, env.admin, "worker")
	if err != nil {
		t.Fatalf("GetWorkload(worker) error = %v", err)
	}
	if got.GetStatus() != "deployed" || got.GetReadyReplicas() != 2 || got.GetDesiredReplicas() != 2 ||
		got.GetActiveDigest() != artifact.GetDigest() {
		t.Fatalf("GetWorkload(worker) = %+v", got)
	}

	deployment, err = env.kube.AppsV1().Deployments("motherbase").Get(ctx, k8s.DeploymentName("worker"), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get worker deployment for broken rollout: %v", err)
	}
	deployment.Generation = 2
	deployment.Status.ObservedGeneration = 2
	deployment.Status.ReadyReplicas = 2
	deployment.Status.UpdatedReplicas = 0
	if _, err := env.kube.AppsV1().Deployments("motherbase").Update(ctx, deployment, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("update worker deployment broken status: %v", err)
	}
	broken := env.listWorkloads()["worker"]
	if broken.GetStatus() != "pending" || broken.GetMessage() != "waiting for pods" ||
		broken.GetReadyReplicas() != 2 || broken.GetDesiredReplicas() != 2 ||
		broken.GetActiveDigest() != artifact.GetDigest() {
		t.Fatalf("broken rollout worker status = %+v", broken)
	}
	got, err = env.lookupWorkload(ctx, env.admin, "worker")
	if err != nil {
		t.Fatalf("GetWorkload(worker) after broken rollout error = %v", err)
	}
	if got.GetStatus() != "pending" || got.GetReadyReplicas() != 2 || got.GetDesiredReplicas() != 2 {
		t.Fatalf("GetWorkload(worker) after broken rollout = %+v", got)
	}

	deployment, err = env.kube.AppsV1().Deployments("motherbase").Get(ctx, k8s.DeploymentName("worker"), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get worker deployment for recovery: %v", err)
	}
	deployment.Generation = 1
	deployment.Status.ObservedGeneration = 1
	deployment.Status.ReadyReplicas = 2
	deployment.Status.UpdatedReplicas = 2
	if _, err := env.kube.AppsV1().Deployments("motherbase").Update(ctx, deployment, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("update worker deployment recovery: %v", err)
	}
	if recovered := env.listWorkloads()["worker"]; recovered.GetStatus() != "deployed" {
		t.Fatalf("recovered worker status = %+v", recovered)
	}

	env.srv.reconciler = observeErrorReconciler{
		workloadReconciler: env.srv.reconciler,
		err:                errors.New("observe boom"),
	}
	deployment, err = env.kube.AppsV1().Deployments("motherbase").Get(ctx, k8s.DeploymentName("worker"), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get worker deployment for observe failure: %v", err)
	}
	deployment.Generation = 3
	deployment.Status.ObservedGeneration = 3
	deployment.Status.UpdatedReplicas = 0
	deployment.Status.ReadyReplicas = 0
	if _, err := env.kube.AppsV1().Deployments("motherbase").Update(ctx, deployment, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("update worker deployment observe failure: %v", err)
	}
	stored := env.listWorkloads()["worker"]
	if stored.GetStatus() != "deployed" || stored.GetReadyReplicas() != 2 || stored.GetDesiredReplicas() != 2 {
		t.Fatalf("stored status after observe error = %+v", stored)
	}
}

type observeErrorReconciler struct {
	workloadReconciler
	err error
}

func (o observeErrorReconciler) Observe(context.Context, *configspec.Spec) ([]k8s.WorkloadStatus, error) {
	return nil, o.err
}
