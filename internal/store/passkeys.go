package store

import (
	"context"
	"fmt"
	"time"
)

// PasskeyCredential is a stored WebAuthn credential record.
type PasskeyCredential struct {
	UserID       string
	CredentialID string
	JSON         string
	CreatedAt    time.Time
}

// SavePasskeyCredential inserts or replaces a passkey credential by credential
// ID.
func (s *Store) SavePasskeyCredential(ctx context.Context, userID, credentialID, credentialJSON string, now time.Time) error {
	if userID == "" || credentialID == "" || credentialJSON == "" {
		return fmt.Errorf("%w: user id, credential id, and credential json are required", ErrInvalid)
	}
	now = normalizeNow(now)
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO passkey_credentials (credential_id, user_id, credential_json, created_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(credential_id) DO UPDATE SET
			credential_json = excluded.credential_json,
			created_at = excluded.created_at
		WHERE passkey_credentials.user_id = excluded.user_id`,
		credentialID, userID, credentialJSON, unixNanos(now),
	)
	if err != nil {
		return mapError(err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: save passkey credential: %w", err)
	}
	if affected == 0 {
		return fmt.Errorf("%w: passkey credential already belongs to another user", ErrConflict)
	}
	return nil
}

// PasskeyCredentials returns stored credential JSON blobs for a user.
func (s *Store) PasskeyCredentials(ctx context.Context, userID string) ([][]byte, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT credential_json FROM passkey_credentials
		WHERE user_id = ? ORDER BY created_at ASC, credential_id ASC`, userID)
	if err != nil {
		return nil, mapError(err)
	}
	defer func() { _ = rows.Close() }()
	credentials := make([][]byte, 0)
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, mapError(err)
		}
		credentials = append(credentials, []byte(raw))
	}
	if err := rows.Err(); err != nil {
		return nil, mapError(err)
	}
	return credentials, nil
}

// PasskeyByCredentialID returns a stored credential record by credential ID.
func (s *Store) PasskeyByCredentialID(ctx context.Context, credentialID string) (PasskeyCredential, error) {
	var (
		credential PasskeyCredential
		createdAt  int64
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT user_id, credential_id, credential_json, created_at
		FROM passkey_credentials WHERE credential_id = ?`, credentialID,
	).Scan(&credential.UserID, &credential.CredentialID, &credential.JSON, &createdAt)
	if err != nil {
		return PasskeyCredential{}, requireNotFound(err)
	}
	credential.CreatedAt = fromUnixNanos(createdAt)
	return credential, nil
}

// UpdatePasskeyCredential replaces the JSON record and timestamp of an
// existing credential.
func (s *Store) UpdatePasskeyCredential(ctx context.Context, credentialID, credentialJSON string, now time.Time) error {
	now = normalizeNow(now)
	result, err := s.db.ExecContext(ctx,
		`UPDATE passkey_credentials SET credential_json = ?, created_at = ? WHERE credential_id = ?`,
		credentialJSON, unixNanos(now), credentialID,
	)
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
