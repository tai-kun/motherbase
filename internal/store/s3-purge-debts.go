package store

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// RecordS3PurgeDebt records bucket as needing a purge. Re-recording an existing
// debt is a no-op.
func (s *Store) RecordS3PurgeDebt(ctx context.Context, bucket string) error {
	if strings.TrimSpace(bucket) == "" {
		return fmt.Errorf("%w: bucket is required", ErrInvalid)
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO s3_purge_debts (bucket, created_at) VALUES (?, ?)
		ON CONFLICT(bucket) DO NOTHING`,
		bucket, unixNanos(time.Now().UTC()),
	)
	return mapError(err)
}

// ListS3PurgeDebts returns buckets with unresolved purge debts sorted by name.
func (s *Store) ListS3PurgeDebts(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT bucket FROM s3_purge_debts ORDER BY bucket ASC`)
	if err != nil {
		return nil, mapError(err)
	}
	defer func() { _ = rows.Close() }()
	buckets := make([]string, 0)
	for rows.Next() {
		var bucket string
		if err := rows.Scan(&bucket); err != nil {
			return nil, mapError(err)
		}
		buckets = append(buckets, bucket)
	}
	if err := rows.Err(); err != nil {
		return nil, mapError(err)
	}
	return buckets, nil
}

// DeleteS3PurgeDebt removes the purge debt for bucket. Deleting a missing debt
// is a no-op.
func (s *Store) DeleteS3PurgeDebt(ctx context.Context, bucket string) error {
	if strings.TrimSpace(bucket) == "" {
		return fmt.Errorf("%w: bucket is required", ErrInvalid)
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM s3_purge_debts WHERE bucket = ?`, bucket)
	return mapError(err)
}
