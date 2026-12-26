// Package store provides the SQLite-backed persistence layer for the
// MotherBase control plane.
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/ncruces/go-sqlite3"
	"github.com/ncruces/go-sqlite3/driver"

	"github.com/tai-kun/motherbase/internal/principal"
)

var (
	// ErrNotFound indicates the requested resource does not exist.
	ErrNotFound = errors.New("store: not found")
	// ErrConflict indicates a unique constraint violation.
	ErrConflict = errors.New("store: conflict")
	// ErrInvalid indicates invalid input.
	ErrInvalid = errors.New("store: invalid input")
)

var workloadNamePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

// Store wraps a SQLite connection pool with MotherBase persistence methods.
type Store struct {
	db                       *sql.DB
	kvFenceLimitPerNamespace int64
}

// OpenOption configures a Store during Open.
type OpenOption func(*Store)

// WithKVFenceLimitPerNamespace bounds persistent KV fence rows per namespace.
func WithKVFenceLimitPerNamespace(limit int64) OpenOption {
	return func(s *Store) {
		s.kvFenceLimitPerNamespace = limit
	}
}

// Open opens or creates the SQLite database at path and applies migrations.
// A path of ":memory:" creates an in-memory database.
func Open(path string, opts ...OpenOption) (*Store, error) {
	if path == "" {
		return nil, fmt.Errorf("%w: empty database path", ErrInvalid)
	}
	dsn, err := databaseDSN(path)
	if err != nil {
		return nil, err
	}
	db, err := driver.Open(dsn)
	if err != nil {
		return nil, fmt.Errorf("store: open database: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	st := &Store{db: db, kvFenceLimitPerNamespace: defaultKVFenceLimitPerNs}
	for _, opt := range opts {
		if opt != nil {
			opt(st)
		}
	}
	if st.kvFenceLimitPerNamespace <= 0 {
		st.kvFenceLimitPerNamespace = defaultKVFenceLimitPerNs
	}
	if err := st.migrate(context.Background()); err != nil {
		_ = db.Close()
		return nil, err
	}
	return st, nil
}

func databaseDSN(path string) (string, error) {
	if path == ":memory:" {
		return "file::memory:?_txlock=immediate&_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)", nil
	}
	if strings.HasPrefix(path, "file:") {
		return fileDatabaseDSN(path)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("store: resolve database path: %w", err)
	}
	if err := prepareDatabaseFile(abs, true); err != nil {
		return "", err
	}
	u := &url.URL{Scheme: "file", Path: abs}
	applyDatabasePragmas(u, false, false)
	return u.String(), nil
}

func fileDatabaseDSN(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("store: parse database DSN: %w", err)
	}
	q := u.Query()
	mode := strings.ToLower(q.Get("mode"))
	memory := mode == "memory" || u.Opaque == ":memory:" || u.Path == ":memory:"
	readOnly := mode == "ro"
	if !memory {
		filePath := u.Path
		if filePath == "" {
			filePath = u.Opaque
		}
		if filePath != "" && (u.Host == "" || u.Host == "localhost") {
			abs, absErr := filepath.Abs(filePath)
			if absErr != nil {
				return "", fmt.Errorf("store: resolve database path: %w", absErr)
			}
			if readOnly {
				if err := secureExistingDatabaseFile(abs); err != nil {
					return "", err
				}
			} else if err := prepareDatabaseFile(abs, true); err != nil {
				return "", err
			}
			u.Host = ""
			u.Path = abs
			u.Opaque = ""
			u.RawPath = ""
		}
	}
	applyDatabasePragmas(u, memory, readOnly)
	return u.String(), nil
}

func applyDatabasePragmas(u *url.URL, memory, readOnly bool) {
	q := u.Query()
	if !readOnly && q.Get("_txlock") == "" {
		q.Set("_txlock", "immediate")
	}
	addPragmaIfMissing(q, "busy_timeout", "busy_timeout(10000)")
	addPragmaIfMissing(q, "foreign_keys", "foreign_keys(1)")
	if !readOnly && !memory {
		addPragmaIfMissing(q, "journal_mode", "journal_mode(WAL)")
	}
	u.RawQuery = q.Encode()
}

func addPragmaIfMissing(q url.Values, name, value string) {
	for _, pragma := range q["_pragma"] {
		normalized := strings.ToLower(strings.TrimSpace(pragma))
		if normalized == name || strings.HasPrefix(normalized, name+"(") || strings.HasPrefix(normalized, name+"=") {
			return
		}
	}
	q.Add("_pragma", value)
}

func prepareDatabaseFile(abs string, create bool) error {
	if !create {
		return secureExistingDatabaseFile(abs)
	}
	dir := filepath.Dir(abs)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("store: create data directory: %w", err)
	}
	file, err := os.OpenFile(abs, os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // database path is an explicit configuration value
	if err != nil {
		return fmt.Errorf("store: create database file: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("store: close database file: %w", err)
	}
	if err := os.Chmod(abs, 0o600); err != nil {
		return fmt.Errorf("store: set database permissions: %w", err)
	}
	return nil
}

func secureExistingDatabaseFile(abs string) error {
	info, err := os.Stat(abs)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("store: stat database file: %w", err)
	}
	if info.IsDir() {
		return fmt.Errorf("%w: database path is a directory", ErrInvalid)
	}
	if err := os.Chmod(abs, 0o600); err != nil {
		return fmt.Errorf("store: set database permissions: %w", err)
	}
	return nil
}

// Close closes the underlying database connection pool.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// Ping verifies the database connection is usable.
func (s *Store) Ping(ctx context.Context) error {
	return s.db.PingContext(ctx)
}

func (s *Store) migrate(ctx context.Context) error {
	statements := []string{
		`CREATE TABLE IF NOT EXISTS config_revisions (
			revision INTEGER PRIMARY KEY AUTOINCREMENT,
			yaml TEXT NOT NULL,
			message TEXT NOT NULL DEFAULT '',
			etag TEXT NOT NULL UNIQUE,
			updated_at INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS users (
			id TEXT PRIMARY KEY,
			username TEXT NOT NULL UNIQUE,
			email TEXT NOT NULL DEFAULT '',
			password_hash TEXT NOT NULL DEFAULT '',
			role TEXT NOT NULL,
			created_at INTEGER NOT NULL,
			auth_issuer TEXT NOT NULL DEFAULT '',
			auth_subject TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS sessions (
			token_hash TEXT PRIMARY KEY,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			expires_at INTEGER NOT NULL,
			created_at INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_sessions_expires_at ON sessions(expires_at)`,
		`CREATE TABLE IF NOT EXISTS api_tokens (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			prefix TEXT NOT NULL,
			token_hash TEXT NOT NULL UNIQUE,
			role TEXT NOT NULL,
			created_at INTEGER NOT NULL,
			last_used_at INTEGER,
			revoked_at INTEGER
		)`,
		`CREATE TABLE IF NOT EXISTS secret_versions (
			name TEXT NOT NULL,
			version INTEGER NOT NULL,
			nonce BLOB NOT NULL,
			ciphertext BLOB NOT NULL,
			updated_at INTEGER NOT NULL,
			PRIMARY KEY (name, version)
		)`,
		`CREATE TABLE IF NOT EXISTS artifacts (
			workload TEXT NOT NULL,
			digest TEXT NOT NULL,
			filename TEXT NOT NULL,
			media_type TEXT NOT NULL,
			generation INTEGER NOT NULL,
			size_bytes INTEGER NOT NULL,
			created_at INTEGER NOT NULL,
			PRIMARY KEY (workload, digest),
			UNIQUE (workload, generation)
		)`,
		`CREATE TABLE IF NOT EXISTS workload_states (
			name TEXT PRIMARY KEY,
			active_digest TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'pending',
			message TEXT NOT NULL DEFAULT '',
			endpoint TEXT NOT NULL DEFAULT '',
			updated_at INTEGER NOT NULL,
			active_generation INTEGER NOT NULL DEFAULT 0,
			desired_replicas INTEGER NOT NULL DEFAULT 0,
			ready_replicas INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE TABLE IF NOT EXISTS logs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			timestamp TEXT NOT NULL,
			level TEXT NOT NULL,
			source TEXT NOT NULL DEFAULT '',
			workload TEXT NOT NULL DEFAULT '',
			message TEXT NOT NULL,
			attrs_json TEXT NOT NULL DEFAULT '{}'
		)`,
		`CREATE INDEX IF NOT EXISTS idx_logs_workload_id ON logs(workload, id)`,
		`CREATE INDEX IF NOT EXISTS idx_logs_level_id ON logs(level, id)`,
		`CREATE TABLE IF NOT EXISTS passkey_credentials (
			credential_id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			credential_json TEXT NOT NULL,
			created_at INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_passkey_credentials_user ON passkey_credentials(user_id)`,
		`CREATE TABLE IF NOT EXISTS kv_fences (
			namespace TEXT NOT NULL,
			name TEXT NOT NULL,
			token INTEGER NOT NULL,
			PRIMARY KEY (namespace, name)
		)`,
		`CREATE TABLE IF NOT EXISTS s3_purge_debts (
			bucket TEXT PRIMARY KEY,
			created_at INTEGER NOT NULL
		)`,
	}
	for _, statement := range statements {
		if _, err := s.db.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("store: migrate: %w", err)
		}
	}
	for _, column := range []struct {
		name       string
		definition string
	}{
		{name: "auth_issuer", definition: "TEXT NOT NULL DEFAULT ''"},
		{name: "auth_subject", definition: "TEXT NOT NULL DEFAULT ''"},
	} {
		if err := s.ensureUserColumn(ctx, column.name, column.definition); err != nil {
			return err
		}
	}
	if _, err := s.db.ExecContext(ctx, `
		CREATE UNIQUE INDEX IF NOT EXISTS idx_users_oidc_identity
		ON users(auth_issuer, auth_subject)
		WHERE auth_issuer <> '' AND auth_subject <> ''`); err != nil {
		return fmt.Errorf("store: migrate: %w", err)
	}
	return nil
}

func (s *Store) ensureUserColumn(ctx context.Context, column, definition string) error {
	exists, err := s.userColumnExists(ctx, column)
	if err != nil {
		return err
	}
	if exists {
		return nil
	}
	if _, err := s.db.ExecContext(ctx, `ALTER TABLE users ADD COLUMN `+column+` `+definition); err != nil {
		return fmt.Errorf("store: migrate users.%s: %w", column, err)
	}
	return nil
}

func (s *Store) userColumnExists(ctx context.Context, column string) (bool, error) {
	rows, err := s.db.QueryContext(ctx, `PRAGMA table_info(users)`)
	if err != nil {
		return false, fmt.Errorf("store: inspect users table: %w", err)
	}
	defer func() { _ = rows.Close() }()
	exists := false
	for rows.Next() {
		var (
			cid       int
			name      string
			columnTyp string
			notNull   int
			defaultV  sql.NullString
			pk        int
		)
		if err := rows.Scan(&cid, &name, &columnTyp, &notNull, &defaultV, &pk); err != nil {
			return false, fmt.Errorf("store: inspect users table: %w", err)
		}
		if name == column {
			exists = true
		}
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("store: inspect users table: %w", err)
	}
	return exists, nil
}

type sqlNullInt64 = sql.NullInt64

func roleOf(value string) principal.Role {
	return principal.Role(value)
}

func isNotFound(err error) bool {
	return errors.Is(err, ErrNotFound)
}

func mapError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	var sqliteErr *sqlite3.Error
	if errors.As(err, &sqliteErr) {
		switch sqliteErr.ExtendedCode() {
		case sqlite3.CONSTRAINT_UNIQUE, sqlite3.CONSTRAINT_PRIMARYKEY:
			return fmt.Errorf("%w: %w", ErrConflict, err)
		}
	}
	return err
}

func requireNotFound(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return mapError(err)
}

func unixNanos(t time.Time) int64 {
	return t.UTC().UnixNano()
}

func fromUnixNanos(ns int64) time.Time {
	return time.Unix(0, ns).UTC()
}

func normalizeNow(now time.Time) time.Time {
	if now.IsZero() {
		return time.Now().UTC()
	}
	return now.UTC()
}

func newID() (string, error) {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", fmt.Errorf("store: generate id: %w", err)
	}
	return hex.EncodeToString(buf[:]), nil
}

// ValidateWorkloadName checks that name is a safe workload identifier.
func ValidateWorkloadName(name string) error {
	if !workloadNamePattern.MatchString(name) {
		return fmt.Errorf("%w: invalid workload name %q", ErrInvalid, name)
	}
	return nil
}

func validRole(role principal.Role) bool {
	switch role {
	case principal.RoleAdmin, principal.RoleOperator, principal.RoleViewer:
		return true
	default:
		return false
	}
}
