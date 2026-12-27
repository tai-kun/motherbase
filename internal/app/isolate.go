package app

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/tai-kun/motherbase/internal/runtime/isolate"
)

const (
	defaultIsolateDataDir     = "./data"
	defaultIsolateListen      = ":8082"
	defaultIsolateProbeListen = ":8083"
	defaultIsolateControlURL  = "http://motherbase-control:8080"
	defaultWorkerdBin         = "workerd"
	isolateShutdownTimeout    = 15 * time.Second
)

// IsolateRunnerOptions holds the resolved startup configuration for the isolate-runner role.
type IsolateRunnerOptions struct {
	DataDir        string
	Listen         string
	ProbeListen    string
	ControlURL     string
	InternalSecret string
	ControlCAFile  string
	WorkerdBin     string
	RuntimeDir     string
}

// ParseIsolateRunnerOptions resolves isolate-runner options from flags and
// environment variables. Flags take precedence over environment values.
func ParseIsolateRunnerOptions(args []string, getenv func(string) string) (IsolateRunnerOptions, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	var opts IsolateRunnerOptions
	fs := flag.NewFlagSet("isolate-runner", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	bindIsolateRunnerFlags(fs, &opts, getenv)
	if err := fs.Parse(args); err != nil {
		return IsolateRunnerOptions{}, err
	}
	if fs.NArg() > 0 {
		return IsolateRunnerOptions{}, fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}

	opts.DataDir = strings.TrimSpace(opts.DataDir)
	if opts.DataDir == "" {
		return IsolateRunnerOptions{}, errors.New("data-dir is required")
	}
	opts.Listen = strings.TrimSpace(opts.Listen)
	if opts.Listen == "" {
		return IsolateRunnerOptions{}, errors.New("listen address is required")
	}
	opts.ProbeListen = strings.TrimSpace(opts.ProbeListen)
	if opts.ProbeListen == "" {
		return IsolateRunnerOptions{}, errors.New("probe-listen address is required")
	}
	normalizedControlURL, err := validateHTTPURL(opts.ControlURL, "control-url")
	if err != nil {
		return IsolateRunnerOptions{}, err
	}
	opts.ControlURL = normalizedControlURL
	opts.InternalSecret = strings.TrimSpace(opts.InternalSecret)
	if opts.InternalSecret == "" {
		return IsolateRunnerOptions{}, errors.New("internal-secret is required: pass --internal-secret or set MOTHERBASE_INTERNAL_SECRET")
	}
	opts.WorkerdBin = strings.TrimSpace(opts.WorkerdBin)
	if opts.WorkerdBin == "" {
		opts.WorkerdBin = defaultWorkerdBin
	}
	opts.RuntimeDir = strings.TrimSpace(opts.RuntimeDir)
	return opts, nil
}

func bindIsolateRunnerFlags(fs *flag.FlagSet, opts *IsolateRunnerOptions, getenv func(string) string) {
	fs.StringVar(&opts.DataDir, "data-dir", envOr(getenv, "MOTHERBASE_DATA_DIR", defaultIsolateDataDir), "data directory (env MOTHERBASE_DATA_DIR)")
	fs.StringVar(&opts.Listen, "listen", envOr(getenv, "MOTHERBASE_LISTEN", defaultIsolateListen), "listen address (env MOTHERBASE_LISTEN)")
	fs.StringVar(&opts.ProbeListen, "probe-listen", envOr(getenv, "MOTHERBASE_PROBE_LISTEN", defaultIsolateProbeListen), "probe listen address (env MOTHERBASE_PROBE_LISTEN)")
	fs.StringVar(&opts.ControlURL, "control-url", envOr(getenv, "MOTHERBASE_CONTROL_URL", defaultIsolateControlURL), "control plane URL (env MOTHERBASE_CONTROL_URL)")
	fs.StringVar(&opts.ControlCAFile, "control-ca-file", envOr(getenv, "MOTHERBASE_CONTROL_CA_FILE", ""), "CA certificate for the control plane TLS connection (env MOTHERBASE_CONTROL_CA_FILE)")
	fs.StringVar(&opts.InternalSecret, "internal-secret", getenv("MOTHERBASE_INTERNAL_SECRET"), "internal secret shared with control (env MOTHERBASE_INTERNAL_SECRET)")
	fs.StringVar(&opts.WorkerdBin, "workerd-bin", envOr(getenv, "MOTHERBASE_WORKERD_BIN", defaultWorkerdBin), "workerd binary path (env MOTHERBASE_WORKERD_BIN)")
	fs.StringVar(&opts.RuntimeDir, "runtime-dir", envOr(getenv, "MOTHERBASE_RUNTIME_DIR", ""), "writable runtime directory (env MOTHERBASE_RUNTIME_DIR)")
}

// RunIsolateRunner constructs and serves the isolate runtime until ctx is canceled.
//
//nolint:gocritic // Role runner accepts resolved options by value.
func RunIsolateRunner(ctx context.Context, opts IsolateRunnerOptions) error {
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	srv, err := isolate.New(isolate.Options{
		DataDir:        opts.DataDir,
		ControlURL:     opts.ControlURL,
		InternalSecret: opts.InternalSecret,
		ControlCAFile:  opts.ControlCAFile,
		WorkerdBin:     opts.WorkerdBin,
		RuntimeDir:     opts.RuntimeDir,
		Logger:         logger,
	})
	if err != nil {
		return err
	}

	listener, err := net.Listen("tcp", opts.Listen)
	if err != nil {
		_ = closeIsolateServer(srv)
		return fmt.Errorf("isolate-runner: listen: %w", err)
	}
	probeAddr := strings.TrimSpace(opts.ProbeListen)
	if probeAddr == "" {
		probeAddr = defaultIsolateProbeListen
	}
	probeListener, err := net.Listen("tcp", probeAddr)
	if err != nil {
		_ = listener.Close()
		_ = closeIsolateServer(srv)
		return fmt.Errorf("isolate-runner: listen probe: %w", err)
	}
	httpServer := &http.Server{
		Addr:              opts.Listen,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       120 * time.Second,
		MaxHeaderBytes:    32 << 10,
		IdleTimeout:       120 * time.Second,
	}
	probeServer := &http.Server{
		Addr:              probeAddr,
		Handler:           srv.ProbeHandler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		MaxHeaderBytes:    32 << 10,
		IdleTimeout:       30 * time.Second,
	}
	serveErrCh := make(chan error, 2)
	go func() {
		serveErrCh <- httpServer.Serve(listener)
	}()
	go func() {
		serveErrCh <- probeServer.Serve(probeListener)
	}()
	logger.Info("isolate runner listening", "addr", listener.Addr().String())
	logger.Info("isolate probe listening", "addr", probeListener.Addr().String())

	var serveErr error
	select {
	case serveErr = <-serveErrCh:
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), isolateShutdownTimeout)
	var (
		shutdownWG    sync.WaitGroup
		shutdownErr   error
		shutdownErrMu sync.Mutex
	)
	shutdownWG.Add(2)
	go func() {
		defer shutdownWG.Done()
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			shutdownErrMu.Lock()
			shutdownErr = errors.Join(shutdownErr, err)
			shutdownErrMu.Unlock()
		}
	}()
	go func() {
		defer shutdownWG.Done()
		if err := probeServer.Shutdown(shutdownCtx); err != nil {
			shutdownErrMu.Lock()
			shutdownErr = errors.Join(shutdownErr, err)
			shutdownErrMu.Unlock()
		}
	}()
	shutdownWG.Wait()
	cancel()
	if shutdownErr != nil {
		_ = httpServer.Close()
		_ = probeServer.Close()
	}
	otherServeErr := <-serveErrCh
	serveErr = errors.Join(ignoreServerClosed(serveErr), ignoreServerClosed(otherServeErr))
	closeErr := closeIsolateServer(srv)

	if serveErr != nil {
		if closeErr != nil {
			return errors.Join(fmt.Errorf("isolate-runner: serve: %w", serveErr), closeErr)
		}
		return fmt.Errorf("isolate-runner: serve: %w", serveErr)
	}
	if closeErr != nil {
		return fmt.Errorf("isolate-runner: close: %w", closeErr)
	}
	if shutdownErr != nil {
		return fmt.Errorf("isolate-runner: shutdown: %w", shutdownErr)
	}
	return nil
}

func ignoreServerClosed(err error) error {
	if err == nil || errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func closeIsolateServer(srv *isolate.Server) error {
	ctx, cancel := context.WithTimeout(context.Background(), isolateShutdownTimeout)
	defer cancel()
	return srv.Close(ctx)
}
