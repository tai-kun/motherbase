package app

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/tai-kun/motherbase/internal/runtime/pod"
)

const (
	defaultPodDataDir         = "./data"
	defaultPodListen          = ":8080"
	defaultPodNodeBin         = "node"
	defaultPodShutdownTimeout = 10 * time.Second
)

// PodWrapperOptions holds the resolved startup configuration for the pod-wrapper role.
type PodWrapperOptions struct {
	DataDir          string
	ControlURL       string
	ControlCAFile    string
	Workload         string
	ListenAddr       string
	ProbeListen      string
	WorkloadToken    string
	NodeBin          string
	ShutdownTimeout  time.Duration
	MemoryLimitBytes int64
}

// ParsePodWrapperOptions resolves pod-wrapper options from flags and
// environment variables. Flags take precedence over environment values.
func ParsePodWrapperOptions(args []string, getenv func(string) string) (PodWrapperOptions, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	var opts PodWrapperOptions
	fs := flag.NewFlagSet("pod-wrapper", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	if err := bindPodWrapperFlags(fs, &opts, getenv); err != nil {
		return PodWrapperOptions{}, err
	}
	if err := fs.Parse(args); err != nil {
		return PodWrapperOptions{}, err
	}
	if fs.NArg() > 0 {
		return PodWrapperOptions{}, fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}

	opts.DataDir = strings.TrimSpace(opts.DataDir)
	if opts.DataDir == "" {
		return PodWrapperOptions{}, errors.New("data-dir is required")
	}
	normalizedControlURL, err := validateHTTPURL(opts.ControlURL, "control-url")
	if err != nil {
		return PodWrapperOptions{}, err
	}
	opts.ControlURL = normalizedControlURL
	opts.Workload = strings.TrimSpace(opts.Workload)
	if opts.Workload == "" {
		return PodWrapperOptions{}, errors.New("workload is required: pass --workload or set MOTHERBASE_WORKLOAD")
	}
	opts.ListenAddr = strings.TrimSpace(opts.ListenAddr)
	if opts.ListenAddr == "" {
		return PodWrapperOptions{}, errors.New("listen address is required")
	}
	opts.ProbeListen = strings.TrimSpace(opts.ProbeListen)
	opts.WorkloadToken = strings.TrimSpace(getenv("MOTHERBASE_WORKLOAD_TOKEN"))
	if opts.WorkloadToken == "" {
		return PodWrapperOptions{}, errors.New("MOTHERBASE_WORKLOAD_TOKEN is required")
	}
	opts.NodeBin = strings.TrimSpace(opts.NodeBin)
	if opts.NodeBin == "" {
		opts.NodeBin = defaultPodNodeBin
	}
	if opts.ShutdownTimeout <= 0 {
		return PodWrapperOptions{}, errors.New("shutdown-timeout must be positive")
	}
	if opts.MemoryLimitBytes < 0 {
		return PodWrapperOptions{}, errors.New("memory-limit-bytes must not be negative")
	}
	return opts, nil
}

func bindPodWrapperFlags(fs *flag.FlagSet, opts *PodWrapperOptions, getenv func(string) string) error {
	fs.StringVar(&opts.DataDir, "data-dir", envOr(getenv, "MOTHERBASE_DATA_DIR", defaultPodDataDir), "data directory (env MOTHERBASE_DATA_DIR)")
	fs.StringVar(&opts.ControlURL, "control-url", envOr(getenv, "MOTHERBASE_CONTROL_URL", ""), "control plane URL (env MOTHERBASE_CONTROL_URL)")
	fs.StringVar(&opts.ControlCAFile, "control-ca-file", envOr(getenv, "MOTHERBASE_CONTROL_CA_FILE", ""), "CA certificate for the control plane TLS connection (env MOTHERBASE_CONTROL_CA_FILE)")
	fs.StringVar(&opts.Workload, "workload", envOr(getenv, "MOTHERBASE_WORKLOAD", ""), "workload name (env MOTHERBASE_WORKLOAD)")
	fs.StringVar(&opts.ListenAddr, "listen", envOr(getenv, "MOTHERBASE_LISTEN", defaultPodListen), "listen address (env MOTHERBASE_LISTEN)")
	fs.StringVar(&opts.ProbeListen, "probe-listen", envOr(getenv, "MOTHERBASE_PROBE_LISTEN", ""), "dedicated probe listen address, empty disables (env MOTHERBASE_PROBE_LISTEN)")
	fs.StringVar(&opts.NodeBin, "node-bin", envOr(getenv, "MOTHERBASE_NODE_BIN", defaultPodNodeBin), "node binary path (env MOTHERBASE_NODE_BIN)")
	shutdownDefault, err := envDuration(getenv, "MOTHERBASE_SHUTDOWN_TIMEOUT", defaultPodShutdownTimeout)
	if err != nil {
		return err
	}
	fs.DurationVar(&opts.ShutdownTimeout, "shutdown-timeout", shutdownDefault, "graceful shutdown timeout (env MOTHERBASE_SHUTDOWN_TIMEOUT)")
	memoryDefault, err := envInt64(getenv, "MOTHERBASE_MEMORY_LIMIT_BYTES", 0)
	if err != nil {
		return err
	}
	fs.Int64Var(&opts.MemoryLimitBytes, "memory-limit-bytes", memoryDefault, "child memory limit in bytes, 0 disables wrapper RSS guard and relies on cgroup limits (env MOTHERBASE_MEMORY_LIMIT_BYTES)")
	return nil
}

// RunPodWrapper runs the pod workload wrapper and maps child exit codes to the
// returned exit code. Returns a non-nil error for wrapper failures.
//
//nolint:gocritic // Role runner accepts resolved options by value.
func RunPodWrapper(ctx context.Context, opts PodWrapperOptions) (int, error) {
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	err := pod.Run(ctx, pod.Options{
		Workload:         opts.Workload,
		DataDir:          opts.DataDir,
		ControlURL:       opts.ControlURL,
		ControlCAFile:    opts.ControlCAFile,
		ListenAddr:       opts.ListenAddr,
		ProbeListen:      opts.ProbeListen,
		WorkloadToken:    opts.WorkloadToken,
		NodeBin:          opts.NodeBin,
		ShutdownTimeout:  opts.ShutdownTimeout,
		MemoryLimitBytes: opts.MemoryLimitBytes,
		Logger:           logger,
	})
	return podExitResult(err)
}

func podExitResult(err error) (int, error) {
	if err == nil {
		return 0, nil
	}
	var exitErr *pod.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.Code, nil
	}
	return 1, err
}
