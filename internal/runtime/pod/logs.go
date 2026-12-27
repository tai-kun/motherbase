package pod

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/tai-kun/motherbase/internal/runtime/protocol"
)

const (
	maxLogLineBytes = 64 << 10
	logQueueSize    = 256
	logBatchMax     = 100
	logBatchWindow  = 100 * time.Millisecond
	logSendTimeout  = 5 * time.Second
)

type logSender struct {
	ch       chan protocol.LogLine
	done     chan struct{}
	ctx      context.Context
	cancel   context.CancelFunc
	workload string
	endpoint string
	token    string
	logger   *slog.Logger
	client   *http.Client
}

func newLogSender(opts *Options, logger *slog.Logger) *logSender {
	ctx, cancel := context.WithCancel(context.Background())
	return &logSender{
		ch:       make(chan protocol.LogLine, logQueueSize),
		done:     make(chan struct{}),
		ctx:      ctx,
		cancel:   cancel,
		workload: opts.Workload,
		endpoint: strings.TrimRight(opts.ControlURL, "/") + protocol.LogsPath,
		token:    opts.WorkloadToken,
		logger:   logger,
		client:   opts.HTTPClient,
	}
}

func (l *logSender) start() {
	go l.run()
}

func (l *logSender) enqueue(line protocol.LogLine) {
	select {
	case l.ch <- line:
	default:
		select {
		case <-l.ch:
		default:
		}
		select {
		case l.ch <- line:
		default:
		}
	}
}

func (l *logSender) run() {
	defer close(l.done)
	for {
		select {
		case <-l.ctx.Done():
			return
		default:
		}
		var (
			line protocol.LogLine
			ok   bool
		)
		select {
		case <-l.ctx.Done():
			return
		case line, ok = <-l.ch:
		}
		if !ok {
			return
		}
		batch := make([]protocol.LogLine, 0, logBatchMax)
		batch = append(batch, line)
		timer := time.NewTimer(logBatchWindow)
		closed := false
	collect:
		for len(batch) < logBatchMax {
			select {
			case next, ok := <-l.ch:
				if !ok {
					closed = true
					break collect
				}
				batch = append(batch, next)
			case <-timer.C:
				break collect
			case <-l.ctx.Done():
				timer.Stop()
				return
			}
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		l.send(batch)
		if closed {
			return
		}
	}
}

func (l *logSender) send(batch []protocol.LogLine) {
	payload, err := json.Marshal(protocol.LogBatch{Workload: l.workload, Entries: batch})
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(l.ctx, logSendTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, l.endpoint, bytes.NewReader(payload))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(protocol.WorkloadTokenHeader, l.token)
	resp, err := l.client.Do(req)
	if err != nil {
		l.logger.Debug("pod log post failed", "workload", l.workload, "error", err)
		return
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		l.logger.Debug("pod log post rejected", "workload", l.workload, "status", resp.StatusCode)
	}
}

func scanLines(reader io.Reader, emit func(string)) {
	br := bufio.NewReaderSize(reader, 4096)
	var buf []byte
	truncated := false
	for {
		chunk, err := br.ReadSlice('\n')
		if !truncated {
			remaining := maxLogLineBytes - len(buf)
			if remaining > 0 {
				if len(chunk) > remaining {
					buf = append(buf, chunk[:remaining]...)
					truncated = true
				} else {
					buf = append(buf, chunk...)
				}
			} else if len(chunk) > 0 {
				truncated = true
			}
		}
		if err == nil {
			line := strings.TrimRight(strings.TrimSuffix(string(buf), "\n"), "\r")
			emit(line)
			buf = buf[:0]
			truncated = false
			continue
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if len(buf) > 0 {
			line := strings.TrimRight(strings.TrimSuffix(string(buf), "\n"), "\r")
			emit(line)
		}
		return
	}
}
