package store_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	sqliteDriver "github.com/ncruces/go-sqlite3/driver"

	"github.com/tai-kun/motherbase/internal/principal"
	"github.com/tai-kun/motherbase/internal/store"
)

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "motherbase.db"))
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	})
	return st
}

func TestOpenCreatesDirectoryAndFilePermissions(t *testing.T) {
	// Arrange
	dir := filepath.Join(t.TempDir(), "data")
	path := filepath.Join(dir, "motherbase.db")

	// Act
	st, err := store.Open(path)

	// Assert
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer func() { _ = st.Close() }()
	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat data dir: %v", err)
	}
	if got := dirInfo.Mode().Perm(); got != 0o700 {
		t.Errorf("data dir mode = %o, want 700", got)
	}
	fileInfo, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat db file: %v", err)
	}
	if got := fileInfo.Mode().Perm(); got != 0o600 {
		t.Errorf("db file mode = %o, want 600", got)
	}
	if err := st.Ping(context.Background()); err != nil {
		t.Errorf("Ping() error = %v", err)
	}
}

func TestMigrationsAreIdempotent(t *testing.T) {
	// Arrange
	path := filepath.Join(t.TempDir(), "motherbase.db")
	first, err := store.Open(path)
	if err != nil {
		t.Fatalf("first Open() error = %v", err)
	}
	if _, err := first.SaveConfig(context.Background(), "project:\n  name: test\n", "", "etag-1"); err != nil {
		t.Fatalf("SaveConfig() error = %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("first Close() error = %v", err)
	}

	// Act
	second, err := store.Open(path)

	// Assert
	if err != nil {
		t.Fatalf("second Open() error = %v", err)
	}
	defer func() { _ = second.Close() }()
	rev, err := second.CurrentConfig(context.Background())
	if err != nil {
		t.Fatalf("CurrentConfig() error = %v", err)
	}
	if rev.ETag != "etag-1" {
		t.Errorf("etag = %q, want etag-1", rev.ETag)
	}
}

func TestOpenInvalidPath(t *testing.T) {
	// Act
	_, err := store.Open("")

	// Assert
	if !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("Open() error = %v, want ErrInvalid", err)
	}
}

func TestConfigRevisions(t *testing.T) {
	// Arrange
	ctx := context.Background()
	st := openTestStore(t)

	if _, err := st.CurrentConfig(ctx); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("CurrentConfig() empty error = %v, want ErrNotFound", err)
	}

	// Act
	first, err := st.SaveConfig(ctx, "project:\n  name: one\n", "initial", "etag-1")
	if err != nil {
		t.Fatalf("SaveConfig() error = %v", err)
	}
	second, err := st.SaveConfig(ctx, "project:\n  name: two\n", "update", "etag-2")
	if err != nil {
		t.Fatalf("SaveConfig() second error = %v", err)
	}

	// Assert
	if first.Revision != 1 || second.Revision != 2 {
		t.Fatalf("revisions = %d, %d, want 1, 2", first.Revision, second.Revision)
	}
	if first.UpdatedAt.IsZero() || second.UpdatedAt.IsZero() {
		t.Error("updated_at must be set")
	}
	current, err := st.CurrentConfig(ctx)
	if err != nil {
		t.Fatalf("CurrentConfig() error = %v", err)
	}
	if current.Revision != 2 || current.YAML != second.YAML || current.Message != "update" || current.ETag != "etag-2" {
		t.Errorf("current = %+v, want second revision", current)
	}
	at, err := st.ConfigAt(ctx, 1)
	if err != nil {
		t.Fatalf("ConfigAt() error = %v", err)
	}
	if at.YAML != first.YAML || at.ETag != "etag-1" {
		t.Errorf("ConfigAt(1) = %+v, want first revision", at)
	}
	if _, err := st.ConfigAt(ctx, 99); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("ConfigAt(missing) error = %v, want ErrNotFound", err)
	}
	revisions, err := st.ListConfigRevisions(ctx)
	if err != nil {
		t.Fatalf("ListConfigRevisions() error = %v", err)
	}
	if len(revisions) != 2 || revisions[0].Revision != 2 || revisions[1].Revision != 1 {
		t.Errorf("revisions = %+v, want newest first", revisions)
	}
	if _, err := st.SaveConfig(ctx, "dup", "", "etag-2"); !errors.Is(err, store.ErrConflict) {
		t.Errorf("duplicate etag error = %v, want ErrConflict", err)
	}
	if _, err := st.SaveConfig(ctx, "no etag", "", ""); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("empty etag error = %v, want ErrInvalid", err)
	}
}

func TestUsersCRUDAndConflicts(t *testing.T) {
	// Arrange
	ctx := context.Background()
	st := openTestStore(t)

	// Act
	user, err := st.CreateUser(ctx, "alice", "alice@example.com", "hash-1", principal.RoleAdmin)
	if err != nil {
		t.Fatalf("CreateUser() error = %v", err)
	}

	// Assert
	if len(user.ID) != 32 {
		t.Errorf("generated ID length = %d, want 32", len(user.ID))
	}
	if user.Username != "alice" || user.Role != principal.RoleAdmin || user.PasswordHash != "hash-1" || user.Email != "alice@example.com" {
		t.Errorf("user = %+v", user)
	}
	if user.CreatedAt.IsZero() {
		t.Error("CreatedAt must be set")
	}
	count, err := st.CountUsers(ctx)
	if err != nil || count != 1 {
		t.Fatalf("CountUsers() = %d, %v, want 1, nil", count, err)
	}
	byName, err := st.UserByUsername(ctx, "alice")
	if err != nil || byName.ID != user.ID {
		t.Fatalf("UserByUsername() = %+v, %v", byName, err)
	}
	if _, err := st.UserByUsername(ctx, "Alice"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("case-sensitive lookup error = %v, want ErrNotFound", err)
	}
	byID, err := st.UserByID(ctx, user.ID)
	if err != nil || byID.Username != "alice" {
		t.Fatalf("UserByID() = %+v, %v", byID, err)
	}
	if _, err := st.UserByID(ctx, "missing"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("UserByID(missing) error = %v, want ErrNotFound", err)
	}
	if _, err := st.CreateUser(ctx, "alice", "", "hash-2", principal.RoleViewer); !errors.Is(err, store.ErrConflict) {
		t.Errorf("duplicate username error = %v, want ErrConflict", err)
	}
	if _, err := st.CreateUser(ctx, "bob", "", "", principal.Role("bogus")); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("invalid role error = %v, want ErrInvalid", err)
	}
	if _, err := st.CreateUser(ctx, "", "", "", principal.RoleViewer); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("empty username error = %v, want ErrInvalid", err)
	}
	if err := st.UpdateUserPasswordHash(ctx, user.ID, "hash-2"); err != nil {
		t.Fatalf("UpdateUserPasswordHash() error = %v", err)
	}
	updated, err := st.UserByID(ctx, user.ID)
	if err != nil || updated.PasswordHash != "hash-2" {
		t.Fatalf("updated user = %+v, %v", updated, err)
	}
	if err := st.UpdateUserPasswordHash(ctx, "missing", "x"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("UpdateUserPasswordHash(missing) error = %v, want ErrNotFound", err)
	}
}

func TestSessionsExpiryAndDeletion(t *testing.T) {
	// Arrange
	ctx := context.Background()
	st := openTestStore(t)
	user, err := st.CreateUser(ctx, "alice", "", "hash", principal.RoleAdmin)
	if err != nil {
		t.Fatalf("CreateUser() error = %v", err)
	}
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := st.CreateSession(ctx, "active-hash", user.ID, now.Add(time.Hour)); err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}
	if err := st.CreateSession(ctx, "expired-hash", user.ID, now.Add(-time.Second)); err != nil {
		t.Fatalf("CreateSession() expired error = %v", err)
	}

	// Act
	gotUser, expiresAt, err := st.UserBySessionTokenHash(ctx, "active-hash", now)

	// Assert
	if err != nil {
		t.Fatalf("UserBySessionTokenHash() error = %v", err)
	}
	if gotUser.ID != user.ID || !expiresAt.Equal(now.Add(time.Hour)) {
		t.Errorf("session = %+v, %v", gotUser, expiresAt)
	}
	if _, _, err := st.UserBySessionTokenHash(ctx, "expired-hash", now); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("expired session error = %v, want ErrNotFound", err)
	}
	if err := st.DeleteSession(ctx, "active-hash"); err != nil {
		t.Fatalf("DeleteSession() error = %v", err)
	}
	if err := st.DeleteSession(ctx, "missing"); err != nil {
		t.Errorf("DeleteSession(missing) error = %v, want nil", err)
	}
	if _, _, err := st.UserBySessionTokenHash(ctx, "active-hash", now); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("deleted session error = %v, want ErrNotFound", err)
	}
	if err := st.CreateSession(ctx, "old-hash", user.ID, now.Add(-time.Hour)); err != nil {
		t.Fatalf("CreateSession() old error = %v", err)
	}
	if err := st.DeleteExpiredSessions(ctx, now); err != nil {
		t.Fatalf("DeleteExpiredSessions() error = %v", err)
	}
	if _, _, err := st.UserBySessionTokenHash(ctx, "old-hash", now); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("purged session error = %v, want ErrNotFound", err)
	}
	if err := st.CreateSession(ctx, "", user.ID, now); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("empty token error = %v, want ErrInvalid", err)
	}
	if err := st.CreateSession(ctx, "orphan", "missing-user", now.Add(time.Hour)); err == nil {
		t.Error("session with missing user should fail foreign key")
	}
}

func TestAPITokensLifecycle(t *testing.T) {
	// Arrange
	ctx := context.Background()
	st := openTestStore(t)
	createdAt := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)

	// Act
	token, err := st.CreateAPIToken(ctx, "tok-1", "deploy", "abc12345", "hash-1", principal.RoleOperator, createdAt)
	if err != nil {
		t.Fatalf("CreateAPIToken() error = %v", err)
	}

	// Assert
	if token.ID != "tok-1" || token.LastUsedAt != nil || token.RevokedAt != nil || !token.CreatedAt.Equal(createdAt) {
		t.Errorf("token = %+v", token)
	}
	if _, err := st.CreateAPIToken(ctx, "tok-1", "dup", "p", "hash-2", principal.RoleAdmin, createdAt); !errors.Is(err, store.ErrConflict) {
		t.Errorf("duplicate id error = %v, want ErrConflict", err)
	}
	if _, err := st.CreateAPIToken(ctx, "tok-2", "dup", "p", "hash-1", principal.RoleAdmin, createdAt); !errors.Is(err, store.ErrConflict) {
		t.Errorf("duplicate hash error = %v, want ErrConflict", err)
	}
	if _, err := st.CreateAPIToken(ctx, "tok-3", "bad", "p", "hash-3", principal.Role("bad"), createdAt); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("invalid role error = %v, want ErrInvalid", err)
	}
	second, err := st.CreateAPIToken(ctx, "tok-2", "ci", "def67890", "hash-2", principal.RoleViewer, createdAt.Add(time.Minute))
	if err != nil {
		t.Fatalf("CreateAPIToken() second error = %v", err)
	}
	listed, err := st.ListAPITokens(ctx)
	if err != nil {
		t.Fatalf("ListAPITokens() error = %v", err)
	}
	if len(listed) != 2 || listed[0].ID != second.ID || listed[1].ID != "tok-1" {
		t.Errorf("listed = %+v, want newest first", listed)
	}
	byHash, err := st.TokenByHash(ctx, "hash-1")
	if err != nil || byHash.ID != "tok-1" {
		t.Fatalf("TokenByHash() = %+v, %v", byHash, err)
	}
	if _, err := st.TokenByHash(ctx, "missing"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("TokenByHash(missing) error = %v, want ErrNotFound", err)
	}
	usedAt := createdAt.Add(2 * time.Minute)
	if err := st.UpdateTokenLastUsed(ctx, "tok-1", usedAt); err != nil {
		t.Fatalf("UpdateTokenLastUsed() error = %v", err)
	}
	if err := st.UpdateTokenLastUsed(ctx, "missing", usedAt); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("UpdateTokenLastUsed(missing) error = %v, want ErrNotFound", err)
	}
	if err := st.UpdateTokenLastUsed(ctx, "tok-1", usedAt.Add(-8*time.Minute)); err != nil {
		t.Fatalf("UpdateTokenLastUsed(earlier) error = %v", err)
	}
	monotonic, err := st.TokenByHash(ctx, "hash-1")
	if err != nil {
		t.Fatalf("TokenByHash() monotonic error = %v", err)
	}
	if monotonic.LastUsedAt == nil || !monotonic.LastUsedAt.Equal(usedAt) {
		t.Fatalf("LastUsedAt = %v, want %v", monotonic.LastUsedAt, usedAt)
	}
	revokedAt := createdAt.Add(3 * time.Minute)
	if err := st.RevokeAPIToken(ctx, "tok-1", revokedAt); err != nil {
		t.Fatalf("RevokeAPIToken() error = %v", err)
	}
	if err := st.RevokeAPIToken(ctx, "tok-1", revokedAt.Add(time.Hour)); err != nil {
		t.Fatalf("RevokeAPIToken() again error = %v", err)
	}
	if err := st.RevokeAPIToken(ctx, "missing", revokedAt); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("RevokeAPIToken(missing) error = %v, want ErrNotFound", err)
	}
	revoked, err := st.TokenByHash(ctx, "hash-1")
	if err != nil {
		t.Fatalf("TokenByHash() revoked error = %v", err)
	}
	if revoked.LastUsedAt == nil || !revoked.LastUsedAt.Equal(usedAt) {
		t.Errorf("LastUsedAt = %v, want %v", revoked.LastUsedAt, usedAt)
	}
	if revoked.RevokedAt == nil || !revoked.RevokedAt.Equal(revokedAt) {
		t.Errorf("RevokedAt = %v, want %v", revoked.RevokedAt, revokedAt)
	}
}

func TestSecretsRetentionAndRotation(t *testing.T) {
	// Arrange
	ctx := context.Background()
	st := openTestStore(t)
	t0 := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	if _, err := st.AddSecretVersion(ctx, "API_KEY", []byte("n1"), []byte("c1"), t0); err != nil {
		t.Fatalf("AddSecretVersion() error = %v", err)
	}
	if _, err := st.AddSecretVersion(ctx, "DB_URL", []byte("n0"), []byte("c0"), t0); err != nil {
		t.Fatalf("AddSecretVersion() DB_URL error = %v", err)
	}

	// Act
	meta2, err := st.AddSecretVersion(ctx, "API_KEY", []byte("n2"), []byte("c2"), t0.Add(time.Hour))
	if err != nil {
		t.Fatalf("AddSecretVersion() 2 error = %v", err)
	}
	meta3, err := st.AddSecretVersion(ctx, "API_KEY", []byte("n3"), []byte("c3"), t0.Add(2*time.Hour))
	if err != nil {
		t.Fatalf("AddSecretVersion() 3 error = %v", err)
	}

	// Assert
	if meta2.Generation != 2 || meta2.ActiveVersion != 2 || meta2.PreviousVersion != 1 {
		t.Errorf("meta2 = %+v", meta2)
	}
	if meta3.Generation != 3 || meta3.ActiveVersion != 3 || meta3.PreviousVersion != 2 || !meta3.UpdatedAt.Equal(t0.Add(2*time.Hour)) {
		t.Errorf("meta3 = %+v", meta3)
	}
	versions, err := st.SecretVersions(ctx, "API_KEY")
	if err != nil {
		t.Fatalf("SecretVersions() error = %v", err)
	}
	if len(versions) != 2 {
		t.Fatalf("versions len = %d, want 2", len(versions))
	}
	if versions[0].Version != 3 || string(versions[0].Ciphertext) != "c3" || versions[1].Version != 2 || string(versions[1].Ciphertext) != "c2" {
		t.Errorf("versions = %+v", versions)
	}
	metas, err := st.ListSecretMetadata(ctx)
	if err != nil {
		t.Fatalf("ListSecretMetadata() error = %v", err)
	}
	if len(metas) != 2 || metas[0].Name != "API_KEY" || metas[1].Name != "DB_URL" {
		t.Fatalf("metas = %+v, want sorted names", metas)
	}
	if metas[0].Generation != 3 || metas[0].PreviousVersion != 2 || metas[1].PreviousVersion != 0 {
		t.Errorf("metas = %+v", metas)
	}
	if err := st.ReplaceSecretCiphertexts(ctx, "API_KEY", []store.SecretCiphertext{
		{Version: 2, Nonce: []byte("rn2"), Ciphertext: []byte("rc2")},
		{Version: 3, Nonce: []byte("rn3"), Ciphertext: []byte("rc3")},
	}, t0.Add(3*time.Hour)); err != nil {
		t.Fatalf("ReplaceSecretCiphertexts() error = %v", err)
	}
	replaced, err := st.SecretVersions(ctx, "API_KEY")
	if err != nil {
		t.Fatalf("SecretVersions() replaced error = %v", err)
	}
	if len(replaced) != 2 || string(replaced[0].Ciphertext) != "rc3" || string(replaced[1].Ciphertext) != "rc2" || string(replaced[0].Nonce) != "rn3" {
		t.Errorf("replaced = %+v", replaced)
	}
	if err := st.ReplaceSecretCiphertexts(ctx, "MISSING", []store.SecretCiphertext{{Version: 1, Nonce: []byte("n"), Ciphertext: []byte("c")}}, t0); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("ReplaceSecretCiphertexts(missing) error = %v, want ErrNotFound", err)
	}
	if err := st.DeleteSecret(ctx, "API_KEY"); err != nil {
		t.Fatalf("DeleteSecret() error = %v", err)
	}
	if _, err := st.SecretVersions(ctx, "API_KEY"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("SecretVersions(deleted) error = %v, want ErrNotFound", err)
	}
	if err := st.DeleteSecret(ctx, "API_KEY"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("DeleteSecret(deleted) error = %v, want ErrNotFound", err)
	}
	if _, err := st.AddSecretVersion(ctx, "", []byte("n"), []byte("c"), t0); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("empty name error = %v, want ErrInvalid", err)
	}
	if _, err := st.AddSecretVersion(ctx, "X", nil, []byte("c"), t0); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("empty nonce error = %v, want ErrInvalid", err)
	}
}

func TestArtifactsDedupeAndGenerations(t *testing.T) {
	// Arrange
	ctx := context.Background()
	st := openTestStore(t)
	t0 := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)

	// Act
	first, err := st.RegisterArtifact(ctx, "api", "digest-1", "api.js", "text/javascript", 10, t0)
	if err != nil {
		t.Fatalf("RegisterArtifact() error = %v", err)
	}
	duplicate, err := st.RegisterArtifact(ctx, "api", "digest-1", "api.js", "text/javascript", 10, t0.Add(time.Hour))
	if err != nil {
		t.Fatalf("RegisterArtifact() duplicate error = %v", err)
	}
	second, err := st.RegisterArtifact(ctx, "api", "digest-2", "api.js", "text/javascript", 20, t0.Add(2*time.Hour))
	if err != nil {
		t.Fatalf("RegisterArtifact() second error = %v", err)
	}
	other, err := st.RegisterArtifact(ctx, "worker", "digest-1", "worker.wasm", "application/wasm", 30, t0)
	if err != nil {
		t.Fatalf("RegisterArtifact() other workload error = %v", err)
	}

	// Assert
	if first.Generation != 1 || duplicate.Generation != 1 || !duplicate.CreatedAt.Equal(first.CreatedAt) {
		t.Errorf("first = %+v, duplicate = %+v", first, duplicate)
	}
	if second.Generation != 2 || other.Generation != 1 {
		t.Errorf("second gen = %d, other gen = %d", second.Generation, other.Generation)
	}
	listed, err := st.ListArtifacts(ctx, "api")
	if err != nil {
		t.Fatalf("ListArtifacts() error = %v", err)
	}
	if len(listed) != 2 || listed[0].Generation != 2 || listed[1].Generation != 1 {
		t.Errorf("listed = %+v, want generation desc", listed)
	}
	all, err := st.ListArtifacts(ctx, "")
	if err != nil || len(all) != 3 {
		t.Fatalf("ListArtifacts(all) = %d, %v", len(all), err)
	}
	byDigest, err := st.ArtifactByDigest(ctx, "api", "digest-2")
	if err != nil || byDigest.Generation != 2 {
		t.Fatalf("ArtifactByDigest() = %+v, %v", byDigest, err)
	}
	byGen, err := st.ArtifactByGeneration(ctx, "api", 1)
	if err != nil || byGen.Digest != "digest-1" {
		t.Fatalf("ArtifactByGeneration() = %+v, %v", byGen, err)
	}
	if _, err := st.ArtifactByGeneration(ctx, "api", 99); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("ArtifactByGeneration(missing) error = %v, want ErrNotFound", err)
	}
	if _, err := st.RegisterArtifact(ctx, "../bad", "d", "f", "m", 1, t0); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("invalid workload error = %v, want ErrInvalid", err)
	}
	if _, err := st.RegisterArtifact(ctx, "api", "", "f", "m", 1, t0); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("empty digest error = %v, want ErrInvalid", err)
	}
	if _, err := st.RegisterArtifact(ctx, "api", "d", "f", "m", -1, t0); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("negative size error = %v, want ErrInvalid", err)
	}
}

func TestWorkloadStates(t *testing.T) {
	// Arrange
	ctx := context.Background()
	st := openTestStore(t)
	t0 := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	state := store.WorkloadState{
		Name:             "api",
		ActiveDigest:     "digest-1",
		Status:           "ready",
		Message:          "running",
		Endpoint:         "https://api.example.com",
		UpdatedAt:        t0,
		ActiveGeneration: 1,
		DesiredReplicas:  3,
		ReadyReplicas:    3,
	}

	// Act
	if err := st.UpsertWorkloadState(ctx, state); err != nil {
		t.Fatalf("UpsertWorkloadState() error = %v", err)
	}
	if err := st.SetWorkloadActiveArtifact(ctx, "api", "digest-2", 2, t0.Add(time.Hour)); err != nil {
		t.Fatalf("SetWorkloadActiveArtifact() error = %v", err)
	}

	// Assert
	got, err := st.GetWorkloadState(ctx, "api")
	if err != nil {
		t.Fatalf("GetWorkloadState() error = %v", err)
	}
	if got.ActiveDigest != "digest-2" || got.ActiveGeneration != 2 || !got.UpdatedAt.Equal(t0.Add(time.Hour)) {
		t.Errorf("updated active artifact = %+v", got)
	}
	if got.Status != "ready" || got.Message != "running" || got.Endpoint != "https://api.example.com" || got.DesiredReplicas != 3 || got.ReadyReplicas != 3 {
		t.Errorf("preserved fields = %+v", got)
	}
	if err := st.SetWorkloadActiveArtifact(ctx, "web", "digest-w", 4, t0); err != nil {
		t.Fatalf("SetWorkloadActiveArtifact() new error = %v", err)
	}
	web, err := st.GetWorkloadState(ctx, "web")
	if err != nil {
		t.Fatalf("GetWorkloadState(web) error = %v", err)
	}
	if web.Status != "pending" || web.ActiveDigest != "digest-w" || web.ActiveGeneration != 4 {
		t.Errorf("default created state = %+v", web)
	}
	states, err := st.ListWorkloadStates(ctx)
	if err != nil || len(states) != 2 || states[0].Name != "api" || states[1].Name != "web" {
		t.Fatalf("ListWorkloadStates() = %+v, %v", states, err)
	}
	if err := st.UpsertWorkloadState(ctx, store.WorkloadState{Name: "api", Status: "error", UpdatedAt: t0.Add(2 * time.Hour)}); err != nil {
		t.Fatalf("UpsertWorkloadState() overwrite error = %v", err)
	}
	overwritten, err := st.GetWorkloadState(ctx, "api")
	if err != nil || overwritten.Status != "error" || overwritten.ActiveDigest != "" {
		t.Fatalf("overwritten = %+v, %v", overwritten, err)
	}
	if _, err := st.GetWorkloadState(ctx, "missing"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("GetWorkloadState(missing) error = %v, want ErrNotFound", err)
	}
	if err := st.DeleteWorkloadState(ctx, "web"); err != nil {
		t.Fatalf("DeleteWorkloadState() error = %v", err)
	}
	if err := st.DeleteWorkloadState(ctx, "web"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("DeleteWorkloadState(missing) error = %v, want ErrNotFound", err)
	}
	if err := st.UpsertWorkloadState(ctx, store.WorkloadState{Name: "../evil"}); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("invalid workload error = %v, want ErrInvalid", err)
	}
}

func TestLogQueriesFilteringAndEscaping(t *testing.T) {
	// Arrange
	ctx := context.Background()
	st := openTestStore(t)
	entries := []store.LogEntry{
		{Timestamp: "2026-01-01T00:00:01Z", Level: "info", Source: "api", Workload: "api", Message: "starting up", AttrsJSON: `{"a":1}`},
		{Timestamp: "2026-01-01T00:00:02Z", Level: "ERROR", Source: "api", Workload: "api", Message: "100% failed", AttrsJSON: "{}"},
		{Timestamp: "2026-01-01T00:00:03Z", Level: "WARN", Source: "worker", Workload: "worker", Message: "slow_worker path", AttrsJSON: "{}"},
		{Timestamp: "2026-01-01T00:00:04Z", Level: "INFO", Source: "api", Workload: "api", Message: `literal \ backslash`, AttrsJSON: "{}"},
		{Timestamp: "2026-01-01T00:00:05Z", Level: "DEBUG", Source: "api", Workload: "api", Message: "Starting again", AttrsJSON: "{}"},
	}
	ids := make([]int64, 0, len(entries))
	for _, entry := range entries {
		stored, err := st.AppendLog(ctx, entry)
		if err != nil {
			t.Fatalf("AppendLog() error = %v", err)
		}
		if stored.ID == 0 || stored.Timestamp == "" {
			t.Errorf("stored entry = %+v", stored)
		}
		ids = append(ids, stored.ID)
	}
	generated, err := st.AppendLog(ctx, store.LogEntry{Message: "generated"})
	if err != nil {
		t.Fatalf("AppendLog() generated error = %v", err)
	}

	// Act & Assert
	if generated.Level != "INFO" || generated.AttrsJSON != "{}" || generated.Timestamp == "" {
		t.Errorf("generated defaults = %+v", generated)
	}
	byWorkload, err := st.QueryLogs(ctx, store.LogFilter{Workload: "api"})
	if err != nil {
		t.Fatalf("QueryLogs() workload error = %v", err)
	}
	wantWorkload := []int64{ids[0], ids[1], ids[3], ids[4]}
	if gotIDs(byWorkload) != fmt.Sprint(wantWorkload) {
		t.Errorf("workload IDs = %v, want %v", gotIDs(byWorkload), wantWorkload)
	}
	byLevel, err := st.QueryLogs(ctx, store.LogFilter{Level: "error"})
	if err != nil || len(byLevel) != 1 || byLevel[0].ID != ids[1] {
		t.Fatalf("QueryLogs() level = %+v, %v", byLevel, err)
	}
	caseInsensitive, err := st.QueryLogs(ctx, store.LogFilter{Query: "STARTING"})
	if err != nil || len(caseInsensitive) != 2 {
		t.Fatalf("QueryLogs() case insensitive = %+v, %v", caseInsensitive, err)
	}
	percent, err := st.QueryLogs(ctx, store.LogFilter{Query: "100%"})
	if err != nil || len(percent) != 1 || percent[0].ID != ids[1] {
		t.Fatalf("QueryLogs() percent escape = %+v, %v", percent, err)
	}
	decoy, err := st.AppendLog(ctx, store.LogEntry{Message: "1000 items"})
	if err != nil {
		t.Fatalf("AppendLog() percent decoy error = %v", err)
	}
	percent, err = st.QueryLogs(ctx, store.LogFilter{Query: "100%"})
	if err != nil || len(percent) != 1 || percent[0].ID != ids[1] {
		t.Errorf("QueryLogs() percent escape with decoy = %+v, %v", percent, err)
	}
	underscore, err := st.QueryLogs(ctx, store.LogFilter{Query: "slow_worker"})
	if err != nil || len(underscore) != 1 || underscore[0].ID != ids[2] {
		t.Errorf("QueryLogs() underscore escape = %+v, %v", underscore, err)
	}
	backslash, err := st.QueryLogs(ctx, store.LogFilter{Query: `\ back`})
	if err != nil || len(backslash) != 1 || backslash[0].ID != ids[3] {
		t.Errorf("QueryLogs() backslash escape = %+v, %v", backslash, err)
	}
	windowed, err := st.QueryLogs(ctx, store.LogFilter{AfterID: ids[1], BeforeID: ids[4]})
	if err != nil || gotIDs(windowed) != fmt.Sprint([]int64{ids[2], ids[3]}) {
		t.Errorf("QueryLogs() window = %+v, %v", windowed, err)
	}
	newest, err := st.QueryLogs(ctx, store.LogFilter{Limit: 2})
	if err != nil {
		t.Fatalf("QueryLogs() newest error = %v", err)
	}
	if len(newest) != 2 || newest[0].ID != generated.ID || newest[1].ID != decoy.ID {
		t.Errorf("QueryLogs() newest = %v, want generated and decoy ascending", gotIDs(newest))
	}
	oldest, err := st.QueryLogs(ctx, store.LogFilter{Limit: 2, FromOldest: true})
	if err != nil {
		t.Fatalf("QueryLogs() oldest error = %v", err)
	}
	if len(oldest) != 2 || oldest[0].ID != ids[0] || oldest[1].ID != ids[1] {
		t.Errorf("QueryLogs() oldest = %v, want first two ascending", gotIDs(oldest))
	}
	capped, err := st.QueryLogs(ctx, store.LogFilter{Limit: 100000})
	if err != nil || len(capped) != len(entries)+2 {
		t.Errorf("QueryLogs() capped len = %d, %v", len(capped), err)
	}
	empty, err := st.QueryLogs(ctx, store.LogFilter{Query: "no-such-text"})
	if err != nil || len(empty) != 0 {
		t.Errorf("QueryLogs() empty = %+v, %v", empty, err)
	}
}

func TestConcurrentLogWrites(t *testing.T) {
	// Arrange
	ctx := context.Background()
	st := openTestStore(t)
	const writers = 8
	const perWriter = 20

	// Act
	var wg sync.WaitGroup
	errs := make(chan error, writers*perWriter)
	for i := range writers {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for j := range perWriter {
				_, err := st.AppendLog(ctx, store.LogEntry{
					Level:    "INFO",
					Workload: "api",
					Message:  fmt.Sprintf("worker=%d seq=%d", worker, j),
				})
				if err != nil {
					errs <- err
				}
			}
		}(i)
	}
	wg.Wait()
	close(errs)

	// Assert
	for err := range errs {
		t.Errorf("AppendLog() error = %v", err)
	}
	entries, err := st.QueryLogs(ctx, store.LogFilter{Workload: "api", Limit: 1000})
	if err != nil {
		t.Fatalf("QueryLogs() error = %v", err)
	}
	if len(entries) != writers*perWriter {
		t.Fatalf("entry count = %d, want %d", len(entries), writers*perWriter)
	}
	for i := 1; i < len(entries); i++ {
		if entries[i].ID <= entries[i-1].ID {
			t.Fatalf("entries not ascending at %d: %d <= %d", i, entries[i].ID, entries[i-1].ID)
		}
	}
	seen := make(map[string]bool, len(entries))
	for _, entry := range entries {
		seen[entry.Message] = true
	}
	if len(seen) != writers*perWriter {
		t.Errorf("unique messages = %d, want %d", len(seen), writers*perWriter)
	}
}

func TestPasskeyCredentials(t *testing.T) {
	// Arrange
	ctx := context.Background()
	st := openTestStore(t)
	user, err := st.CreateUser(ctx, "alice", "", "", principal.RoleAdmin)
	if err != nil {
		t.Fatalf("CreateUser() error = %v", err)
	}
	t0 := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)

	// Act
	if err := st.SavePasskeyCredential(ctx, user.ID, "cred-1", `{"id":"cred-1","signCount":0}`, t0); err != nil {
		t.Fatalf("SavePasskeyCredential() error = %v", err)
	}
	if err := st.SavePasskeyCredential(ctx, user.ID, "cred-2", `{"id":"cred-2","signCount":0}`, t0.Add(time.Second)); err != nil {
		t.Fatalf("SavePasskeyCredential() second error = %v", err)
	}
	if err := st.SavePasskeyCredential(ctx, user.ID, "cred-1", `{"id":"cred-1","signCount":5}`, t0.Add(2*time.Second)); err != nil {
		t.Fatalf("SavePasskeyCredential() upsert error = %v", err)
	}

	// Assert
	credentials, err := st.PasskeyCredentials(ctx, user.ID)
	if err != nil {
		t.Fatalf("PasskeyCredentials() error = %v", err)
	}
	if len(credentials) != 2 {
		t.Fatalf("credentials len = %d, want 2", len(credentials))
	}
	joined := sortedStrings([][]byte(credentials))
	want := []string{`{"id":"cred-1","signCount":5}`, `{"id":"cred-2","signCount":0}`}
	if strings.Join(joined, "|") != strings.Join(want, "|") {
		t.Errorf("credentials = %v, want %v", joined, want)
	}
	credential, err := st.PasskeyByCredentialID(ctx, "cred-1")
	if err != nil || credential.UserID != user.ID || !strings.Contains(credential.JSON, `"signCount":5`) {
		t.Fatalf("PasskeyByCredentialID() = %+v, %v", credential, err)
	}
	if _, err := st.PasskeyByCredentialID(ctx, "missing"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("PasskeyByCredentialID(missing) error = %v, want ErrNotFound", err)
	}
	updatedAt := t0.Add(time.Minute)
	if err := st.UpdatePasskeyCredential(ctx, "cred-1", `{"id":"cred-1","signCount":9}`, updatedAt); err != nil {
		t.Fatalf("UpdatePasskeyCredential() error = %v", err)
	}
	credential, err = st.PasskeyByCredentialID(ctx, "cred-1")
	if err != nil || !strings.Contains(credential.JSON, `"signCount":9`) || !credential.CreatedAt.Equal(updatedAt) {
		t.Fatalf("updated credential = %+v, %v", credential, err)
	}
	if err := st.UpdatePasskeyCredential(ctx, "missing", "{}", updatedAt); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("UpdatePasskeyCredential(missing) error = %v, want ErrNotFound", err)
	}
	if err := st.SavePasskeyCredential(ctx, "", "cred-3", "{}", t0); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("empty user id error = %v, want ErrInvalid", err)
	}
	if err := st.SavePasskeyCredential(ctx, "missing-user", "cred-3", "{}", t0); err == nil {
		t.Error("credential with missing user should fail foreign key")
	}
}

func TestPasskeyCredentialOwnershipConflict(t *testing.T) {
	// Arrange
	ctx := context.Background()
	st := openTestStore(t)
	alice, err := st.CreateUser(ctx, "alice", "", "", principal.RoleAdmin)
	if err != nil {
		t.Fatalf("CreateUser(alice) error = %v", err)
	}
	bob, err := st.CreateUser(ctx, "bob", "", "", principal.RoleViewer)
	if err != nil {
		t.Fatalf("CreateUser(bob) error = %v", err)
	}
	t0 := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	const origJSON = `{"id":"cred-shared","signCount":1}`
	if err := st.SavePasskeyCredential(ctx, alice.ID, "cred-shared", origJSON, t0); err != nil {
		t.Fatalf("SavePasskeyCredential(alice) error = %v", err)
	}

	// Act
	err = st.SavePasskeyCredential(ctx, bob.ID, "cred-shared", `{"id":"cred-shared","signCount":99}`, t0.Add(time.Minute))

	// Assert
	if !errors.Is(err, store.ErrConflict) {
		t.Fatalf("SavePasskeyCredential(bob, existing cred) error = %v, want ErrConflict", err)
	}
	stored, err := st.PasskeyByCredentialID(ctx, "cred-shared")
	if err != nil {
		t.Fatalf("PasskeyByCredentialID(cred-shared) error = %v", err)
	}
	if stored.UserID != alice.ID {
		t.Fatalf("stored owner = %q, want %q", stored.UserID, alice.ID)
	}
	if stored.JSON != origJSON {
		t.Fatalf("stored JSON = %q, want %q", stored.JSON, origJSON)
	}
}

func TestMigrationFromLegacySchema(t *testing.T) {
	// Arrange
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "legacy.db")
	legacy, err := sqliteDriver.Open("file:" + path)
	if err != nil {
		t.Fatalf("open legacy db: %v", err)
	}
	if _, err := legacy.ExecContext(ctx, `
		CREATE TABLE users (
			id TEXT PRIMARY KEY,
			username TEXT NOT NULL UNIQUE,
			email TEXT NOT NULL DEFAULT '',
			password_hash TEXT NOT NULL DEFAULT '',
			role TEXT NOT NULL,
			created_at INTEGER NOT NULL
		)`); err != nil {
		t.Fatalf("create legacy users: %v", err)
	}
	createdAt := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := legacy.ExecContext(ctx,
		`INSERT INTO users (id, username, email, password_hash, role, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		"legacy-id", "alice", "alice@example.com", "hash", "admin", createdAt.UnixNano(),
	); err != nil {
		t.Fatalf("insert legacy user: %v", err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatalf("close legacy db: %v", err)
	}

	// Act
	st, err := store.Open(path)

	// Assert
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	legacyUser, err := st.UserByUsername(ctx, "alice")
	if err != nil {
		t.Fatalf("UserByUsername(legacy) error = %v", err)
	}
	if legacyUser.ID != "legacy-id" || legacyUser.Email != "alice@example.com" ||
		legacyUser.AuthIssuer != "" || legacyUser.AuthSubject != "" {
		t.Fatalf("legacy user = %+v", legacyUser)
	}
	if _, err := st.UserByOIDCSubject(ctx, "https://issuer.example.com", "sub-1"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("UserByOIDCSubject() error = %v, want ErrNotFound", err)
	}
	oidcUser, err := st.CreateOIDCUser(ctx, "alice-oidc", "alice@example.com", "", principal.RoleViewer, "https://issuer.example.com", "sub-1")
	if err != nil {
		t.Fatalf("CreateOIDCUser() after migration error = %v", err)
	}
	if oidcUser.ID == legacyUser.ID {
		t.Fatal("OIDC user reused legacy user")
	}
	local, err := st.CreateUser(ctx, "bob", "", "hash", principal.RoleViewer)
	if err != nil {
		t.Fatalf("CreateUser() after migration error = %v", err)
	}
	if local.AuthIssuer != "" || local.AuthSubject != "" {
		t.Fatalf("local user identity = %+v", local)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	// Act/Assert: migration is idempotent on reopen.
	reopened, err := store.Open(path)
	if err != nil {
		t.Fatalf("reopen Open() error = %v", err)
	}
	defer func() { _ = reopened.Close() }()
	got, err := reopened.UserByOIDCSubject(ctx, "https://issuer.example.com", "sub-1")
	if err != nil || got.ID != oidcUser.ID {
		t.Fatalf("UserByOIDCSubject() after reopen = %+v, %v", got, err)
	}
}

func TestOIDCIdentityUniquenessAndUserUpdates(t *testing.T) {
	// Arrange
	ctx := context.Background()
	st := openTestStore(t)

	// Act
	user, err := st.CreateOIDCUser(ctx, "alice", "alice@example.com", "hash", principal.RoleOperator, "https://issuer.example.com", "sub-1")

	// Assert
	if err != nil {
		t.Fatalf("CreateOIDCUser() error = %v", err)
	}
	if user.AuthIssuer != "https://issuer.example.com" || user.AuthSubject != "sub-1" {
		t.Fatalf("user identity = %+v", user)
	}
	bySubject, err := st.UserByOIDCSubject(ctx, "https://issuer.example.com", "sub-1")
	if err != nil || bySubject.ID != user.ID {
		t.Fatalf("UserByOIDCSubject() = %+v, %v", bySubject, err)
	}
	if _, err := st.CreateOIDCUser(ctx, "alice2", "", "", principal.RoleViewer, "https://issuer.example.com", "sub-1"); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("duplicate OIDC identity error = %v, want ErrConflict", err)
	}
	if _, err := st.CreateOIDCUser(ctx, "alice3", "", "", principal.RoleViewer, "https://other-issuer.example.com", "sub-1"); err != nil {
		t.Fatalf("same subject different issuer error = %v", err)
	}
	if _, err := st.CreateUser(ctx, "local-1", "", "", principal.RoleViewer); err != nil {
		t.Fatalf("CreateUser(local-1) error = %v", err)
	}
	if _, err := st.CreateUser(ctx, "local-2", "", "", principal.RoleViewer); err != nil {
		t.Fatalf("CreateUser(local-2) error = %v", err)
	}
	if _, err := st.UserByOIDCSubject(ctx, "", ""); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("UserByOIDCSubject(empty) error = %v, want ErrNotFound", err)
	}
	if _, err := st.UserByOIDCSubject(ctx, "https://issuer.example.com", ""); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("UserByOIDCSubject(missing subject) error = %v, want ErrNotFound", err)
	}
	if _, err := st.CreateOIDCUser(ctx, "partial", "", "", principal.RoleViewer, "https://issuer.example.com", ""); !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("partial OIDC identity error = %v, want ErrInvalid", err)
	}
	if err := st.UpdateUserEmail(ctx, user.ID, "new@example.com"); err != nil {
		t.Fatalf("UpdateUserEmail() error = %v", err)
	}
	if err := st.UpdateUserRole(ctx, user.ID, principal.RoleAdmin); err != nil {
		t.Fatalf("UpdateUserRole() error = %v", err)
	}
	if err := st.UpdateUserEmail(ctx, "missing", "x@example.com"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("UpdateUserEmail(missing) error = %v, want ErrNotFound", err)
	}
	if err := st.UpdateUserRole(ctx, "missing", principal.RoleViewer); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("UpdateUserRole(missing) error = %v, want ErrNotFound", err)
	}
	if err := st.UpdateUserRole(ctx, user.ID, principal.Role("owner")); !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("UpdateUserRole(invalid) error = %v, want ErrInvalid", err)
	}
	updated, err := st.UserByID(ctx, user.ID)
	if err != nil || updated.Email != "new@example.com" || updated.Role != principal.RoleAdmin ||
		updated.AuthIssuer != user.AuthIssuer || updated.AuthSubject != user.AuthSubject {
		t.Fatalf("updated user = %+v, %v", updated, err)
	}
}

func TestDeleteSessionsHelpers(t *testing.T) {
	// Arrange
	ctx := context.Background()
	st := openTestStore(t)
	alice, err := st.CreateUser(ctx, "alice", "", "", principal.RoleAdmin)
	if err != nil {
		t.Fatalf("CreateUser(alice) error = %v", err)
	}
	bob, err := st.CreateUser(ctx, "bob", "", "", principal.RoleViewer)
	if err != nil {
		t.Fatalf("CreateUser(bob) error = %v", err)
	}
	now := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	for _, session := range []struct {
		hash   string
		userID string
	}{
		{hash: "alice-1", userID: alice.ID},
		{hash: "alice-2", userID: alice.ID},
		{hash: "bob-1", userID: bob.ID},
	} {
		if err := st.CreateSession(ctx, session.hash, session.userID, now.Add(time.Hour)); err != nil {
			t.Fatalf("CreateSession(%s) error = %v", session.hash, err)
		}
	}

	// Act
	if err := st.DeleteAllSessions(ctx); err != nil {
		t.Fatalf("DeleteAllSessions() error = %v", err)
	}

	// Assert
	if _, _, err := st.UserBySessionTokenHash(ctx, "bob-1", now); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("bob-1 after DeleteAllSessions error = %v, want ErrNotFound", err)
	}
	if err := st.DeleteAllSessions(ctx); err != nil {
		t.Errorf("DeleteAllSessions() on empty error = %v", err)
	}
}

func TestKVFenceMonotonicAcrossReopen(t *testing.T) {
	// Arrange
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "fences.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	first, err := st.NextKVFence(ctx, "cache", "lease-a")
	if err != nil {
		t.Fatalf("NextKVFence() error = %v", err)
	}
	second, err := st.NextKVFence(ctx, "cache", "lease-a")
	if err != nil {
		t.Fatalf("NextKVFence() second error = %v", err)
	}
	other, err := st.NextKVFence(ctx, "other", "lease-a")
	if err != nil {
		t.Fatalf("NextKVFence(other) error = %v", err)
	}
	if first != 1 || second != 2 || other != 1 {
		t.Fatalf("fences = %d, %d, %d, want 1, 2, 1", first, second, other)
	}
	const workers = 16
	tokens := make(chan int64, workers)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			token, err := st.NextKVFence(ctx, "cache", "lease-a")
			if err != nil {
				t.Errorf("NextKVFence(concurrent) error = %v", err)
				return
			}
			tokens <- token
		}()
	}
	wg.Wait()
	close(tokens)
	seen := make(map[int64]bool, workers)
	for token := range tokens {
		if seen[token] {
			t.Errorf("duplicate fence token %d", token)
		}
		seen[token] = true
		if token < 3 || token > 2+workers {
			t.Errorf("token = %d, want in [3,%d]", token, 2+workers)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	// Act
	reopened, err := store.Open(path)
	if err != nil {
		t.Fatalf("reopen Open() error = %v", err)
	}
	defer func() { _ = reopened.Close() }()
	next, err := reopened.NextKVFence(ctx, "cache", "lease-a")

	// Assert
	if err != nil {
		t.Fatalf("NextKVFence() after reopen error = %v", err)
	}
	if next != int64(3+workers) {
		t.Fatalf("NextKVFence() after reopen = %d, want %d", next, 3+workers)
	}
	if _, err := reopened.NextKVFence(ctx, "", "lease"); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("empty namespace error = %v, want ErrInvalid", err)
	}
}

func TestSaveConfigAndActivate(t *testing.T) {
	// Arrange
	ctx := context.Background()
	st := openTestStore(t)
	t0 := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	if err := st.UpsertWorkloadState(ctx, store.WorkloadState{
		Name:             "api",
		ActiveDigest:     "old",
		Status:           "ready",
		Message:          "running",
		Endpoint:         "https://api.example.com",
		UpdatedAt:        t0,
		ActiveGeneration: 1,
		DesiredReplicas:  2,
		ReadyReplicas:    2,
	}); err != nil {
		t.Fatalf("UpsertWorkloadState(api) error = %v", err)
	}
	if err := st.UpsertWorkloadState(ctx, store.WorkloadState{Name: "stale", Status: "ready", UpdatedAt: t0}); err != nil {
		t.Fatalf("UpsertWorkloadState(stale) error = %v", err)
	}

	// Act
	first, err := st.SaveConfigAndActivate(ctx, "project:\n  name: app\n", "initial", map[string]store.ActiveRef{
		"api":    {Digest: "digest-1", Generation: 2},
		"worker": {Digest: "digest-w", Generation: 1},
	}, false)

	// Assert
	if err != nil {
		t.Fatalf("SaveConfigAndActivate() error = %v", err)
	}
	if first.Revision != 1 || first.ETag != "56e430934b276fc4d56076cdf32a9156560e7d08f5dd23c74f7a9aa8da02fddb" || first.UpdatedAt.IsZero() {
		t.Fatalf("first revision = %+v", first)
	}
	apiState, err := st.GetWorkloadState(ctx, "api")
	if err != nil {
		t.Fatalf("GetWorkloadState(api) error = %v", err)
	}
	if apiState.ActiveDigest != "digest-1" || apiState.ActiveGeneration != 2 ||
		apiState.Status != "ready" || apiState.Message != "running" ||
		apiState.Endpoint != "https://api.example.com" || apiState.DesiredReplicas != 2 || apiState.ReadyReplicas != 2 {
		t.Fatalf("updated api state = %+v", apiState)
	}
	workerState, err := st.GetWorkloadState(ctx, "worker")
	if err != nil {
		t.Fatalf("GetWorkloadState(worker) error = %v", err)
	}
	if workerState.ActiveDigest != "digest-w" || workerState.ActiveGeneration != 1 || workerState.Status != "pending" {
		t.Fatalf("created worker state = %+v", workerState)
	}
	if _, err := st.GetWorkloadState(ctx, "stale"); err != nil {
		t.Fatalf("GetWorkloadState(stale) should be preserved: %v", err)
	}

	// Act: second revision with same YAML but different revision/pruned state.
	second, err := st.SaveConfigAndActivate(ctx, "project:\n  name: app\n", "prune", map[string]store.ActiveRef{
		"api": {Digest: "digest-2", Generation: 3},
	}, true)

	// Assert
	if err != nil {
		t.Fatalf("SaveConfigAndActivate() second error = %v", err)
	}
	if second.Revision != 2 || second.ETag != "9e314420398ba8ddbbf5a44eef84eedeffbf08659645e4a028e9dcb591dac2c5" || second.ETag == first.ETag {
		t.Fatalf("second revision = %+v", second)
	}
	if _, err := st.GetWorkloadState(ctx, "stale"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("stale state error = %v, want ErrNotFound", err)
	}
	if _, err := st.GetWorkloadState(ctx, "worker"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("worker state error = %v, want ErrNotFound", err)
	}
	apiState, err = st.GetWorkloadState(ctx, "api")
	if err != nil || apiState.ActiveDigest != "digest-2" || apiState.ActiveGeneration != 3 || apiState.Status != "ready" {
		t.Fatalf("api state after prune = %+v, %v", apiState, err)
	}

	// Act: invalid active reference must not create a revision or state change.
	_, err = st.SaveConfigAndActivate(ctx, "invalid", "bad", map[string]store.ActiveRef{
		"../evil": {Digest: "d", Generation: 1},
	}, true)

	// Assert
	if !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("invalid active error = %v, want ErrInvalid", err)
	}
	current, err := st.CurrentConfig(ctx)
	if err != nil || current.Revision != 2 {
		t.Fatalf("CurrentConfig() after failed tx = %+v, %v", current, err)
	}
	if err := st.UpdateConfigETag(ctx, 1, "legacy-fixed"); err != nil {
		t.Fatalf("UpdateConfigETag() error = %v", err)
	}
	at, err := st.ConfigAt(ctx, 1)
	if err != nil || at.ETag != "legacy-fixed" {
		t.Fatalf("ConfigAt(1) = %+v, %v", at, err)
	}
	if err := st.UpdateConfigETag(ctx, 99, "etag"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("UpdateConfigETag(missing) error = %v, want ErrNotFound", err)
	}
	if err := st.UpdateConfigETag(ctx, 1, ""); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("UpdateConfigETag(empty) error = %v, want ErrInvalid", err)
	}
	if err := st.UpdateConfigETag(ctx, 1, second.ETag); !errors.Is(err, store.ErrConflict) {
		t.Errorf("UpdateConfigETag(duplicate) error = %v, want ErrConflict", err)
	}
}

func TestAddSecretVersionWithConcurrencyAndRollback(t *testing.T) {
	// Arrange
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "secrets.db")
	st1, err := store.Open(path)
	if err != nil {
		t.Fatalf("Open(st1) error = %v", err)
	}
	t.Cleanup(func() { _ = st1.Close() })
	st2, err := store.Open(path)
	if err != nil {
		t.Fatalf("Open(st2) error = %v", err)
	}
	t.Cleanup(func() { _ = st2.Close() })
	t0 := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)

	const total = 16
	var mu sync.Mutex
	versions := make(map[uint32]int, total)
	errCh := make(chan error, total)
	var wg sync.WaitGroup
	for i := range total {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			st := st1
			if worker%2 == 1 {
				st = st2
			}
			_, err := st.AddSecretVersionWith(ctx, "API_KEY", t0, func(version uint32) ([]byte, []byte, error) {
				mu.Lock()
				versions[version]++
				mu.Unlock()
				return []byte(fmt.Sprintf("n%d", version)), []byte(fmt.Sprintf("c%d", version)), nil
			})
			if err != nil {
				errCh <- err
			}
		}(i)
	}
	wg.Wait()
	close(errCh)

	// Assert
	for err := range errCh {
		t.Errorf("AddSecretVersionWith() error = %v", err)
	}
	if len(versions) != total {
		t.Fatalf("callback versions = %d, want %d unique versions", len(versions), total)
	}
	for version, count := range versions {
		if count != 1 || version < 1 || version > total {
			t.Errorf("version %d called %d times", version, count)
		}
	}
	stored, err := st1.SecretVersions(ctx, "API_KEY")
	if err != nil {
		t.Fatalf("SecretVersions() error = %v", err)
	}
	if len(stored) != 2 || stored[0].Version != total || stored[1].Version != total-1 {
		t.Fatalf("stored versions = %+v, want latest two", stored)
	}
	for _, version := range stored {
		if string(version.Ciphertext) != fmt.Sprintf("c%d", version.Version) {
			t.Errorf("ciphertext version mismatch: %q for version %d", version.Ciphertext, version.Version)
		}
	}

	// Act: encrypt failure must roll back without inserting a version.
	boom := errors.New("boom")
	_, err = st1.AddSecretVersionWith(ctx, "API_KEY", t0, func(uint32) ([]byte, []byte, error) {
		return nil, nil, boom
	})

	// Assert
	if !errors.Is(err, boom) {
		t.Fatalf("encrypt error = %v, want boom", err)
	}
	afterFailure, err := st1.SecretVersions(ctx, "API_KEY")
	if err != nil || len(afterFailure) != 2 || afterFailure[0].Version != total {
		t.Fatalf("versions after failed encrypt = %+v, %v", afterFailure, err)
	}
	if _, err := st1.AddSecretVersionWith(ctx, "API_KEY", t0, nil); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("nil encrypt error = %v, want ErrInvalid", err)
	}
}

func TestLogPagingAndPrune(t *testing.T) {
	// Arrange
	ctx := context.Background()
	st := openTestStore(t)
	t0 := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	ids := make([]int64, 0, 10)
	for i := range 10 {
		entry, err := st.AppendLog(ctx, store.LogEntry{
			Timestamp: t0.Add(time.Duration(i) * time.Minute).Format(time.RFC3339Nano),
			Level:     "INFO",
			Workload:  "api",
			Message:   fmt.Sprintf("entry-%d", i),
		})
		if err != nil {
			t.Fatalf("AppendLog(%d) error = %v", i, err)
		}
		ids = append(ids, entry.ID)
	}

	// Act/Assert: before_id-only returns the newest page before the boundary.
	before, err := st.QueryLogs(ctx, store.LogFilter{BeforeID: ids[7], Limit: 2})
	if err != nil {
		t.Fatalf("QueryLogs(before_id) error = %v", err)
	}
	if got := gotIDs(before); got != fmt.Sprint([]int64{ids[5], ids[6]}) {
		t.Errorf("before_id IDs = %s, want %v", got, []int64{ids[5], ids[6]})
	}
	before3, err := st.QueryLogs(ctx, store.LogFilter{BeforeID: ids[7], Limit: 3})
	if err != nil || gotIDs(before3) != fmt.Sprint([]int64{ids[4], ids[5], ids[6]}) {
		t.Errorf("before_id limit 3 = %s, %v", gotIDs(before3), err)
	}
	emptyBefore, err := st.QueryLogs(ctx, store.LogFilter{BeforeID: ids[0], Limit: 2})
	if err != nil || len(emptyBefore) != 0 {
		t.Errorf("before_id first boundary = %v, %v", gotIDs(emptyBefore), err)
	}
	after, err := st.QueryLogs(ctx, store.LogFilter{AfterID: ids[7], Limit: 2})
	if err != nil || gotIDs(after) != fmt.Sprint([]int64{ids[8], ids[9]}) {
		t.Errorf("after_id = %s, %v", gotIDs(after), err)
	}
	window, err := st.QueryLogs(ctx, store.LogFilter{AfterID: ids[4], BeforeID: ids[8], Limit: 2})
	if err != nil || gotIDs(window) != fmt.Sprint([]int64{ids[5], ids[6]}) {
		t.Errorf("window = %s, %v", gotIDs(window), err)
	}

	// Act/Assert: page helper reports hasMore and preserves ascending order.
	page, hasMore, err := st.QueryLogsPage(ctx, store.LogFilter{AfterID: ids[4]}, 2)
	if err != nil || !hasMore || gotIDs(page) != fmt.Sprint([]int64{ids[5], ids[6]}) {
		t.Errorf("forward page = %s, hasMore=%v, err=%v", gotIDs(page), hasMore, err)
	}
	lastPage, hasMore, err := st.QueryLogsPage(ctx, store.LogFilter{AfterID: ids[7]}, 5)
	if err != nil || hasMore || gotIDs(lastPage) != fmt.Sprint([]int64{ids[8], ids[9]}) {
		t.Errorf("last page = %s, hasMore=%v, err=%v", gotIDs(lastPage), hasMore, err)
	}
	newestPage, hasMore, err := st.QueryLogsPage(ctx, store.LogFilter{}, 3)
	if err != nil || !hasMore || gotIDs(newestPage) != fmt.Sprint([]int64{ids[7], ids[8], ids[9]}) {
		t.Errorf("newest page = %s, hasMore=%v, err=%v", gotIDs(newestPage), hasMore, err)
	}
	beforePage, hasMore, err := st.QueryLogsPage(ctx, store.LogFilter{BeforeID: ids[2]}, 2)
	if err != nil || hasMore || gotIDs(beforePage) != fmt.Sprint([]int64{ids[0], ids[1]}) {
		t.Errorf("before page = %s, hasMore=%v, err=%v", gotIDs(beforePage), hasMore, err)
	}
	beforePageMore, hasMore, err := st.QueryLogsPage(ctx, store.LogFilter{BeforeID: ids[7]}, 2)
	if err != nil || !hasMore || gotIDs(beforePageMore) != fmt.Sprint([]int64{ids[5], ids[6]}) {
		t.Errorf("before page with more = %s, hasMore=%v, err=%v", gotIDs(beforePageMore), hasMore, err)
	}

	// Act: forward walk from oldest visits every entry in order.
	var walked []int64
	cursor := int64(0)
	for {
		walkPage, walkMore, walkErr := st.QueryLogsPage(ctx, store.LogFilter{AfterID: cursor, FromOldest: true}, 3)
		if walkErr != nil {
			t.Fatalf("QueryLogsPage(FromOldest) error = %v", walkErr)
		}
		for _, entry := range walkPage {
			walked = append(walked, entry.ID)
		}
		if !walkMore {
			break
		}
		if len(walkPage) == 0 {
			t.Fatal("hasMore true with empty page")
		}
		cursor = walkPage[len(walkPage)-1].ID
	}

	// Assert
	if gotIDsFromInt64 := fmt.Sprint(walked); gotIDsFromInt64 != fmt.Sprint(ids) {
		t.Fatalf("FromOldest walk = %s, want %v", gotIDsFromInt64, ids)
	}

	// Act/Assert: prune by cutoff keeps entries at or after the cutoff.
	cutoff := t0.Add(5 * time.Minute)
	if err := st.PruneLogs(ctx, cutoff, 0); err != nil {
		t.Fatalf("PruneLogs(cutoff) error = %v", err)
	}
	remaining, err := st.QueryLogs(ctx, store.LogFilter{Limit: 100})
	if err != nil || gotIDs(remaining) != fmt.Sprint(ids[5:]) {
		t.Errorf("after cutoff prune = %s, %v, want %v", gotIDs(remaining), err, ids[5:])
	}
	if err := st.PruneLogs(ctx, time.Time{}, 2); err != nil {
		t.Fatalf("PruneLogs(maxRows) error = %v", err)
	}
	remaining, err = st.QueryLogs(ctx, store.LogFilter{Limit: 100})
	if err != nil || gotIDs(remaining) != fmt.Sprint(ids[8:]) {
		t.Errorf("after maxRows prune = %s, %v, want %v", gotIDs(remaining), err, ids[8:])
	}
	if err := st.PruneLogs(ctx, time.Time{}, -1); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("PruneLogs(negative) error = %v, want ErrInvalid", err)
	}

	// Arrange / Act / Assert: fractional-second timestamps prune chronologically.
	fractionStore := openTestStore(t)
	withFraction, err := fractionStore.AppendLog(ctx, store.LogEntry{
		Timestamp: t0.Add(500 * time.Millisecond).Format(time.RFC3339Nano),
		Level:     "INFO",
		Message:   "fraction",
	})
	if err != nil {
		t.Fatalf("AppendLog(fraction) error = %v", err)
	}
	exactSecond, err := fractionStore.AppendLog(ctx, store.LogEntry{
		Timestamp: t0.Add(time.Second).Format(time.RFC3339Nano),
		Level:     "INFO",
		Message:   "exact",
	})
	if err != nil {
		t.Fatalf("AppendLog(exact second) error = %v", err)
	}
	if err := fractionStore.PruneLogs(ctx, t0, 0); err != nil {
		t.Fatalf("PruneLogs(cutoff) error = %v", err)
	}
	fractionRemaining, err := fractionStore.QueryLogs(ctx, store.LogFilter{Limit: 10})
	if err != nil || gotIDs(fractionRemaining) != fmt.Sprint([]int64{withFraction.ID, exactSecond.ID}) {
		t.Fatalf("cutoff kept = %s, %v, want [%d %d]", gotIDs(fractionRemaining), err, withFraction.ID, exactSecond.ID)
	}
	if err := fractionStore.PruneLogs(ctx, t0.Add(600*time.Millisecond), 0); err != nil {
		t.Fatalf("PruneLogs(subsecond cutoff) error = %v", err)
	}
	fractionRemaining, err = fractionStore.QueryLogs(ctx, store.LogFilter{Limit: 10})
	if err != nil || gotIDs(fractionRemaining) != fmt.Sprint([]int64{exactSecond.ID}) {
		t.Fatalf("subsecond cutoff kept = %s, %v, want [%d]", gotIDs(fractionRemaining), err, exactSecond.ID)
	}
}

func TestOpenFileDSNProtections(t *testing.T) {
	// Arrange
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "nested")
	path := filepath.Join(dir, "motherbase.db")
	dsn := "file:" + path + "?cache=shared"

	// Act
	st, err := store.Open(dsn)

	// Assert
	if err != nil {
		t.Fatalf("Open(file DSN) error = %v", err)
	}
	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat data dir: %v", err)
	}
	if got := dirInfo.Mode().Perm(); got != 0o700 {
		t.Errorf("data dir mode = %o, want 700", got)
	}
	fileInfo, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat db file: %v", err)
	}
	if got := fileInfo.Mode().Perm(); got != 0o600 {
		t.Errorf("db file mode = %o, want 600", got)
	}
	if _, err := st.SaveConfig(ctx, "project:\n  name: app\n", "", "etag-1"); err != nil {
		t.Fatalf("SaveConfig() error = %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	// Act/Assert: existing over-permissive file is tightened on reopen.
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	reopened, err := store.Open(dsn)
	if err != nil {
		t.Fatalf("reopen Open(file DSN) error = %v", err)
	}
	defer func() { _ = reopened.Close() }()
	fileInfo, err = os.Stat(path)
	if err != nil {
		t.Fatalf("stat reopened db file: %v", err)
	}
	if got := fileInfo.Mode().Perm(); got != 0o600 {
		t.Errorf("reopened db file mode = %o, want 600", got)
	}
	current, err := reopened.CurrentConfig(ctx)
	if err != nil || current.ETag != "etag-1" {
		t.Fatalf("CurrentConfig() after file DSN reopen = %+v, %v", current, err)
	}
}

func gotIDs(entries []store.LogEntry) string {
	ids := make([]int64, len(entries))
	for i, entry := range entries {
		ids[i] = entry.ID
	}
	return fmt.Sprint(ids)
}

func sortedStrings(values [][]byte) []string {
	out := make([]string, len(values))
	for i, value := range values {
		out[i] = string(value)
	}
	sort.Strings(out)
	return out
}
