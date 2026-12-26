package logging_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	motherbasev1 "github.com/tai-kun/motherbase/gen/go/motherbase/v1"
	"github.com/tai-kun/motherbase/gen/go/motherbase/v1/motherbasev1connect"
	"github.com/tai-kun/motherbase/internal/logging"
	"github.com/tai-kun/motherbase/internal/principal"
	"github.com/tai-kun/motherbase/internal/store"
)

type streamGate struct {
	blocking atomic.Bool
	release  chan struct{}
	once     sync.Once
}

func (g *streamGate) releaseAll() {
	g.once.Do(func() { close(g.release) })
}

type gatedResponseWriter struct {
	http.ResponseWriter
	gate *streamGate
}

func (g *gatedResponseWriter) Write(p []byte) (int, error) {
	if g.gate.blocking.Load() {
		<-g.gate.release
	}
	return g.ResponseWriter.Write(p)
}

func (g *gatedResponseWriter) Flush() {
	if flusher, ok := g.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func newGatedLogTestServer(t *testing.T, st *store.Store, b *logging.Broadcaster) (motherbasev1connect.LogServiceClient, *streamGate) {
	t.Helper()
	svc := logging.NewService(st, b, testAuthorizer{})
	path, connectHandler := motherbasev1connect.NewLogServiceHandler(svc)
	gate := &streamGate{release: make(chan struct{})}
	mux := http.NewServeMux()
	mux.Handle(path, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := principal.Anonymous()
		if r.Header.Get("X-Test-Principal") == "admin" {
			p = principal.Principal{Kind: principal.KindSession, UserID: "u1", Username: "admin", Role: principal.RoleAdmin}
		}
		connectHandler.ServeHTTP(&gatedResponseWriter{ResponseWriter: w, gate: gate}, r.WithContext(principal.WithContext(r.Context(), p)))
	}))
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	t.Cleanup(gate.releaseAll)
	client := motherbasev1connect.NewLogServiceClient(server.Client(), server.URL)
	return client, gate
}

func TestListLogsPagingFieldsAndFatalLevel(t *testing.T) {
	// Arrange
	ctx := context.Background()
	st := openStore(t)
	b := logging.NewBroadcaster()
	defer b.Close()
	_, client := newLogTestServer(t, st, b, testAuthorizer{}, nil)
	ids := make([]int64, 0, 6)
	for i := 0; i < 6; i++ {
		level := "INFO"
		if i == 3 {
			level = "FATAL"
		}
		entry, err := st.AppendLog(ctx, store.LogEntry{
			Level:    level,
			Source:   "api",
			Workload: "api",
			Message:  "entry",
		})
		if err != nil {
			t.Fatalf("AppendLog(%d) error = %v", i, err)
		}
		ids = append(ids, entry.ID)
	}

	// Act: newest page reports next_after_id and has_more.
	newest, err := client.ListLogs(ctx, adminRequest(&motherbasev1.ListLogsRequest{Limit: 2}))
	if err != nil {
		t.Fatalf("ListLogs(newest) error = %v", err)
	}
	if len(newest.Msg.Entries) != 2 || newest.Msg.Entries[0].Id != ids[4] || newest.Msg.Entries[1].Id != ids[5] {
		t.Fatalf("newest entries = %+v, want ids %d,%d", newest.Msg.Entries, ids[4], ids[5])
	}
	if newest.Msg.NextAfterId != ids[5] || !newest.Msg.HasMore {
		t.Fatalf("newest next_after_id=%d has_more=%v, want %d/true", newest.Msg.NextAfterId, newest.Msg.HasMore, ids[5])
	}

	// Act: forward pagination walks every remaining entry exactly once.
	var walked []int64
	cursor := ids[0]
	for {
		page, err := client.ListLogs(ctx, adminRequest(&motherbasev1.ListLogsRequest{AfterId: cursor, Limit: 2}))
		if err != nil {
			t.Fatalf("ListLogs(after=%d) error = %v", cursor, err)
		}
		for _, entry := range page.Msg.Entries {
			walked = append(walked, entry.Id)
		}
		if len(page.Msg.Entries) > 0 && page.Msg.NextAfterId != page.Msg.Entries[len(page.Msg.Entries)-1].Id {
			t.Fatalf("next_after_id=%d, want last entry id %d", page.Msg.NextAfterId, page.Msg.Entries[len(page.Msg.Entries)-1].Id)
		}
		if !page.Msg.HasMore {
			if page.Msg.NextAfterId != 0 && len(page.Msg.Entries) > 0 && page.Msg.NextAfterId != ids[5] {
				t.Fatalf("final next_after_id = %d, want %d", page.Msg.NextAfterId, ids[5])
			}
			break
		}
		if len(page.Msg.Entries) == 0 {
			t.Fatal("has_more true with empty page")
		}
		cursor = page.Msg.NextAfterId
	}
	wantWalked := ids[1:]
	if len(walked) != len(wantWalked) {
		t.Fatalf("walked = %v, want %v", walked, wantWalked)
	}
	for i := range wantWalked {
		if walked[i] != wantWalked[i] {
			t.Fatalf("walked[%d] = %d, want %d", i, walked[i], wantWalked[i])
		}
	}

	// Act: empty forward page clears next_after_id and has_more.
	empty, err := client.ListLogs(ctx, adminRequest(&motherbasev1.ListLogsRequest{AfterId: ids[5], Limit: 2}))
	if err != nil {
		t.Fatalf("ListLogs(empty) error = %v", err)
	}
	if empty.Msg.NextAfterId != 0 || empty.Msg.HasMore || len(empty.Msg.Entries) != 0 {
		t.Fatalf("empty page = %+v, want no entries/0/false", empty.Msg)
	}

	// Act: FATAL level filter is accepted and matches normalized FATAL entries.
	fatal, err := client.ListLogs(ctx, adminRequest(&motherbasev1.ListLogsRequest{Level: "fatal"}))
	if err != nil {
		t.Fatalf("ListLogs(fatal) error = %v", err)
	}
	if len(fatal.Msg.Entries) != 1 || fatal.Msg.Entries[0].Level != "FATAL" || fatal.Msg.Entries[0].Id != ids[3] {
		t.Fatalf("fatal filter entries = %+v", fatal.Msg.Entries)
	}
}

func TestWatchLogsDropResyncNoMissingEntries(t *testing.T) {
	// Arrange
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	st := openStore(t)
	b := logging.NewBroadcaster()
	defer b.Close()
	client, gate := newGatedLogTestServer(t, st, b)
	first := writeLog(t, st, b, store.LogEntry{Level: "INFO", Workload: "api", Message: "first"})
	stream, err := client.WatchLogs(ctx, adminRequest(&motherbasev1.WatchLogsRequest{Workload: "api"}))
	if err != nil {
		t.Fatalf("WatchLogs() error = %v", err)
	}
	expectedIDs := []int64{first.ID}
	got := receiveNext(t, stream, 3*time.Second)
	if got.Id != first.ID || got.Message != "first" {
		t.Fatalf("first entry = %+v, want id %d", got, first.ID)
	}

	// Act: block the stream writer, then publish until the broadcaster drops.
	gate.blocking.Store(true)
	payload := strings.Repeat("x", 128)
	const maxBurst = 1000
	for i := 0; i < maxBurst && b.Dropped() == 0; i++ {
		entry := writeLog(t, st, b, store.LogEntry{Level: "INFO", Workload: "api", Message: payload})
		expectedIDs = append(expectedIDs, entry.ID)
	}
	if b.Dropped() == 0 {
		t.Fatalf("expected broadcaster drops while stream was blocked (published %d)", len(expectedIDs))
	}
	gate.releaseAll()

	// Assert: resync delivers every stored entry exactly once in ascending order.
	receivedIDs := make([]int64, 0, len(expectedIDs))
	receivedIDs = append(receivedIDs, first.ID)
	lastID := first.ID
	for len(receivedIDs) < len(expectedIDs) {
		entry := receiveNext(t, stream, 10*time.Second)
		if entry.Id <= lastID {
			t.Fatalf("entry id %d not strictly ascending after %d", entry.Id, lastID)
		}
		lastID = entry.Id
		receivedIDs = append(receivedIDs, entry.Id)
	}
	if len(receivedIDs) != len(expectedIDs) {
		t.Fatalf("received %d entries, want %d", len(receivedIDs), len(expectedIDs))
	}
	for i := range expectedIDs {
		if receivedIDs[i] != expectedIDs[i] {
			t.Fatalf("received IDs mismatch at %d: got %d, want %d", i, receivedIDs[i], expectedIDs[i])
		}
	}
	// Verify no duplicate trailing entries are sent.
	extraCh := make(chan *motherbasev1.LogEntry, 1)
	go func() {
		if stream.Receive() {
			extraCh <- stream.Msg()
		}
	}()
	select {
	case extra := <-extraCh:
		t.Fatalf("unexpected duplicate/late entry: %+v", extra)
	case <-time.After(250 * time.Millisecond):
	}
	cancel()
}
