package control

import (
	"context"
	"errors"
	"fmt"
	"time"

	"connectrpc.com/connect"

	motherbasev1 "github.com/tai-kun/motherbase/gen/go/motherbase/v1"
	"github.com/tai-kun/motherbase/internal/principal"
	"github.com/tai-kun/motherbase/internal/store"
)

func artifactProto(artifact *store.Artifact, active bool) *motherbasev1.Artifact {
	return &motherbasev1.Artifact{
		Workload:   artifact.Workload,
		Digest:     artifact.Digest,
		Generation: artifact.Generation,
		Filename:   artifact.Filename,
		SizeBytes:  artifact.SizeBytes,
		CreatedAt:  artifact.CreatedAt.UTC().Format(time.RFC3339),
		Active:     active,
		MediaType:  artifact.MediaType,
	}
}

func (s *Server) artifactIsActive(ctx context.Context, artifact *store.Artifact) bool {
	state, err := s.store.GetWorkloadState(ctx, artifact.Workload)
	if err == nil {
		return state.ActiveDigest == artifact.Digest && state.ActiveGeneration == artifact.Generation
	}
	if !errors.Is(err, store.ErrNotFound) {
		return false
	}
	snap := s.currentState()
	if snap == nil {
		return false
	}
	active, ok := snap.active[artifact.Workload]
	return ok && active.Digest == artifact.Digest && active.Generation == artifact.Generation
}

func (s *Server) acquireUploadSlot(ctx context.Context) (func(), error) {
	if s.uploadSlots == nil {
		return func() {}, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, uploadContextError(err)
	}
	select {
	case s.uploadSlots <- struct{}{}:
		return func() { <-s.uploadSlots }, nil
	case <-ctx.Done():
		return nil, uploadContextError(ctx.Err())
	default:
		return nil, connect.NewError(connect.CodeResourceExhausted, errors.New("artifact upload concurrency limit reached"))
	}
}

func uploadContextError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return connect.NewError(connect.CodeDeadlineExceeded, err)
	}
	return connect.NewError(connect.CodeCanceled, err)
}

// UploadArtifact stores a workload artifact without activating it.
func (s *Server) UploadArtifact(ctx context.Context, req *connect.Request[motherbasev1.UploadArtifactRequest]) (*connect.Response[motherbasev1.UploadArtifactResponse], error) {
	if req == nil || req.Msg == nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("request is required"))
	}
	msg := req.Msg
	workloadName := msg.GetWorkload()
	if err := s.authorize(ctx, "workloads:"+workloadName, principal.ActionWrite); err != nil {
		return nil, err
	}
	if err := store.ValidateWorkloadName(workloadName); err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}
	if msg.GetFilename() == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("artifact filename is required"))
	}
	if len(msg.GetContent()) == 0 {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("artifact content is required"))
	}
	snap := s.currentState()
	if snap == nil {
		return nil, connect.NewError(connect.CodeInternal, errors.New("control: configuration is not loaded"))
	}
	if workload, exists := snap.spec.Workloads[workloadName]; exists && workload.Runtime == "oci-pod" {
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("oci-pod workload %q does not use artifacts", workloadName))
	}
	release, err := s.acquireUploadSlot(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	artifact, err := s.artifactStore.Upload(ctx, workloadName, msg.GetFilename(), msg.GetContent(), msg.GetMediaType())
	if err != nil {
		if errors.Is(err, store.ErrInvalid) {
			return nil, connect.NewError(connect.CodeInvalidArgument, err)
		}
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("upload artifact: %w", err))
	}
	active := s.artifactIsActive(ctx, &artifact)
	return connect.NewResponse(&motherbasev1.UploadArtifactResponse{
		Artifact: artifactProto(&artifact, active),
	}), nil
}

// ListArtifacts returns uploaded artifact metadata for a workload.
func (s *Server) ListArtifacts(ctx context.Context, req *connect.Request[motherbasev1.ListArtifactsRequest]) (*connect.Response[motherbasev1.ListArtifactsResponse], error) {
	workloadName := ""
	if req != nil && req.Msg != nil {
		workloadName = req.Msg.GetWorkload()
	}
	if err := s.authorize(ctx, "artifacts:"+workloadName, principal.ActionRead); err != nil {
		return nil, err
	}
	artifacts, err := s.store.ListArtifacts(ctx, workloadName)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("list artifacts: %w", err))
	}
	states, err := s.store.ListWorkloadStates(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("list workload states: %w", err))
	}
	byWorkload := make(map[string]store.WorkloadState, len(states))
	for i := range states {
		byWorkload[states[i].Name] = states[i]
	}
	snap := s.currentState()
	out := make([]*motherbasev1.Artifact, 0, len(artifacts))
	for i := range artifacts {
		artifact := artifacts[i]
		active := false
		if state, ok := byWorkload[artifact.Workload]; ok {
			active = state.ActiveDigest == artifact.Digest && state.ActiveGeneration == artifact.Generation
		} else if snap != nil {
			if current, ok := snap.active[artifact.Workload]; ok {
				active = current.Digest == artifact.Digest && current.Generation == artifact.Generation
			}
		}
		out = append(out, artifactProto(&artifact, active))
	}
	return connect.NewResponse(&motherbasev1.ListArtifactsResponse{Artifacts: out}), nil
}
