package isolate

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/tai-kun/motherbase/internal/runtime/protocol"
)

type noopCache[K comparable, V any] struct{}

func (noopCache[K, V]) Get(K) (V, bool) {
	var zero V
	return zero, false
}

func (noopCache[K, V]) Set(K, V) {}

func (noopCache[K, V]) Delete(K) {}

type configCacheValue struct {
	cfg         *protocol.IsolateRuntimeConfig
	fingerprint string
}

type configCacheEntry struct {
	value     configCacheValue
	expiresAt time.Time
}

type configTTLCache struct {
	ttl     time.Duration
	entries map[string]configCacheEntry
}

func newConfigTTLCache(ttl time.Duration) *configTTLCache {
	return &configTTLCache{
		ttl:     ttl,
		entries: make(map[string]configCacheEntry),
	}
}

func (c *configTTLCache) Get(key string) (configCacheValue, bool) {
	entry, ok := c.entries[key]
	if !ok {
		return configCacheValue{}, false
	}
	if !time.Now().Before(entry.expiresAt) {
		delete(c.entries, key)
		return configCacheValue{}, false
	}
	return entry.value, true
}

func (c *configTTLCache) Set(key string, value configCacheValue) {
	c.entries[key] = configCacheEntry{
		value:     value,
		expiresAt: time.Now().Add(c.ttl),
	}
}

func (c *configTTLCache) Delete(key string) {
	delete(c.entries, key)
}

type configFetchError struct {
	status int
	err    error
}

func (e *configFetchError) Error() string {
	if e.err == nil {
		return ""
	}
	return e.err.Error()
}

func (e *configFetchError) Unwrap() error {
	return e.err
}

func (s *Server) fetchIsolateConfigCached(ctx context.Context, workload, digest string) (cfg *protocol.IsolateRuntimeConfig, fingerprint string, status int, err error) {
	key := workload + "\x00" + digest
	val, err := s.configGroup.Do(ctx, key, func(fnCtx context.Context) (configCacheValue, error) {
		fetched, fetchStatus, fetchErr := s.fetchIsolateConfig(fnCtx, workload, digest)
		if fetchErr != nil {
			return configCacheValue{}, &configFetchError{status: fetchStatus, err: fetchErr}
		}
		if fetched == nil {
			return configCacheValue{}, &configFetchError{status: fetchStatus, err: errors.New("isolate config is nil")}
		}
		return configCacheValue{
			cfg:         fetched,
			fingerprint: configFingerprint(fetched),
		}, nil
	})
	if err != nil {
		var fetchErr *configFetchError
		if errors.As(err, &fetchErr) {
			return nil, "", fetchErr.status, fetchErr.err
		}
		return nil, "", http.StatusBadGateway, err
	}
	return val.cfg, val.fingerprint, http.StatusOK, nil
}
