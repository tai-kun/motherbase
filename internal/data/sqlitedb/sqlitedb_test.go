package sqlitedb

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/tai-kun/motherbase/gen/go/motherbase/v1"
	"github.com/tai-kun/motherbase/gen/go/motherbase/v1/motherbasev1connect"
	"github.com/tai-kun/motherbase/internal/configspec"
	"github.com/tai-kun/motherbase/internal/principal"
)

func testAdmin() principal.Principal {
	return principal.Principal{Kind: principal.KindSession, UserID: "u-admin", Username: "admin", Role: principal.RoleAdmin}
}

func testViewer() principal.Principal {
	return principal.Principal{Kind: principal.KindSession, UserID: "u-viewer", Username: "viewer", Role: principal.RoleViewer}
}

func testOperator() principal.Principal {
	return principal.Principal{Kind: principal.KindSession, UserID: "u-operator", Username: "operator", Role: principal.RoleOperator}
}

func testCapability(workload string) principal.Principal {
	return principal.Principal{Kind: principal.KindCapability, Workload: workload}
}

func ctxAs(p principal.Principal) context.Context { //nolint:gocritic // Test helper matches value Principal API.
	return principal.WithContext(context.Background(), p)
}

func adminCtx() context.Context {
	return ctxAs(testAdmin())
}

func viewerCtx() context.Context {
	return ctxAs(testViewer())
}

type matrixAuthorizer struct{}

func (matrixAuthorizer) Can(p principal.Principal, _ string, action string) bool { //nolint:gocritic // Interface method signature uses value Principal.
	switch p.Kind {
	case principal.KindSession, principal.KindAPIToken, principal.KindPerimeter:
		switch p.Role {
		case principal.RoleAdmin, principal.RoleOperator:
			return true
		case principal.RoleViewer:
			return action == principal.ActionRead
		}
	case principal.KindCapability:
		switch p.Workload {
		case "reader":
			return action == principal.ActionRead
		case "writer":
			return true
		}
	}
	return false
}

func (matrixAuthorizer) CanInvoke(string, string, string, string) bool { return false }

func testSpec() *configspec.Spec {
	return &configspec.Spec{
		Databases: map[string]configspec.DatabaseSpec{
			"main": {
				Type:               "sqlite",
				Extensions:         []string{"fts5", "sqlite-vec"},
				PITR:               true,
				DeletionProtection: true,
			},
			"scratch": {
				Type:       "sqlite",
				Extensions: []string{"fts5"},
			},
		},
	}
}

func newTestService(t *testing.T, spec *configspec.Spec, authz principal.Authorizer) *Service {
	t.Helper()
	var specFn func() *configspec.Spec
	if spec != nil {
		specFn = func() *configspec.Spec { return spec }
	}
	svc, err := New(Options{
		DataDir: t.TempDir(),
		Spec:    specFn,
		Authz:   authz,
	})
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

func mustExec(t *testing.T, svc *Service, ctx context.Context, database, sqlText, params string) *v1.ExecResponse {
	t.Helper()
	resp, err := svc.Exec(ctx, connect.NewRequest(&v1.ExecRequest{
		Database:   database,
		Sql:        sqlText,
		ParamsJson: params,
	}))
	if err != nil {
		t.Fatalf("Exec(%q) error = %v", sqlText, err)
	}
	return resp.Msg
}

func mustQuery(t *testing.T, svc *Service, ctx context.Context, database, sqlText, params string, maxRows int32) *v1.QueryResult {
	t.Helper()
	resp, err := svc.Query(ctx, connect.NewRequest(&v1.QueryRequest{
		Database:   database,
		Sql:        sqlText,
		ParamsJson: params,
		MaxRows:    maxRows,
	}))
	if err != nil {
		t.Fatalf("Query(%q) error = %v", sqlText, err)
	}
	return resp.Msg.GetResult()
}

func parseRow(t *testing.T, row string) []any {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(row))
	dec.UseNumber()
	var values []any
	if err := dec.Decode(&values); err != nil {
		t.Fatalf("decode row %q: %v", row, err)
	}
	return values
}

func TestIntegrationFTS5VecAndParams(t *testing.T) {
	// Arrange
	svc := newTestService(t, testSpec(), matrixAuthorizer{})
	ctx := adminCtx()

	// Act: ListDatabases before opening files
	listResp, err := svc.ListDatabases(ctx, connect.NewRequest(&v1.ListDatabasesRequest{}))
	if err != nil {
		t.Fatalf("ListDatabases() error = %v", err)
	}
	databases := listResp.Msg.GetDatabases()
	if len(databases) != 2 || databases[0].GetName() != "main" || databases[1].GetName() != "scratch" {
		t.Fatalf("ListDatabases() = %+v, want sorted main and scratch", databases)
	}
	mainInfo := databases[0]
	if mainInfo.GetDeletionProtection() != true || mainInfo.GetPitr() != true || mainInfo.GetSizeBytes() != 0 || mainInfo.GetUpdatedAt() != "" {
		t.Fatalf("main DatabaseInfo = %+v", mainInfo)
	}
	if !reflect.DeepEqual(mainInfo.GetExtensions(), []string{"fts5", "sqlite-vec"}) {
		t.Fatalf("main extensions = %v", mainInfo.GetExtensions())
	}
	wantPath := filepath.Join(filepath.Dir(filepath.Dir(mainInfo.GetPath())), "databases", "main.db")
	if mainInfo.GetPath() != wantPath {
		t.Fatalf("main path = %q, want %q", mainInfo.GetPath(), wantPath)
	}
	if _, err := os.Stat(wantPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("database file should be created lazily, stat err = %v", err)
	}

	// Act: DDL and inserts with params
	create := mustExec(t, svc, ctx, "main", `CREATE TABLE docs(id INTEGER PRIMARY KEY, title TEXT, body TEXT, data BLOB)`, "")
	if create.GetRowsAffected() != 0 {
		t.Fatalf("CREATE rows_affected = %d, want 0", create.GetRowsAffected())
	}
	insert := mustExec(t, svc, ctx, "main", `INSERT INTO docs(title, body, data) VALUES (?, ?, ?)`,
		`["Hello", "world", {"$base64":"AAEC/w=="}]`)
	if insert.GetRowsAffected() != 1 || insert.GetLastInsertId() != 1 {
		t.Fatalf("INSERT result = %+v, want rows=1 last_id=1", insert)
	}
	blob := []byte{0x00, 0x01, 0x02, 0xff}
	mustExec(t, svc, ctx, "main", `INSERT INTO docs(title, body, data) VALUES (?, ?, ?)`,
		fmt.Sprintf(`["Pi", 3.5, {"$base64":%q}]`, base64.StdEncoding.EncodeToString(blob)))
	mustExec(t, svc, ctx, "main", `INSERT INTO docs(title, body, data) VALUES (?, ?, ?)`, `["Null", null, null]`)

	// Act: Query with typed params and JSON conversion
	result := mustQuery(t, svc, ctx, "main",
		`SELECT ? AS s, ? AS i, ? AS f, ? AS b, ? AS n, ? AS blob`,
		`["x", 42, 1.5, true, null, {"$base64":"AQID"}]`, 0)
	if !reflect.DeepEqual(result.GetColumns(), []string{"s", "i", "f", "b", "n", "blob"}) {
		t.Fatalf("columns = %v", result.GetColumns())
	}
	if result.GetRowCount() != 1 || len(result.GetRowsJson()) != 1 || result.GetTruncated() {
		t.Fatalf("result metadata = count %d rows %v truncated %v", result.GetRowCount(), result.GetRowsJson(), result.GetTruncated())
	}
	row := parseRow(t, result.GetRowsJson()[0])
	if row[0] != "x" || row[1].(json.Number).String() != "42" || row[2].(json.Number).String() != "1.5" || row[3].(json.Number).String() != "1" {
		t.Fatalf("typed params row = %#v", row)
	}
	if row[4] != nil {
		t.Fatalf("null column = %#v, want nil", row[4])
	}
	blobObj, ok := row[5].(map[string]any)
	if !ok || blobObj["$base64"] != "AQID" {
		t.Fatalf("blob column = %#v", row[5])
	}

	// Act: BLOB roundtrip
	blobResult := mustQuery(t, svc, ctx, "main", `SELECT hex(data) FROM docs WHERE id = ?`, `[2]`, 0)
	row = parseRow(t, blobResult.GetRowsJson()[0])
	if row[0] != "000102FF" {
		t.Fatalf("BLOB hex = %v, want 000102FF", row[0])
	}
	stored := mustQuery(t, svc, ctx, "main", `SELECT data FROM docs WHERE id = ?`, `[2]`, 0)
	row = parseRow(t, stored.GetRowsJson()[0])
	if row[0].(map[string]any)["$base64"] != "AAEC/w==" {
		t.Fatalf("stored blob = %#v", row[0])
	}

	// Act: FTS5 virtual table and Japanese MATCH
	mustExec(t, svc, ctx, "main", `CREATE VIRTUAL TABLE docs_fts USING fts5(title, body)`, "")
	mustExec(t, svc, ctx, "main", `INSERT INTO docs_fts(title, body) VALUES ('hello', '世界 検索')`, "")
	fts := mustQuery(t, svc, ctx, "main", `SELECT title, body FROM docs_fts WHERE docs_fts MATCH ?`, `["hello"]`, 0)
	if fts.GetRowCount() != 1 {
		t.Fatalf("FTS5 match hello rows = %v", fts.GetRowsJson())
	}
	ftsJP := mustQuery(t, svc, ctx, "main", `SELECT title FROM docs_fts WHERE docs_fts MATCH ?`, `["世界"]`, 0)
	if ftsJP.GetRowCount() != 1 {
		t.Fatalf("FTS5 Japanese match rows = %v", ftsJP.GetRowsJson())
	}

	// Act: sqlite-vec extension and KNN query
	versionResult := mustQuery(t, svc, ctx, "main", `SELECT vec_version()`, "", 0)
	version := parseRow(t, versionResult.GetRowsJson()[0])[0].(string)
	if !strings.HasPrefix(version, "v") {
		t.Fatalf("vec_version() = %q", version)
	}
	mustExec(t, svc, ctx, "main", `CREATE VIRTUAL TABLE vec_docs USING vec0(embedding float[4])`, "")
	mustExec(t, svc, ctx, "main", `INSERT INTO vec_docs(rowid, embedding) VALUES (1, '[1,0,0,0]')`, "")
	mustExec(t, svc, ctx, "main", `INSERT INTO vec_docs(rowid, embedding) VALUES (2, '[0,1,0,0]')`, "")
	knn := mustQuery(t, svc, ctx, "main",
		`SELECT rowid, distance FROM vec_docs WHERE embedding MATCH ? ORDER BY distance LIMIT 2`,
		`["[1,0,0,0]"]`, 0)
	if knn.GetRowCount() != 2 {
		t.Fatalf("KNN rows = %v", knn.GetRowsJson())
	}
	first := parseRow(t, knn.GetRowsJson()[0])
	if first[0].(json.Number).String() != "1" {
		t.Fatalf("KNN first rowid = %v, want 1", first[0])
	}

	// Act: ListTables includes regular and virtual tables sorted
	tablesResp, err := svc.ListTables(ctx, connect.NewRequest(&v1.ListTablesRequest{Database: "main"}))
	if err != nil {
		t.Fatalf("ListTables() error = %v", err)
	}
	tableNames := make(map[string]string)
	for _, table := range tablesResp.Msg.GetTables() {
		tableNames[table.GetName()] = table.GetType()
	}
	for _, name := range []string{"docs", "docs_fts", "vec_docs"} {
		if tableNames[name] != "table" {
			t.Errorf("ListTables missing table %q: %v", name, tableNames)
		}
	}
	for i := 1; i < len(tablesResp.Msg.GetTables()); i++ {
		prev := tablesResp.Msg.GetTables()[i-1].GetName()
		cur := tablesResp.Msg.GetTables()[i].GetName()
		if prev > cur {
			t.Fatalf("ListTables not sorted: %q before %q", prev, cur)
		}
	}

	// Act: ListDatabases after access reports file metadata
	listResp, err = svc.ListDatabases(ctx, connect.NewRequest(&v1.ListDatabasesRequest{}))
	if err != nil {
		t.Fatalf("ListDatabases() after access error = %v", err)
	}
	mainInfo = listResp.Msg.GetDatabases()[0]
	if _, err := time.Parse(time.RFC3339, mainInfo.GetUpdatedAt()); err != nil {
		t.Fatalf("UpdatedAt = %q is not RFC3339: %v", mainInfo.GetUpdatedAt(), err)
	}
	if mainInfo.GetSizeBytes() < 0 {
		t.Fatalf("SizeBytes = %d", mainInfo.GetSizeBytes())
	}

	// Act: row limit and truncation
	limit := mustQuery(t, svc, ctx, "main", `SELECT id FROM docs ORDER BY id`, "", 2)
	if limit.GetRowCount() != 2 || !limit.GetTruncated() || len(limit.GetRowsJson()) != 2 {
		t.Fatalf("limited result = count %d rows %d truncated %v", limit.GetRowCount(), len(limit.GetRowsJson()), limit.GetTruncated())
	}
	all := mustQuery(t, svc, ctx, "main", `SELECT id FROM docs ORDER BY id`, "", 10)
	if all.GetRowCount() != 3 || all.GetTruncated() {
		t.Fatalf("untruncated result = count %d truncated %v", all.GetRowCount(), all.GetTruncated())
	}
	capped := mustQuery(t, svc, ctx, "main",
		`WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c WHERE x < 1200) SELECT x FROM c`,
		"", 5000)
	if capped.GetRowCount() != 1000 || !capped.GetTruncated() {
		t.Fatalf("capped result = count %d truncated %v, want 1000/true", capped.GetRowCount(), capped.GetTruncated())
	}
	negativeMax, err := svc.Query(ctx, connect.NewRequest(&v1.QueryRequest{Database: "main", Sql: "SELECT 1", MaxRows: -1}))
	if connect.CodeOf(err) != connect.CodeInvalidArgument || negativeMax != nil {
		t.Fatalf("negative max_rows = (%v, %v), want InvalidArgument", negativeMax, err)
	}

	// Act: params and sql validation errors
	badParams := []string{`not-json`, `{"a":1}`, `[1,]`, `[{"$base64":"!!!"}]`, `[{"other":1}]`, `[[1]]`, `[1] trailing`}
	for _, params := range badParams {
		_, err := svc.Query(ctx, connect.NewRequest(&v1.QueryRequest{Database: "main", Sql: "SELECT 1", ParamsJson: params}))
		if connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("Query params %q error = %v, want InvalidArgument", params, err)
		}
	}
	_, err = svc.Query(ctx, connect.NewRequest(&v1.QueryRequest{Database: "main", Sql: "SELECT 1; SELECT 2"}))
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("multi-statement Query error = %v, want InvalidArgument", err)
	}
	_, err = svc.Query(ctx, connect.NewRequest(&v1.QueryRequest{Database: "main", Sql: "   "}))
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("empty Query error = %v, want InvalidArgument", err)
	}
	_, err = svc.Query(ctx, connect.NewRequest(&v1.QueryRequest{Database: "main", Sql: "SELECT * FROM missing_table"}))
	if connect.CodeOf(err) != connect.CodeInvalidArgument || !strings.Contains(err.Error(), "missing_table") {
		t.Fatalf("bad SQL Query error = %v, want InvalidArgument with SQLite message", err)
	}
	quoted := mustQuery(t, svc, ctx, "main", `SELECT ';' AS semi; -- trailing comment`, "", 0)
	if quoted.GetRowCount() != 1 {
		t.Fatalf("quoted semicolon query rows = %v", quoted.GetRowsJson())
	}
}

func TestReadOnlyAndSecurityRestrictions(t *testing.T) {
	// Arrange
	svc := newTestService(t, testSpec(), matrixAuthorizer{})
	ctx := adminCtx()
	mustExec(t, svc, ctx, "main", `CREATE TABLE docs(id INTEGER PRIMARY KEY, title TEXT)`, "")
	mustExec(t, svc, ctx, "main", `INSERT INTO docs(title) VALUES ('one')`, "")

	// Act: Query cannot mutate via DML, DDL, CTE writes, or pragma
	mutations := []string{
		`INSERT INTO docs(title) VALUES ('evil')`,
		`WITH x AS (SELECT 1) DELETE FROM docs`,
		`WITH x AS (SELECT 1) INSERT INTO docs(title) SELECT 'evil' FROM x`,
		`CREATE TABLE evil(x)`,
		`DROP TABLE docs`,
		`UPDATE docs SET title = 'x'`,
	}
	for _, sqlText := range mutations {
		_, err := svc.Query(ctx, connect.NewRequest(&v1.QueryRequest{Database: "main", Sql: sqlText}))
		if connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("Query mutation %q error = %v, want InvalidArgument", sqlText, err)
		}
	}
	countResult := mustQuery(t, svc, ctx, "main", `SELECT count(*) FROM docs`, "", 0)
	if parseRow(t, countResult.GetRowsJson()[0])[0].(json.Number).String() != "1" {
		t.Fatalf("read-only Query mutated database: %v", countResult.GetRowsJson())
	}

	// Act: filesystem-affecting statements are denied in both pools
	dir := t.TempDir()
	evilPath := filepath.Join(dir, "evil.db")
	vacuumPath := filepath.Join(dir, "vacuum.db")
	for _, sqlText := range []string{
		fmt.Sprintf(`ATTACH DATABASE '%s' AS evil`, evilPath),
		fmt.Sprintf(`VACUUM INTO '%s'`, vacuumPath),
	} {
		_, err := svc.Exec(ctx, connect.NewRequest(&v1.ExecRequest{Database: "main", Sql: sqlText}))
		if connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("Exec(%q) error = %v, want InvalidArgument", sqlText, err)
		}
		_, err = svc.Query(ctx, connect.NewRequest(&v1.QueryRequest{Database: "main", Sql: sqlText}))
		if connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("Query(%q) error = %v, want InvalidArgument", sqlText, err)
		}
	}
	for _, path := range []string{evilPath, vacuumPath} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("forbidden SQL created %s (stat err = %v)", path, err)
		}
	}

	// Act: Exec rejects multiple statements and executes only when single
	multiSQL := `INSERT INTO docs(title) VALUES ('multi1'); INSERT INTO docs(title) VALUES ('multi2')`
	_, err := svc.Exec(ctx, connect.NewRequest(&v1.ExecRequest{Database: "main", Sql: multiSQL}))
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("multi-statement Exec error = %v, want InvalidArgument", err)
	}
	countResult = mustQuery(t, svc, ctx, "main", `SELECT count(*) FROM docs`, "", 0)
	if parseRow(t, countResult.GetRowsJson()[0])[0].(json.Number).String() != "1" {
		t.Fatalf("multi-statement Exec partially executed: %v", countResult.GetRowsJson())
	}
	mustExec(t, svc, ctx, "main", `INSERT INTO docs(title) VALUES ('a;b')`, "")
	litResult := mustQuery(t, svc, ctx, "main", `SELECT title FROM docs WHERE title = 'a;b'`, "", 0)
	if litResult.GetRowCount() != 1 {
		t.Fatalf("semicolon in literal not inserted: %v", litResult.GetRowsJson())
	}

	// Act: CREATE TRIGGER with internal semicolons is accepted as one statement
	mustExec(t, svc, ctx, "main", `CREATE TABLE audit(x TEXT)`, "")
	mustExec(t, svc, ctx, "main",
		`CREATE TRIGGER docs_audit AFTER INSERT ON docs BEGIN INSERT INTO audit(x) VALUES (new.title); END`, "")
	mustExec(t, svc, ctx, "main", `INSERT INTO docs(title) VALUES ('triggered')`, "")
	auditResult := mustQuery(t, svc, ctx, "main", `SELECT x FROM audit`, "", 0)
	if auditResult.GetRowCount() != 1 || parseRow(t, auditResult.GetRowsJson()[0])[0] != "triggered" {
		t.Fatalf("trigger audit rows = %v", auditResult.GetRowsJson())
	}
}

func TestAuthMatrix(t *testing.T) {
	svc := newTestService(t, testSpec(), matrixAuthorizer{})
	admin := newTestService(t, testSpec(), nil)

	type check struct {
		name     string
		ctx      context.Context
		svc      *Service
		call     func(*Service, context.Context) error
		wantCode connect.Code
	}
	okCode := connect.Code(0)
	listDB := func(s *Service, ctx context.Context) error {
		_, err := s.ListDatabases(ctx, connect.NewRequest(&v1.ListDatabasesRequest{}))
		return err
	}
	query := func(s *Service, ctx context.Context) error {
		_, err := s.Query(ctx, connect.NewRequest(&v1.QueryRequest{Database: "main", Sql: "SELECT 1"}))
		return err
	}
	listTables := func(s *Service, ctx context.Context) error {
		_, err := s.ListTables(ctx, connect.NewRequest(&v1.ListTablesRequest{Database: "main"}))
		return err
	}
	exec := func(s *Service, ctx context.Context) error {
		_, err := s.Exec(ctx, connect.NewRequest(&v1.ExecRequest{Database: "main", Sql: "CREATE TABLE IF NOT EXISTS auth_matrix(x)"}))
		return err
	}
	deleteScratch := func(s *Service, ctx context.Context) error {
		_, err := s.DeleteDatabase(ctx, connect.NewRequest(&v1.DeleteDatabaseRequest{Name: "scratch"}))
		return err
	}

	checks := []check{
		{name: "anonymous list", ctx: context.Background(), svc: svc, call: listDB, wantCode: connect.CodeUnauthenticated},
		{name: "anonymous query", ctx: context.Background(), svc: svc, call: query, wantCode: connect.CodeUnauthenticated},
		{name: "anonymous exec", ctx: context.Background(), svc: svc, call: exec, wantCode: connect.CodeUnauthenticated},
		{name: "anonymous delete", ctx: context.Background(), svc: svc, call: deleteScratch, wantCode: connect.CodeUnauthenticated},
		{name: "viewer list", ctx: viewerCtx(), svc: svc, call: listDB, wantCode: okCode},
		{name: "viewer query", ctx: viewerCtx(), svc: svc, call: query, wantCode: okCode},
		{name: "viewer list tables", ctx: viewerCtx(), svc: svc, call: listTables, wantCode: okCode},
		{name: "viewer exec denied", ctx: viewerCtx(), svc: svc, call: exec, wantCode: connect.CodePermissionDenied},
		{name: "viewer delete denied", ctx: viewerCtx(), svc: svc, call: deleteScratch, wantCode: connect.CodePermissionDenied},
		{name: "operator exec", ctx: ctxAs(testOperator()), svc: svc, call: exec, wantCode: okCode},
		{name: "operator delete denied", ctx: ctxAs(testOperator()), svc: svc, call: deleteScratch, wantCode: connect.CodePermissionDenied},
		{name: "admin delete", ctx: adminCtx(), svc: svc, call: deleteScratch, wantCode: okCode},
		{name: "capability reader list denied", ctx: ctxAs(testCapability("reader")), svc: svc, call: listDB, wantCode: connect.CodePermissionDenied},
		{name: "capability reader query", ctx: ctxAs(testCapability("reader")), svc: svc, call: query, wantCode: okCode},
		{name: "capability reader tables", ctx: ctxAs(testCapability("reader")), svc: svc, call: listTables, wantCode: okCode},
		{name: "capability reader exec denied", ctx: ctxAs(testCapability("reader")), svc: svc, call: exec, wantCode: connect.CodePermissionDenied},
		{name: "capability reader delete denied", ctx: ctxAs(testCapability("reader")), svc: svc, call: deleteScratch, wantCode: connect.CodePermissionDenied},
		{name: "capability writer list denied", ctx: ctxAs(testCapability("writer")), svc: svc, call: listDB, wantCode: connect.CodePermissionDenied},
		{name: "capability writer query", ctx: ctxAs(testCapability("writer")), svc: svc, call: query, wantCode: okCode},
		{name: "capability writer exec", ctx: ctxAs(testCapability("writer")), svc: svc, call: exec, wantCode: okCode},
		{name: "capability writer delete denied", ctx: ctxAs(testCapability("writer")), svc: svc, call: deleteScratch, wantCode: connect.CodePermissionDenied},
		{name: "capability denied query", ctx: ctxAs(testCapability("other")), svc: svc, call: query, wantCode: connect.CodePermissionDenied},
		{name: "capability denied exec", ctx: ctxAs(testCapability("other")), svc: svc, call: exec, wantCode: connect.CodePermissionDenied},
		{name: "capability with admin role is not human", ctx: ctxAs(principal.Principal{Kind: principal.KindCapability, Workload: "reader", Role: principal.RoleAdmin}), svc: svc, call: listDB, wantCode: connect.CodePermissionDenied},
		{name: "nil authz human list allowed", ctx: adminCtx(), svc: admin, call: listDB, wantCode: okCode},
		{name: "nil authz human query denied", ctx: adminCtx(), svc: admin, call: query, wantCode: connect.CodePermissionDenied},
		{name: "nil authz human exec denied", ctx: adminCtx(), svc: admin, call: exec, wantCode: connect.CodePermissionDenied},
	}

	for _, tc := range checks {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			err := tc.call(tc.svc, tc.ctx)

			// Assert
			if tc.wantCode == okCode {
				if err != nil {
					t.Fatalf("error = %v, want nil", err)
				}
				return
			}
			if connect.CodeOf(err) != tc.wantCode {
				t.Fatalf("code = %v (err %v), want %v", connect.CodeOf(err), err, tc.wantCode)
			}
		})
	}

	// Act unknown database with allowed admin principal
	_, err := svc.Query(adminCtx(), connect.NewRequest(&v1.QueryRequest{Database: "missing", Sql: "SELECT 1"}))
	if connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("unknown database error = %v, want NotFound", err)
	}
}

func TestDeleteDatabaseProtectionAndIdempotency(t *testing.T) {
	// Arrange
	spec := testSpec()
	svc := newTestService(t, spec, matrixAuthorizer{})
	ctx := adminCtx()
	mustExec(t, svc, ctx, "main", `CREATE TABLE t(x)`, "")
	mustExec(t, svc, ctx, "scratch", `CREATE TABLE t(x)`, "")
	mainPath, ok := svc.databasePath("main")
	if !ok {
		t.Fatal("databasePath(main) failed")
	}
	scratchPath, _ := svc.databasePath("scratch")

	// Act: protected delete without force fails
	_, err := svc.DeleteDatabase(ctx, connect.NewRequest(&v1.DeleteDatabaseRequest{Name: "main"}))
	if connect.CodeOf(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), "deletion protection") {
		t.Fatalf("protected delete error = %v, want FailedPrecondition mentioning deletion protection", err)
	}
	if _, statErr := os.Stat(mainPath); statErr != nil {
		t.Fatalf("protected database file missing: %v", statErr)
	}
	if res := mustQuery(t, svc, ctx, "main", `SELECT count(*) FROM t`, "", 0); res.GetRowCount() != 1 {
		t.Fatalf("protected database no longer queryable")
	}

	// Act: force deletes despite protection
	if _, err := svc.DeleteDatabase(ctx, connect.NewRequest(&v1.DeleteDatabaseRequest{Name: "main", Force: true})); err != nil {
		t.Fatalf("forced delete error = %v", err)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if _, statErr := os.Stat(mainPath + suffix); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("main database sidecar %q still exists (stat err %v)", suffix, statErr)
		}
	}

	// Act: unprotected delete and repeat idempotent delete
	if _, err := svc.DeleteDatabase(ctx, connect.NewRequest(&v1.DeleteDatabaseRequest{Name: "scratch"})); err != nil {
		t.Fatalf("first unprotected delete error = %v", err)
	}
	if _, statErr := os.Stat(scratchPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("scratch database still exists (stat err %v)", statErr)
	}
	if _, err := svc.DeleteDatabase(ctx, connect.NewRequest(&v1.DeleteDatabaseRequest{Name: "scratch"})); err != nil {
		t.Fatalf("second unprotected delete error = %v, want idempotent success", err)
	}

	// Act: unknown database
	_, err = svc.DeleteDatabase(ctx, connect.NewRequest(&v1.DeleteDatabaseRequest{Name: "unknown"}))
	if connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("unknown delete error = %v, want NotFound", err)
	}
}

func TestSpecLifecycleLazyOpenAndMissingDatabase(t *testing.T) {
	// Arrange
	spec := &configspec.Spec{Databases: map[string]configspec.DatabaseSpec{
		"main": {Type: "sqlite"},
	}}
	svc := newTestService(t, spec, matrixAuthorizer{})
	ctx := adminCtx()

	// Act: new declared database appears lazily on spec update
	spec.Databases["added"] = configspec.DatabaseSpec{Type: "sqlite", Extensions: []string{"fts5"}}
	result := mustQuery(t, svc, ctx, "added", `SELECT 1 AS one`, "", 0)
	if result.GetRowCount() != 1 {
		t.Fatalf("added database query rows = %v", result.GetRowsJson())
	}
	addedPath, _ := svc.databasePath("added")
	if _, err := os.Stat(addedPath); err != nil {
		t.Fatalf("added database file missing after query: %v", err)
	}

	// Act: removed database is no longer listed or accessible but file remains
	mustExec(t, svc, ctx, "main", `CREATE TABLE keep(x)`, "")
	delete(spec.Databases, "main")
	list, err := svc.ListDatabases(ctx, connect.NewRequest(&v1.ListDatabasesRequest{}))
	if err != nil {
		t.Fatalf("ListDatabases() error = %v", err)
	}
	if len(list.Msg.GetDatabases()) != 1 || list.Msg.GetDatabases()[0].GetName() != "added" {
		t.Fatalf("databases after removal = %+v", list.Msg.GetDatabases())
	}
	_, err = svc.Query(ctx, connect.NewRequest(&v1.QueryRequest{Database: "main", Sql: "SELECT 1"}))
	if connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("removed database query error = %v, want NotFound", err)
	}
	_, err = svc.DeleteDatabase(ctx, connect.NewRequest(&v1.DeleteDatabaseRequest{Name: "main", Force: true}))
	if connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("removed database delete error = %v, want NotFound", err)
	}
	mainPath, _ := svc.databasePath("main")
	if _, statErr := os.Stat(mainPath); statErr != nil {
		t.Fatalf("removed database file should remain: %v", statErr)
	}

	// Act: nil spec declares no databases
	empty := newTestService(t, nil, matrixAuthorizer{})
	list, err = empty.ListDatabases(ctx, connect.NewRequest(&v1.ListDatabasesRequest{}))
	if err != nil || len(list.Msg.GetDatabases()) != 0 {
		t.Fatalf("nil spec ListDatabases = (%v, %v)", list, err)
	}
	_, err = empty.Query(ctx, connect.NewRequest(&v1.QueryRequest{Database: "main", Sql: "SELECT 1"}))
	if connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("nil spec query error = %v, want NotFound", err)
	}
}

func TestPersistenceAcrossRestartAndClose(t *testing.T) {
	// Arrange
	spec := testSpec()
	dataDir := t.TempDir()
	svc1, err := New(Options{DataDir: dataDir, Spec: func() *configspec.Spec { return spec }, Authz: matrixAuthorizer{}})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	ctx := adminCtx()
	mustExec(t, svc1, ctx, "main", `CREATE TABLE persisted(id INTEGER PRIMARY KEY, v TEXT)`, "")
	mustExec(t, svc1, ctx, "main", `INSERT INTO persisted(v) VALUES (?)`, `["saved"]`)

	// Act: close and reopen
	if err := svc1.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if err := svc1.Close(); err != nil {
		t.Fatalf("second Close() error = %v", err)
	}
	_, err = svc1.Query(ctx, connect.NewRequest(&v1.QueryRequest{Database: "main", Sql: "SELECT 1"}))
	if connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("Query after Close error = %v, want FailedPrecondition", err)
	}
	_, err = svc1.ListDatabases(ctx, connect.NewRequest(&v1.ListDatabasesRequest{}))
	if connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("ListDatabases after Close error = %v, want FailedPrecondition", err)
	}
	_, err = svc1.Exec(ctx, connect.NewRequest(&v1.ExecRequest{Database: "main", Sql: "CREATE TABLE x(y)"}))
	if connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("Exec after Close error = %v, want FailedPrecondition", err)
	}

	// Assert: persisted rows visible on a new service instance
	svc2, err := New(Options{DataDir: dataDir, Spec: func() *configspec.Spec { return spec }, Authz: matrixAuthorizer{}})
	if err != nil {
		t.Fatalf("reopen New() error = %v", err)
	}
	defer svc2.Close()
	result := mustQuery(t, svc2, ctx, "main", `SELECT v FROM persisted`, "", 0)
	if result.GetRowCount() != 1 || parseRow(t, result.GetRowsJson()[0])[0] != "saved" {
		t.Fatalf("reopened rows = %v", result.GetRowsJson())
	}
}

func TestConcurrentQueriesAndExecs(t *testing.T) {
	// Arrange
	spec := testSpec()
	spec.Databases["other"] = configspec.DatabaseSpec{Type: "sqlite"}
	svc := newTestService(t, spec, matrixAuthorizer{})
	ctx := adminCtx()
	mustExec(t, svc, ctx, "main", `CREATE TABLE items(id INTEGER PRIMARY KEY, v INTEGER)`, "")

	// Act: concurrent opens, writes, and reads
	const writers = 12
	const readers = 12
	var wg sync.WaitGroup
	errCh := make(chan error, writers+readers)
	for i := range writers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			_, err := svc.Exec(ctx, connect.NewRequest(&v1.ExecRequest{
				Database:   "main",
				Sql:        `INSERT INTO items(id, v) VALUES (?, ?)`,
				ParamsJson: fmt.Sprintf(`[%d, %d]`, id, id*10),
			}))
			if err != nil {
				errCh <- fmt.Errorf("exec %d: %w", id, err)
			}
		}(i)
	}
	for i := range readers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			_, err := svc.Query(ctx, connect.NewRequest(&v1.QueryRequest{Database: "main", Sql: `SELECT count(*) FROM items`}))
			if err != nil {
				errCh <- fmt.Errorf("query main %d: %w", id, err)
			}
			_, err = svc.Query(ctx, connect.NewRequest(&v1.QueryRequest{Database: "other", Sql: `SELECT ?`, ParamsJson: fmt.Sprintf(`[%d]`, id)}))
			if err != nil {
				errCh <- fmt.Errorf("query other %d: %w", id, err)
			}
		}(i)
	}
	wg.Wait()
	close(errCh)

	// Assert
	for err := range errCh {
		t.Error(err)
	}
	count := mustQuery(t, svc, ctx, "main", `SELECT count(*) FROM items`, "", 0)
	if got := parseRow(t, count.GetRowsJson()[0])[0].(json.Number).String(); got != "12" {
		t.Fatalf("items count = %s, want 12", got)
	}
}

type headerRoundTripper struct {
	base  http.RoundTripper
	key   string
	value string
}

func (h *headerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Header.Set(h.key, h.value)
	return h.base.RoundTrip(clone)
}

func TestConnectHandlerIntegration(t *testing.T) {
	// Arrange
	svc := newTestService(t, testSpec(), matrixAuthorizer{})
	mux := http.NewServeMux()
	path, handler := motherbasev1connect.NewSQLiteServiceHandler(svc)
	mux.Handle(path, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		if r.Header.Get("X-Test-Principal") == "admin" {
			ctx = principal.WithContext(ctx, testAdmin())
		}
		handler.ServeHTTP(w, r.WithContext(ctx))
	}))
	server := httptest.NewServer(mux)
	defer server.Close()

	authedClient := motherbasev1connect.NewSQLiteServiceClient(&http.Client{
		Transport: &headerRoundTripper{base: http.DefaultTransport, key: "X-Test-Principal", value: "admin"},
	}, server.URL)

	// Act: authorized Exec/Query through generated Connect client
	execResp, err := authedClient.Exec(context.Background(), connect.NewRequest(&v1.ExecRequest{
		Database: "main",
		Sql:      `CREATE TABLE remote(x INTEGER)`,
	}))
	if err != nil || execResp.Msg == nil {
		t.Fatalf("remote Exec error = %v", err)
	}
	if _, err := authedClient.Exec(context.Background(), connect.NewRequest(&v1.ExecRequest{
		Database:   "main",
		Sql:        `INSERT INTO remote(x) VALUES (?)`,
		ParamsJson: `[7]`,
	})); err != nil {
		t.Fatalf("remote INSERT error = %v", err)
	}
	queryResp, err := authedClient.Query(context.Background(), connect.NewRequest(&v1.QueryRequest{
		Database: "main",
		Sql:      `SELECT x FROM remote`,
	}))
	if err != nil {
		t.Fatalf("remote Query error = %v", err)
	}
	if !bytes.Equal([]byte(queryResp.Msg.GetResult().GetRowsJson()[0]), []byte(`[7]`)) {
		t.Fatalf("remote rows = %v", queryResp.Msg.GetResult().GetRowsJson())
	}

	// Act: unauthenticated request through generated Connect client
	anonClient := motherbasev1connect.NewSQLiteServiceClient(server.Client(), server.URL)
	_, err = anonClient.Query(context.Background(), connect.NewRequest(&v1.QueryRequest{Database: "main", Sql: "SELECT 1"}))
	if connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Fatalf("anonymous remote Query error = %v, want Unauthenticated", err)
	}
}
