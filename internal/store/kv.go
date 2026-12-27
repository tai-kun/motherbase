package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

const (
	maxKVFenceToken          int64 = 1<<63 - 1
	defaultKVFenceLimitPerNs       = 10000
)

var (
	// ErrKVFenceLimit is returned when a namespace reaches the persistent fence row limit.
	ErrKVFenceLimit = errors.New("store: kv fence limit reached")
)

// NextKVFence atomically increments and returns the persistent fencing token
// for a KV lease name.
func (s *Store) NextKVFence(ctx context.Context, namespace, name string) (int64, error) {
	if namespace == "" || name == "" {
		return 0, fmt.Errorf("%w: namespace and name are required", ErrInvalid)
	}
	limit := s.kvFenceLimitPerNamespace
	if limit <= 0 {
		limit = defaultKVFenceLimitPerNs
	}
	var token int64
	err := s.db.QueryRowContext(ctx, `
		INSERT INTO kv_fences (namespace, name, token)
		SELECT ?, ?, 1
		WHERE EXISTS (SELECT 1 FROM kv_fences WHERE namespace = ? AND name = ?)
		   OR (SELECT COUNT(*) FROM kv_fences WHERE namespace = ?) < ?
		ON CONFLICT(namespace, name) DO UPDATE SET token = kv_fences.token + 1
		WHERE kv_fences.token < ?
		RETURNING token`, namespace, name, namespace, name, namespace, limit, maxKVFenceToken).Scan(&token)
	if errors.Is(err, sql.ErrNoRows) {
		var existing int64
		lookupErr := s.db.QueryRowContext(ctx, `SELECT token FROM kv_fences WHERE namespace = ? AND name = ?`, namespace, name).Scan(&existing)
		if lookupErr == nil {
			return 0, fmt.Errorf("%w: kv fencing token exhausted for %s/%s", ErrInvalid, namespace, name)
		}
		if errors.Is(lookupErr, sql.ErrNoRows) {
			return 0, fmt.Errorf("%w: namespace %s", ErrKVFenceLimit, namespace)
		}
		return 0, mapError(lookupErr)
	}
	if err != nil {
		return 0, mapError(err)
	}
	if token <= 0 {
		return 0, fmt.Errorf("%w: kv fencing token out of range", ErrInvalid)
	}
	return token, nil
}

// DeleteKVFences removes all persistent fence rows for namespace.
func (s *Store) DeleteKVFences(ctx context.Context, namespace string) error {
	if namespace == "" {
		return fmt.Errorf("%w: namespace is required", ErrInvalid)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM kv_fences WHERE namespace = ?`, namespace); err != nil {
		return mapError(err)
	}
	return nil
}
