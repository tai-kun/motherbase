package store

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// LogEntry is a single persisted structured log record. Timestamp is an
// RFC3339Nano UTC string.
type LogEntry struct {
	ID        int64
	Timestamp string
	Level     string
	Source    string
	Workload  string
	Message   string
	AttrsJSON string
}

// LogFilter filters log queries. AfterID and BeforeID are exclusive bounds.
type LogFilter struct {
	AfterID  int64
	BeforeID int64
	Limit    int
	Workload string
	Level    string
	Query    string
	// FromOldest disables the newest-first default when AfterID and BeforeID
	// are both zero, returning the oldest matching entries first.
	FromOldest bool
}

const (
	defaultLogLimit    = 200
	maxLogLimit        = 1000
	maxLogMessageBytes = 64 << 10
)

// AppendLog inserts a log entry and returns it with its assigned ID. Invalid or
// empty timestamps are normalized to the current UTC RFC3339Nano time, unknown
// levels default to INFO, messages are truncated rune-safely to 64 KiB, and an
// empty attrs JSON defaults to "{}".
//
//nolint:gocritic // public API accepts LogEntry by value
func (s *Store) AppendLog(ctx context.Context, entry LogEntry) (LogEntry, error) {
	entry.Timestamp = normalizeLogTimestamp(entry.Timestamp, time.Now())
	entry.Level = normalizeLogLevel(entry.Level)
	entry.Message = truncateLogMessage(entry.Message)
	if entry.AttrsJSON == "" {
		entry.AttrsJSON = "{}"
	}
	result, err := s.db.ExecContext(ctx, `
		INSERT INTO logs (timestamp, level, source, workload, message, attrs_json)
		VALUES (?, ?, ?, ?, ?, ?)`,
		entry.Timestamp, entry.Level, entry.Source, entry.Workload, entry.Message, entry.AttrsJSON,
	)
	if err != nil {
		return LogEntry{}, mapError(err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		return LogEntry{}, fmt.Errorf("store: log id: %w", err)
	}
	entry.ID = id
	return entry, nil
}

func normalizeLogTimestamp(raw string, now time.Time) string {
	if raw != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, raw); err == nil {
			return parsed.UTC().Format(time.RFC3339Nano)
		}
	}
	return now.UTC().Format(time.RFC3339Nano)
}

func normalizeLogLevel(level string) string {
	normalized := strings.ToUpper(strings.TrimSpace(level))
	switch normalized {
	case "DEBUG", "INFO", "WARN", "ERROR", "FATAL":
		return normalized
	default:
		return "INFO"
	}
}

func truncateLogMessage(message string) string {
	if len(message) <= maxLogMessageBytes {
		return message
	}
	cut := 0
	for i := 0; i < len(message); {
		if i >= maxLogMessageBytes {
			break
		}
		_, size := utf8.DecodeRuneInString(message[i:])
		if size <= 0 {
			break
		}
		if i+size > maxLogMessageBytes {
			break
		}
		i += size
		cut = i
	}
	return message[:cut]
}

// QueryLogs returns matching log entries ordered ascending by ID. When both
// AfterID and BeforeID are zero, the newest matching entries up to the limit
// are returned, still in ascending order. With only BeforeID set, the newest
// matching entries before BeforeID are returned, still in ascending order.
// Limit defaults to 200 and is capped at 1000.
//
//nolint:gocritic // public API accepts LogFilter by value
func (s *Store) QueryLogs(ctx context.Context, filter LogFilter) ([]LogEntry, error) {
	entries, _, err := s.queryLogs(ctx, &filter, filter.Limit, false)
	return entries, err
}

// QueryLogsPage returns a page of matching log entries ordered ascending by
// ID plus whether more matching entries exist beyond the page. A non-positive
// limit falls back to filter.Limit or the default limit.
//
//nolint:gocritic // public API accepts LogFilter by value
func (s *Store) QueryLogsPage(ctx context.Context, filter LogFilter, limit int) ([]LogEntry, bool, error) {
	if limit <= 0 {
		limit = filter.Limit
	}
	return s.queryLogs(ctx, &filter, limit, true)
}

func (s *Store) queryLogs(ctx context.Context, filter *LogFilter, limit int, probe bool) ([]LogEntry, bool, error) {
	limit = normalizeLogLimit(limit)

	conditions := make([]string, 0, 5)
	args := make([]any, 0, 6)
	if filter.AfterID > 0 {
		conditions = append(conditions, "id > ?")
		args = append(args, filter.AfterID)
	}
	if filter.BeforeID > 0 {
		conditions = append(conditions, "id < ?")
		args = append(args, filter.BeforeID)
	}
	if filter.Workload != "" {
		conditions = append(conditions, "workload = ?")
		args = append(args, filter.Workload)
	}
	if level := strings.ToUpper(strings.TrimSpace(filter.Level)); level != "" {
		conditions = append(conditions, "level = ?")
		args = append(args, level)
	}
	if filter.Query != "" {
		conditions = append(conditions, `message LIKE ? ESCAPE '\'`)
		args = append(args, "%"+escapeLike(filter.Query)+"%")
	}
	where := ""
	if len(conditions) > 0 {
		where = " WHERE " + strings.Join(conditions, " AND ")
	}

	descending := filter.AfterID == 0 && !filter.FromOldest
	query := `SELECT id, timestamp, level, source, workload, message, attrs_json FROM logs` + where
	if descending {
		query += ` ORDER BY id DESC LIMIT ?`
	} else {
		query += ` ORDER BY id ASC LIMIT ?`
	}
	fetchLimit := limit
	if probe {
		fetchLimit = limit + 1
	}
	args = append(args, fetchLimit)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, false, mapError(err)
	}
	defer func() { _ = rows.Close() }()
	entries := make([]LogEntry, 0, fetchLimit)
	for rows.Next() {
		var entry LogEntry
		if err := rows.Scan(&entry.ID, &entry.Timestamp, &entry.Level, &entry.Source, &entry.Workload, &entry.Message, &entry.AttrsJSON); err != nil {
			return nil, false, mapError(err)
		}
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, false, mapError(err)
	}
	hasMore := false
	if probe && len(entries) > limit {
		hasMore = true
		entries = entries[:limit]
	}
	if descending {
		reverseLogEntries(entries)
	}
	return entries, hasMore, nil
}

func normalizeLogLimit(limit int) int {
	if limit <= 0 {
		return defaultLogLimit
	}
	if limit > maxLogLimit {
		return maxLogLimit
	}
	return limit
}

// PruneLogs deletes log entries with timestamps older than cutoff and, when
// maxRows is positive, keeps only the newest maxRows entries. A zero cutoff
// skips the timestamp deletion; maxRows zero skips the row cap.
func (s *Store) PruneLogs(ctx context.Context, cutoff time.Time, maxRows int64) error {
	if maxRows < 0 {
		return fmt.Errorf("%w: maxRows must be non-negative", ErrInvalid)
	}
	if cutoff.IsZero() && maxRows == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return mapError(err)
	}
	defer func() { _ = tx.Rollback() }()
	if !cutoff.IsZero() {
		if _, err := tx.ExecContext(ctx, `DELETE FROM logs WHERE julianday(timestamp) < julianday(?)`, cutoff.UTC().Format(time.RFC3339Nano)); err != nil {
			return mapError(err)
		}
	}
	if maxRows > 0 {
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM logs WHERE id NOT IN (
				SELECT id FROM logs ORDER BY id DESC LIMIT ?
			)`, maxRows); err != nil {
			return mapError(err)
		}
	}
	if err := tx.Commit(); err != nil {
		return mapError(err)
	}
	return nil
}

func escapeLike(value string) string {
	value = strings.ReplaceAll(value, `\`, `\\`)
	value = strings.ReplaceAll(value, `%`, `\%`)
	value = strings.ReplaceAll(value, `_`, `\_`)
	return value
}

func reverseLogEntries(entries []LogEntry) {
	for i, j := 0, len(entries)-1; i < j; i, j = i+1, j-1 {
		entries[i], entries[j] = entries[j], entries[i]
	}
}
