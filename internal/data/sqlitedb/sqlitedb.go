// Package sqlitedb provides shared SQLite databases with authorization,
// read-only query execution, and FTS5/sqlite-vec support.
package sqlitedb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	"github.com/ncruces/go-sqlite3"
	"github.com/ncruces/go-sqlite3/driver"
	"github.com/ncruces/go-sqlite3/ext/fts5"

	v1 "github.com/tai-kun/motherbase/gen/go/motherbase/v1"
	"github.com/tai-kun/motherbase/gen/go/motherbase/v1/motherbasev1connect"
	"github.com/tai-kun/motherbase/internal/configspec"
	"github.com/tai-kun/motherbase/internal/principal"
)

var _ motherbasev1connect.SQLiteServiceHandler = (*Service)(nil)

const (
	defaultQueryTimeout    = 5 * time.Second
	defaultExecTimeout     = 30 * time.Second
	defaultMaxResultBytes  = int64(8 << 20)
	defaultMaxRowBytes     = int64(1 << 20)
	defaultPoolIdleTimeout = 5 * time.Minute
	maxSQLTextBytes        = 256 << 10
	maxParamsJSONBytes     = 8 << 20
	maxParamsCount         = 1000
	maxQueryColumns        = 1000
	maxSQLiteLength        = 2 << 20
	maxSQLiteSQLLength     = 1 << 20
	maxSQLiteColumn        = 1000
	maxSQLiteExprDepth     = 200
)

// Options configures a SQLite Service.
type Options struct {
	DataDir         string
	Spec            func() *configspec.Spec
	Authz           principal.Authorizer
	Logger          *slog.Logger
	QueryTimeout    time.Duration
	ExecTimeout     time.Duration
	MaxResultBytes  int64
	MaxRowBytes     int64
	PoolIdleTimeout time.Duration
}

// Service manages declared SQLite databases for concurrent callers.
type Service struct {
	dbDir           string
	specFn          func() *configspec.Spec
	authz           principal.Authorizer
	logger          *slog.Logger
	mu              sync.Mutex
	pools           map[string]*dbPools
	openLocks       map[string]*sync.Mutex
	dbLocks         map[string]*sync.RWMutex
	closed          bool
	queryTimeout    time.Duration
	execTimeout     time.Duration
	maxResultBytes  int64
	maxRowBytes     int64
	poolIdleTimeout time.Duration
}

type dbPools struct {
	rw       *sql.DB
	ro       *sql.DB
	lastUsed time.Time
}

// New validates Options, creates the databases directory, and returns a Service.
func New(opts Options) (*Service, error) { //nolint:gocritic // Public API takes Options by value.
	if strings.TrimSpace(opts.DataDir) == "" {
		return nil, errors.New("sqlitedb: data dir is required")
	}
	absDir, err := filepath.Abs(opts.DataDir)
	if err != nil {
		return nil, fmt.Errorf("sqlitedb: resolve data dir: %w", err)
	}
	dbDir := filepath.Join(absDir, "databases")
	if err := os.MkdirAll(dbDir, 0o750); err != nil {
		return nil, fmt.Errorf("sqlitedb: create databases directory: %w", err)
	}
	specFn := opts.Spec
	if specFn == nil {
		specFn = func() *configspec.Spec { return &configspec.Spec{} }
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	queryTimeout := opts.QueryTimeout
	if queryTimeout <= 0 {
		queryTimeout = defaultQueryTimeout
	}
	execTimeout := opts.ExecTimeout
	if execTimeout <= 0 {
		execTimeout = defaultExecTimeout
	}
	maxResultBytes := opts.MaxResultBytes
	if maxResultBytes <= 0 {
		maxResultBytes = defaultMaxResultBytes
	}
	maxRowBytes := opts.MaxRowBytes
	if maxRowBytes <= 0 {
		maxRowBytes = defaultMaxRowBytes
	}
	poolIdleTimeout := opts.PoolIdleTimeout
	if poolIdleTimeout <= 0 {
		poolIdleTimeout = defaultPoolIdleTimeout
	}
	return &Service{
		dbDir:           dbDir,
		specFn:          specFn,
		authz:           opts.Authz,
		logger:          logger,
		pools:           make(map[string]*dbPools),
		openLocks:       make(map[string]*sync.Mutex),
		dbLocks:         make(map[string]*sync.RWMutex),
		queryTimeout:    queryTimeout,
		execTimeout:     execTimeout,
		maxResultBytes:  maxResultBytes,
		maxRowBytes:     maxRowBytes,
		poolIdleTimeout: poolIdleTimeout,
	}, nil
}

func (s *Service) currentSpec() *configspec.Spec {
	spec := s.specFn()
	if spec == nil {
		return &configspec.Spec{}
	}
	return spec
}

func (s *Service) databaseSpec(name string) (configspec.DatabaseSpec, bool) {
	if !safeResourceName(name) {
		return configspec.DatabaseSpec{}, false
	}
	spec := s.currentSpec()
	if spec.Databases == nil {
		return configspec.DatabaseSpec{}, false
	}
	db, ok := spec.Databases[name]
	return db, ok
}

func (s *Service) databasePath(name string) (string, bool) {
	if !safeResourceName(name) {
		return "", false
	}
	path := filepath.Join(s.dbDir, name+".db")
	if filepath.Dir(path) != s.dbDir {
		return "", false
	}
	return path, true
}

func safeResourceName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	if strings.ContainsAny(name, "/\\\x00") || strings.Contains(name, "..") {
		return false
	}
	return true
}

func (s *Service) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

func closePools(list []*dbPools) error {
	var errs []error
	for _, pools := range list {
		if pools == nil {
			continue
		}
		if pools.ro != nil {
			if err := pools.ro.Close(); err != nil {
				errs = append(errs, err)
			}
		}
		if pools.rw != nil {
			if err := pools.rw.Close(); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// Close closes every open database pool. It is safe to call more than once.
func (s *Service) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	list := make([]*dbPools, 0, len(s.pools))
	for name, pools := range s.pools {
		list = append(list, pools)
		delete(s.pools, name)
	}
	s.mu.Unlock()
	return closePools(list)
}

// EvictRemovedDatabases closes cached pools for databases that are not in the
// declared set. A nil declared set uses the current spec.
func (s *Service) EvictRemovedDatabases(declared map[string]bool) error {
	if declared == nil {
		declared = make(map[string]bool)
		spec := s.currentSpec()
		for name := range spec.Databases {
			declared[name] = true
		}
	}
	var names []string
	s.mu.Lock()
	if !s.closed {
		for name := range s.pools {
			if !declared[name] {
				names = append(names, name)
			}
		}
	}
	s.mu.Unlock()
	var errs []error
	for _, name := range names {
		lock := s.dbLockFor(name)
		lock.Lock()
		s.mu.Lock()
		var pools *dbPools
		if !s.closed && !declared[name] {
			pools = s.pools[name]
			delete(s.pools, name)
		}
		s.mu.Unlock()
		if pools != nil {
			if err := closePools([]*dbPools{pools}); err != nil {
				errs = append(errs, err)
			}
		}
		lock.Unlock()
	}
	return errors.Join(errs...)
}

func (s *Service) dbLockFor(name string) *sync.RWMutex {
	s.mu.Lock()
	lock := s.dbLocks[name]
	if lock == nil {
		lock = &sync.RWMutex{}
		s.dbLocks[name] = lock
	}
	s.mu.Unlock()
	return lock
}

func (s *Service) openLockFor(name string) *sync.Mutex {
	s.mu.Lock()
	lock := s.openLocks[name]
	if lock == nil {
		lock = &sync.Mutex{}
		s.openLocks[name] = lock
	}
	s.mu.Unlock()
	return lock
}

func (s *Service) lookupPools(name string) (stale []*dbPools, found *dbPools, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, nil, closedError()
	}
	now := time.Now()
	for poolName, pools := range s.pools {
		if now.Sub(pools.lastUsed) > s.poolIdleTimeout {
			delete(s.pools, poolName)
			stale = append(stale, pools)
		}
	}
	if pools, ok := s.pools[name]; ok {
		pools.lastUsed = now
		return stale, pools, nil
	}
	return stale, nil, nil
}

func (s *Service) getPools(ctx context.Context, name string) (*dbPools, error) {
	stale, pools, err := s.lookupPools(name)
	_ = closePools(stale)
	if err != nil {
		return nil, err
	}
	if pools != nil {
		return pools, nil
	}
	openLock := s.openLockFor(name)
	openLock.Lock()
	defer openLock.Unlock()
	stale, pools, err = s.lookupPools(name)
	_ = closePools(stale)
	if err != nil {
		return nil, err
	}
	if pools != nil {
		return pools, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, s.sqlErrorCtx(ctx, err)
	}
	pools, err = s.openPools(ctx, name)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = closePools([]*dbPools{pools})
		return nil, closedError()
	}
	if existing, ok := s.pools[name]; ok {
		s.mu.Unlock()
		_ = closePools([]*dbPools{pools})
		return existing, nil
	}
	pools.lastUsed = time.Now()
	s.pools[name] = pools
	s.mu.Unlock()
	return pools, nil
}

func (s *Service) openPools(ctx context.Context, name string) (*dbPools, error) {
	path, ok := s.databasePath(name)
	if !ok {
		return nil, notFoundError(name)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o640) //nolint:gosec // path is confined to the service database directory
	if err != nil {
		return nil, internalError(fmt.Errorf("create database file: %w", err))
	}
	if err := file.Close(); err != nil {
		return nil, internalError(fmt.Errorf("close database file: %w", err))
	}
	if err := os.Chmod(path, 0o640); err != nil { //nolint:gosec // Managed database files use group-readable 0640 permissions.
		return nil, internalError(fmt.Errorf("set database file permissions: %w", err))
	}

	rw, err := openRW(ctx, path)
	if err != nil {
		return nil, internalError(fmt.Errorf("open read-write pool: %w", err))
	}
	ro, err := openRO(ctx, path)
	if err != nil {
		_ = rw.Close()
		return nil, internalError(fmt.Errorf("open read-only pool: %w", err))
	}
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		sidecar := path + suffix
		if err := os.Chmod(sidecar, 0o640); err != nil && !errors.Is(err, os.ErrNotExist) { //nolint:gosec // Managed database sidecars use group-readable 0640 permissions.
			_ = ro.Close()
			_ = rw.Close()
			return nil, internalError(fmt.Errorf("set database permissions: %w", err))
		}
	}
	s.logger.Debug("opened sqlite database", "database", name)
	return &dbPools{rw: rw, ro: ro, lastUsed: time.Now()}, nil
}

func sqliteFileDSN(path string, readonly bool) string {
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(path)}
	q := u.Query()
	q.Add("_pragma", "busy_timeout(10000)")
	if readonly {
		q.Set("mode", "ro")
		q.Add("_pragma", "query_only(1)")
	} else {
		q.Set("_txlock", "immediate")
		q.Add("_pragma", "journal_mode(WAL)")
		q.Add("_pragma", "foreign_keys(1)")
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func openRW(ctx context.Context, path string) (*sql.DB, error) {
	db, err := driver.Open(sqliteFileDSN(path, false), connInitializer())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

func openRO(ctx context.Context, path string) (*sql.DB, error) {
	db, err := driver.Open(sqliteFileDSN(path, true), connInitializer())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(4)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

func connInitializer() func(*sqlite3.Conn) error {
	return func(conn *sqlite3.Conn) error {
		if err := fts5.Register(conn); err != nil {
			return err
		}
		conn.Limit(sqlite3.LIMIT_LENGTH, maxSQLiteLength)
		conn.Limit(sqlite3.LIMIT_SQL_LENGTH, maxSQLiteSQLLength)
		conn.Limit(sqlite3.LIMIT_COLUMN, maxSQLiteColumn)
		conn.Limit(sqlite3.LIMIT_EXPR_DEPTH, maxSQLiteExprDepth)
		conn.Limit(sqlite3.LIMIT_VARIABLE_NUMBER, maxParamsCount)
		return nil
	}
}

func rawConn(dc any) (*sqlite3.Conn, error) {
	provider, ok := dc.(interface{ Raw() *sqlite3.Conn })
	if !ok {
		return nil, errors.New("sqlitedb: unexpected driver connection")
	}
	raw := provider.Raw()
	if raw == nil {
		return nil, errors.New("sqlitedb: unexpected driver connection")
	}
	return raw, nil
}

func setConnInterrupt(conn *sql.Conn, ctx context.Context) (func(), error) {
	var old context.Context
	if err := conn.Raw(func(dc any) error {
		raw, err := rawConn(dc)
		if err != nil {
			return err
		}
		old = raw.SetInterrupt(ctx)
		return nil
	}); err != nil {
		return nil, err
	}
	if old == nil {
		old = context.Background()
	}
	reset := func() {
		_ = conn.Raw(func(dc any) error {
			raw, err := rawConn(dc)
			if err != nil {
				return err
			}
			raw.SetInterrupt(old)
			return nil
		})
	}
	return reset, nil
}

func ensureAuthorizer(conn *sql.Conn) (*pragmaGuard, func(), error) {
	guard := &pragmaGuard{}
	if err := conn.Raw(func(dc any) error {
		raw, err := rawConn(dc)
		if err != nil {
			return err
		}
		return raw.SetAuthorizer(authorizer(guard))
	}); err != nil {
		return nil, nil, err
	}
	reset := func() {
		guard.clear()
		_ = conn.Raw(func(dc any) error {
			raw, err := rawConn(dc)
			if err != nil {
				return err
			}
			return raw.SetAuthorizer(nil)
		})
	}
	return guard, reset, nil
}

func (s *Service) sqlErrorCtx(ctx context.Context, err error) error {
	if ctx != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			if errors.Is(ctxErr, context.DeadlineExceeded) {
				return connect.NewError(connect.CodeDeadlineExceeded, ctxErr)
			}
			if errors.Is(ctxErr, context.Canceled) {
				return connect.NewError(connect.CodeCanceled, ctxErr)
			}
		}
	}
	return sqlError(err)
}

// ListDatabases returns metadata for every database declared in the spec.
func (s *Service) ListDatabases(ctx context.Context, _ *connect.Request[v1.ListDatabasesRequest]) (*connect.Response[v1.ListDatabasesResponse], error) {
	if err := requireHuman(ctx); err != nil {
		return nil, err
	}
	if s.isClosed() {
		return nil, closedError()
	}
	spec := s.currentSpec()
	names := make([]string, 0, len(spec.Databases))
	for name := range spec.Databases {
		names = append(names, name)
	}
	sort.Strings(names)

	databases := make([]*v1.DatabaseInfo, 0, len(names))
	for _, name := range names {
		dbSpec := spec.Databases[name]
		path, ok := s.databasePath(name)
		if !ok {
			continue
		}
		info := &v1.DatabaseInfo{
			Name:               name,
			Path:               path,
			Extensions:         append([]string(nil), dbSpec.Extensions...),
			DeletionProtection: dbSpec.DeletionProtection,
			Pitr:               dbSpec.PITR,
		}
		stat, err := os.Stat(path)
		if err == nil {
			info.SizeBytes = stat.Size()
			info.UpdatedAt = stat.ModTime().UTC().Format(time.RFC3339)
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, internalError(fmt.Errorf("stat database: %w", err))
		}
		databases = append(databases, info)
	}
	return connect.NewResponse(&v1.ListDatabasesResponse{Databases: databases}), nil
}

// ListTables lists user tables and views in a declared database.
func (s *Service) ListTables(ctx context.Context, req *connect.Request[v1.ListTablesRequest]) (*connect.Response[v1.ListTablesResponse], error) {
	name := req.Msg.GetDatabase()
	if err := s.authorize(ctx, principal.ResourceSQLite(name), principal.ActionRead); err != nil {
		return nil, err
	}
	if _, ok := s.databaseSpec(name); !ok {
		return nil, notFoundError(name)
	}
	dbLock := s.dbLockFor(name)
	dbLock.RLock()
	defer dbLock.RUnlock()
	pools, err := s.getPools(ctx, name)
	if err != nil {
		return nil, err
	}
	queryCtx, cancel := context.WithTimeout(ctx, s.queryTimeout)
	defer cancel()
	conn, err := pools.ro.Conn(queryCtx)
	if err != nil {
		return nil, s.sqlErrorCtx(queryCtx, err)
	}
	defer func() { _ = conn.Close() }()
	_, resetAuth, err := ensureAuthorizer(conn)
	if err != nil {
		return nil, s.sqlErrorCtx(queryCtx, err)
	}
	defer resetAuth()
	resetInterrupt, err := setConnInterrupt(conn, queryCtx)
	if err != nil {
		return nil, s.sqlErrorCtx(queryCtx, err)
	}
	defer resetInterrupt()
	rows, err := conn.QueryContext(queryCtx, `SELECT name, type, COALESCE(sql, '') FROM sqlite_schema WHERE type IN ('table','view') AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		return nil, s.sqlErrorCtx(queryCtx, err)
	}
	defer func() { _ = rows.Close() }()

	tables := make([]*v1.TableInfo, 0)
	for rows.Next() {
		var name, typ, sqlText string
		if err := rows.Scan(&name, &typ, &sqlText); err != nil {
			return nil, s.sqlErrorCtx(queryCtx, err)
		}
		tables = append(tables, &v1.TableInfo{Name: name, Type: typ, Sql: sqlText})
	}
	if err := rows.Err(); err != nil {
		return nil, s.sqlErrorCtx(queryCtx, err)
	}
	return connect.NewResponse(&v1.ListTablesResponse{Tables: tables}), nil
}

// Query executes a single read-only SQL statement against a declared database.
func (s *Service) Query(ctx context.Context, req *connect.Request[v1.QueryRequest]) (*connect.Response[v1.QueryResponse], error) {
	database := req.Msg.GetDatabase()
	if err := s.authorize(ctx, principal.ResourceSQLite(database), principal.ActionRead); err != nil {
		return nil, err
	}
	if _, ok := s.databaseSpec(database); !ok {
		return nil, notFoundError(database)
	}
	sqlText := req.Msg.GetSql()
	if strings.TrimSpace(sqlText) == "" {
		return nil, invalidArgumentError(errors.New("sql is required"))
	}
	if len(sqlText) > maxSQLTextBytes {
		return nil, invalidArgumentError(fmt.Errorf("sql exceeds %d bytes", maxSQLTextBytes))
	}
	args, err := decodeParams(req.Msg.GetParamsJson())
	if err != nil {
		return nil, invalidArgumentError(err)
	}
	maxRows := int(req.Msg.GetMaxRows())
	if maxRows < 0 {
		return nil, invalidArgumentError(errors.New("max_rows must not be negative"))
	}
	if maxRows == 0 {
		maxRows = 500
	}
	if maxRows > 1000 {
		maxRows = 1000
	}
	dbLock := s.dbLockFor(database)
	dbLock.RLock()
	defer dbLock.RUnlock()

	pools, err := s.getPools(ctx, database)
	if err != nil {
		return nil, err
	}
	queryCtx, cancel := context.WithTimeout(ctx, s.queryTimeout)
	defer cancel()
	conn, err := pools.ro.Conn(queryCtx)
	if err != nil {
		return nil, s.sqlErrorCtx(queryCtx, err)
	}
	defer func() { _ = conn.Close() }()
	guard, resetAuth, err := ensureAuthorizer(conn)
	if err != nil {
		return nil, s.sqlErrorCtx(queryCtx, err)
	}
	defer resetAuth()
	resetInterrupt, err := setConnInterrupt(conn, queryCtx)
	if err != nil {
		return nil, s.sqlErrorCtx(queryCtx, err)
	}
	defer resetInterrupt()
	if err := validateStatement(conn, sqlText, guard); err != nil {
		return nil, s.sqlErrorCtx(queryCtx, err)
	}
	rows, err := conn.QueryContext(queryCtx, sqlText, args...)
	if err != nil {
		return nil, s.sqlErrorCtx(queryCtx, err)
	}
	defer func() { _ = rows.Close() }()

	columns, err := rows.Columns()
	if err != nil {
		return nil, s.sqlErrorCtx(queryCtx, err)
	}
	if len(columns) > maxQueryColumns {
		return nil, invalidArgumentError(fmt.Errorf("query has %d columns; maximum is %d", len(columns), maxQueryColumns))
	}
	result := &v1.QueryResult{Columns: columns, RowsJson: make([]string, 0)}
	var totalBytes int64
	for rows.Next() {
		if len(result.RowsJson) >= maxRows {
			result.Truncated = true
			break
		}
		values := make([]any, len(columns))
		dest := make([]any, len(columns))
		for i := range values {
			dest[i] = &values[i]
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, s.sqlErrorCtx(queryCtx, err)
		}
		rowJSON, err := marshalRowBounded(values, s.maxRowBytes)
		if err != nil {
			if errors.Is(err, errRowTooLarge) {
				result.Truncated = true
				break
			}
			return nil, internalError(fmt.Errorf("encode row: %w", err))
		}
		if s.maxResultBytes > 0 && totalBytes+int64(len(rowJSON)) > s.maxResultBytes {
			result.Truncated = true
			break
		}
		totalBytes += int64(len(rowJSON))
		result.RowsJson = append(result.RowsJson, string(rowJSON))
	}
	if err := rows.Err(); err != nil {
		return nil, s.sqlErrorCtx(queryCtx, err)
	}
	if err := rows.Close(); err != nil {
		return nil, s.sqlErrorCtx(queryCtx, err)
	}
	result.RowCount = int32(len(result.RowsJson)) //nolint:gosec // row count is capped at 1000.
	return connect.NewResponse(&v1.QueryResponse{Result: result}), nil
}

// Exec executes a single SQL statement against the read-write pool. VACUUM,
// REINDEX, and ANALYZE are denied, as are transaction control statements.
func (s *Service) Exec(ctx context.Context, req *connect.Request[v1.ExecRequest]) (*connect.Response[v1.ExecResponse], error) {
	database := req.Msg.GetDatabase()
	if err := s.authorize(ctx, principal.ResourceSQLite(database), principal.ActionWrite); err != nil {
		return nil, err
	}
	if _, ok := s.databaseSpec(database); !ok {
		return nil, notFoundError(database)
	}
	sqlText := req.Msg.GetSql()
	if strings.TrimSpace(sqlText) == "" {
		return nil, invalidArgumentError(errors.New("sql is required"))
	}
	if len(sqlText) > maxSQLTextBytes {
		return nil, invalidArgumentError(fmt.Errorf("sql exceeds %d bytes", maxSQLTextBytes))
	}
	args, err := decodeParams(req.Msg.GetParamsJson())
	if err != nil {
		return nil, invalidArgumentError(err)
	}
	dbLock := s.dbLockFor(database)
	dbLock.RLock()
	defer dbLock.RUnlock()

	pools, err := s.getPools(ctx, database)
	if err != nil {
		return nil, err
	}
	execCtx, cancel := context.WithTimeout(ctx, s.execTimeout)
	defer cancel()
	conn, err := pools.rw.Conn(execCtx)
	if err != nil {
		return nil, s.sqlErrorCtx(execCtx, err)
	}
	defer func() { _ = conn.Close() }()
	guard, resetAuth, err := ensureAuthorizer(conn)
	if err != nil {
		return nil, s.sqlErrorCtx(execCtx, err)
	}
	defer resetAuth()
	resetInterrupt, err := setConnInterrupt(conn, execCtx)
	if err != nil {
		return nil, s.sqlErrorCtx(execCtx, err)
	}
	defer resetInterrupt()
	if err := validateStatement(conn, sqlText, guard); err != nil {
		return nil, s.sqlErrorCtx(execCtx, err)
	}
	result, err := conn.ExecContext(execCtx, sqlText, args...)
	if err != nil {
		return nil, s.sqlErrorCtx(execCtx, err)
	}
	resp := &v1.ExecResponse{}
	if affected, err := result.RowsAffected(); err == nil {
		resp.RowsAffected = affected
	}
	if id, err := result.LastInsertId(); err == nil {
		resp.LastInsertId = id
	}
	return connect.NewResponse(resp), nil
}

// DeleteDatabase removes a declared database file and its sidecars.
func (s *Service) DeleteDatabase(ctx context.Context, req *connect.Request[v1.DeleteDatabaseRequest]) (*connect.Response[v1.DeleteDatabaseResponse], error) {
	if err := requireAdminHuman(ctx); err != nil {
		return nil, err
	}
	name := req.Msg.GetName()
	dbSpec, ok := s.databaseSpec(name)
	if !ok {
		return nil, notFoundError(name)
	}
	if dbSpec.DeletionProtection && !req.Msg.GetForce() {
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("sqlitedb: database %q has deletion protection enabled; use force to delete", name))
	}
	path, ok := s.databasePath(name)
	if !ok {
		return nil, notFoundError(name)
	}
	dbLock := s.dbLockFor(name)
	dbLock.Lock()
	defer dbLock.Unlock()

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, closedError()
	}
	pools := s.pools[name]
	delete(s.pools, name)
	s.mu.Unlock()
	closeErr := closePools([]*dbPools{pools})
	var removeErr error
	for _, file := range []string{path, path + "-wal", path + "-shm", path + "-journal"} {
		if err := os.Remove(file); err != nil && !errors.Is(err, os.ErrNotExist) {
			removeErr = errors.Join(removeErr, err)
		}
	}

	if err := errors.Join(closeErr, removeErr); err != nil {
		return nil, internalError(fmt.Errorf("delete database %q: %w", name, err))
	}
	return connect.NewResponse(&v1.DeleteDatabaseResponse{}), nil
}
