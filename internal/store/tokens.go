package store

import (
	"context"
	"fmt"
	"time"

	"github.com/tai-kun/motherbase/internal/principal"
)

// APIToken is token metadata. The secret value is stored only as a hash.
type APIToken struct {
	ID         string
	Name       string
	Prefix     string
	TokenHash  string
	Role       principal.Role
	CreatedAt  time.Time
	LastUsedAt *time.Time
	RevokedAt  *time.Time
}

// CreateAPIToken stores API token metadata using the provided ID and hash.
func (s *Store) CreateAPIToken(ctx context.Context, id, name, prefix, tokenHash string, role principal.Role, createdAt time.Time) (APIToken, error) {
	if id == "" || name == "" || tokenHash == "" {
		return APIToken{}, fmt.Errorf("%w: id, name, and token hash are required", ErrInvalid)
	}
	if !validRole(role) {
		return APIToken{}, fmt.Errorf("%w: invalid role %q", ErrInvalid, role)
	}
	createdAt = normalizeNow(createdAt)
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO api_tokens (id, name, prefix, token_hash, role, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		id, name, prefix, tokenHash, string(role), unixNanos(createdAt),
	)
	if err != nil {
		return APIToken{}, mapError(err)
	}
	return APIToken{
		ID:        id,
		Name:      name,
		Prefix:    prefix,
		TokenHash: tokenHash,
		Role:      role,
		CreatedAt: createdAt,
	}, nil
}

// ListAPITokens returns all API tokens including revoked ones, newest first.
func (s *Store) ListAPITokens(ctx context.Context) ([]APIToken, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, prefix, token_hash, role, created_at, last_used_at, revoked_at
		FROM api_tokens ORDER BY created_at DESC, id DESC`)
	if err != nil {
		return nil, mapError(err)
	}
	defer func() { _ = rows.Close() }()
	tokens := make([]APIToken, 0)
	for rows.Next() {
		token, err := scanAPIToken(rows)
		if err != nil {
			return nil, err
		}
		tokens = append(tokens, token)
	}
	if err := rows.Err(); err != nil {
		return nil, mapError(err)
	}
	return tokens, nil
}

// TokenByHash looks up an API token by its token hash, revoked or active.
func (s *Store) TokenByHash(ctx context.Context, tokenHash string) (APIToken, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, name, prefix, token_hash, role, created_at, last_used_at, revoked_at
		FROM api_tokens WHERE token_hash = ?`, tokenHash)
	token, err := scanAPIToken(row)
	if err != nil {
		return APIToken{}, err
	}
	return token, nil
}

// UpdateTokenLastUsed records the most recent use time of an API token without
// moving it backwards.
func (s *Store) UpdateTokenLastUsed(ctx context.Context, id string, now time.Time) error {
	timestamp := unixNanos(normalizeNow(now))
	result, err := s.db.ExecContext(ctx, `
		UPDATE api_tokens
		SET last_used_at = CASE WHEN last_used_at IS NULL OR last_used_at < ? THEN ? ELSE last_used_at END
		WHERE id = ?`, timestamp, timestamp, id)
	if err != nil {
		return mapError(err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: update token last used: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

// RevokeAPIToken marks a token revoked. Revoking an already revoked token is a
// no-op; a missing token returns ErrNotFound.
func (s *Store) RevokeAPIToken(ctx context.Context, id string, now time.Time) error {
	result, err := s.db.ExecContext(ctx,
		`UPDATE api_tokens SET revoked_at = COALESCE(revoked_at, ?) WHERE id = ?`,
		unixNanos(normalizeNow(now)), id,
	)
	if err != nil {
		return mapError(err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: revoke token: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

func scanAPIToken(row rowScanner) (APIToken, error) {
	var (
		token      APIToken
		role       string
		createdAt  int64
		lastUsedAt sqlNullInt64
		revokedAt  sqlNullInt64
	)
	if err := row.Scan(&token.ID, &token.Name, &token.Prefix, &token.TokenHash, &role, &createdAt, &lastUsedAt, &revokedAt); err != nil {
		return APIToken{}, requireNotFound(err)
	}
	token.Role = roleOf(role)
	token.CreatedAt = fromUnixNanos(createdAt)
	if lastUsedAt.Valid {
		t := fromUnixNanos(lastUsedAt.Int64)
		token.LastUsedAt = &t
	}
	if revokedAt.Valid {
		t := fromUnixNanos(revokedAt.Int64)
		token.RevokedAt = &t
	}
	return token, nil
}
