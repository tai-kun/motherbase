package logging_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"connectrpc.com/connect"

	motherbasev1 "github.com/tai-kun/motherbase/gen/go/motherbase/v1"
	"github.com/tai-kun/motherbase/gen/go/motherbase/v1/motherbasev1connect"
	"github.com/tai-kun/motherbase/internal/logging"
	"github.com/tai-kun/motherbase/internal/principal"
	"github.com/tai-kun/motherbase/internal/store"
)

type testAuthorizer struct{}

//nolint:gocritic // principal.Authorizer interface requires Principal by value
func (testAuthorizer) Can(p principal.Principal, resource, action string) bool {
	return p.IsAdmin() && resource == "logs:all" && action == principal.ActionRead
}

func (testAuthorizer) CanInvoke(string, string, string, string) bool { return false }

func newLogTestServer(t *testing.T, st *store.Store, b *logging.Broadcaster, authz principal.Authorizer, onDone func()) (string, motherbasev1connect.LogServiceClient) {
	t.Helper()
	svc := logging.NewService(st, b, authz)
	path, handler := motherbasev1connect.NewLogServiceHandler(svc)
	mux := http.NewServeMux()
	mux.Handle(path, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := principal.Anonymous()
		switch r.Header.Get("X-Test-Principal") {
		case "admin":
			p = principal.Principal{Kind: principal.KindSession, UserID: "u1", Username: "admin", Role: principal.RoleAdmin}
		case "viewer":
			p = principal.Principal{Kind: principal.KindSession, UserID: "u2", Username: "viewer", Role: principal.RoleViewer}
		}
		if r.Header.Get("X-Test-No-Principal") != "" {
			p = principal.Anonymous()
		}
		handler.ServeHTTP(w, r.WithContext(principal.WithContext(r.Context(), p)))
		if onDone != nil {
			onDone()
		}
	}))
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	client := motherbasev1connect.NewLogServiceClient(server.Client(), server.URL)
	return server.URL, client
}

func adminRequest[T any](msg *T) *connect.Request[T] {
	req := connect.NewRequest(msg)
	req.Header().Set("X-Test-Principal", "admin")
	return req
}

func TestServiceAuthAndValidation(t *testing.T) {
	// Arrange
	st := openStore(t)
	b := logging.NewBroadcaster()
	defer b.Close()
	_, client := newLogTestServer(t, st, b, testAuthorizer{}, nil)
	ctx := context.Background()

	// Act & Assert: unauthenticated
	_, err := client.ListLogs(ctx, connect.NewRequest(&motherbasev1.ListLogsRequest{Level: "fatal"}))
	if connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Errorf("ListLogs(anonymous) code = %v, want Unauthenticated (%v)", connect.CodeOf(err), err)
	}
	viewerReq := connect.NewRequest(&motherbasev1.ListLogsRequest{})
	viewerReq.Header().Set("X-Test-Principal", "viewer")
	_, err = client.ListLogs(ctx, viewerReq)
	if connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("ListLogs(viewer) code = %v, want PermissionDenied (%v)", connect.CodeOf(err), err)
	}
	if got := watchLogsError(ctx, client, connect.NewRequest(&motherbasev1.WatchLogsRequest{})); connect.CodeOf(got) != connect.CodeUnauthenticated {
		t.Errorf("WatchLogs(anonymous) code = %v, want Unauthenticated (%v)", connect.CodeOf(got), got)
	}

	// nil authz forbidden
	_, noAuthzClient := newLogTestServer(t, st, b, nil, nil)
	_, err = noAuthzClient.ListLogs(ctx, adminRequest(&motherbasev1.ListLogsRequest{}))
	if connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("ListLogs(nil authz) code = %v, want PermissionDenied (%v)", connect.CodeOf(err), err)
	}

	// validation
	invalidReqs := []*motherbasev1.ListLogsRequest{
		{AfterId: -1},
		{BeforeId: -1},
		{Limit: -1},
		{Level: "trace"},
	}
	for _, msg := range invalidReqs {
		_, err = client.ListLogs(ctx, adminRequest(msg))
		if connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("ListLogs(%+v) code = %v, want InvalidArgument (%v)", msg, connect.CodeOf(err), err)
		}
	}
	if got := watchLogsError(ctx, client, adminRequest(&motherbasev1.WatchLogsRequest{AfterId: -1})); connect.CodeOf(got) != connect.CodeInvalidArgument {
		t.Errorf("WatchLogs(negative after) code = %v, want InvalidArgument (%v)", connect.CodeOf(got), got)
	}
	if got := watchLogsError(ctx, client, adminRequest(&motherbasev1.WatchLogsRequest{Level: "bogus"})); connect.CodeOf(got) != connect.CodeInvalidArgument {
		t.Errorf("WatchLogs(invalid level) code = %v, want InvalidArgument (%v)", connect.CodeOf(got), got)
	}
}

func watchLogsError(ctx context.Context, client motherbasev1connect.LogServiceClient, req *connect.Request[motherbasev1.WatchLogsRequest]) error {
	stream, err := client.WatchLogs(ctx, req)
	if err != nil {
		return err
	}
	if stream.Receive() {
		return nil
	}
	return stream.Err()
}

func TestServiceListLogs(t *testing.T) {
	// Arrange
	ctx := context.Background()
	st := openStore(t)
	b := logging.NewBroadcaster()
	defer b.Close()
	_, client := newLogTestServer(t, st, b, testAuthorizer{}, nil)
	entries := []store.LogEntry{
		{Timestamp: "2026-01-01T00:00:01Z", Level: "INFO", Source: "api", Workload: "api", Message: "start", AttrsJSON: `{"a":1}`},
		{Timestamp: "2026-01-01T00:00:02Z", Level: "ERROR", Source: "api", Workload: "api", Message: "failed 100%", AttrsJSON: "{}"},
		{Timestamp: "2026-01-01T00:00:03Z", Level: "WARN", Source: "worker", Workload: "worker", Message: "slow", AttrsJSON: "{}"},
		{Timestamp: "2026-01-01T00:00:04Z", Level: "ERROR", Source: "api", Workload: "api", Message: "failed again", AttrsJSON: "{}"},
	}
	for _, entry := range entries {
		if _, err := st.AppendLog(ctx, entry); err != nil {
			t.Fatalf("AppendLog() error = %v", err)
		}
	}

	// Act
	all, err := client.ListLogs(ctx, adminRequest(&motherbasev1.ListLogsRequest{}))
	// Assert
	if err != nil {
		t.Fatalf("ListLogs() error = %v", err)
	}
	if len(all.Msg.Entries) != 4 {
		t.Fatalf("all entries = %d, want 4", len(all.Msg.Entries))
	}
	if all.Msg.Entries[0].Message != "start" || all.Msg.Entries[0].Source != "api" || all.Msg.Entries[0].Workload != "api" ||
		all.Msg.Entries[0].AttrsJson != `{"a":1}` || all.Msg.Entries[0].Timestamp != "2026-01-01T00:00:01Z" {
		t.Errorf("first entry = %+v", all.Msg.Entries[0])
	}

	filtered, err := client.ListLogs(ctx, adminRequest(&motherbasev1.ListLogsRequest{
		Workload: "api",
		Level:    "error",
		Query:    "FAILED",
		Limit:    1,
	}))
	if err != nil {
		t.Fatalf("ListLogs(filtered) error = %v", err)
	}
	if len(filtered.Msg.Entries) != 1 || filtered.Msg.Entries[0].Message != "failed again" {
		t.Errorf("filtered limit 1 = %+v", filtered.Msg.Entries)
	}

	newest, err := client.ListLogs(ctx, adminRequest(&motherbasev1.ListLogsRequest{Workload: "api", Limit: 2}))
	if err != nil {
		t.Fatalf("ListLogs(newest) error = %v", err)
	}
	if len(newest.Msg.Entries) != 2 || newest.Msg.Entries[0].Id != 2 || newest.Msg.Entries[1].Id != 4 {
		t.Errorf("newest = %+v, want ids 2,4 ascending", newest.Msg.Entries)
	}

	windowed, err := client.ListLogs(ctx, adminRequest(&motherbasev1.ListLogsRequest{AfterId: 1, BeforeId: 4}))
	if err != nil {
		t.Fatalf("ListLogs(windowed) error = %v", err)
	}
	if len(windowed.Msg.Entries) != 2 || windowed.Msg.Entries[0].Id != 2 || windowed.Msg.Entries[1].Id != 3 {
		t.Errorf("windowed = %+v", windowed.Msg.Entries)
	}
}

//nolint:gocritic // test helper constructs LogEntry literals inline
func writeLog(t *testing.T, st *store.Store, b *logging.Broadcaster, entry store.LogEntry) store.LogEntry {
	t.Helper()
	stored, err := st.AppendLog(context.Background(), entry)
	if err != nil {
		t.Fatalf("AppendLog() error = %v", err)
	}
	b.Publish(stored)
	return stored
}

type receiveResult struct {
	entry *motherbasev1.LogEntry
	err   error
}

func receiveNext(t *testing.T, stream *connect.ServerStreamForClient[motherbasev1.LogEntry], timeout time.Duration) *motherbasev1.LogEntry {
	t.Helper()
	ch := make(chan receiveResult, 1)
	go func() {
		if stream.Receive() {
			ch <- receiveResult{entry: stream.Msg()}
			return
		}
		ch <- receiveResult{err: stream.Err()}
	}()
	select {
	case res := <-ch:
		if res.err != nil {
			t.Fatalf("Receive() error = %v", res.err)
		}
		return res.entry
	case <-time.After(timeout):
		t.Fatal("timed out waiting for streamed log entry")
		return nil
	}
}

func TestServiceWatchLogsBacklogLiveFiltersAndCancellation(t *testing.T) {
	// Arrange
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st := openStore(t)
	b := logging.NewBroadcaster()
	defer b.Close()
	handlerDone := make(chan struct{}, 1)
	_, client := newLogTestServer(t, st, b, testAuthorizer{}, func() {
		select {
		case handlerDone <- struct{}{}:
		default:
		}
	})
	first := writeLog(t, st, b, store.LogEntry{Level: "ERROR", Workload: "api", Message: "backlog-1"})
	backlogMatch1 := writeLog(t, st, b, store.LogEntry{Level: "ERROR", Workload: "api", Message: "backlog-2"})
	writeLog(t, st, b, store.LogEntry{Level: "INFO", Workload: "api", Message: "backlog-3"})
	backlogMatch2 := writeLog(t, st, b, store.LogEntry{Level: "ERROR", Workload: "api", Message: "backlog-4"})
	writeLog(t, st, b, store.LogEntry{Level: "ERROR", Workload: "worker", Message: "backlog-5"})

	// Act
	stream, err := client.WatchLogs(ctx, adminRequest(&motherbasev1.WatchLogsRequest{
		AfterId:  first.ID,
		Workload: "api",
		Level:    "error",
	}))
	if err != nil {
		t.Fatalf("WatchLogs() error = %v", err)
	}

	// Assert backlog
	got1 := receiveNext(t, stream, 3*time.Second)
	if got1.Id != backlogMatch1.ID || got1.Message != "backlog-2" || got1.Level != "ERROR" {
		t.Errorf("backlog 1 = %+v, want id %d", got1, backlogMatch1.ID)
	}
	got2 := receiveNext(t, stream, 3*time.Second)
	if got2.Id != backlogMatch2.ID || got2.Message != "backlog-4" {
		t.Errorf("backlog 2 = %+v, want id %d", got2, backlogMatch2.ID)
	}

	// Non-matching live entries are skipped.
	writeLog(t, st, b, store.LogEntry{Level: "INFO", Workload: "api", Message: "live-info"})
	writeLog(t, st, b, store.LogEntry{Level: "ERROR", Workload: "worker", Message: "live-worker"})
	// Duplicate of an already delivered ID is suppressed.
	b.Publish(backlogMatch2)
	liveMatch := writeLog(t, st, b, store.LogEntry{Level: "ERROR", Workload: "api", Message: "live-match"})
	got3 := receiveNext(t, stream, 3*time.Second)
	if got3.Id != liveMatch.ID || got3.Message != "live-match" {
		t.Errorf("live entry = %+v, want id %d", got3, liveMatch.ID)
	}

	// Cancel and verify the handler exits cleanly.
	cancel()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case <-handlerDone:
			goto done
		case <-deadline:
			t.Fatal("WatchLogs handler did not exit after context cancellation")
		}
	}
done:
	// Client stream should report cancellation rather than hang.
	recvDone := make(chan error, 1)
	go func() {
		for stream.Receive() {
		}
		recvDone <- stream.Err()
	}()
	select {
	case err := <-recvDone:
		if err == nil {
			t.Error("expected stream error after cancellation")
		} else if !errors.Is(err, context.Canceled) && connect.CodeOf(err) != connect.CodeCanceled {
			t.Logf("stream error after cancellation = %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("stream.Receive did not return after cancellation")
	}
}

func TestServiceWatchLogsPagesLargeBacklog(t *testing.T) {
	// Arrange
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	st := openStore(t)
	b := logging.NewBroadcaster()
	defer b.Close()
	_, client := newLogTestServer(t, st, b, testAuthorizer{}, nil)
	const total = 1005
	for i := range total {
		if _, err := st.AppendLog(ctx, store.LogEntry{Level: "INFO", Workload: "api", Message: fmt.Sprintf("log-%d", i)}); err != nil {
			t.Fatalf("AppendLog() error = %v", err)
		}
	}

	// Act
	stream, err := client.WatchLogs(ctx, adminRequest(&motherbasev1.WatchLogsRequest{Workload: "api"}))

	// Assert
	if err != nil {
		t.Fatalf("WatchLogs() error = %v", err)
	}
	count := 0
	lastID := int64(0)
	for count < total {
		entry := receiveNext(t, stream, 10*time.Second)
		if entry.Id <= lastID {
			t.Fatalf("ids not ascending: %d after %d", entry.Id, lastID)
		}
		lastID = entry.Id
		count++
	}
	if count != total {
		t.Fatalf("received %d entries, want %d", count, total)
	}
	cancel()
}

func TestServiceWatchLogsNilBroadcasterStillReplays(t *testing.T) {
	// Arrange
	ctx, cancel := context.WithCancel(context.Background())
	st := openStore(t)
	_, client := newLogTestServer(t, st, nil, testAuthorizer{}, nil)
	first, err := st.AppendLog(ctx, store.LogEntry{Level: "INFO", Workload: "api", Message: "one"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AppendLog(ctx, store.LogEntry{Level: "INFO", Workload: "api", Message: "two"}); err != nil {
		t.Fatal(err)
	}

	// Act
	stream, err := client.WatchLogs(ctx, adminRequest(&motherbasev1.WatchLogsRequest{AfterId: first.ID}))

	// Assert
	if err != nil {
		t.Fatalf("WatchLogs() error = %v", err)
	}
	entry := receiveNext(t, stream, 3*time.Second)
	if entry.Message != "two" {
		t.Errorf("entry = %+v, want two", entry)
	}
	cancel()
}
