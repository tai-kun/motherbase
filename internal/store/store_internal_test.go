package store

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ncruces/go-sqlite3/driver"
)

func parseDSNQuery(t *testing.T, dsn string) url.Values {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("url.Parse(%q) error = %v", dsn, err)
	}
	return u.Query()
}

func assertDSNQueryValues(t *testing.T, query url.Values, key string, want ...string) {
	t.Helper()
	got := slices.Clone(query[key])
	wantSorted := slices.Clone(want)
	slices.Sort(got)
	slices.Sort(wantSorted)
	if !slices.Equal(got, wantSorted) {
		t.Errorf("DSN query %s = %v, want %v", key, query[key], want)
	}
}

func hasPragma(query url.Values, name string) bool {
	name = strings.ToLower(name)
	for _, pragma := range query["_pragma"] {
		normalized := strings.ToLower(strings.TrimSpace(pragma))
		if normalized == name || strings.HasPrefix(normalized, name+"(") || strings.HasPrefix(normalized, name+"=") {
			return true
		}
	}
	return false
}

func TestFileDSNProtectionsAndPragmas(t *testing.T) {
	// Arrange
	dir := filepath.Join(t.TempDir(), "nested")
	path := filepath.Join(dir, "motherbase.db")
	dsn, err := databaseDSN("file:" + path + "?cache=shared")
	if err != nil {
		t.Fatalf("databaseDSN() error = %v", err)
	}
	query := parseDSNQuery(t, dsn)
	assertDSNQueryValues(t, query, "cache", "shared")
	assertDSNQueryValues(t, query, "_txlock", "immediate")
	assertDSNQueryValues(t, query, "_pragma", "busy_timeout(10000)", "foreign_keys(1)", "journal_mode(WAL)")

	// Act
	db, err := driver.Open(dsn)
	if err != nil {
		t.Fatalf("driver.Open() error = %v", err)
	}
	defer func() { _ = db.Close() }()

	// Assert
	var journalMode string
	if err := db.QueryRow(`PRAGMA journal_mode`).Scan(&journalMode); err != nil {
		t.Fatalf("PRAGMA journal_mode error = %v", err)
	}
	if !strings.EqualFold(journalMode, "wal") {
		t.Errorf("journal_mode = %q, want wal", journalMode)
	}
	var busyTimeout int
	if err := db.QueryRow(`PRAGMA busy_timeout`).Scan(&busyTimeout); err != nil {
		t.Fatalf("PRAGMA busy_timeout error = %v", err)
	}
	if busyTimeout != 10000 {
		t.Errorf("busy_timeout = %d, want 10000", busyTimeout)
	}
	var foreignKeys int
	if err := db.QueryRow(`PRAGMA foreign_keys`).Scan(&foreignKeys); err != nil {
		t.Fatalf("PRAGMA foreign_keys error = %v", err)
	}
	if foreignKeys != 1 {
		t.Errorf("foreign_keys = %d, want 1", foreignKeys)
	}

	// Arrange
	memoryDSN, err := databaseDSN(":memory:")
	if err != nil {
		t.Fatalf("databaseDSN(:memory:) error = %v", err)
	}
	memoryQuery := parseDSNQuery(t, memoryDSN)
	assertDSNQueryValues(t, memoryQuery, "_txlock", "immediate")
	if hasPragma(memoryQuery, "journal_mode") {
		t.Errorf("memory DSN _pragma = %v, want no journal_mode", memoryQuery["_pragma"])
	}

	// Act
	memoryDB, err := driver.Open(memoryDSN)
	if err != nil {
		t.Fatalf("driver.Open(:memory:) error = %v", err)
	}
	defer func() { _ = memoryDB.Close() }()

	// Assert
	var memoryBusyTimeout int
	if err := memoryDB.QueryRow(`PRAGMA busy_timeout`).Scan(&memoryBusyTimeout); err != nil {
		t.Fatalf("memory PRAGMA busy_timeout error = %v", err)
	}
	if memoryBusyTimeout != 10000 {
		t.Errorf("memory busy_timeout = %d, want 10000", memoryBusyTimeout)
	}
	var memoryForeignKeys int
	if err := memoryDB.QueryRow(`PRAGMA foreign_keys`).Scan(&memoryForeignKeys); err != nil {
		t.Fatalf("memory PRAGMA foreign_keys error = %v", err)
	}
	if memoryForeignKeys != 1 {
		t.Errorf("memory foreign_keys = %d, want 1", memoryForeignKeys)
	}
}

func TestFileDSNReadOnlyDoesNotCreateFile(t *testing.T) {
	// Arrange
	path := filepath.Join(t.TempDir(), "missing.db")
	dsn, err := databaseDSN("file:" + path + "?mode=ro")
	if err != nil {
		t.Fatalf("databaseDSN(mode=ro) error = %v", err)
	}
	query := parseDSNQuery(t, dsn)
	assertDSNQueryValues(t, query, "mode", "ro")
	if hasPragma(query, "journal_mode") {
		t.Errorf("read-only DSN _pragma = %v, want no journal_mode", query["_pragma"])
	}

	// Act
	st, err := Open("file:" + path + "?mode=ro")

	// Assert
	if err == nil {
		_ = st.Close()
		t.Fatal("Open(mode=ro missing) error = nil, want error")
	}
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Fatalf("stat missing.db error = %v, want not exist", statErr)
	}
}

func TestFileDSNReadOnlyExistingDatabase(t *testing.T) {
	// Arrange
	path := filepath.Join(t.TempDir(), "existing.db")
	writer, err := driver.Open("file:" + path)
	if err != nil {
		t.Fatalf("driver.Open(writer) error = %v", err)
	}
	if _, err := writer.Exec(`CREATE TABLE items (id INTEGER PRIMARY KEY)`); err != nil {
		t.Fatalf("CREATE TABLE error = %v", err)
	}
	if _, err := writer.Exec(`INSERT INTO items (id) VALUES (1)`); err != nil {
		t.Fatalf("INSERT fixture error = %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("writer.Close() error = %v", err)
	}
	dsn, err := databaseDSN("file:" + path + "?mode=ro")
	if err != nil {
		t.Fatalf("databaseDSN(mode=ro) error = %v", err)
	}
	query := parseDSNQuery(t, dsn)
	assertDSNQueryValues(t, query, "mode", "ro")
	if hasPragma(query, "journal_mode") {
		t.Errorf("read-only DSN _pragma = %v, want no journal_mode", query["_pragma"])
	}

	// Act
	db, err := driver.Open(dsn)
	if err != nil {
		t.Fatalf("driver.Open(mode=ro) error = %v", err)
	}
	defer func() { _ = db.Close() }()

	// Assert
	var journalMode string
	if err := db.QueryRow(`PRAGMA journal_mode`).Scan(&journalMode); err != nil {
		t.Fatalf("PRAGMA journal_mode error = %v", err)
	}
	if strings.EqualFold(journalMode, "wal") {
		t.Errorf("read-only journal_mode = %q, want not wal", journalMode)
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM items`).Scan(&count); err != nil {
		t.Fatalf("SELECT count(*) error = %v", err)
	}
	if count != 1 {
		t.Errorf("items count = %d, want 1", count)
	}
	if _, err := db.Exec(`INSERT INTO items (id) VALUES (2)`); err == nil {
		t.Error("INSERT on read-only database succeeded, want error")
	}
}

func TestListSecretMetadataWithVersionGap(t *testing.T) {
	// Arrange
	ctx := context.Background()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open(:memory:) error = %v", err)
	}
	defer func() { _ = st.Close() }()
	t0 := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	if _, err := st.AddSecretVersion(ctx, "GAP_SECRET", []byte("n1"), []byte("c1"), t0); err != nil {
		t.Fatalf("AddSecretVersion(1) error = %v", err)
	}
	if _, err := st.db.ExecContext(ctx, `
		INSERT INTO secret_versions (name, version, nonce, ciphertext, updated_at)
		VALUES (?, ?, ?, ?, ?)`,
		"GAP_SECRET", 3, []byte("n3"), []byte("c3"), unixNanos(t0.Add(time.Hour)),
	); err != nil {
		t.Fatalf("insert gap version 3: %v", err)
	}

	// Act
	metas, err := st.ListSecretMetadata(ctx)

	// Assert
	if err != nil {
		t.Fatalf("ListSecretMetadata() error = %v", err)
	}
	if len(metas) != 1 {
		t.Fatalf("metas len = %d, want 1", len(metas))
	}
	if metas[0].ActiveVersion != 3 || metas[0].Generation != 3 || metas[0].PreviousVersion != 1 {
		t.Fatalf("meta = %+v, want ActiveVersion=3 Generation=3 PreviousVersion=1", metas[0])
	}
}
