package control

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tai-kun/motherbase/internal/runtime/protocol"
	"github.com/tai-kun/motherbase/internal/store"
)

func postRuntimeLogs(srv *Server, token string, payload []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/internal/runtime/logs", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set(protocol.WorkloadTokenHeader, token)
	}
	rec := httptest.NewRecorder()
	srv.handleRuntimeLogs(rec, req)
	return rec
}

func TestHandleRuntimeLogsRequiresValidWorkloadToken(t *testing.T) {
	// Arrange
	env, validToken := setupTokenExpiryEnv(t)
	env.clock.Set(time.Now().UTC())
	body, err := json.Marshal(protocol.LogBatch{
		Workload: "worker",
		Entries: []protocol.LogLine{
			{Stream: "stdout", Message: "hello"},
		},
	})
	if err != nil {
		t.Fatalf("marshal log batch: %v", err)
	}

	cases := []struct {
		name  string
		token string
	}{
		{name: "missing token", token: ""},
		{name: "invalid token", token: "not-a-real-token"},
		{name: "other workload token", token: WorkloadBootstrapToken(env.srv.opts.InternalSecret, "other")},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			rec := postRuntimeLogs(env.srv, tc.token, body)

			// Assert
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401; body = %s", rec.Code, rec.Body.String())
			}
		})
	}

	// Assert: unauthenticated calls must not persist any logs.
	logs, err := env.srv.store.QueryLogs(context.Background(), store.LogFilter{Workload: "worker"})
	if err != nil {
		t.Fatalf("QueryLogs() error = %v", err)
	}
	if len(logs) != 0 {
		t.Fatalf("persisted logs = %d, want 0", len(logs))
	}

	// Act: valid workload token is accepted.
	okRec := postRuntimeLogs(env.srv, validToken, body)
	if okRec.Code != http.StatusNoContent {
		t.Fatalf("valid token status = %d, want 204; body = %s", okRec.Code, okRec.Body.String())
	}
}

func TestHandleRuntimeLogsRejectsOversizedMessageAtomically(t *testing.T) {
	// Arrange
	env, token := setupTokenExpiryEnv(t)
	env.clock.Set(time.Now().UTC())

	oversizedBatch, err := json.Marshal(protocol.LogBatch{
		Workload: "worker",
		Entries: []protocol.LogLine{
			{Stream: "stdout", Message: "first-valid-entry"},
			{Stream: "stderr", Message: strings.Repeat("x", maxRuntimeLogMessage+1)},
		},
	})
	if err != nil {
		t.Fatalf("marshal oversized log batch: %v", err)
	}

	// Act
	rec := postRuntimeLogs(env.srv, token, oversizedBatch)

	// Assert
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized status = %d, want 413; body = %s", rec.Code, rec.Body.String())
	}
	logs, err := env.srv.store.QueryLogs(context.Background(), store.LogFilter{Workload: "worker"})
	if err != nil {
		t.Fatalf("QueryLogs() error = %v", err)
	}
	if len(logs) != 0 {
		t.Fatalf("persisted logs after rejected batch = %d, want 0 (must not partially persist)", len(logs))
	}

	// Arrange: exact boundary length must succeed.
	boundaryBatch, err := json.Marshal(protocol.LogBatch{
		Workload: "worker",
		Entries: []protocol.LogLine{
			{Stream: "stdout", Message: strings.Repeat("b", maxRuntimeLogMessage)},
		},
	})
	if err != nil {
		t.Fatalf("marshal boundary log batch: %v", err)
	}

	// Act
	okRec := postRuntimeLogs(env.srv, token, boundaryBatch)

	// Assert
	if okRec.Code != http.StatusNoContent {
		t.Fatalf("boundary status = %d, want 204; body = %s", okRec.Code, okRec.Body.String())
	}
	logs, err = env.srv.store.QueryLogs(context.Background(), store.LogFilter{Workload: "worker"})
	if err != nil {
		t.Fatalf("QueryLogs() after boundary error = %v", err)
	}
	if len(logs) != 1 || len(logs[0].Message) != maxRuntimeLogMessage {
		t.Fatalf("persisted boundary logs = %d, want 1 of len %d", len(logs), maxRuntimeLogMessage)
	}
}
