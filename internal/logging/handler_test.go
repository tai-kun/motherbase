package logging_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/tai-kun/motherbase/internal/logging"
	"github.com/tai-kun/motherbase/internal/store"
)

func openStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "motherbase.db"))
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestHandlerPersistsRecordAndBroadcasts(t *testing.T) {
	// Arrange
	ctx := context.Background()
	st := openStore(t)
	b := logging.NewBroadcaster()
	defer b.Close()
	sub, unsub := b.Subscribe(ctx)
	defer unsub()
	h := logging.NewHandler(st, b, logging.HandlerOptions{Source: "control", MinLevel: slog.LevelDebug})
	logger := slog.New(h)
	fixed := time.Date(2026, 7, 8, 9, 10, 11, 123456789, time.FixedZone("JST", 9*3600))
	record := slog.NewRecord(fixed, slog.LevelWarn, "deployment started", 0)
	record.AddAttrs(
		slog.String("workload", "api"),
		slog.Int("replicas", 2),
		slog.Bool("canary", true),
		slog.Duration("elapsed", 1500*time.Millisecond),
		slog.Group("http", slog.String("method", "GET"), slog.Int("status", 200)),
		slog.Any("error", errors.New("boom")),
	)
	_ = logger

	// Act
	err := h.Handle(ctx, record)

	// Assert
	if err != nil {
		t.Fatalf("Handle() error = %v", err)
	}
	entries, err := st.QueryLogs(ctx, store.LogFilter{})
	if err != nil {
		t.Fatalf("QueryLogs() error = %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("entries len = %d, want 1", len(entries))
	}
	entry := entries[0]
	if entry.Timestamp != "2026-07-08T00:10:11.123456789Z" {
		t.Errorf("timestamp = %q, want UTC RFC3339Nano", entry.Timestamp)
	}
	if entry.Level != "WARN" || entry.Source != "control" || entry.Workload != "api" || entry.Message != "deployment started" {
		t.Errorf("entry = %+v", entry)
	}
	var attrs map[string]any
	if err := json.Unmarshal([]byte(entry.AttrsJSON), &attrs); err != nil {
		t.Fatalf("attrs JSON %q: %v", entry.AttrsJSON, err)
	}
	want := map[string]any{
		"workload": "api",
		"replicas": float64(2),
		"canary":   true,
		"elapsed":  "1.5s",
		"http": map[string]any{
			"method": "GET",
			"status": float64(200),
		},
		"error": "boom",
	}
	if !reflect.DeepEqual(attrs, want) {
		t.Errorf("attrs = %#v, want %#v", attrs, want)
	}
	select {
	case published := <-sub:
		if published.ID != entry.ID || published.Message != entry.Message {
			t.Errorf("published = %+v, want stored entry", published)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for broadcast")
	}
}

func TestHandlerLevelsAndMinLevel(t *testing.T) {
	// Arrange
	ctx := context.Background()
	st := openStore(t)
	h := logging.NewHandler(st, nil, logging.HandlerOptions{Source: "test", MinLevel: slog.LevelDebug})
	logger := slog.New(h)

	// Act
	logger.Debug("debug-message")
	logger.Info("info-message")
	logger.Warn("warn-message")
	logger.Error("error-message")
	logger.Log(ctx, slog.LevelInfo+1, "custom-info")
	logger.Log(ctx, logging.LevelFatal, "custom-error")

	// Assert
	entries, err := st.QueryLogs(ctx, store.LogFilter{Limit: 100})
	if err != nil {
		t.Fatalf("QueryLogs() error = %v", err)
	}
	wantLevels := []string{"DEBUG", "INFO", "WARN", "ERROR", "INFO", "FATAL"}
	if len(entries) != len(wantLevels) {
		t.Fatalf("entries len = %d, want %d", len(entries), len(wantLevels))
	}
	for i, want := range wantLevels {
		if entries[i].Level != want {
			t.Errorf("entries[%d].Level = %q, want %q", i, entries[i].Level, want)
		}
	}
	if !h.Enabled(ctx, slog.LevelDebug) {
		t.Error("Enabled(Debug) should be true")
	}
	restricted := logging.NewHandler(st, nil, logging.HandlerOptions{MinLevel: slog.LevelWarn})
	if restricted.Enabled(ctx, slog.LevelInfo) || !restricted.Enabled(ctx, slog.LevelWarn) {
		t.Error("Enabled() did not respect MinLevel")
	}
	// Direct Handle below MinLevel is dropped.
	record := slog.NewRecord(time.Now(), slog.LevelInfo, "drop-me", 0)
	if err := restricted.Handle(ctx, record); err != nil {
		t.Fatalf("Handle() dropped record error = %v", err)
	}
	entries, err = st.QueryLogs(ctx, store.LogFilter{Query: "drop-me"})
	if err != nil || len(entries) != 0 {
		t.Errorf("drop-me entries = %+v, %v", entries, err)
	}
}

func TestHandlerWithAttrsAndGroups(t *testing.T) {
	// Arrange
	ctx := context.Background()
	st := openStore(t)
	base := logging.NewHandler(st, nil, logging.HandlerOptions{Source: "test", MinLevel: slog.LevelDebug})
	derived := base.WithAttrs([]slog.Attr{
		slog.String("service", "control"),
		slog.Group("env", slog.String("name", "prod"), slog.Group("region", slog.String("zone", "a"))),
	}).WithGroup("request")
	logger := slog.New(derived)
	plainLogger := slog.New(base)

	// Act
	logger.Warn("grouped", slog.String("workload", "api"), slog.Int("status", 500), slog.Group("user", slog.String("id", "u1")))
	plainLogger.Info("base")

	// Assert
	entries, err := st.QueryLogs(ctx, store.LogFilter{Limit: 10})
	if err != nil {
		t.Fatalf("QueryLogs() error = %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("entries len = %d, want 2", len(entries))
	}
	grouped := entries[0]
	if grouped.Workload != "api" || grouped.Source != "test" || grouped.Message != "grouped" {
		t.Errorf("grouped entry = %+v", grouped)
	}
	var attrs map[string]any
	if err := json.Unmarshal([]byte(grouped.AttrsJSON), &attrs); err != nil {
		t.Fatalf("attrs JSON %q: %v", grouped.AttrsJSON, err)
	}
	want := map[string]any{
		"service": "control",
		"env": map[string]any{
			"name":   "prod",
			"region": map[string]any{"zone": "a"},
		},
		"request": map[string]any{
			"workload": "api",
			"status":   float64(500),
			"user":     map[string]any{"id": "u1"},
		},
	}
	if !reflect.DeepEqual(attrs, want) {
		t.Errorf("attrs = %#v, want %#v", attrs, want)
	}
	baseEntry := entries[1]
	if baseEntry.Message != "base" || baseEntry.Workload != "" {
		t.Errorf("base entry = %+v", baseEntry)
	}
	var baseAttrs map[string]any
	if err := json.Unmarshal([]byte(baseEntry.AttrsJSON), &baseAttrs); err != nil {
		t.Fatalf("base attrs JSON %q: %v", baseEntry.AttrsJSON, err)
	}
	if len(baseAttrs) != 0 {
		t.Errorf("base attrs = %#v, want empty object", baseAttrs)
	}

	// WithGroup("") is a no-op; derived handlers do not mutate the base.
	if base.WithGroup("") != base {
		t.Error("WithGroup(\"\") should return the same handler")
	}
	bound := base.WithAttrs([]slog.Attr{slog.String("bound", "1")})
	baseLogger := slog.New(base)
	boundLogger := slog.New(bound)
	baseLogger.Info("after-bound")
	boundLogger.Info("with-bound")
	entries, err = st.QueryLogs(ctx, store.LogFilter{Query: "after-bound"})
	if err != nil || len(entries) != 1 {
		t.Fatalf("after-bound entries = %+v, %v", entries, err)
	}
	var attrsAfter map[string]any
	if err := json.Unmarshal([]byte(entries[0].AttrsJSON), &attrsAfter); err != nil {
		t.Fatal(err)
	}
	if len(attrsAfter) != 0 {
		t.Errorf("base handler mutated by WithAttrs: %v", attrsAfter)
	}
}

func TestHandlerSourceFromAttrAndLogValuer(t *testing.T) {
	// Arrange
	ctx := context.Background()
	st := openStore(t)
	h := logging.NewHandler(st, nil, logging.HandlerOptions{MinLevel: slog.LevelDebug})
	logger := slog.New(h).With("source", "bound-source", "workload", "bound-workload")

	// Act
	logger.Info("with-source", slog.String("source", "attr-source"), slog.String("workload", "attr-workload"), slog.Any("valuer", testLogValuer{}))
	logger.Info("bound-only")

	// Assert
	entries, err := st.QueryLogs(ctx, store.LogFilter{Limit: 10})
	if err != nil {
		t.Fatalf("QueryLogs() error = %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("entries len = %d, want 2", len(entries))
	}
	if entries[0].Source != "attr-source" || entries[0].Workload != "attr-workload" {
		t.Errorf("record attr override = %+v", entries[0])
	}
	var attrs map[string]any
	if err := json.Unmarshal([]byte(entries[0].AttrsJSON), &attrs); err != nil {
		t.Fatal(err)
	}
	if attrs["source"] != "attr-source" || attrs["workload"] != "attr-workload" || attrs["valuer"] != "resolved" {
		t.Errorf("attrs = %#v", attrs)
	}
	if entries[1].Source != "bound-source" || entries[1].Workload != "bound-workload" {
		t.Errorf("bound attrs entry = %+v", entries[1])
	}
}

type testLogValuer struct{}

func (testLogValuer) LogValue() slog.Value {
	return slog.StringValue("resolved")
}

func TestHandlerAppendFailureReturnsError(t *testing.T) {
	// Arrange
	ctx := context.Background()
	st := openStore(t)
	b := logging.NewBroadcaster()
	defer b.Close()
	sub, unsub := b.Subscribe(ctx)
	defer unsub()
	h := logging.NewHandler(st, b, logging.HandlerOptions{Source: "test"})
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	// Act
	err := h.Handle(ctx, slog.NewRecord(time.Now(), slog.LevelInfo, "will fail", 0))

	// Assert
	if err == nil {
		t.Fatal("Handle() error = nil, want store error")
	}
	select {
	case entry := <-sub:
		t.Fatalf("entry should not be published on append failure: %+v", entry)
	default:
	}

	// Act / Assert: nil store errors instead of panicking
	nilHandler := logging.NewHandler(nil, nil, logging.HandlerOptions{})
	if err := nilHandler.Handle(ctx, slog.NewRecord(time.Now(), slog.LevelInfo, "nil store", 0)); err == nil {
		t.Fatal("Handle() with nil store error = nil, want error")
	}
}
