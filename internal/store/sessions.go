package store

import (
	"context"
	"fmt"
	"time"
)

// CreateSession stores a hashed session token for a user.
func (s *Store) CreateSession(ctx context.Context, tokenHash, userID string, expiresAt time.Time) error {
	if tokenHash == "" || userID == "" {
		return fmt.Errorf("%w: token hash and user id are required", ErrInvalid)
	}
	now := time.Now().UTC()
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO sessions (token_hash, user_id, expires_at, created_at) VALUES (?, ?, ?, ?)`,
		tokenHash, userID, unixNanos(expiresAt), unixNanos(now),
	)
	return mapError(err)
}

// UserBySessionTokenHash resolves an unexpired session. Expired sessions are
// deleted and reported as ErrNotFound.
func (s *Store) UserBySessionTokenHash(ctx context.Context, tokenHash string, now time.Time) (User, time.Time, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var (
		user      User
		role      string
		createdAt int64
		expiresAt int64
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT u.id, u.username, u.email, u.password_hash, u.role, u.created_at, u.auth_issuer, u.auth_subject, s.expires_at
		FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = ?`, tokenHash,
	).Scan(&user.ID, &user.Username, &user.Email, &user.PasswordHash, &role, &createdAt, &user.AuthIssuer, &user.AuthSubject, &expiresAt)
	if err != nil {
		return User{}, time.Time{}, requireNotFound(err)
	}
	if expiresAt <= unixNanos(now) {
		_, _ = s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, tokenHash)
		return User{}, time.Time{}, ErrNotFound
	}
	user.Role = roleOf(role)
	user.CreatedAt = fromUnixNanos(createdAt)
	return user, fromUnixNanos(expiresAt), nil
}

// DeleteSession removes a session token hash. Deleting a missing session is a
// no-op.
func (s *Store) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, tokenHash)
	return mapError(err)
}

// DeleteAllSessions removes every session.
func (s *Store) DeleteAllSessions(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions`)
	return mapError(err)
}

// DeleteExpiredSessions removes sessions expired at or before now.
func (s *Store) DeleteExpiredSessions(ctx context.Context, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ?`, unixNanos(now))
	return mapError(err)
}
