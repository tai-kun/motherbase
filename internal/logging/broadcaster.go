// Package logging provides log persistence, structured slog handling, live
// fan-out, and the ConnectRPC LogService implementation.
package logging

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/tai-kun/motherbase/internal/store"
)

const subscriberBuffer = 256

type subscriber struct {
	ch     chan store.LogEntry
	done   chan struct{}
	closed bool
}

// Broadcaster fans out log entries to live subscribers without blocking
// publishers. Slow subscribers whose buffers are full drop new entries.
type Broadcaster struct {
	mu      sync.Mutex
	subs    map[*subscriber]struct{}
	closed  bool
	dropped atomic.Uint64
}

// NewBroadcaster creates an active broadcaster.
func NewBroadcaster() *Broadcaster {
	return &Broadcaster{subs: make(map[*subscriber]struct{})}
}

// Subscribe registers a subscriber. The returned unsubscribe function is
// idempotent and safe to call concurrently with Publish and Close. When ctx is
// done the subscription is removed automatically.
func (b *Broadcaster) Subscribe(ctx context.Context) (entries <-chan store.LogEntry, unsubscribe func()) {
	sub := &subscriber{
		ch:   make(chan store.LogEntry, subscriberBuffer),
		done: make(chan struct{}),
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		closedCh := make(chan store.LogEntry)
		close(closedCh)
		return closedCh, func() {}
	}
	b.subs[sub] = struct{}{}
	b.mu.Unlock()

	var once sync.Once
	unsubscribe = func() {
		once.Do(func() {
			b.mu.Lock()
			b.removeLocked(sub)
			b.mu.Unlock()
		})
	}
	if ctx != nil {
		go func() {
			select {
			case <-ctx.Done():
				unsubscribe()
			case <-sub.done:
			}
		}()
	}
	return sub.ch, unsubscribe
}

func (b *Broadcaster) removeLocked(sub *subscriber) {
	if sub.closed {
		return
	}
	sub.closed = true
	delete(b.subs, sub)
	close(sub.ch)
	close(sub.done)
}

// Publish sends entry to all subscribers without blocking. Entries are dropped
// for subscribers with full buffers and counted by Dropped.
//
//nolint:gocritic // public API accepts store.LogEntry by value
func (b *Broadcaster) Publish(entry store.LogEntry) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	for sub := range b.subs {
		select {
		case sub.ch <- entry:
		default:
			b.dropped.Add(1)
		}
	}
}

// Dropped returns the number of entries dropped because subscriber buffers
// were full.
func (b *Broadcaster) Dropped() uint64 {
	return b.dropped.Load()
}

// Close closes all subscriber channels and prevents future subscriptions.
func (b *Broadcaster) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	b.closed = true
	for sub := range b.subs {
		b.removeLocked(sub)
	}
}
