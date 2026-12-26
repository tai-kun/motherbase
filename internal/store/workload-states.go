package store

import (
	"context"
	"time"
)

// WorkloadState is the observed runtime state of a workload.
type WorkloadState struct {
	Name             string
	ActiveDigest     string
	Status           string
	Message          string
	Endpoint         string
	UpdatedAt        time.Time
	ActiveGeneration int64
	DesiredReplicas  int32
	ReadyReplicas    int32
}

// GetWorkloadState returns the state of a workload or ErrNotFound.
func (s *Store) GetWorkloadState(ctx context.Context, name string) (WorkloadState, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT name, active_digest, status, message, endpoint, updated_at,
		       active_generation, desired_replicas, ready_replicas
		FROM workload_states WHERE name = ?`, name)
	return scanWorkloadState(row)
}

// UpsertWorkloadState inserts or fully replaces a workload state.
//
//nolint:gocritic // public API accepts WorkloadState by value
func (s *Store) UpsertWorkloadState(ctx context.Context, st WorkloadState) error {
	if err := ValidateWorkloadName(st.Name); err != nil {
		return err
	}
	if st.Status == "" {
		st.Status = "pending"
	}
	updatedAt := normalizeNow(st.UpdatedAt)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO workload_states (
			name, active_digest, status, message, endpoint, updated_at,
			active_generation, desired_replicas, ready_replicas
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET
			active_digest = excluded.active_digest,
			status = excluded.status,
			message = excluded.message,
			endpoint = excluded.endpoint,
			updated_at = excluded.updated_at,
			active_generation = excluded.active_generation,
			desired_replicas = excluded.desired_replicas,
			ready_replicas = excluded.ready_replicas`,
		st.Name, st.ActiveDigest, st.Status, st.Message, st.Endpoint, unixNanos(updatedAt),
		st.ActiveGeneration, st.DesiredReplicas, st.ReadyReplicas,
	)
	return mapError(err)
}

// ListWorkloadStates returns all workload states sorted by name.
func (s *Store) ListWorkloadStates(ctx context.Context) ([]WorkloadState, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT name, active_digest, status, message, endpoint, updated_at,
		       active_generation, desired_replicas, ready_replicas
		FROM workload_states ORDER BY name ASC`)
	if err != nil {
		return nil, mapError(err)
	}
	defer func() { _ = rows.Close() }()
	states := make([]WorkloadState, 0)
	for rows.Next() {
		st, err := scanWorkloadState(rows)
		if err != nil {
			return nil, err
		}
		states = append(states, st)
	}
	if err := rows.Err(); err != nil {
		return nil, mapError(err)
	}
	return states, nil
}

// SetWorkloadActiveArtifact updates only the active artifact fields of a
// workload state, preserving status, message, endpoint, and replica fields. If
// the state does not exist, a default pending state is created.
func (s *Store) SetWorkloadActiveArtifact(ctx context.Context, name, digest string, generation int64, now time.Time) error {
	if err := ValidateWorkloadName(name); err != nil {
		return err
	}
	if generation < 0 {
		return ErrInvalid
	}
	now = normalizeNow(now)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO workload_states (
			name, active_digest, status, message, endpoint, updated_at,
			active_generation, desired_replicas, ready_replicas
		) VALUES (?, ?, 'pending', '', '', ?, ?, 0, 0)
		ON CONFLICT(name) DO UPDATE SET
			active_digest = excluded.active_digest,
			active_generation = excluded.active_generation,
			updated_at = excluded.updated_at`,
		name, digest, unixNanos(now), generation,
	)
	return mapError(err)
}

// DeleteWorkloadState removes a workload state or returns ErrNotFound.
func (s *Store) DeleteWorkloadState(ctx context.Context, name string) error {
	result, err := s.db.ExecContext(ctx, `DELETE FROM workload_states WHERE name = ?`, name)
	if err != nil {
		return mapError(err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

func scanWorkloadState(row rowScanner) (WorkloadState, error) {
	var (
		st        WorkloadState
		updatedAt int64
	)
	if err := row.Scan(&st.Name, &st.ActiveDigest, &st.Status, &st.Message, &st.Endpoint, &updatedAt,
		&st.ActiveGeneration, &st.DesiredReplicas, &st.ReadyReplicas); err != nil {
		return WorkloadState{}, requireNotFound(err)
	}
	st.UpdatedAt = fromUnixNanos(updatedAt)
	return st, nil
}
