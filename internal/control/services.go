package control

import (
	"context"
	"errors"
	"fmt"
	"math"

	"connectrpc.com/connect"

	motherbasev1 "github.com/tai-kun/motherbase/gen/go/motherbase/v1"
	"github.com/tai-kun/motherbase/internal/principal"
	"github.com/tai-kun/motherbase/internal/secrets"
	"github.com/tai-kun/motherbase/internal/store"
)

func secretMetadataProto(metadata store.SecretMetadata) *motherbasev1.SecretMetadata {
	return &motherbasev1.SecretMetadata{
		Name:            metadata.Name,
		Generation:      uint32ToInt32(metadata.Generation),
		ActiveVersion:   uint32ToInt32(metadata.ActiveVersion),
		PreviousVersion: uint32ToInt32(metadata.PreviousVersion),
		UpdatedAt:       formatTimestamp(metadata.UpdatedAt),
	}
}

func uint32ToInt32(value uint32) int32 {
	if value > math.MaxInt32 {
		return math.MaxInt32
	}
	return int32(value) //nolint:gosec // bounded by the check above
}

// ListSecrets returns secret metadata without any secret values.
func (s *Server) ListSecrets(ctx context.Context, _ *connect.Request[motherbasev1.ListSecretsRequest]) (*connect.Response[motherbasev1.ListSecretsResponse], error) {
	if err := s.authorize(ctx, "secrets:all", principal.ActionRead); err != nil {
		return nil, err
	}
	metas, err := s.secretStore.List(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("list secrets: %w", err))
	}
	out := make([]*motherbasev1.SecretMetadata, 0, len(metas))
	for i := range metas {
		out = append(out, secretMetadataProto(metas[i]))
	}
	return connect.NewResponse(&motherbasev1.ListSecretsResponse{Secrets: out}), nil
}

// SetSecret stores a new encrypted version of a secret.
func (s *Server) SetSecret(ctx context.Context, req *connect.Request[motherbasev1.SetSecretRequest]) (*connect.Response[motherbasev1.SetSecretResponse], error) {
	if req == nil || req.Msg == nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("request is required"))
	}
	if err := s.authorize(ctx, "secrets:all", principal.ActionWrite); err != nil {
		return nil, err
	}
	meta, err := s.secretStore.Set(ctx, req.Msg.GetName(), req.Msg.GetValue())
	if err != nil {
		switch {
		case errors.Is(err, secrets.ErrInvalidSecret), errors.Is(err, store.ErrInvalid):
			return nil, connect.NewError(connect.CodeInvalidArgument, err)
		default:
			return nil, connect.NewError(connect.CodeInternal, errors.New("failed to store secret"))
		}
	}
	return connect.NewResponse(&motherbasev1.SetSecretResponse{
		Secret: secretMetadataProto(meta),
	}), nil
}

// DeleteSecret removes all versions of a secret.
func (s *Server) DeleteSecret(ctx context.Context, req *connect.Request[motherbasev1.DeleteSecretRequest]) (*connect.Response[motherbasev1.DeleteSecretResponse], error) {
	if req == nil || req.Msg == nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("request is required"))
	}
	if err := s.authorize(ctx, "secrets:all", principal.ActionWrite); err != nil {
		return nil, err
	}
	err := s.secretStore.Delete(ctx, req.Msg.GetName())
	switch {
	case errors.Is(err, secrets.ErrSecretNotFound), errors.Is(err, store.ErrNotFound):
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("secret %q not found", req.Msg.GetName()))
	case errors.Is(err, secrets.ErrInvalidSecret):
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	case err != nil:
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to delete secret"))
	default:
		return connect.NewResponse(&motherbasev1.DeleteSecretResponse{}), nil
	}
}

// GetHostMetrics returns a point-in-time host resource usage snapshot.
func (s *Server) GetHostMetrics(ctx context.Context, _ *connect.Request[motherbasev1.GetHostMetricsRequest]) (*connect.Response[motherbasev1.GetHostMetricsResponse], error) {
	if err := s.authorize(ctx, "host:all", principal.ActionRead); err != nil {
		return nil, err
	}
	metrics, err := s.hostCollector.Sample(ctx)
	if err != nil {
		switch {
		case errors.Is(err, context.Canceled):
			return nil, connect.NewError(connect.CodeCanceled, err)
		case errors.Is(err, context.DeadlineExceeded):
			return nil, connect.NewError(connect.CodeDeadlineExceeded, err)
		default:
			return nil, connect.NewError(connect.CodeInternal, errors.New("failed to collect host metrics"))
		}
	}
	return connect.NewResponse(&motherbasev1.GetHostMetricsResponse{
		Metrics: &motherbasev1.HostMetrics{
			CpuPercent:       metrics.CPUPercent,
			CpuCount:         int32(metrics.CPUCount), //nolint:gosec // CPU count fits in int32
			MemoryTotalBytes: metrics.MemoryTotalBytes,
			MemoryUsedBytes:  metrics.MemoryUsedBytes,
			DiskTotalBytes:   metrics.DiskTotalBytes,
			DiskUsedBytes:    metrics.DiskUsedBytes,
			Load1:            metrics.Load1,
			Load5:            metrics.Load5,
			Load15:           metrics.Load15,
			UptimeSeconds:    metrics.UptimeSeconds,
			Hostname:         metrics.Hostname,
			CollectedAt:      metrics.CollectedAt,
		},
	}), nil
}
