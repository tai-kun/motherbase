package store

import (
	"context"
	"fmt"
	"time"
)

// Artifact is a registered workload artifact generation.
type Artifact struct {
	Workload   string
	Digest     string
	Filename   string
	MediaType  string
	Generation int64
	SizeBytes  int64
	CreatedAt  time.Time
}

// RegisterArtifact idempotently registers an artifact. Re-registering the same
// workload and digest returns the existing artifact; a new digest receives the
// next generation.
func (s *Store) RegisterArtifact(ctx context.Context, workload, digest, filename, mediaType string, size int64, now time.Time) (Artifact, error) {
	if err := ValidateWorkloadName(workload); err != nil {
		return Artifact{}, err
	}
	if digest == "" || filename == "" {
		return Artifact{}, fmt.Errorf("%w: digest and filename are required", ErrInvalid)
	}
	if size < 0 {
		return Artifact{}, fmt.Errorf("%w: size must be non-negative", ErrInvalid)
	}
	now = normalizeNow(now)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Artifact{}, mapError(err)
	}
	defer func() { _ = tx.Rollback() }()

	existing, err := scanArtifact(tx.QueryRowContext(ctx, `
		SELECT workload, digest, filename, media_type, generation, size_bytes, created_at
		FROM artifacts WHERE workload = ? AND digest = ?`, workload, digest))
	if err == nil {
		return existing, nil
	}
	if !isNotFound(err) {
		return Artifact{}, err
	}

	var maxGeneration int64
	if err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(generation), 0) FROM artifacts WHERE workload = ?`, workload,
	).Scan(&maxGeneration); err != nil {
		return Artifact{}, mapError(err)
	}
	generation := maxGeneration + 1
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO artifacts (workload, digest, filename, media_type, generation, size_bytes, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		workload, digest, filename, mediaType, generation, size, unixNanos(now),
	); err != nil {
		return Artifact{}, mapError(err)
	}
	if err := tx.Commit(); err != nil {
		return Artifact{}, mapError(err)
	}
	return Artifact{
		Workload:   workload,
		Digest:     digest,
		Filename:   filename,
		MediaType:  mediaType,
		Generation: generation,
		SizeBytes:  size,
		CreatedAt:  now,
	}, nil
}

// ListArtifacts lists artifacts newest generation first. An empty workload
// lists artifacts across all workloads.
func (s *Store) ListArtifacts(ctx context.Context, workload string) ([]Artifact, error) {
	query := `SELECT workload, digest, filename, media_type, generation, size_bytes, created_at FROM artifacts`
	var args []any
	if workload != "" {
		query += ` WHERE workload = ?`
		args = append(args, workload)
	}
	query += ` ORDER BY workload ASC, generation DESC`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, mapError(err)
	}
	defer func() { _ = rows.Close() }()
	artifacts := make([]Artifact, 0)
	for rows.Next() {
		artifact, err := scanArtifact(rows)
		if err != nil {
			return nil, err
		}
		artifacts = append(artifacts, artifact)
	}
	if err := rows.Err(); err != nil {
		return nil, mapError(err)
	}
	return artifacts, nil
}

// ArtifactByDigest returns the artifact for workload with the given digest.
func (s *Store) ArtifactByDigest(ctx context.Context, workload, digest string) (Artifact, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT workload, digest, filename, media_type, generation, size_bytes, created_at
		FROM artifacts WHERE workload = ? AND digest = ?`, workload, digest)
	return scanArtifact(row)
}

// ArtifactByGeneration returns the artifact for workload with the given
// generation.
func (s *Store) ArtifactByGeneration(ctx context.Context, workload string, generation int64) (Artifact, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT workload, digest, filename, media_type, generation, size_bytes, created_at
		FROM artifacts WHERE workload = ? AND generation = ?`, workload, generation)
	return scanArtifact(row)
}

func scanArtifact(row rowScanner) (Artifact, error) {
	var (
		artifact  Artifact
		createdAt int64
	)
	if err := row.Scan(&artifact.Workload, &artifact.Digest, &artifact.Filename, &artifact.MediaType, &artifact.Generation, &artifact.SizeBytes, &createdAt); err != nil {
		return Artifact{}, requireNotFound(err)
	}
	artifact.CreatedAt = fromUnixNanos(createdAt)
	return artifact, nil
}
