package logging_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/tai-kun/motherbase/internal/logging"
	"github.com/tai-kun/motherbase/internal/store"
)

func TestBroadcasterFanOutAndUnsubscribe(t *testing.T) {
	// Arrange
	b := logging.NewBroadcaster()
	ctx := context.Background()
	first, unsubFirst := b.Subscribe(ctx)
	second, unsubSecond := b.Subscribe(ctx)
	defer unsubSecond()
	entry := store.LogEntry{ID: 1, Level: "INFO", Message: "hello"}

	// Act
	b.Publish(entry)
	unsubFirst()
	unsubFirst()
	b.Publish(store.LogEntry{ID: 2, Level: "INFO", Message: "after"})

	// Assert
	if got := <-first; got.ID != 1 || got.Message != "hello" {
		t.Fatalf("first subscriber got %+v, want id 1", got)
	}
	if _, ok := <-first; ok {
		t.Fatal("first subscriber channel should be closed after unsubscribe")
	}
	if got := <-second; got.ID != 1 {
		t.Fatalf("second subscriber first = %+v, want id 1", got)
	}
	if got := <-second; got.ID != 2 {
		t.Fatalf("second subscriber second = %+v, want id 2", got)
	}
}

func TestBroadcasterContextCancelUnsubscribes(t *testing.T) {
	// Arrange
	b := logging.NewBroadcaster()
	ctx, cancel := context.WithCancel(context.Background())
	ch, _ := b.Subscribe(ctx)

	// Act
	cancel()

	// Assert
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatal("channel should be closed after context cancellation")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for subscription cancellation")
	}
	b.Publish(store.LogEntry{ID: 1})
}

func TestBroadcasterDropNewestAndNeverBlock(t *testing.T) {
	// Arrange
	b := logging.NewBroadcaster()
	ch, unsub := b.Subscribe(context.Background())
	defer unsub()
	const burst = 1000

	// Act
	for i := 1; i <= burst; i++ {
		b.Publish(store.LogEntry{ID: int64(i)})
	}

	// Assert
	buffered := len(ch)
	if buffered <= 0 || buffered >= burst {
		t.Fatalf("buffered = %d, want 0 < buffered < %d", buffered, burst)
	}
	if got, want := b.Dropped(), uint64(burst-buffered); got != want {
		t.Errorf("Dropped() = %d, want %d", got, want)
	}
	for i := 1; i <= buffered; i++ {
		got := <-ch
		if got.ID != int64(i) {
			t.Fatalf("entry %d = %d, want %d", i, got.ID, i)
		}
	}
	select {
	case got := <-ch:
		t.Fatalf("unexpected extra entry %+v", got)
	default:
	}
}

func TestBroadcasterCloseAndSubscribeAfterClose(t *testing.T) {
	// Arrange
	b := logging.NewBroadcaster()
	ch, unsub := b.Subscribe(context.Background())

	// Act
	b.Close()
	b.Close()
	b.Publish(store.LogEntry{ID: 1})
	unsub()
	unsub()

	// Assert
	if _, ok := <-ch; ok {
		t.Fatal("channel should be closed by Close")
	}
	closedCh, closedUnsub := b.Subscribe(context.Background())
	defer closedUnsub()
	if _, ok := <-closedCh; ok {
		t.Fatal("Subscribe after Close should return a closed channel")
	}
	b.Close()
}

func TestBroadcasterConcurrentPublishSubscribeUnsubscribe(t *testing.T) {
	// Arrange
	b := logging.NewBroadcaster()
	const workers = 8
	const iterations = 50
	var wg sync.WaitGroup

	// Act
	for w := range workers {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			ctx := context.Background()
			for i := range iterations {
				ch, unsub := b.Subscribe(ctx)
				b.Publish(store.LogEntry{ID: int64(worker*iterations + i), Message: fmt.Sprintf("w%d-%d", worker, i)})
				if i%2 == 0 {
					select {
					case <-ch:
					default:
					}
				}
				unsub()
				unsub()
			}
		}(w)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range iterations {
			b.Publish(store.LogEntry{ID: int64(-i - 1)})
		}
	}()
	wg.Wait()

	// Assert
	ch, unsub := b.Subscribe(context.Background())
	defer unsub()
	b.Publish(store.LogEntry{ID: 999})
	if got := <-ch; got.ID != 999 {
		t.Errorf("post-concurrency publish = %+v", got)
	}
	b.Close()
}
