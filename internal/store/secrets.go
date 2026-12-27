package store

import (
	"context"
	"fmt"
	"time"
)

// SecretCiphertext is a single encrypted secret version.
type SecretCiphertext struct {
	Name       string
	Version    uint32
	Nonce      []byte
	Ciphertext []byte
}

// SecretMetadata describes a secret's active and previous versions.
type SecretMetadata struct {
	Name            string
	Generation      uint32
	ActiveVersion   uint32
	PreviousVersion uint32
	UpdatedAt       time.Time
}

// AddSecretVersion stores a new encrypted version, retaining only the active
// and immediately previous versions.
func (s *Store) AddSecretVersion(ctx context.Context, name string, nonce, ciphertext []byte, now time.Time) (SecretMetadata, error) {
	if name == "" {
		return SecretMetadata{}, fmt.Errorf("%w: secret name is required", ErrInvalid)
	}
	if len(nonce) == 0 || len(ciphertext) == 0 {
		return SecretMetadata{}, fmt.Errorf("%w: nonce and ciphertext are required", ErrInvalid)
	}
	return s.AddSecretVersionWith(ctx, name, now, func(uint32) ([]byte, []byte, error) {
		return nonce, ciphertext, nil
	})
}

// AddSecretVersionWith reads the next version number, invokes encrypt inside
// the transaction, and stores the returned ciphertext while retaining only the
// active and immediately previous versions.
func (s *Store) AddSecretVersionWith(ctx context.Context, name string, updatedAt time.Time, encrypt func(nextVersion uint32) (nonce, ciphertext []byte, err error)) (SecretMetadata, error) {
	if name == "" {
		return SecretMetadata{}, fmt.Errorf("%w: secret name is required", ErrInvalid)
	}
	if encrypt == nil {
		return SecretMetadata{}, fmt.Errorf("%w: encrypt function is required", ErrInvalid)
	}
	now := normalizeNow(updatedAt)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SecretMetadata{}, mapError(err)
	}
	defer func() { _ = tx.Rollback() }()

	var maxVersion uint32
	if err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(version), 0) FROM secret_versions WHERE name = ?`, name,
	).Scan(&maxVersion); err != nil {
		return SecretMetadata{}, mapError(err)
	}
	if maxVersion == ^uint32(0) {
		return SecretMetadata{}, fmt.Errorf("%w: secret version overflow", ErrInvalid)
	}
	newVersion := maxVersion + 1
	nonce, ciphertext, err := encrypt(newVersion)
	if err != nil {
		return SecretMetadata{}, fmt.Errorf("store: encrypt secret version: %w", err)
	}
	if len(nonce) == 0 || len(ciphertext) == 0 {
		return SecretMetadata{}, fmt.Errorf("%w: nonce and ciphertext are required", ErrInvalid)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO secret_versions (name, version, nonce, ciphertext, updated_at) VALUES (?, ?, ?, ?, ?)`,
		name, newVersion, nonce, ciphertext, unixNanos(now),
	); err != nil {
		return SecretMetadata{}, mapError(err)
	}
	if newVersion > 1 {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM secret_versions WHERE name = ? AND version < ?`, name, newVersion-1,
		); err != nil {
			return SecretMetadata{}, mapError(err)
		}
	}
	if err := tx.Commit(); err != nil {
		return SecretMetadata{}, mapError(err)
	}
	meta := SecretMetadata{
		Name:          name,
		Generation:    newVersion,
		ActiveVersion: newVersion,
		UpdatedAt:     now,
	}
	if maxVersion > 0 {
		meta.PreviousVersion = maxVersion
	}
	return meta, nil
}

// SecretVersions returns up to the two newest versions newest first, or
// ErrNotFound if the secret does not exist.
func (s *Store) SecretVersions(ctx context.Context, name string) ([]SecretCiphertext, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT name, version, nonce, ciphertext FROM secret_versions WHERE name = ? ORDER BY version DESC LIMIT 2`, name,
	)
	if err != nil {
		return nil, mapError(err)
	}
	defer func() { _ = rows.Close() }()
	versions := make([]SecretCiphertext, 0, 2)
	for rows.Next() {
		var version SecretCiphertext
		if err := rows.Scan(&version.Name, &version.Version, &version.Nonce, &version.Ciphertext); err != nil {
			return nil, mapError(err)
		}
		versions = append(versions, version)
	}
	if err := rows.Err(); err != nil {
		return nil, mapError(err)
	}
	if len(versions) == 0 {
		return nil, ErrNotFound
	}
	return versions, nil
}

// ListSecretMetadata lists metadata for all secrets sorted by name.
func (s *Store) ListSecretMetadata(ctx context.Context) ([]SecretMetadata, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT sv.name, sv.version, sv.updated_at, MIN(v.version)
		FROM secret_versions sv
		JOIN secret_versions v ON v.name = sv.name
		WHERE sv.version = (SELECT MAX(latest.version) FROM secret_versions latest WHERE latest.name = sv.name)
		GROUP BY sv.name, sv.version, sv.updated_at
		ORDER BY sv.name ASC`)
	if err != nil {
		return nil, mapError(err)
	}
	defer func() { _ = rows.Close() }()
	metas := make([]SecretMetadata, 0)
	for rows.Next() {
		var (
			meta      SecretMetadata
			maxVer    uint32
			minVer    uint32
			updatedAt int64
		)
		if err := rows.Scan(&meta.Name, &maxVer, &updatedAt, &minVer); err != nil {
			return nil, mapError(err)
		}
		meta.Generation = maxVer
		meta.ActiveVersion = maxVer
		if minVer < maxVer {
			meta.PreviousVersion = maxVer - 1
		}
		meta.UpdatedAt = fromUnixNanos(updatedAt)
		metas = append(metas, meta)
	}
	if err := rows.Err(); err != nil {
		return nil, mapError(err)
	}
	return metas, nil
}

// DeleteSecret removes all versions of a secret.
func (s *Store) DeleteSecret(ctx context.Context, name string) error {
	result, err := s.db.ExecContext(ctx, `DELETE FROM secret_versions WHERE name = ?`, name)
	if err != nil {
		return mapError(err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: delete secret: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

// ReplaceAllSecretCiphertexts atomically replaces ciphertext versions for
// multiple secrets in a single transaction.
func (s *Store) ReplaceAllSecretCiphertexts(ctx context.Context, updates map[string][]SecretCiphertext, now time.Time) error {
	if len(updates) == 0 {
		return nil
	}
	now = normalizeNow(now)
	for name, entries := range updates {
		if name == "" || len(entries) == 0 {
			return fmt.Errorf("%w: invalid secret replacement", ErrInvalid)
		}
		seen := make(map[uint32]bool, len(entries))
		for _, entry := range entries {
			if entry.Version == 0 || len(entry.Nonce) == 0 || len(entry.Ciphertext) == 0 {
				return fmt.Errorf("%w: invalid secret ciphertext entry", ErrInvalid)
			}
			if seen[entry.Version] {
				return fmt.Errorf("%w: duplicate secret version %d", ErrInvalid, entry.Version)
			}
			seen[entry.Version] = true
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return mapError(err)
	}
	defer func() { _ = tx.Rollback() }()
	for name, entries := range updates {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM secret_versions WHERE name = ?`, name).Scan(&count); err != nil {
			return mapError(err)
		}
		if count == 0 {
			return ErrNotFound
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM secret_versions WHERE name = ?`, name); err != nil {
			return mapError(err)
		}
		for _, entry := range entries {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO secret_versions (name, version, nonce, ciphertext, updated_at) VALUES (?, ?, ?, ?, ?)`,
				name, entry.Version, entry.Nonce, entry.Ciphertext, unixNanos(now),
			); err != nil {
				return mapError(err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return mapError(err)
	}
	return nil
}

// ReplaceSecretCiphertexts replaces all stored ciphertext versions for a
// secret, preserving version numbers. It is used for master key rotation.
func (s *Store) ReplaceSecretCiphertexts(ctx context.Context, name string, entries []SecretCiphertext, now time.Time) error {
	if name == "" {
		return fmt.Errorf("%w: secret name is required", ErrInvalid)
	}
	if len(entries) == 0 {
		return fmt.Errorf("%w: entries are required", ErrInvalid)
	}
	now = normalizeNow(now)
	seen := make(map[uint32]bool, len(entries))
	for _, entry := range entries {
		if entry.Version == 0 || len(entry.Nonce) == 0 || len(entry.Ciphertext) == 0 {
			return fmt.Errorf("%w: invalid secret ciphertext entry", ErrInvalid)
		}
		if seen[entry.Version] {
			return fmt.Errorf("%w: duplicate secret version %d", ErrInvalid, entry.Version)
		}
		seen[entry.Version] = true
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return mapError(err)
	}
	defer func() { _ = tx.Rollback() }()

	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM secret_versions WHERE name = ?`, name).Scan(&count); err != nil {
		return mapError(err)
	}
	if count == 0 {
		return ErrNotFound
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM secret_versions WHERE name = ?`, name); err != nil {
		return mapError(err)
	}
	for _, entry := range entries {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO secret_versions (name, version, nonce, ciphertext, updated_at) VALUES (?, ?, ?, ?, ?)`,
			name, entry.Version, entry.Nonce, entry.Ciphertext, unixNanos(now),
		); err != nil {
			return mapError(err)
		}
	}
	if err := tx.Commit(); err != nil {
		return mapError(err)
	}
	return nil
}
