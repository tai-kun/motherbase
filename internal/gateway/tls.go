package gateway

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/caddyserver/certmagic"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

const (
	shutdownTimeout       = 10 * time.Second
	defaultReadTimeout    = 60 * time.Second
	defaultMaxHeaderBytes = 32 << 10
)

// TLSConfig configures gateway TLS termination.
type TLSConfig struct {
	Mode       string
	Email      string
	Domains    []string
	CertFile   string
	KeyFile    string
	StorageDir string
}

// ServerOptions configures Serve.
type ServerOptions struct {
	Addr              string
	Handler           http.Handler
	TLS               TLSConfig
	TLSConfigFunc     func() TLSConfig
	Logger            *slog.Logger
	ReadTimeout       time.Duration
	WriteTimeout      time.Duration
	ReadHeaderTimeout time.Duration
	IdleTimeout       time.Duration
	MaxHeaderBytes    int
	Listen            func(network, address string) (net.Listener, error)
}

// Serve starts an HTTP or HTTPS server until ctx is canceled and then performs
// a graceful shutdown. Returned errors exclude the normal http.ErrServerClosed
// resulting from graceful shutdown.
func Serve(ctx context.Context, opts ServerOptions) error { //nolint:gocritic // public API accepts ServerOptions by value
	if ctx == nil {
		ctx = context.Background()
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	if opts.TLSConfigFunc != nil {
		opts.TLS = opts.TLSConfigFunc()
	}
	mode, err := validateTLSConfig(&opts.TLS)
	if err != nil {
		return err
	}
	if strings.TrimSpace(opts.Addr) == "" {
		return errors.New("gateway: listen address is required")
	}
	handler := opts.Handler
	if handler == nil {
		handler = http.NotFoundHandler()
	}
	listen := opts.Listen
	if listen == nil {
		listen = net.Listen
	}

	var tlsConfig *tls.Config
	var acmeRuntime *acmeRuntime
	var cleanup func()
	switch mode {
	case "custom":
		cfgFn := opts.TLSConfigFunc
		if cfgFn == nil {
			initial := opts.TLS
			cfgFn = func() TLSConfig { return initial }
		}
		reloader := &certificateReloader{cfg: cfgFn}
		if _, loadErr := reloader.load(); loadErr != nil {
			return loadErr
		}
		tlsConfig = &tls.Config{
			MinVersion:     tls.VersionTLS12,
			GetCertificate: reloader.getCertificate,
			NextProtos:     []string{"h2", "http/1.1"},
		}
	case "acme":
		runtime, runtimeErr := newACMERuntime(&opts.TLS, logger)
		if runtimeErr != nil {
			return runtimeErr
		}
		acmeRuntime = runtime
		cleanup = runtime.cache.Stop
	}
	if cleanup != nil {
		defer cleanup()
	}

	listener, err := listen("tcp", opts.Addr)
	if err != nil {
		return fmt.Errorf("gateway: listen: %w", err)
	}
	if acmeRuntime != nil {
		if port := resolvedPort(listener, opts.Addr); port > 0 {
			acmeRuntime.configureChallengePorts(port)
		}
		tlsConfig = acmeRuntime.tlsConfig
		handler = acmeRuntime.HTTPChallengeHandler(handler)
		listener = newHTTPOrTLSListener(listener, tlsConfig)
	} else if tlsConfig != nil {
		listener = tls.NewListener(listener, tlsConfig)
	}

	maxHeaderBytes := opts.MaxHeaderBytes
	if maxHeaderBytes <= 0 {
		maxHeaderBytes = defaultMaxHeaderBytes
	}
	server := &http.Server{
		Addr:              opts.Addr,
		Handler:           handler,
		ReadHeaderTimeout: durationOrDefault(opts.ReadHeaderTimeout, 10*time.Second),
		ReadTimeout:       durationOrDefault(opts.ReadTimeout, defaultReadTimeout),
		IdleTimeout:       durationOrDefault(opts.IdleTimeout, 120*time.Second),
		MaxHeaderBytes:    maxHeaderBytes,
	}
	if opts.WriteTimeout > 0 {
		server.WriteTimeout = opts.WriteTimeout
	}

	done := make(chan struct{})
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		select {
		case <-ctx.Done():
			shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
			defer cancel()
			if shutdownErr := server.Shutdown(shutdownCtx); shutdownErr != nil {
				logger.Warn("gateway graceful shutdown timed out", "error", shutdownErr)
				_ = server.Close()
			}
		case <-done:
		}
	}()

	serveErrCh := make(chan error, 1)
	go func() {
		serveErrCh <- server.Serve(listener)
	}()
	if acmeRuntime != nil {
		// Serve is already accepting connections so ACME HTTP-01 challenges
		// and readiness probes can reach the gateway while the order runs.
		if manageErr := acmeRuntime.magic.ManageSync(ctx, opts.TLS.Domains); manageErr != nil {
			shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
			if shutdownErr := server.Shutdown(shutdownCtx); shutdownErr != nil {
				logger.Warn("gateway shutdown after ACME failure", "error", shutdownErr)
				_ = server.Close()
			}
			cancel()
			return fmt.Errorf("gateway: acme certificate management: %w", manageErr)
		}
	}
	serveErr := <-serveErrCh
	close(done)
	<-shutdownDone
	if errors.Is(serveErr, http.ErrServerClosed) {
		return nil
	}
	return serveErr
}

func durationOrDefault(value, fallback time.Duration) time.Duration {
	if value <= 0 {
		return fallback
	}
	return value
}

func validateTLSConfig(cfg *TLSConfig) (string, error) {
	mode := cfg.Mode
	if mode == "" {
		mode = "off"
	}
	switch mode {
	case "off":
		return mode, nil
	case "custom":
		if cfg.CertFile == "" {
			return "", errors.New("gateway: tls cert file is required for custom mode")
		}
		if cfg.KeyFile == "" {
			return "", errors.New("gateway: tls key file is required for custom mode")
		}
		return mode, nil
	case "acme":
		if err := validateACMEConfig(cfg); err != nil {
			return "", err
		}
		return mode, nil
	default:
		return "", fmt.Errorf("gateway: unsupported tls mode %q", cfg.Mode)
	}
}

func validateACMEConfig(cfg *TLSConfig) error {
	if strings.TrimSpace(cfg.Email) == "" {
		return errors.New("gateway: acme email is required")
	}
	if len(cfg.Domains) == 0 {
		return errors.New("gateway: at least one acme domain is required")
	}
	for _, domain := range cfg.Domains {
		if domain == "" || strings.ContainsAny(domain, " \t\r\n") {
			return fmt.Errorf("gateway: invalid acme domain %q", domain)
		}
	}
	return nil
}

type certificateReloader struct {
	cfg func() TLSConfig

	mu      sync.Mutex
	certPEM []byte
	keyPEM  []byte
	cert    *tls.Certificate
}

func (r *certificateReloader) load() (*tls.Certificate, error) {
	cfg := r.cfg()
	if cfg.Mode != "" && cfg.Mode != "custom" {
		return nil, fmt.Errorf("gateway: unsupported tls mode %q", cfg.Mode)
	}
	if cfg.CertFile == "" {
		return nil, errors.New("gateway: tls cert file is required for custom mode")
	}
	if cfg.KeyFile == "" {
		return nil, errors.New("gateway: tls key file is required for custom mode")
	}
	certPEM, err := os.ReadFile(cfg.CertFile)
	if err != nil {
		return nil, fmt.Errorf("gateway: load tls certificate: %w", err)
	}
	keyPEM, err := os.ReadFile(cfg.KeyFile)
	if err != nil {
		return nil, fmt.Errorf("gateway: load tls certificate: %w", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cert != nil && bytes.Equal(r.certPEM, certPEM) && bytes.Equal(r.keyPEM, keyPEM) {
		return r.cert, nil
	}
	certificate, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, fmt.Errorf("gateway: load tls certificate: %w", err)
	}
	r.certPEM = certPEM
	r.keyPEM = keyPEM
	r.cert = &certificate
	return r.cert, nil
}

func (r *certificateReloader) getCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	return r.load()
}

type acmeRuntime struct {
	magic     *certmagic.Config
	cache     *certmagic.Cache
	tlsConfig *tls.Config
	issuer    *certmagic.ACMEIssuer
}

func (r *acmeRuntime) configureChallengePorts(port int) {
	if r == nil || r.issuer == nil || port <= 0 || port > 65535 {
		return
	}
	r.issuer.AltHTTPPort = port
	r.issuer.AltTLSALPNPort = port
}

func (r *acmeRuntime) HTTPChallengeHandler(next http.Handler) http.Handler {
	if r == nil || r.issuer == nil {
		return next
	}
	return r.issuer.HTTPChallengeHandler(next)
}

func resolvedPort(listener net.Listener, addr string) int {
	if listener != nil {
		if tcpAddr, ok := listener.Addr().(*net.TCPAddr); ok && tcpAddr.Port > 0 {
			return tcpAddr.Port
		}
		if listenerAddr := listener.Addr(); listenerAddr != nil {
			if _, portText, err := net.SplitHostPort(listenerAddr.String()); err == nil {
				if port, conversionErr := strconv.Atoi(portText); conversionErr == nil && port > 0 {
					return port
				}
			}
		}
	}
	_, portText, err := net.SplitHostPort(addr)
	if err != nil {
		return 0
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port <= 0 {
		return 0
	}
	return port
}

func newACMERuntime(cfg *TLSConfig, logger *slog.Logger) (*acmeRuntime, error) {
	if err := validateACMEConfig(cfg); err != nil {
		return nil, err
	}
	zapLogger := newZapLogger(logger)
	var configPtr atomic.Pointer[certmagic.Config]
	cache := certmagic.NewCache(certmagic.CacheOptions{
		GetConfigForCert: func(certmagic.Certificate) (*certmagic.Config, error) {
			current := configPtr.Load()
			if current == nil {
				return nil, errors.New("gateway: acme config not ready")
			}
			return current, nil
		},
		Logger: zapLogger,
	})
	var storage certmagic.Storage
	if cfg.StorageDir != "" {
		storage = &certmagic.FileStorage{Path: cfg.StorageDir}
	}
	magic := certmagic.New(cache, certmagic.Config{
		Storage: storage,
		Logger:  zapLogger,
	})
	issuer := certmagic.NewACMEIssuer(magic, certmagic.ACMEIssuer{
		Email:  cfg.Email,
		Agreed: true,
		Logger: zapLogger,
	})
	magic.Issuers = []certmagic.Issuer{issuer}
	configPtr.Store(magic)

	tlsConfig := magic.TLSConfig()
	tlsConfig.MinVersion = tls.VersionTLS12
	tlsConfig.NextProtos = append([]string{"h2", "http/1.1"}, tlsConfig.NextProtos...)
	return &acmeRuntime{
		magic:     magic,
		cache:     cache,
		tlsConfig: tlsConfig,
		issuer:    issuer,
	}, nil
}

func newZapLogger(logger *slog.Logger) *zap.Logger {
	if logger == nil {
		return zap.NewNop()
	}
	core := zapcore.NewCore(
		zapcore.NewConsoleEncoder(zap.NewProductionEncoderConfig()),
		zapcore.AddSync(slogZapWriter{logger: logger}),
		zapcore.InfoLevel,
	)
	return zap.New(core)
}

type slogZapWriter struct {
	logger *slog.Logger
}

func (w slogZapWriter) Write(p []byte) (int, error) {
	w.logger.Info(strings.TrimRight(string(p), "\r\n"))
	return len(p), nil
}

func (w slogZapWriter) Sync() error {
	return nil
}
