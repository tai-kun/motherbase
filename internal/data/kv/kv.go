// Package kv provides an in-memory sharded key-value store with TTLs and
// monotonic fencing leases, plus a Connect service handler.
package kv

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tai-kun/motherbase/internal/configspec"
	"github.com/tai-kun/motherbase/internal/principal"
)

const (
	shardCount = 64
	// DefaultMaxKeyBytes is the default maximum key length in bytes.
	DefaultMaxKeyBytes = 512
	// DefaultMaxValueBytes is the default maximum value size in bytes.
	DefaultMaxValueBytes = 1 << 20
	// DefaultMaxTTL is the default maximum TTL for entries and leases.
	DefaultMaxTTL = 30 * 24 * time.Hour
	// DefaultMaxEntriesPerNamespace is the default item+lease entry limit per namespace.
	DefaultMaxEntriesPerNamespace = 10000
	// DefaultMaxBytesPerNamespace is the default total key+value/lease bytes per namespace.
	DefaultMaxBytesPerNamespace = 64 << 20
	// DefaultMaxLeaseNameBytes is the default maximum lease name length in bytes.
	DefaultMaxLeaseNameBytes = 256
	// DefaultMaxLeaseHolderBytes is the default maximum lease holder length in bytes.
	DefaultMaxLeaseHolderBytes = 256
)

var (
	// ErrClosed is returned when the store has been closed.
	ErrClosed = errors.New("kv: store is closed")
	// ErrInvalidKey is returned for an empty key or namespace.
	ErrInvalidKey = errors.New("kv: invalid key")
	// ErrKeyTooLarge is returned when a key exceeds MaxKeyBytes.
	ErrKeyTooLarge = errors.New("kv: key too large")
	// ErrValueTooLarge is returned when a value exceeds MaxValueBytes.
	ErrValueTooLarge = errors.New("kv: value too large")
	// ErrInvalidTTL is returned when a TTL is negative or non-positive where required.
	ErrInvalidTTL = errors.New("kv: invalid ttl")
	// ErrTTLTooLarge is returned when a TTL exceeds MaxTTL.
	ErrTTLTooLarge = errors.New("kv: ttl exceeds maximum")
	// ErrNamespaceFull is returned when a namespace reaches MaxEntriesPerNamespace.
	ErrNamespaceFull = errors.New("kv: namespace entry limit reached")
	// ErrNamespaceBytesFull is returned when a namespace reaches MaxBytesPerNamespace.
	ErrNamespaceBytesFull = errors.New("kv: namespace byte quota reached")
	// ErrLeaseFieldTooLarge is returned when a lease name or holder is too long.
	ErrLeaseFieldTooLarge = errors.New("kv: lease name or holder too large")
	// ErrFenceExhausted is returned when a fencing token cannot be incremented.
	ErrFenceExhausted = errors.New("kv: fencing token exhausted")
)

// FenceSource provides persistent monotonic fencing tokens for lease names.
type FenceSource interface {
	NextKVFence(ctx context.Context, namespace, name string) (int64, error)
}

// Options configures a Store or Service.
type Options struct {
	Spec                   func() *configspec.Spec
	Authz                  principal.Authorizer
	Now                    func() time.Time
	Logger                 *slog.Logger
	JanitorInterval        time.Duration
	MaxKeyBytes            int
	MaxValueBytes          int
	MaxTTL                 time.Duration
	MaxEntriesPerNamespace int
	MaxBytesPerNamespace   int64
	MaxLeaseNameBytes      int
	MaxLeaseHolderBytes    int
	FenceSource            FenceSource
}

type itemKey struct {
	namespace string
	key       string
}

type leaseKey struct {
	namespace string
	name      string
}

type kvEntry struct {
	value     []byte
	expiresAt time.Time
}

type leaseEntry struct {
	leaseID      string
	holder       string
	expiresAt    time.Time
	fencingToken int64
}

type shard struct {
	mu     sync.Mutex
	items  map[itemKey]kvEntry
	leases map[leaseKey]leaseEntry
	fences map[leaseKey]int64
}

type namespaceUsage struct {
	entries int
	bytes   int64
}

// Store is a concurrency-safe sharded in-memory key-value and lease store.
type Store struct {
	shards            [shardCount]shard
	now               func() time.Time
	logger            *slog.Logger
	interval          time.Duration
	stop              chan struct{}
	done              chan struct{}
	closeOnce         sync.Once
	closed            atomic.Bool
	maxKeyBytes       int
	maxValueBytes     int
	maxTTL            time.Duration
	maxEntries        int
	maxBytes          int64
	maxLeaseNameBytes int
	maxLeaseHolderLen int
	fenceSource       FenceSource
	countMu           sync.Mutex
	namespaceUsage    map[string]namespaceUsage
}

var leaseCounter atomic.Uint64

// New creates a Store. If JanitorInterval is positive, a background goroutine
// periodically removes expired entries and leases until Close is called.
func New(opts Options) *Store { //nolint:gocritic // Public API takes Options by value.
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	maxKey := opts.MaxKeyBytes
	if maxKey <= 0 {
		maxKey = DefaultMaxKeyBytes
	}
	maxValue := opts.MaxValueBytes
	if maxValue <= 0 {
		maxValue = DefaultMaxValueBytes
	}
	maxTTL := opts.MaxTTL
	if maxTTL <= 0 {
		maxTTL = DefaultMaxTTL
	}
	maxEntries := opts.MaxEntriesPerNamespace
	if maxEntries <= 0 {
		maxEntries = DefaultMaxEntriesPerNamespace
	}
	maxBytes := opts.MaxBytesPerNamespace
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBytesPerNamespace
	}
	maxLeaseName := opts.MaxLeaseNameBytes
	if maxLeaseName <= 0 {
		maxLeaseName = DefaultMaxLeaseNameBytes
	}
	maxLeaseHolder := opts.MaxLeaseHolderBytes
	if maxLeaseHolder <= 0 {
		maxLeaseHolder = DefaultMaxLeaseHolderBytes
	}
	s := &Store{
		now:               now,
		logger:            logger,
		interval:          opts.JanitorInterval,
		maxKeyBytes:       maxKey,
		maxValueBytes:     maxValue,
		maxTTL:            maxTTL,
		maxEntries:        maxEntries,
		maxBytes:          maxBytes,
		maxLeaseNameBytes: maxLeaseName,
		maxLeaseHolderLen: maxLeaseHolder,
		fenceSource:       opts.FenceSource,
		namespaceUsage:    make(map[string]namespaceUsage),
	}
	for i := range s.shards {
		s.shards[i].items = make(map[itemKey]kvEntry)
		s.shards[i].leases = make(map[leaseKey]leaseEntry)
		s.shards[i].fences = make(map[leaseKey]int64)
	}
	if s.interval > 0 {
		s.stop = make(chan struct{})
		s.done = make(chan struct{})
		go s.janitor()
	}
	return s
}

func (s *Store) janitor() {
	defer close(s.done)
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-ticker.C:
			if removed := s.sweep(); removed > 0 {
				s.logger.Debug("kv janitor removed expired entries", "count", removed)
			}
		}
	}
}

// Close stops the background janitor and rejects later operations. It is safe
// to call more than once.
func (s *Store) Close() error {
	s.closeOnce.Do(func() {
		s.closed.Store(true)
		if s.stop != nil {
			close(s.stop)
			<-s.done
		}
	})
	return nil
}

func (s *Store) shardFor(namespace, id string) *shard {
	h := fnv.New64a()
	_, _ = h.Write([]byte(namespace))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(id))
	return &s.shards[h.Sum64()%shardCount]
}

func itemEntryBytes(key string, value []byte) int64 {
	return int64(len(key) + len(value))
}

func leaseEntryBytes(name, holder string) int64 {
	return int64(len(name) + len(holder))
}

func (s *Store) adjustNamespace(namespace string, entryDelta int, byteDelta int64) error {
	s.countMu.Lock()
	defer s.countMu.Unlock()
	current := s.namespaceUsage[namespace]
	nextEntries := current.entries + entryDelta
	nextBytes := current.bytes + byteDelta
	if nextEntries < 0 {
		nextEntries = 0
	}
	if nextBytes < 0 {
		nextBytes = 0
	}
	if entryDelta > 0 && nextEntries > s.maxEntries {
		return ErrNamespaceFull
	}
	if byteDelta > 0 && nextBytes > s.maxBytes {
		return ErrNamespaceBytesFull
	}
	if nextEntries == 0 {
		delete(s.namespaceUsage, namespace)
		return nil
	}
	s.namespaceUsage[namespace] = namespaceUsage{entries: nextEntries, bytes: nextBytes}
	return nil
}

func (s *Store) releaseItem(namespace, key string, value []byte) {
	_ = s.adjustNamespace(namespace, -1, -itemEntryBytes(key, value))
}

func (s *Store) releaseLease(namespace, name, holder string) {
	_ = s.adjustNamespace(namespace, -1, -leaseEntryBytes(name, holder))
}

func (s *Store) sweep() int {
	if s.closed.Load() {
		return 0
	}
	now := s.now()
	removed := 0
	for i := range s.shards {
		sh := &s.shards[i]
		sh.mu.Lock()
		for k, entry := range sh.items {
			if !entry.expiresAt.IsZero() && !now.Before(entry.expiresAt) {
				delete(sh.items, k)
				s.releaseItem(k.namespace, k.key, entry.value)
				removed++
			}
		}
		for k, lease := range sh.leases {
			if !now.Before(lease.expiresAt) {
				delete(sh.leases, k)
				s.releaseLease(k.namespace, k.name, lease.holder)
				removed++
			}
		}
		sh.mu.Unlock()
	}
	return removed
}

func cloneBytes(value []byte) []byte {
	if value == nil {
		return nil
	}
	out := make([]byte, len(value))
	copy(out, value)
	return out
}

// Lookup returns a copy of the value for namespace/key, its expiry, and whether
// it exists. Expired entries are treated as missing and removed lazily.
func (s *Store) Lookup(namespace, key string) (value []byte, expiresAt time.Time, found bool, err error) {
	if s.closed.Load() {
		return nil, time.Time{}, false, ErrClosed
	}
	now := s.now()
	sh := s.shardFor(namespace, key)
	k := itemKey{namespace: namespace, key: key}
	sh.mu.Lock()
	defer sh.mu.Unlock()
	entry, ok := sh.items[k]
	if !ok {
		return nil, time.Time{}, false, nil
	}
	if !entry.expiresAt.IsZero() && !now.Before(entry.expiresAt) {
		delete(sh.items, k)
		s.releaseItem(namespace, key, entry.value)
		return nil, time.Time{}, false, nil
	}
	return cloneBytes(entry.value), entry.expiresAt, true, nil
}

// Put stores a copy of value with an optional TTL and validates key, value,
// TTL, and namespace quota limits. A TTL of zero stores the entry without expiry.
func (s *Store) Put(namespace, key string, value []byte, ttl time.Duration) (time.Time, error) {
	if s.closed.Load() {
		return time.Time{}, ErrClosed
	}
	if key == "" {
		return time.Time{}, ErrInvalidKey
	}
	if len(key) > s.maxKeyBytes {
		return time.Time{}, ErrKeyTooLarge
	}
	if len(value) > s.maxValueBytes {
		return time.Time{}, ErrValueTooLarge
	}
	if int64(len(key)+len(value)) > s.maxBytes {
		return time.Time{}, ErrNamespaceBytesFull
	}
	if ttl < 0 {
		return time.Time{}, ErrInvalidTTL
	}
	if ttl > s.maxTTL {
		return time.Time{}, ErrTTLTooLarge
	}
	now := s.now()
	stored := cloneBytes(value)
	if stored == nil {
		stored = []byte{}
	}
	var expiresAt time.Time
	if ttl > 0 {
		expiresAt = now.Add(ttl)
	}
	sh := s.shardFor(namespace, key)
	k := itemKey{namespace: namespace, key: key}
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if s.closed.Load() {
		return time.Time{}, ErrClosed
	}
	existing, exists := sh.items[k]
	entryDelta := 1
	byteDelta := itemEntryBytes(key, stored)
	if exists {
		entryDelta = 0
		byteDelta = itemEntryBytes(key, stored) - itemEntryBytes(key, existing.value)
	}
	if err := s.adjustNamespace(namespace, entryDelta, byteDelta); err != nil {
		return time.Time{}, err
	}
	sh.items[k] = kvEntry{value: stored, expiresAt: expiresAt}
	return expiresAt, nil
}

// Remove deletes namespace/key and reports whether a live entry existed.
func (s *Store) Remove(namespace, key string) (bool, error) {
	if s.closed.Load() {
		return false, ErrClosed
	}
	now := s.now()
	sh := s.shardFor(namespace, key)
	k := itemKey{namespace: namespace, key: key}
	sh.mu.Lock()
	defer sh.mu.Unlock()
	entry, ok := sh.items[k]
	if !ok {
		return false, nil
	}
	delete(sh.items, k)
	s.releaseItem(namespace, key, entry.value)
	if !entry.expiresAt.IsZero() && !now.Before(entry.expiresAt) {
		return false, nil
	}
	return true, nil
}

// PurgeNamespace removes all items, leases, and fences for namespace, including
// persisted fence rows when the fence source supports DeleteKVFences.
func (s *Store) PurgeNamespace(ctx context.Context, namespace string) error {
	if s.closed.Load() {
		return ErrClosed
	}
	if namespace == "" {
		return ErrInvalidKey
	}
	if ctx == nil {
		ctx = context.Background()
	}
	for i := range s.shards {
		sh := &s.shards[i]
		sh.mu.Lock()
		for k, entry := range sh.items {
			if k.namespace == namespace {
				delete(sh.items, k)
				s.releaseItem(k.namespace, k.key, entry.value)
			}
		}
		for k, lease := range sh.leases {
			if k.namespace == namespace {
				delete(sh.leases, k)
				s.releaseLease(k.namespace, k.name, lease.holder)
			}
		}
		for k := range sh.fences {
			if k.namespace == namespace {
				delete(sh.fences, k)
			}
		}
		sh.mu.Unlock()
	}
	s.countMu.Lock()
	delete(s.namespaceUsage, namespace)
	s.countMu.Unlock()
	if purger, ok := s.fenceSource.(interface {
		DeleteKVFences(ctx context.Context, namespace string) error
	}); ok {
		if err := purger.DeleteKVFences(ctx, namespace); err != nil {
			return err
		}
	}
	return nil
}

func newLeaseID() string {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err == nil {
		return hex.EncodeToString(buf[:])
	}
	return fmt.Sprintf("%x%08x", time.Now().UnixNano(), leaseCounter.Add(1))
}

// AcquireLease attempts to acquire the named lease using the configured fence
// source (or an in-memory fallback). It returns the new lease ID, fencing
// token, expiry, and whether acquisition succeeded.
func (s *Store) AcquireLease(ctx context.Context, namespace, name, holder string, ttl time.Duration) (leaseID string, fencingToken int64, expiresAt time.Time, acquired bool, err error) {
	if s.closed.Load() {
		return "", 0, time.Time{}, false, ErrClosed
	}
	if ttl <= 0 {
		return "", 0, time.Time{}, false, ErrInvalidTTL
	}
	if ttl > s.maxTTL {
		return "", 0, time.Time{}, false, ErrTTLTooLarge
	}
	if name == "" || holder == "" {
		return "", 0, time.Time{}, false, nil
	}
	if len(name) > s.maxLeaseNameBytes || len(holder) > s.maxLeaseHolderLen {
		return "", 0, time.Time{}, false, ErrLeaseFieldTooLarge
	}
	if ctx == nil {
		ctx = context.Background()
	}
	now := s.now()
	sh := s.shardFor(namespace, name)
	k := leaseKey{namespace: namespace, name: name}
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if s.closed.Load() {
		return "", 0, time.Time{}, false, ErrClosed
	}
	existing, ok := sh.leases[k]
	if ok && now.Before(existing.expiresAt) {
		return "", 0, time.Time{}, false, nil
	}
	entryDelta := 1
	newLeaseBytes := leaseEntryBytes(name, holder)
	byteDelta := newLeaseBytes
	if ok {
		entryDelta = 0
		byteDelta = newLeaseBytes - leaseEntryBytes(name, existing.holder)
	}
	if adjustErr := s.adjustNamespace(namespace, entryDelta, byteDelta); adjustErr != nil {
		return "", 0, time.Time{}, false, adjustErr
	}
	rollback := func() {
		if resetErr := s.adjustNamespace(namespace, -entryDelta, -byteDelta); resetErr != nil {
			s.logger.Error("kv lease quota rollback failed", "namespace", namespace, "error", resetErr)
		}
	}
	var fence int64
	if s.fenceSource != nil {
		token, fenceErr := s.fenceSource.NextKVFence(ctx, namespace, name)
		if fenceErr != nil {
			rollback()
			return "", 0, time.Time{}, false, fenceErr
		}
		if token <= 0 {
			rollback()
			return "", 0, time.Time{}, false, fmt.Errorf("%w: non-positive token", ErrFenceExhausted)
		}
		fence = token
	} else {
		current := sh.fences[k]
		if current == math.MaxInt64 {
			rollback()
			return "", 0, time.Time{}, false, ErrFenceExhausted
		}
		fence = current + 1
		sh.fences[k] = fence
	}
	leaseID = newLeaseID()
	for leaseID == "" {
		leaseID = newLeaseID()
	}
	expiresAt = now.Add(ttl)
	sh.leases[k] = leaseEntry{
		leaseID:      leaseID,
		holder:       holder,
		expiresAt:    expiresAt,
		fencingToken: fence,
	}
	return leaseID, fence, expiresAt, true, nil
}

// RenewLease extends a matching active lease and reports success.
func (s *Store) RenewLease(namespace, name, leaseID string, ttl time.Duration) (time.Time, bool, error) {
	if s.closed.Load() {
		return time.Time{}, false, ErrClosed
	}
	if ttl <= 0 {
		return time.Time{}, false, ErrInvalidTTL
	}
	if ttl > s.maxTTL {
		return time.Time{}, false, ErrTTLTooLarge
	}
	if leaseID == "" {
		return time.Time{}, false, nil
	}
	now := s.now()
	sh := s.shardFor(namespace, name)
	k := leaseKey{namespace: namespace, name: name}
	sh.mu.Lock()
	defer sh.mu.Unlock()
	existing, ok := sh.leases[k]
	if !ok {
		return time.Time{}, false, nil
	}
	if !now.Before(existing.expiresAt) {
		delete(sh.leases, k)
		s.releaseLease(namespace, name, existing.holder)
		return time.Time{}, false, nil
	}
	if existing.leaseID != leaseID {
		return time.Time{}, false, nil
	}
	expiresAt := now.Add(ttl)
	existing.expiresAt = expiresAt
	sh.leases[k] = existing
	return expiresAt, true, nil
}

// ReleaseLease releases a matching active lease and reports success.
func (s *Store) ReleaseLease(namespace, name, leaseID string) (bool, error) {
	if s.closed.Load() {
		return false, ErrClosed
	}
	if leaseID == "" {
		return false, nil
	}
	now := s.now()
	sh := s.shardFor(namespace, name)
	k := leaseKey{namespace: namespace, name: name}
	sh.mu.Lock()
	defer sh.mu.Unlock()
	existing, ok := sh.leases[k]
	if !ok {
		return false, nil
	}
	if !now.Before(existing.expiresAt) {
		delete(sh.leases, k)
		s.releaseLease(namespace, name, existing.holder)
		return false, nil
	}
	if existing.leaseID != leaseID {
		return false, nil
	}
	delete(sh.leases, k)
	s.releaseLease(namespace, name, existing.holder)
	return true, nil
}
