package isolate

import (
	"context"
	"net/http"
	"time"

	"github.com/tai-kun/motherbase/internal/runtime/protocol"
)

type configCacheEntry struct {
	cfg         *protocol.IsolateRuntimeConfig
	fingerprint string
	expiresAt   time.Time
}

type configFlight struct {
	done        chan struct{}
	cfg         *protocol.IsolateRuntimeConfig
	fingerprint string
	status      int
	err         error
}

func (s *Server) fetchIsolateConfigCached(ctx context.Context, workload, digest string) (cfg *protocol.IsolateRuntimeConfig, fingerprint string, status int, err error) {
	key := workload + "\x00" + digest
	s.configMu.Lock()
	if entry := s.configCache[key]; entry != nil && time.Now().Before(entry.expiresAt) {
		s.configMu.Unlock()
		return entry.cfg, entry.fingerprint, http.StatusOK, nil
	}
	if flight := s.configFlights[key]; flight != nil {
		s.configMu.Unlock()
		select {
		case <-flight.done:
			return flight.cfg, flight.fingerprint, flight.status, flight.err
		case <-ctx.Done():
			return nil, "", http.StatusBadGateway, ctx.Err()
		}
	}
	flight := &configFlight{done: make(chan struct{})}
	s.configFlights[key] = flight
	s.configMu.Unlock()

	cfg, status, err = s.fetchIsolateConfig(ctx, workload, digest)
	fingerprint = ""
	if err == nil && cfg != nil {
		fingerprint = configFingerprint(cfg)
	}
	flight.cfg = cfg
	flight.fingerprint = fingerprint
	flight.status = status
	flight.err = err

	s.configMu.Lock()
	if err == nil && cfg != nil {
		s.configCache[key] = &configCacheEntry{
			cfg:         cfg,
			fingerprint: fingerprint,
			expiresAt:   time.Now().Add(s.opts.ConfigCacheTTL),
		}
	}
	delete(s.configFlights, key)
	close(flight.done)
	s.configMu.Unlock()
	return cfg, fingerprint, status, err
}
