package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ConfigRevision is a stored YAML configuration snapshot.
type ConfigRevision struct {
	Revision  int64
	YAML      string
	Message   string
	ETag      string
	UpdatedAt time.Time
}

// ActiveRef is the active artifact reference for a workload.
type ActiveRef struct {
	Digest     string
	Generation int64
}

// CurrentConfig returns the latest configuration revision or ErrNotFound when
// no configuration has been saved.
func (s *Store) CurrentConfig(ctx context.Context) (ConfigRevision, error) {
	row := s.db.QueryRowContext(ctx, `SELECT revision, yaml, message, etag, updated_at FROM config_revisions ORDER BY revision DESC LIMIT 1`)
	return scanConfigRevision(row)
}

// ConfigAt returns a specific configuration revision or ErrNotFound.
func (s *Store) ConfigAt(ctx context.Context, revision int64) (ConfigRevision, error) {
	row := s.db.QueryRowContext(ctx, `SELECT revision, yaml, message, etag, updated_at FROM config_revisions WHERE revision = ?`, revision)
	return scanConfigRevision(row)
}

// SaveConfig appends a new configuration revision with a monotonic revision
// starting at 1 and returns the stored revision.
func (s *Store) SaveConfig(ctx context.Context, yaml, message, etag string) (ConfigRevision, error) {
	if etag == "" {
		return ConfigRevision{}, fmt.Errorf("%w: etag is required", ErrInvalid)
	}
	now := time.Now().UTC()
	result, err := s.db.ExecContext(ctx,
		`INSERT INTO config_revisions (yaml, message, etag, updated_at) VALUES (?, ?, ?, ?)`,
		yaml, message, etag, unixNanos(now),
	)
	if err != nil {
		return ConfigRevision{}, mapError(err)
	}
	revision, err := result.LastInsertId()
	if err != nil {
		return ConfigRevision{}, fmt.Errorf("store: config revision id: %w", err)
	}
	return ConfigRevision{
		Revision:  revision,
		YAML:      yaml,
		Message:   message,
		ETag:      etag,
		UpdatedAt: now,
	}, nil
}

// SaveConfigAndActivate atomically appends a new configuration revision and
// updates active artifact references. The revision is max+1 and the ETag is
// the SHA-256 hex digest of the YAML concatenated with the decimal revision.
// Workload states preserve status fields; when pruneAbsent is true, states for
// workloads absent from active are deleted.
func (s *Store) SaveConfigAndActivate(ctx context.Context, yaml, message string, active map[string]ActiveRef, pruneAbsent bool) (ConfigRevision, error) {
	for name, ref := range active {
		if err := ValidateWorkloadName(name); err != nil {
			return ConfigRevision{}, err
		}
		if ref.Generation < 0 {
			return ConfigRevision{}, fmt.Errorf("%w: active generation must be non-negative", ErrInvalid)
		}
	}
	now := time.Now().UTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ConfigRevision{}, mapError(err)
	}
	defer func() { _ = tx.Rollback() }()

	var maxRevision int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(revision), 0) FROM config_revisions`).Scan(&maxRevision); err != nil {
		return ConfigRevision{}, mapError(err)
	}
	revision := maxRevision + 1
	etag := configRevisionETag(yaml, revision)
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO config_revisions (revision, yaml, message, etag, updated_at) VALUES (?, ?, ?, ?, ?)`,
		revision, yaml, message, etag, unixNanos(now),
	); err != nil {
		return ConfigRevision{}, mapError(err)
	}
	names := make([]string, 0, len(active))
	for name, ref := range active {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO workload_states (
				name, active_digest, status, message, endpoint, updated_at,
				active_generation, desired_replicas, ready_replicas
			) VALUES (?, ?, 'pending', '', '', ?, ?, 0, 0)
			ON CONFLICT(name) DO UPDATE SET
				active_digest = excluded.active_digest,
				active_generation = excluded.active_generation,
				updated_at = excluded.updated_at`,
			name, ref.Digest, unixNanos(now), ref.Generation,
		); err != nil {
			return ConfigRevision{}, mapError(err)
		}
		names = append(names, name)
	}
	if pruneAbsent {
		if len(names) == 0 {
			if _, err := tx.ExecContext(ctx, `DELETE FROM workload_states`); err != nil {
				return ConfigRevision{}, mapError(err)
			}
		} else {
			placeholders := strings.Repeat("?,", len(names)-1) + "?"
			args := make([]any, len(names))
			for i, name := range names {
				args[i] = name
			}
			deleteQuery := `DELETE FROM workload_states WHERE name NOT IN (` + placeholders + `)` //nolint:gosec // placeholders contains only "?" characters.
			if _, err := tx.ExecContext(ctx, deleteQuery, args...); err != nil {
				return ConfigRevision{}, mapError(err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return ConfigRevision{}, mapError(err)
	}
	return ConfigRevision{
		Revision:  revision,
		YAML:      yaml,
		Message:   message,
		ETag:      etag,
		UpdatedAt: now,
	}, nil
}

func configRevisionETag(yaml string, revision int64) string {
	sum := sha256.Sum256([]byte(yaml + strconv.FormatInt(revision, 10)))
	return hex.EncodeToString(sum[:])
}

// UpdateConfigETag replaces the stored ETag of an existing revision.
func (s *Store) UpdateConfigETag(ctx context.Context, revision int64, etag string) error {
	if revision <= 0 || etag == "" {
		return fmt.Errorf("%w: revision and etag are required", ErrInvalid)
	}
	result, err := s.db.ExecContext(ctx, `UPDATE config_revisions SET etag = ? WHERE revision = ?`, etag, revision)
	if err != nil {
		return mapError(err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: update config etag: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

// ListConfigRevisions returns configuration revisions newest first.
func (s *Store) ListConfigRevisions(ctx context.Context) ([]ConfigRevision, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT revision, yaml, message, etag, updated_at FROM config_revisions ORDER BY revision DESC`)
	if err != nil {
		return nil, mapError(err)
	}
	defer func() { _ = rows.Close() }()
	revisions := make([]ConfigRevision, 0)
	for rows.Next() {
		rev, err := scanConfigRevision(rows)
		if err != nil {
			return nil, err
		}
		revisions = append(revisions, rev)
	}
	if err := rows.Err(); err != nil {
		return nil, mapError(err)
	}
	return revisions, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanConfigRevision(row rowScanner) (ConfigRevision, error) {
	var (
		rev       ConfigRevision
		updatedAt int64
	)
	if err := row.Scan(&rev.Revision, &rev.YAML, &rev.Message, &rev.ETag, &updatedAt); err != nil {
		return ConfigRevision{}, requireNotFound(err)
	}
	rev.UpdatedAt = fromUnixNanos(updatedAt)
	return rev, nil
}
