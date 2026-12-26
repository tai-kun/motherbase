package logging

import (
	"context"
	"errors"
	"strings"
	"time"

	"connectrpc.com/connect"

	motherbasev1 "github.com/tai-kun/motherbase/gen/go/motherbase/v1"
	"github.com/tai-kun/motherbase/internal/principal"
	"github.com/tai-kun/motherbase/internal/store"
)

const (
	defaultHistoryLimit = 1000
	logResource         = "logs:all"
	resyncInterval      = 100 * time.Millisecond
)

var errStreamDone = errors.New("logging: stream done")

// Service implements the ConnectRPC LogService.
type Service struct {
	st    *store.Store
	b     *Broadcaster
	authz principal.Authorizer
}

// NewService constructs a LogService backed by st and b.
func NewService(st *store.Store, b *Broadcaster, authz principal.Authorizer) *Service {
	return &Service{st: st, b: b, authz: authz}
}

func authorizeLogs(ctx context.Context, authz principal.Authorizer) error {
	p, ok := principal.FromContext(ctx)
	if !ok || !p.IsAuthenticated() {
		return connect.NewError(connect.CodeUnauthenticated, principal.ErrUnauthenticated)
	}
	if err := principal.Authorize(p, authz, logResource, principal.ActionRead); err != nil {
		if errors.Is(err, principal.ErrUnauthenticated) {
			return connect.NewError(connect.CodeUnauthenticated, err)
		}
		if errors.Is(err, principal.ErrForbidden) {
			return connect.NewError(connect.CodePermissionDenied, err)
		}
		return connect.NewError(connect.CodeInternal, err)
	}
	return nil
}

func normalizeLevel(level string) (string, error) {
	normalized := strings.ToUpper(strings.TrimSpace(level))
	switch normalized {
	case "", "DEBUG", "INFO", "WARN", "ERROR", "FATAL":
		return normalized, nil
	default:
		return "", connect.NewError(connect.CodeInvalidArgument, errors.New("invalid log level"))
	}
}

func mapStoreError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, store.ErrInvalid) {
		return connect.NewError(connect.CodeInvalidArgument, err)
	}
	return connect.NewError(connect.CodeInternal, err)
}

// ListLogs returns persisted log entries matching the request filters.
func (s *Service) ListLogs(ctx context.Context, req *connect.Request[motherbasev1.ListLogsRequest]) (*connect.Response[motherbasev1.ListLogsResponse], error) {
	if err := authorizeLogs(ctx, s.authz); err != nil {
		return nil, err
	}
	if req == nil || req.Msg == nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("request is required"))
	}
	msg := req.Msg
	if msg.AfterId < 0 || msg.BeforeId < 0 || msg.Limit < 0 {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("negative filter value"))
	}
	level, err := normalizeLevel(msg.Level)
	if err != nil {
		return nil, err
	}
	entries, hasMore, err := s.st.QueryLogsPage(ctx, store.LogFilter{
		AfterID:  msg.AfterId,
		BeforeID: msg.BeforeId,
		Limit:    int(msg.Limit),
		Workload: msg.Workload,
		Level:    level,
		Query:    msg.Query,
	}, int(msg.Limit))
	if err != nil {
		return nil, mapStoreError(err)
	}
	protoEntries := make([]*motherbasev1.LogEntry, 0, len(entries))
	for i := range entries {
		protoEntries = append(protoEntries, toProtoEntry(&entries[i]))
	}
	resp := &motherbasev1.ListLogsResponse{
		Entries: protoEntries,
		HasMore: hasMore,
	}
	if len(entries) > 0 {
		resp.NextAfterId = entries[len(entries)-1].ID
	}
	return connect.NewResponse(resp), nil
}

// WatchLogs replays backlog entries after after_id and then streams live
// matching entries until the request context is done.
func (s *Service) WatchLogs(ctx context.Context, req *connect.Request[motherbasev1.WatchLogsRequest], stream *connect.ServerStream[motherbasev1.LogEntry]) error {
	err := s.watchLogs(ctx, req, stream)
	if errors.Is(err, errStreamDone) {
		return nil
	}
	return err
}

func (s *Service) watchLogs(ctx context.Context, req *connect.Request[motherbasev1.WatchLogsRequest], stream *connect.ServerStream[motherbasev1.LogEntry]) error {
	if err := authorizeLogs(ctx, s.authz); err != nil {
		return err
	}
	if req == nil || req.Msg == nil {
		return connect.NewError(connect.CodeInvalidArgument, errors.New("request is required"))
	}
	msg := req.Msg
	if msg.AfterId < 0 {
		return connect.NewError(connect.CodeInvalidArgument, errors.New("negative after_id"))
	}
	level, err := normalizeLevel(msg.Level)
	if err != nil {
		return err
	}
	workload := msg.Workload

	var liveCh <-chan store.LogEntry
	if s.b != nil {
		ch, unsubscribe := s.b.Subscribe(ctx)
		defer unsubscribe()
		liveCh = ch
	}

	lastSentID := msg.AfterId
	cursor := msg.AfterId
	for {
		if ctx.Err() != nil {
			return errStreamDone
		}
		batch, err := s.st.QueryLogs(ctx, store.LogFilter{
			AfterID:    cursor,
			Limit:      defaultHistoryLimit,
			Workload:   workload,
			Level:      level,
			FromOldest: true,
		})
		if err != nil {
			return mapStoreError(err)
		}
		for i := range batch {
			if ctx.Err() != nil {
				return errStreamDone
			}
			if err := sendEntry(ctx, stream, &batch[i]); err != nil {
				return err
			}
			if ctx.Err() != nil {
				return errStreamDone
			}
			lastSentID = batch[i].ID
		}
		if len(batch) < defaultHistoryLimit {
			break
		}
		cursor = lastSentID
	}

	if liveCh == nil {
		<-ctx.Done()
		return errStreamDone
	}
	lastSeenID := lastSentID
	ticker := time.NewTicker(resyncInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return errStreamDone
		case <-ticker.C:
			newLast, err := s.replayRange(ctx, stream, lastSentID, 0, workload, level)
			if err != nil {
				return err
			}
			if newLast > lastSentID {
				lastSentID = newLast
			}
			if lastSentID > lastSeenID {
				lastSeenID = lastSentID
			}
		case entry, ok := <-liveCh:
			if !ok {
				return errStreamDone
			}
			if entry.ID <= lastSeenID {
				continue
			}
			if entry.ID > lastSeenID+1 {
				newLast, err := s.replayRange(ctx, stream, lastSentID, entry.ID, workload, level)
				if err != nil {
					return err
				}
				if newLast > lastSentID {
					lastSentID = newLast
				}
			}
			lastSeenID = entry.ID
			if workload != "" && entry.Workload != workload {
				continue
			}
			if level != "" && entry.Level != level {
				continue
			}
			if entry.ID <= lastSentID {
				continue
			}
			if err := sendEntry(ctx, stream, &entry); err != nil {
				return err
			}
			if ctx.Err() != nil {
				return errStreamDone
			}
			lastSentID = entry.ID
		}
	}
}

func (s *Service) replayRange(ctx context.Context, stream *connect.ServerStream[motherbasev1.LogEntry], afterID, beforeID int64, workload, level string) (int64, error) {
	cursor := afterID
	last := afterID
	for {
		if ctx.Err() != nil {
			return last, errStreamDone
		}
		batch, err := s.st.QueryLogs(ctx, store.LogFilter{
			AfterID:    cursor,
			BeforeID:   beforeID,
			Limit:      defaultHistoryLimit,
			Workload:   workload,
			Level:      level,
			FromOldest: true,
		})
		if err != nil {
			return last, mapStoreError(err)
		}
		for i := range batch {
			if err := sendEntry(ctx, stream, &batch[i]); err != nil {
				return last, err
			}
			last = batch[i].ID
		}
		if len(batch) < defaultHistoryLimit {
			return last, nil
		}
		cursor = last
	}
}

func sendEntry(ctx context.Context, stream *connect.ServerStream[motherbasev1.LogEntry], entry *store.LogEntry) error {
	if ctx.Err() != nil {
		return errStreamDone
	}
	if err := stream.Send(toProtoEntry(entry)); err != nil {
		if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return errStreamDone
		}
		return err
	}
	return nil
}

func toProtoEntry(entry *store.LogEntry) *motherbasev1.LogEntry {
	return &motherbasev1.LogEntry{
		Id:        entry.ID,
		Timestamp: entry.Timestamp,
		Level:     entry.Level,
		Source:    entry.Source,
		Workload:  entry.Workload,
		Message:   entry.Message,
		AttrsJson: entry.AttrsJSON,
	}
}
