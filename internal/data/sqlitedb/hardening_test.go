package sqlitedb

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/ncruces/go-sqlite3"

	v1 "github.com/tai-kun/motherbase/gen/go/motherbase/v1"
	"github.com/tai-kun/motherbase/internal/configspec"
)

func newServiceWithOptions(t *testing.T, spec *configspec.Spec, opts *Options) *Service {
	t.Helper()
	var options Options
	if opts != nil {
		options = *opts
	}
	if options.DataDir == "" {
		options.DataDir = t.TempDir()
	}
	if options.Spec == nil {
		if spec == nil {
			spec = testSpec()
		}
		options.Spec = func() *configspec.Spec { return spec }
	}
	if options.Authz == nil {
		options.Authz = matrixAuthorizer{}
	}
	svc, err := New(options)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(func() {
		if err := svc.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	})
	return svc
}

func TestPragmaAllowlistAndDSNPragmas(t *testing.T) {
	// Arrange
	svc := newTestService(t, testSpec(), matrixAuthorizer{})
	ctx := adminCtx()
	mustExec(t, svc, ctx, "main", `CREATE TABLE docs(id INTEGER PRIMARY KEY, title TEXT)`, "")
	mustExec(t, svc, ctx, "main", `CREATE TABLE child(id INTEGER PRIMARY KEY, doc_id INTEGER REFERENCES docs(id))`, "")

	// Act/Assert: DSN pragmas were applied before the authorizer and remain effective.
	defaults := map[string]string{
		`PRAGMA busy_timeout`: `[10000]`,
		`PRAGMA query_only`:   `[1]`,
		`PRAGMA journal_mode`: `["wal"]`,
	}
	for sqlText, want := range defaults {
		result := mustQuery(t, svc, ctx, "main", sqlText, "", 0)
		if len(result.GetRowsJson()) != 1 || result.GetRowsJson()[0] != want {
			t.Errorf("%s = %v, want %s", sqlText, result.GetRowsJson(), want)
		}
	}
	pools, err := svc.getPools(ctx, "main")
	if err != nil {
		t.Fatalf("getPools() error = %v", err)
	}
	var fk int
	if err := pools.rw.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fk); err != nil || fk != 1 {
		t.Fatalf("RW DSN foreign_keys = (%d, %v), want 1", fk, err)
	}

	// Act: allowlisted pragmas are accepted on Exec.
	allowed := []string{
		`PRAGMA busy_timeout = 5000`,
		`PRAGMA cache_size = 100`,
		`PRAGMA cache_size = -1000`,
		`PRAGMA mmap_size = 0`,
		`PRAGMA synchronous = NORMAL`,
		`PRAGMA synchronous = FULL`,
		`PRAGMA foreign_keys = 1`,
		`PRAGMA application_id = 42`,
		`PRAGMA user_version = 7`,
	}
	for _, sqlText := range allowed {
		if _, err := svc.Exec(ctx, connect.NewRequest(&v1.ExecRequest{Database: "main", Sql: sqlText})); err != nil {
			t.Errorf("Exec(%q) error = %v, want nil", sqlText, err)
		}
	}
	var busy, cacheSize, syncMode int
	if err := pools.rw.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&busy); err != nil || busy != 5000 {
		t.Errorf("RW busy_timeout = (%d, %v), want 5000", busy, err)
	}
	if err := pools.rw.QueryRowContext(ctx, "PRAGMA cache_size").Scan(&cacheSize); err != nil || cacheSize != -1000 {
		t.Errorf("RW cache_size = (%d, %v), want -1000", cacheSize, err)
	}
	if err := pools.rw.QueryRowContext(ctx, "PRAGMA synchronous").Scan(&syncMode); err != nil || syncMode != 2 {
		t.Errorf("RW synchronous = (%d, %v), want 2 (FULL)", syncMode, err)
	}
	versionResult := mustQuery(t, svc, ctx, "main", `PRAGMA user_version`, "", 0)
	if len(versionResult.GetRowsJson()) != 1 || versionResult.GetRowsJson()[0] != `[7]` {
		t.Errorf("user_version = %v, want [7]", versionResult.GetRowsJson())
	}
	appIDResult := mustQuery(t, svc, ctx, "main", `PRAGMA application_id`, "", 0)
	if len(appIDResult.GetRowsJson()) != 1 || appIDResult.GetRowsJson()[0] != `[42]` {
		t.Errorf("application_id = %v, want [42]", appIDResult.GetRowsJson())
	}
	tableInfo := mustQuery(t, svc, ctx, "main", `PRAGMA table_info(docs)`, "", 0)
	if tableInfo.GetRowCount() != 2 {
		t.Errorf("table_info rows = %v, want 2", tableInfo.GetRowsJson())
	}

	// Act/Assert: all non-allowlisted or invalid pragma forms fail in both Query and Exec.
	denied := []string{
		`PRAGMA journal_mode = OFF`,
		`PRAGMA journal_mode=DELETE`,
		`PRAGMA locking_mode=EXCLUSIVE`,
		`PRAGMA query_only=''`,
		`PRAGMA query_only = OFF`,
		`PRAGMA query_only(0)`,
		`PRAGMA foreign_keys=''`,
		`PRAGMA foreign_keys = OFF`,
		`PRAGMA foreign_keys(0)`,
		`PRAGMA synchronous = OFF`,
		`PRAGMA synchronous = 0`,
		`PRAGMA mmap_size = 1000`,
		`PRAGMA cache_size = -100000`,
		`PRAGMA busy_timeout = 0`,
		`PRAGMA writable_schema = ON`,
		`PRAGMA trusted_schema = ON`,
		`PRAGMA hard_heap_limit = 1000`,
		`PRAGMA temp_store_directory = '/tmp'`,
		`PRAGMA user_version = 'abc'`,
		`PRAGMA user_version = 9999999999999`,
	}
	for _, sqlText := range denied {
		if _, err := svc.Exec(ctx, connect.NewRequest(&v1.ExecRequest{Database: "main", Sql: sqlText})); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("Exec(%q) error = %v, want InvalidArgument", sqlText, err)
		}
		if _, err := svc.Query(ctx, connect.NewRequest(&v1.QueryRequest{Database: "main", Sql: sqlText})); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("Query(%q) error = %v, want InvalidArgument", sqlText, err)
		}
	}

	// Act/Assert: RO connection remains query-only and FK enforcement remains enabled.
	if _, err := svc.Query(ctx, connect.NewRequest(&v1.QueryRequest{Database: "main", Sql: `CREATE TEMP TABLE evil(x)`})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("CREATE TEMP TABLE in Query error = %v, want InvalidArgument", err)
	}
	if _, err := svc.Exec(ctx, connect.NewRequest(&v1.ExecRequest{Database: "main", Sql: `INSERT INTO child(doc_id) VALUES (999)`})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("FK violation insert error = %v, want InvalidArgument", err)
	}
}

func TestQueryTimeoutAndInterruptReset(t *testing.T) {
	// Arrange
	svc := newServiceWithOptions(t, testSpec(), &Options{
		QueryTimeout: 50 * time.Millisecond,
		ExecTimeout:  50 * time.Millisecond,
	})
	ctx := adminCtx()
	mustExec(t, svc, ctx, "main", `CREATE TABLE t(x INTEGER)`, "")

	// Act: runaway recursive CTE is interrupted by the Query timeout.
	start := time.Now()
	_, err := svc.Query(ctx, connect.NewRequest(&v1.QueryRequest{
		Database: "main",
		Sql:      `WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c) SELECT sum(x) FROM c`,
	}))
	elapsed := time.Since(start)

	// Assert
	if connect.CodeOf(err) != connect.CodeDeadlineExceeded {
		t.Fatalf("runaway Query error = %v (code %v), want DeadlineExceeded", err, connect.CodeOf(err))
	}
	if elapsed > 2*time.Second {
		t.Fatalf("runaway Query took %v, want bounded by timeout", elapsed)
	}

	// Act: interrupt state is reset and the connection is reusable.
	after := mustQuery(t, svc, ctx, "main", `SELECT 1`, "", 0)
	if after.GetRowCount() != 1 || after.GetRowsJson()[0] != `[1]` {
		t.Fatalf("Query after timeout = %v", after.GetRowsJson())
	}

	// Act: runaway Exec also times out.
	_, err = svc.Exec(ctx, connect.NewRequest(&v1.ExecRequest{
		Database: "main",
		Sql:      `WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c) INSERT INTO t(x) SELECT x FROM c`,
	}))
	if connect.CodeOf(err) != connect.CodeDeadlineExceeded {
		t.Fatalf("runaway Exec error = %v (code %v), want DeadlineExceeded", err, connect.CodeOf(err))
	}
	mustExec(t, svc, ctx, "main", `INSERT INTO t(x) VALUES (7)`, "")
	count := mustQuery(t, svc, ctx, "main", `SELECT count(*) FROM t`, "", 0)
	if count.GetRowsJson()[0] != `[1]` {
		t.Fatalf("count after Exec timeout = %v, want [1]", count.GetRowsJson())
	}
}

func TestQueryResultLimitsAndHugeBlob(t *testing.T) {
	// Arrange
	svc := newTestService(t, testSpec(), matrixAuthorizer{})
	ctx := adminCtx()

	// Act: huge blob row exceeds MaxRowBytes and is truncated rather than returned.
	huge := mustQuery(t, svc, ctx, "main", `SELECT zeroblob(2097152)`, "", 0)
	if !huge.GetTruncated() || huge.GetRowCount() != 0 || len(huge.GetRowsJson()) != 0 {
		t.Fatalf("huge blob result truncated=%v rows=%d json=%d, want true/0/0", huge.GetTruncated(), huge.GetRowCount(), len(huge.GetRowsJson()))
	}

	// Act: SQLite LENGTH limit (2 MiB) rejects oversized allocations.
	for _, sqlText := range []string{`SELECT length(zeroblob(3145728))`, `SELECT zeroblob(12*1024*1024)`} {
		if _, err := svc.Query(ctx, connect.NewRequest(&v1.QueryRequest{Database: "main", Sql: sqlText})); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("oversized SQLite query %q error = %v, want InvalidArgument", sqlText, err)
		}
	}

	// Act: row and result byte limits stop pagination with Truncated=true.
	limitedSvc := newServiceWithOptions(t, testSpec(), &Options{
		MaxRowBytes:    32,
		MaxResultBytes: 10,
	})
	limited := mustQuery(t, limitedSvc, ctx, "main",
		`WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c WHERE x < 10) SELECT x FROM c`,
		"", 0)
	if !limited.GetTruncated() || len(limited.GetRowsJson()) != 3 || limited.GetRowCount() != 3 {
		t.Fatalf("result byte limit rows=%v truncated=%v, want 3 rows truncated", limited.GetRowsJson(), limited.GetTruncated())
	}
	oversizedRow := mustQuery(t, limitedSvc, ctx, "main", `SELECT '123456789012345678901234567890123456'`, "", 0)
	if !oversizedRow.GetTruncated() || len(oversizedRow.GetRowsJson()) != 0 {
		t.Fatalf("row byte limit = %v truncated=%v, want truncated empty", oversizedRow.GetRowsJson(), oversizedRow.GetTruncated())
	}

	// Act: too many columns are rejected.
	var cols []string
	for i := 0; i < 1002; i++ {
		cols = append(cols, "1")
	}
	if _, err := svc.Query(ctx, connect.NewRequest(&v1.QueryRequest{Database: "main", Sql: "SELECT " + strings.Join(cols, ", ")})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("too many columns error = %v, want InvalidArgument", err)
	}
}

func TestParamsValidationNumericAndLimits(t *testing.T) {
	// Arrange
	svc := newTestService(t, testSpec(), matrixAuthorizer{})
	ctx := adminCtx()

	// Act: int64 boundaries work.
	boundary := mustQuery(t, svc, ctx, "main", `SELECT ?, ?`, `[9223372036854775807,-9223372036854775808]`, 0)
	if boundary.GetRowCount() != 1 || boundary.GetRowsJson()[0] != `[9223372036854775807,-9223372036854775808]` {
		t.Fatalf("boundary ints = %v", boundary.GetRowsJson())
	}

	// Act/Assert: integer overflow, exponent overflow, and non-finite results are errors.
	badParams := []string{
		`[9223372036854775808]`,
		`[-9223372036854775809]`,
		`[1e999]`,
		`[-1e999]`,
		`[NaN]`,
	}
	for _, params := range badParams {
		if _, err := svc.Query(ctx, connect.NewRequest(&v1.QueryRequest{Database: "main", Sql: "SELECT ?", ParamsJson: params})); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("Query params %q error = %v, want InvalidArgument", params, err)
		}
		if _, err := svc.Exec(ctx, connect.NewRequest(&v1.ExecRequest{Database: "main", Sql: "SELECT ?", ParamsJson: params})); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("Exec params %q error = %v, want InvalidArgument", params, err)
		}
	}
	if _, err := svc.Query(ctx, connect.NewRequest(&v1.QueryRequest{Database: "main", Sql: `SELECT 1e999`})); err == nil {
		t.Fatal("Query SELECT 1e999 error = nil, want non-finite result error")
	}

	// Act/Assert: parameter count, params JSON size, and SQL text size limits.
	var many []string
	for i := 0; i < maxParamsCount+1; i++ {
		many = append(many, "0")
	}
	if _, err := svc.Query(ctx, connect.NewRequest(&v1.QueryRequest{Database: "main", Sql: "SELECT 1", ParamsJson: "[" + strings.Join(many, ",") + "]"})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("too many params error = %v, want InvalidArgument", err)
	}
	oversizedParams := `["` + strings.Repeat("a", maxParamsJSONBytes) + `"]`
	if _, err := svc.Query(ctx, connect.NewRequest(&v1.QueryRequest{Database: "main", Sql: "SELECT 1", ParamsJson: oversizedParams})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("oversized params_json error = %v, want InvalidArgument", err)
	}
	oversizedSQL := "SELECT " + strings.Repeat(" ", maxSQLTextBytes) + "1"
	if _, err := svc.Query(ctx, connect.NewRequest(&v1.QueryRequest{Database: "main", Sql: oversizedSQL})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("oversized sql error = %v, want InvalidArgument", err)
	}
	placeholders := make([]string, maxParamsCount)
	for i := range placeholders {
		placeholders[i] = "?"
	}
	res, err := svc.Query(ctx, connect.NewRequest(&v1.QueryRequest{
		Database:   "main",
		Sql:        "SELECT " + strings.Join(placeholders, ","),
		ParamsJson: "[" + strings.Join(many[:maxParamsCount], ",") + "]",
	}))
	if err != nil {
		t.Fatalf("Query with 1000 params error = %v, want nil", err)
	}
	if res.Msg.GetResult().GetRowCount() != 1 {
		t.Fatalf("Query with 1000 params rows = %d, want 1", res.Msg.GetResult().GetRowCount())
	}

	// Act/Assert: disallowed statements are rejected and connection state is not polluted.
	mustExec(t, svc, ctx, "main", `CREATE TABLE denied_test(x INTEGER)`, "")
	mustExec(t, svc, ctx, "main", `CREATE INDEX idx_denied_test ON denied_test(x)`, "")
	for _, sqlText := range []string{
		`VACUUM`, `REINDEX`, `ANALYZE`,
		`BEGIN`, `BEGIN IMMEDIATE`, `COMMIT`, `ROLLBACK`, `END`, `SAVEPOINT sp1`, `RELEASE sp1`,
	} {
		if _, err := svc.Exec(ctx, connect.NewRequest(&v1.ExecRequest{Database: "main", Sql: sqlText})); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("Exec(%q) error = %v, want InvalidArgument", sqlText, err)
		}
	}
	for _, sqlText := range []string{`BEGIN`, `BEGIN IMMEDIATE`} {
		if _, err := svc.Query(ctx, connect.NewRequest(&v1.QueryRequest{Database: "main", Sql: sqlText})); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("Query(%q) error = %v, want InvalidArgument", sqlText, err)
		}
	}
	mustExec(t, svc, ctx, "main", `INSERT INTO denied_test(x) VALUES (1)`, "")
	rows := mustQuery(t, svc, ctx, "main", `SELECT x FROM denied_test`, "", 10)
	if rows.GetRowCount() != 1 {
		t.Fatalf("rows after rejected statements = %v", rows.GetRowsJson())
	}
	var decoded any
	if err := json.Unmarshal([]byte(rows.GetRowsJson()[0]), &decoded); err != nil {
		t.Fatalf("row JSON invalid: %v", err)
	}
}

func TestPoolEvictionAndRemovedDatabases(t *testing.T) {
	// Arrange
	spec := testSpec()
	svc := newServiceWithOptions(t, spec, &Options{PoolIdleTimeout: 20 * time.Millisecond})
	ctx := adminCtx()

	// Act: open both pools, then trigger idle eviction via another getPools call.
	mustQuery(t, svc, ctx, "main", `SELECT 1`, "", 0)
	mustQuery(t, svc, ctx, "scratch", `SELECT 1`, "", 0)
	time.Sleep(30 * time.Millisecond)
	mustQuery(t, svc, ctx, "scratch", `SELECT 1`, "", 0)

	svc.mu.Lock()
	_, mainExists := svc.pools["main"]
	_, scratchExists := svc.pools["scratch"]
	svc.mu.Unlock()
	if mainExists || !scratchExists {
		t.Fatalf("after idle eviction pools main=%v scratch=%v, want false/true", mainExists, scratchExists)
	}
	// Act: EvictRemovedDatabases closes only undeclared pools.
	svc2 := newServiceWithOptions(t, testSpec(), &Options{})
	mustQuery(t, svc2, ctx, "main", `SELECT 1`, "", 0)
	mustQuery(t, svc2, ctx, "scratch", `SELECT 1`, "", 0)
	if err := svc2.EvictRemovedDatabases(map[string]bool{"main": true}); err != nil {
		t.Fatalf("EvictRemovedDatabases() error = %v", err)
	}
	svc2.mu.Lock()
	_, mainKept := svc2.pools["main"]
	_, scratchKept := svc2.pools["scratch"]
	svc2.mu.Unlock()
	if !mainKept || scratchKept {
		t.Fatalf("after EvictRemovedDatabases pools main=%v scratch=%v, want true/false", mainKept, scratchKept)
	}
	// Removed database is lazy-openable again if it is still declared.
	if res := mustQuery(t, svc2, ctx, "scratch", `SELECT 1`, "", 0); res.GetRowsJson()[0] != `[1]` {
		t.Fatalf("reopened scratch query = %v", res.GetRowsJson())
	}

	// Act: nil declared set uses current spec.
	mutableSpec := &configspec.Spec{Databases: map[string]configspec.DatabaseSpec{
		"main":    {Type: "sqlite"},
		"scratch": {Type: "sqlite"},
	}}
	svc3 := newServiceWithOptions(t, mutableSpec, &Options{})
	mustQuery(t, svc3, ctx, "main", `SELECT 1`, "", 0)
	mustQuery(t, svc3, ctx, "scratch", `SELECT 1`, "", 0)
	delete(mutableSpec.Databases, "scratch")
	if err := svc3.EvictRemovedDatabases(nil); err != nil {
		t.Fatalf("EvictRemovedDatabases(nil) error = %v", err)
	}
	svc3.mu.Lock()
	_, scratchStillOpen := svc3.pools["scratch"]
	svc3.mu.Unlock()
	if scratchStillOpen {
		t.Fatal("EvictRemovedDatabases(nil) did not close removed database pool")
	}
}

func TestServiceOptionsDefaults(t *testing.T) {
	svc := newServiceWithOptions(t, testSpec(), &Options{})
	if svc.queryTimeout != 5*time.Second || svc.execTimeout != 30*time.Second ||
		svc.maxResultBytes != 8388608 || svc.maxRowBytes != 1048576 ||
		svc.poolIdleTimeout != 5*time.Minute {
		t.Fatalf("defaults = %+v", svc)
	}
}

func TestLeadingStatementAndPragmaBypassRegression(t *testing.T) {
	// Arrange
	svc := newTestService(t, testSpec(), matrixAuthorizer{})
	ctx := adminCtx()
	mustExec(t, svc, ctx, "main", `CREATE TABLE docs(id INTEGER PRIMARY KEY, title TEXT)`, "")
	mustExec(t, svc, ctx, "main", `INSERT INTO docs(title) VALUES ('real')`, "")
	mustExec(t, svc, ctx, "main", `CREATE TABLE child(id INTEGER PRIMARY KEY, doc_id INTEGER REFERENCES docs(id))`, "")

	// Act: valid single statements with trailing semicolon/comment still work.
	if res := mustQuery(t, svc, ctx, "main", `SELECT 1;`, "", 0); res.GetRowCount() != 1 {
		t.Fatalf("SELECT 1; rows = %v", res.GetRowsJson())
	}
	if res := mustQuery(t, svc, ctx, "main", `SELECT ';' AS semi; -- trailing comment`, "", 0); res.GetRowCount() != 1 {
		t.Fatalf("quoted semicolon query rows = %v", res.GetRowsJson())
	}

	// Act/Assert: leading/multiple statements and PRAGMA bypass forms are rejected.
	bypassSQL := []string{
		`; PRAGMA query_only=''`,
		`; PRAGMA foreign_keys=''`,
		`; PRAGMA journal_mode=''`,
		`; PRAGMA locking_mode='EXCLUSIVE'`,
		`;PRAGMA query_only=0`,
		`/* comment */ ; PRAGMA query_only=''`,
		"-- comment\n; PRAGMA query_only=''",
		`/* comment */ SELECT 1`,
		"-- comment\nSELECT 1",
		`; SELECT 1`,
		`;;`,
		`SELECT 1; SELECT 2`,
		`SELECT 1;;`,
		`PRAGMA query_only=''`,
		`PRAGMA foreign_keys=''`,
		`PRAGMA journal_mode=''`,
		`PRAGMA locking_mode=''`,
	}
	for _, sqlText := range bypassSQL {
		if _, err := svc.Query(ctx, connect.NewRequest(&v1.QueryRequest{Database: "main", Sql: sqlText})); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("Query(%q) error = %v, want InvalidArgument", sqlText, err)
		}
		if _, err := svc.Exec(ctx, connect.NewRequest(&v1.ExecRequest{Database: "main", Sql: sqlText})); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("Exec(%q) error = %v, want InvalidArgument", sqlText, err)
		}
	}

	// Assert: query_only was not disabled, so temp tables cannot shadow main tables.
	if _, err := svc.Query(ctx, connect.NewRequest(&v1.QueryRequest{Database: "main", Sql: `CREATE TEMP TABLE docs(id INTEGER, title TEXT)`})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("CREATE TEMP TABLE after rejected bypass error = %v, want InvalidArgument", err)
	}
	realRows := mustQuery(t, svc, ctx, "main", `SELECT title FROM docs`, "", 0)
	if realRows.GetRowCount() != 1 || realRows.GetRowsJson()[0] != `["real"]` {
		t.Fatalf("docs after rejected bypass = %v, want real row", realRows.GetRowsJson())
	}

	// Assert: foreign_keys remained enabled after rejected bypass.
	if _, err := svc.Exec(ctx, connect.NewRequest(&v1.ExecRequest{Database: "main", Sql: `INSERT INTO child(doc_id) VALUES (999)`})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("FK violation after rejected bypass error = %v, want InvalidArgument", err)
	}

	// Assert: authorizer itself denies empty-arg forms without a validated no-arg pragma.
	auth := authorizer(&pragmaGuard{})
	for _, name := range []string{"query_only", "foreign_keys", "journal_mode", "locking_mode"} {
		if rc := auth(sqlite3.AUTH_PRAGMA, name, "", "", ""); rc != sqlite3.AUTH_DENY {
			t.Errorf("authorizer(AUTH_PRAGMA %q empty) = %v, want DENY", name, rc)
		}
	}
}

func TestDeleteDatabaseWaitsForInFlightAndDoesNotBlockOtherDBs(t *testing.T) {
	// Arrange
	svc := newServiceWithOptions(t, testSpec(), &Options{QueryTimeout: 5 * time.Second})
	ctx := adminCtx()
	mustQuery(t, svc, ctx, "scratch", `SELECT 1`, "", 0)

	queryCtx, cancelQuery := context.WithCancel(adminCtx())
	queryDone := make(chan error, 1)
	go func() {
		_, err := svc.Query(queryCtx, connect.NewRequest(&v1.QueryRequest{
			Database: "scratch",
			Sql:      `WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c) SELECT sum(x) FROM c`,
		}))
		queryDone <- err
	}()
	time.Sleep(100 * time.Millisecond)

	deleteDone := make(chan error, 1)
	go func() {
		_, err := svc.DeleteDatabase(ctx, connect.NewRequest(&v1.DeleteDatabaseRequest{Name: "scratch"}))
		deleteDone <- err
	}()

	// Act: unrelated database operations are not blocked by the pending delete.
	otherStart := time.Now()
	other := mustQuery(t, svc, ctx, "main", `SELECT 1`, "", 0)
	if other.GetRowCount() != 1 || time.Since(otherStart) > time.Second {
		t.Fatalf("unrelated main query blocked or failed: rows=%v elapsed=%v", other.GetRowsJson(), time.Since(otherStart))
	}
	select {
	case err := <-deleteDone:
		t.Fatalf("DeleteDatabase returned before in-flight query drained: %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	// Act: cancelling the in-flight query allows DeleteDatabase to finish.
	cancelQuery()
	select {
	case err := <-queryDone:
		if connect.CodeOf(err) != connect.CodeCanceled && connect.CodeOf(err) != connect.CodeDeadlineExceeded {
			t.Errorf("in-flight query error = %v, want Canceled/DeadlineExceeded", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight query did not stop after cancellation")
	}
	select {
	case err := <-deleteDone:
		if err != nil {
			t.Fatalf("DeleteDatabase() error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("DeleteDatabase did not complete after query drained")
	}
	path, _ := svc.databasePath("scratch")
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("deleted scratch database still exists (stat err %v)", err)
	}
}

func TestDeleteDatabaseRespectsContextCancelWhileWaitingForLock(t *testing.T) {
	// Arrange
	svc := newServiceWithOptions(t, testSpec(), &Options{QueryTimeout: 5 * time.Second})
	ctx := adminCtx()
	mustQuery(t, svc, ctx, "scratch", `SELECT 1`, "", 0)
	_, h, err := svc.dbLocks.RLock(ctx, "scratch")
	if err != nil {
		t.Fatalf("RLock(scratch) error = %v", err)
	}
	released := false
	defer func() {
		if !released {
			h.Release()
		}
	}()

	// Act
	waitCtx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	_, err = svc.DeleteDatabase(waitCtx, connect.NewRequest(&v1.DeleteDatabaseRequest{Name: "scratch"}))

	// Assert
	if connect.CodeOf(err) != connect.CodeDeadlineExceeded {
		t.Fatalf("DeleteDatabase() code = %v (err=%v), want DeadlineExceeded", connect.CodeOf(err), err)
	}

	h.Release()
	released = true
	if _, err := svc.DeleteDatabase(ctx, connect.NewRequest(&v1.DeleteDatabaseRequest{Name: "scratch"})); err != nil {
		t.Fatalf("DeleteDatabase() after unlock error = %v", err)
	}
}
