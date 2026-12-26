package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func openLogsTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "logs.db"))
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestAppendLogNormalizesTimestampLevelAndMessage(t *testing.T) {
	// Arrange
	ctx := context.Background()
	st := openLogsTestStore(t)
	before := time.Now().UTC().Add(-time.Second)

	// Act: invalid timestamp falls back to current UTC time; unknown level becomes INFO.
	invalid, err := st.AppendLog(ctx, LogEntry{Timestamp: "not-a-timestamp", Level: "verbose", Message: "x"})
	if err != nil {
		t.Fatalf("AppendLog(invalid timestamp) error = %v", err)
	}
	parsed, err := time.Parse(time.RFC3339Nano, invalid.Timestamp)
	if err != nil {
		t.Fatalf("invalid timestamp normalized to %q: %v", invalid.Timestamp, err)
	}
	if parsed.Before(before) || parsed.After(time.Now().UTC().Add(time.Second)) {
		t.Fatalf("fallback timestamp %v outside expected window", parsed)
	}
	if invalid.Level != "INFO" {
		t.Fatalf("unknown level = %q, want INFO", invalid.Level)
	}

	// Act: valid offset timestamp is normalized to UTC and level is case-normalized.
	offsetEntry, err := st.AppendLog(ctx, LogEntry{
		Timestamp: "2026-05-06T07:08:09.123+09:00",
		Level:     " fatal ",
		Message:   "boom",
	})
	if err != nil {
		t.Fatalf("AppendLog(offset timestamp) error = %v", err)
	}
	if offsetEntry.Timestamp != "2026-05-05T22:08:09.123Z" {
		t.Fatalf("normalized timestamp = %q, want 2026-05-05T22:08:09.123Z", offsetEntry.Timestamp)
	}
	if offsetEntry.Level != "FATAL" {
		t.Fatalf("normalized level = %q, want FATAL", offsetEntry.Level)
	}

	// Act: long message is truncated rune-safely under 64 KiB.
	longMessage := strings.Repeat("日", maxLogMessageBytes/3+100)
	truncated, err := st.AppendLog(ctx, LogEntry{Level: "ERROR", Message: longMessage})
	if err != nil {
		t.Fatalf("AppendLog(long message) error = %v", err)
	}
	if len(truncated.Message) > maxLogMessageBytes {
		t.Fatalf("truncated message len = %d, want <= %d", len(truncated.Message), maxLogMessageBytes)
	}
	if !utf8.ValidString(truncated.Message) {
		t.Fatal("truncated message is not valid UTF-8")
	}
	if strings.ContainsRune(truncated.Message, utf8.RuneError) {
		t.Fatal("truncated message contains replacement rune")
	}

	// Assert: stored values match returned normalized values.
	entries, err := st.QueryLogs(ctx, LogFilter{Limit: 10})
	if err != nil {
		t.Fatalf("QueryLogs() error = %v", err)
	}
	if len(entries) != 3 {
		t.Fatalf("entries len = %d, want 3", len(entries))
	}
	if entries[0].Timestamp != invalid.Timestamp || entries[0].Level != "INFO" || entries[0].AttrsJSON != "{}" {
		t.Errorf("first stored entry = %+v", entries[0])
	}
	if entries[1].Timestamp != offsetEntry.Timestamp || entries[1].Level != "FATAL" {
		t.Errorf("second stored entry = %+v", entries[1])
	}
	if entries[2].Message != truncated.Message || entries[2].Level != "ERROR" {
		t.Errorf("third stored entry level/message mismatch: level=%q len=%d", entries[2].Level, len(entries[2].Message))
	}
}
