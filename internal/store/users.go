package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/tai-kun/motherbase/internal/principal"
)

const userSelectColumns = "id, username, email, password_hash, role, created_at, auth_issuer, auth_subject"

// User is a persisted MotherBase account.
type User struct {
	ID           string
	Username     string
	Email        string
	PasswordHash string
	Role         principal.Role
	CreatedAt    time.Time
	AuthIssuer   string
	AuthSubject  string
}

// CountUsers returns the number of registered users.
func (s *Store) CountUsers(ctx context.Context) (int, error) {
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&count); err != nil {
		return 0, mapError(err)
	}
	return count, nil
}

// CreateUser creates a user with a generated random hex ID. Usernames are
// unique and matched exactly.
func (s *Store) CreateUser(ctx context.Context, username, email, passwordHash string, role principal.Role) (User, error) {
	return s.CreateOIDCUser(ctx, username, email, passwordHash, role, "", "")
}

// CreateOIDCUser creates a user with an OIDC issuer/subject identity. Both
// issuer and subject must be set together or both empty for a local user.
func (s *Store) CreateOIDCUser(ctx context.Context, username, email, passwordHash string, role principal.Role, issuer, subject string) (User, error) {
	if strings.TrimSpace(username) == "" {
		return User{}, fmt.Errorf("%w: username is required", ErrInvalid)
	}
	if !validRole(role) {
		return User{}, fmt.Errorf("%w: invalid role %q", ErrInvalid, role)
	}
	issuerSet := strings.TrimSpace(issuer) != ""
	subjectSet := strings.TrimSpace(subject) != ""
	if issuerSet != subjectSet || (issuer != "" && !issuerSet) || (subject != "" && !subjectSet) {
		return User{}, fmt.Errorf("%w: auth issuer and subject must both be set", ErrInvalid)
	}
	id, err := newID()
	if err != nil {
		return User{}, err
	}
	now := time.Now().UTC()
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO users (id, username, email, password_hash, role, created_at, auth_issuer, auth_subject) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		id, username, email, passwordHash, string(role), unixNanos(now), issuer, subject,
	)
	if err != nil {
		return User{}, mapError(err)
	}
	return User{
		ID:           id,
		Username:     username,
		Email:        email,
		PasswordHash: passwordHash,
		Role:         role,
		CreatedAt:    now,
		AuthIssuer:   issuer,
		AuthSubject:  subject,
	}, nil
}

// UserByUsername looks up a user by exact username.
func (s *Store) UserByUsername(ctx context.Context, name string) (User, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+userSelectColumns+` FROM users WHERE username = ?`, name,
	)
	return scanUser(row)
}

// UserByID looks up a user by ID.
func (s *Store) UserByID(ctx context.Context, id string) (User, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+userSelectColumns+` FROM users WHERE id = ?`, id,
	)
	return scanUser(row)
}

// UserByOIDCSubject looks up a user by its OIDC issuer and subject identity.
func (s *Store) UserByOIDCSubject(ctx context.Context, issuer, subject string) (User, error) {
	if strings.TrimSpace(issuer) == "" || strings.TrimSpace(subject) == "" {
		return User{}, ErrNotFound
	}
	row := s.db.QueryRowContext(ctx,
		`SELECT `+userSelectColumns+` FROM users WHERE auth_issuer = ? AND auth_subject = ?`, issuer, subject,
	)
	return scanUser(row)
}

// UpdateUserPasswordHash replaces a user's password hash.
func (s *Store) UpdateUserPasswordHash(ctx context.Context, id, hash string) error {
	return s.updateUserField(ctx, "password_hash", hash, id)
}

// UpdateUserEmail replaces a user's email address.
func (s *Store) UpdateUserEmail(ctx context.Context, id, email string) error {
	return s.updateUserField(ctx, "email", email, id)
}

// UpdateUserRole replaces a user's role.
func (s *Store) UpdateUserRole(ctx context.Context, id string, role principal.Role) error {
	if !validRole(role) {
		return fmt.Errorf("%w: invalid role %q", ErrInvalid, role)
	}
	return s.updateUserField(ctx, "role", string(role), id)
}

func (s *Store) updateUserField(ctx context.Context, column, value, id string) error {
	var query string
	switch column {
	case "password_hash":
		query = `UPDATE users SET password_hash = ? WHERE id = ?`
	case "email":
		query = `UPDATE users SET email = ? WHERE id = ?`
	case "role":
		query = `UPDATE users SET role = ? WHERE id = ?`
	default:
		return fmt.Errorf("%w: invalid user column %q", ErrInvalid, column)
	}
	result, err := s.db.ExecContext(ctx, query, value, id)
	if err != nil {
		return mapError(err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: update user %s: %w", column, err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

func scanUser(row rowScanner) (User, error) {
	var (
		user      User
		role      string
		createdAt int64
	)
	if err := row.Scan(&user.ID, &user.Username, &user.Email, &user.PasswordHash, &role, &createdAt, &user.AuthIssuer, &user.AuthSubject); err != nil {
		return User{}, requireNotFound(err)
	}
	user.Role = principal.Role(role)
	user.CreatedAt = fromUnixNanos(createdAt)
	return user, nil
}
