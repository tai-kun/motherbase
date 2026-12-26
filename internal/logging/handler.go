package logging

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/tai-kun/motherbase/internal/store"
)

// LevelFatal is the slog level mapped to the persisted FATAL log level.
const LevelFatal = slog.LevelError + 4

// HandlerOptions configures the persistence slog handler.
type HandlerOptions struct {
	Source   string
	MinLevel slog.Level
}

type boundAttr struct {
	groups []string
	attr   slog.Attr
}

// Handler is an slog.Handler that persists log records to the store and
// publishes them to an optional Broadcaster. Attributes are stored as provided;
// callers are responsible for not logging secret values.
type Handler struct {
	st     *store.Store
	b      *Broadcaster
	opts   HandlerOptions
	groups []string
	attrs  []boundAttr
}

// NewHandler creates a persistence handler rooted at Source with MinLevel.
func NewHandler(st *store.Store, b *Broadcaster, opts HandlerOptions) *Handler {
	return &Handler{st: st, b: b, opts: opts}
}

// Enabled reports whether the handler logs records at or above MinLevel.
func (h *Handler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= h.opts.MinLevel
}

// WithAttrs returns a handler that includes attrs on every record.
func (h *Handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	next := *h
	next.groups = append([]string(nil), h.groups...)
	next.attrs = make([]boundAttr, 0, len(h.attrs)+len(attrs))
	next.attrs = append(next.attrs, h.attrs...)
	for _, attr := range attrs {
		if attr.Key == "" && attr.Value.Kind() != slog.KindGroup {
			continue
		}
		next.attrs = append(next.attrs, boundAttr{
			groups: append([]string(nil), h.groups...),
			attr:   attr,
		})
	}
	return &next
}

// WithGroup returns a handler that nests subsequent attributes under name.
func (h *Handler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	next := *h
	next.groups = append(append([]string(nil), h.groups...), name)
	return &next
}

// Handle persists a record and publishes it after a successful append.
//
//nolint:gocritic // slog.Handler interface requires slog.Record by value
func (h *Handler) Handle(ctx context.Context, record slog.Record) error {
	if !h.Enabled(ctx, record.Level) {
		return nil
	}
	if h.st == nil {
		return errors.New("logging: store is required")
	}
	root := make(map[string]any)
	for _, bound := range h.attrs {
		applyAttrAtPath(root, bound.groups, bound.attr)
	}
	recordAttrs := make([]slog.Attr, 0, record.NumAttrs())
	record.Attrs(func(attr slog.Attr) bool {
		recordAttrs = append(recordAttrs, attr)
		return true
	})
	for _, attr := range recordAttrs {
		applyAttrAtPath(root, h.groups, attr)
	}

	source := h.opts.Source
	if source == "" {
		source = lookupStringAttr(h.attrs, recordAttrs, "source")
	}
	workload := lookupStringAttr(h.attrs, recordAttrs, "workload")

	attrsJSON, err := json.Marshal(root)
	if err != nil {
		return fmt.Errorf("logging: marshal attrs: %w", err)
	}
	entry := store.LogEntry{
		Timestamp: record.Time.UTC().Format(time.RFC3339Nano),
		Level:     levelName(record.Level),
		Source:    source,
		Workload:  workload,
		Message:   record.Message,
		AttrsJSON: string(attrsJSON),
	}
	stored, err := h.st.AppendLog(ctx, entry)
	if err != nil {
		return fmt.Errorf("logging: append log: %w", err)
	}
	if h.b != nil {
		h.b.Publish(stored)
	}
	return nil
}

func levelName(level slog.Level) string {
	switch {
	case level < slog.LevelInfo:
		return "DEBUG"
	case level < slog.LevelWarn:
		return "INFO"
	case level < slog.LevelError:
		return "WARN"
	case level < LevelFatal:
		return "ERROR"
	default:
		return "FATAL"
	}
}

func lookupStringAttr(bound []boundAttr, recordAttrs []slog.Attr, key string) string {
	value := ""
	for _, b := range bound {
		if len(b.groups) == 0 && b.attr.Key == key {
			if s, ok := stringValue(b.attr.Value); ok {
				value = s
			}
		}
	}
	for _, attr := range recordAttrs {
		if attr.Key == key {
			if s, ok := stringValue(attr.Value); ok {
				value = s
			}
		}
	}
	return value
}

func stringValue(value slog.Value) (string, bool) {
	value = value.Resolve()
	switch value.Kind() {
	case slog.KindString:
		return value.String(), true
	case slog.KindAny:
		if err, ok := value.Any().(error); ok && err != nil {
			return err.Error(), true
		}
		if s, ok := value.Any().(string); ok {
			return s, true
		}
	}
	return "", false
}

func applyAttrAtPath(root map[string]any, groups []string, attr slog.Attr) {
	target := root
	for _, group := range groups {
		if group == "" {
			continue
		}
		child, ok := target[group].(map[string]any)
		if !ok {
			child = make(map[string]any)
			target[group] = child
		}
		target = child
	}
	applyAttr(target, attr)
}

func applyAttr(target map[string]any, attr slog.Attr) {
	value := attr.Value.Resolve()
	if attr.Key == "" {
		if value.Kind() == slog.KindGroup {
			for _, child := range value.Group() {
				applyAttr(target, child)
			}
		}
		return
	}
	if value.Kind() == slog.KindGroup {
		child, ok := target[attr.Key].(map[string]any)
		if !ok {
			child = make(map[string]any)
			target[attr.Key] = child
		}
		for _, groupAttr := range value.Group() {
			applyAttr(child, groupAttr)
		}
		return
	}
	target[attr.Key] = attrValue(value)
}

func attrValue(value slog.Value) any {
	switch value.Kind() {
	case slog.KindString:
		return value.String()
	case slog.KindInt64:
		return value.Int64()
	case slog.KindUint64:
		return value.Uint64()
	case slog.KindFloat64:
		return value.Float64()
	case slog.KindBool:
		return value.Bool()
	case slog.KindDuration:
		return value.Duration().String()
	case slog.KindTime:
		return value.Time().Format(time.RFC3339Nano)
	case slog.KindAny:
		raw := value.Any()
		if raw == nil {
			return nil
		}
		if err, ok := raw.(error); ok {
			return err.Error()
		}
		data, err := json.Marshal(raw)
		if err != nil {
			return fmt.Sprint(raw)
		}
		var normalized any
		if err := json.Unmarshal(data, &normalized); err != nil {
			return fmt.Sprint(raw)
		}
		return normalized
	default:
		return value.String()
	}
}
