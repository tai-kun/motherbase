package pod

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/tai-kun/motherbase/internal/runtime/procutil"
	"github.com/tai-kun/motherbase/internal/runtime/protocol"
)

const defaultMaxPodArtifactBytes = int64(512 << 20)

// systemCABundlePaths are candidate system root CA bundle files; the first
// readable one is combined with the internal CA for SSL_CERT_FILE.
var systemCABundlePaths = []string{
	"/etc/ssl/certs/ca-certificates.crt",
	"/etc/pki/tls/certs/ca-bundle.crt",
	"/etc/ssl/cert.pem",
}

const (
	sslCertFileEnvName      = "SSL_CERT_FILE"
	nodeExtraCACertsEnvName = "NODE_EXTRA_CA_CERTS"
)

// Options configures a pod wrapper run.
//
// ListenAddr defaults to 127.0.0.1:0. NodeBin defaults to MOTHERBASE_NODE_BIN or "node".
// ShutdownTimeout defaults to 10s, MemoryLimitBytes defaults to 0 (disabled, relying on
// cgroup limits), PollInterval to 100ms, Logger to slog.Default, and HTTPClient to a client
// with a 10s timeout.
//
// The child receives only PATH, HOME, TMPDIR from the host environment plus MOTHERBASE_WORKLOAD,
// MOTHERBASE_GATEWAY_URL, MOTHERBASE_CAPABILITY_TOKEN (the initial bootstrap token; the wrapper's
// binding proxy refreshes tokens internally), PORT and MOTHERBASE_PORT (the child's private
// loopback listening port), all bootstrap secrets, and for each binding name NAME a
// MOTHERBASE_BINDING_<NAME> URL of the form http://127.0.0.1:<port>/bindings/<NAME>.
// Applications call <bindingURL>/motherbase.v1.SQLiteService/Query through the local proxy.
type Options struct {
	Workload   string
	DataDir    string
	ControlURL string
	// ControlCAFile is the PEM CA bundle used to verify the control plane's
	// TLS certificate when ControlURL is https. Empty uses the system roots.
	ControlCAFile    string
	ListenAddr       string
	ProbeListen      string
	WorkloadToken    string
	NodeBin          string
	ShutdownTimeout  time.Duration
	MemoryLimitBytes int64
	PollInterval     time.Duration
	Logger           *slog.Logger
	HTTPClient       *http.Client
}

// ExitError reports the child process exit code for os.Exit propagation.
type ExitError struct {
	Code int
}

// Error implements error.
func (e *ExitError) Error() string {
	return fmt.Sprintf("workload exited with code %d", e.Code)
}

// ErrMemoryLimitExceeded reports that the pod wrapper killed the child process tree for exceeding its RSS limit.
var ErrMemoryLimitExceeded = errors.New("memory limit exceeded")

type runner struct {
	opts           Options
	logger         *slog.Logger
	client         *http.Client
	forwardClient  *http.Client
	boot           protocol.PodBootstrap
	session        *bindingSession
	artifactPath   string
	combinedCAPath string
	ready          atomic.Bool
	childExited    atomic.Bool
	childAddr      string
	appProxy       http.Handler

	proxySrv       *http.Server
	proxyLn        net.Listener
	proxyDone      chan struct{}
	probeSrv       *http.Server
	probeLn        net.Listener
	probeDone      chan struct{}
	proxyCloseOnce sync.Once
}

// Run fetches bootstrap configuration, runs the pod child process and binding proxy, and supervises shutdown and memory guards.
//
//nolint:gocritic // Options is accepted by value as part of the public API contract.
func Run(ctx context.Context, opts Options) error {
	if err := normalizeOptions(&opts); err != nil {
		return err
	}
	boot, err := fetchBootstrap(ctx, &opts)
	if err != nil {
		return err
	}
	if boot.Workload != "" && boot.Workload != opts.Workload {
		return fmt.Errorf("pod: bootstrap workload %q does not match %q", boot.Workload, opts.Workload)
	}
	boot.Workload = opts.Workload
	switch boot.Runtime {
	case "go-pod", "js-pod":
	default:
		return fmt.Errorf("pod: unsupported runtime %q", boot.Runtime)
	}
	var stagedArtifact, artifactDir string
	if boot.ArtifactFetchPath != "" {
		stagedArtifact, artifactDir, err = stageArtifactFromFetch(ctx, &opts, &boot)
	} else {
		artifactPath, resolveErr := resolveArtifact(opts.DataDir, boot.ArtifactRelPath)
		if resolveErr != nil {
			return fmt.Errorf("pod: resolve artifact: %w", resolveErr)
		}
		stagedArtifact, artifactDir, err = stageArtifact(artifactPath, boot.ArtifactDigest, boot.ArtifactSizeBytes, boot.Runtime)
	}
	if err != nil {
		return err
	}
	defer func() {
		_ = os.RemoveAll(artifactDir)
	}()
	forwardClient := *opts.HTTPClient
	forwardClient.Timeout = 0
	r := &runner{
		opts:          opts,
		logger:        opts.Logger,
		client:        opts.HTTPClient,
		forwardClient: &forwardClient,
		boot:          boot,
		artifactPath:  stagedArtifact,
	}
	if opts.ControlCAFile != "" {
		bundlePath, bundleErr := writeCombinedCABundle(opts.ControlCAFile)
		if bundleErr != nil {
			return fmt.Errorf("pod: prepare combined CA bundle: %w", bundleErr)
		}
		defer func() {
			_ = os.Remove(bundlePath)
		}()
		r.combinedCAPath = bundlePath
	}
	r.session = newPodBindingSession(r, &boot)
	return r.run(ctx)
}

func stageArtifact(sourcePath, expectedDigest string, expectedSize int64, runtimeKind string) (stagedPath, stagedDir string, err error) {
	mode := artifactFileMode(runtimeKind)
	dir, err := createStagingDir()
	if err != nil {
		return "", "", err
	}
	keep := false
	defer func() {
		if !keep {
			_ = os.RemoveAll(dir)
		}
	}()
	base := filepath.Base(sourcePath)
	if base == "" || base == "." || base == string(filepath.Separator) {
		return "", "", errors.New("pod: invalid artifact basename")
	}
	dest := filepath.Join(dir, base)
	src, err := os.Open(sourcePath) //nolint:gosec // Path is resolved under DataDir by resolveArtifact.
	if err != nil {
		return "", "", fmt.Errorf("pod: open artifact: %w", err)
	}
	defer func() {
		_ = src.Close()
	}()
	info, err := src.Stat()
	if err != nil {
		return "", "", fmt.Errorf("pod: stat artifact: %w", err)
	}
	if expectedSize > 0 && info.Size() != expectedSize {
		return "", "", fmt.Errorf("pod: artifact size mismatch: got %d, want %d", info.Size(), expectedSize)
	}
	dst, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode) //nolint:gosec // Destination is inside a private temp dir.
	if err != nil {
		return "", "", fmt.Errorf("pod: create staged artifact: %w", err)
	}
	copied, copyErr := io.Copy(dst, src)
	closeErr := dst.Close()
	if copyErr != nil {
		return "", "", fmt.Errorf("pod: copy artifact: %w", copyErr)
	}
	if closeErr != nil {
		return "", "", fmt.Errorf("pod: close staged artifact: %w", closeErr)
	}
	if copied != info.Size() {
		return "", "", fmt.Errorf("pod: copied artifact size mismatch: got %d, want %d", copied, info.Size())
	}
	if err := os.Chmod(dest, mode); err != nil { //nolint:gosec // Staged copy needs execute permission for go-pod.
		return "", "", fmt.Errorf("pod: chmod staged artifact: %w", err)
	}
	if err := verifyArtifactDigest(dest, expectedDigest); err != nil {
		return "", "", err
	}
	keep = true
	return dest, dir, nil
}

func stageArtifactFromFetch(ctx context.Context, opts *Options, boot *protocol.PodBootstrap) (stagedPath, stagedDir string, err error) {
	if !strings.HasPrefix(boot.ArtifactFetchPath, "/") || strings.HasPrefix(boot.ArtifactFetchPath, "//") {
		return "", "", errors.New("pod: invalid artifact fetch path")
	}
	if strings.ContainsRune(boot.Workload, 0) {
		return "", "", errors.New("pod: invalid workload")
	}
	fetchURL, err := url.Parse(strings.TrimRight(opts.ControlURL, "/") + boot.ArtifactFetchPath)
	if err != nil || (fetchURL.Scheme != "http" && fetchURL.Scheme != "https") || fetchURL.Host == "" {
		return "", "", errors.New("pod: invalid artifact fetch URL")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fetchURL.String(), http.NoBody) //nolint:gosec // URL is configured control URL plus trusted bootstrap path.
	if err != nil {
		return "", "", fmt.Errorf("pod: build artifact fetch request: %w", err)
	}
	req.Header.Set(protocol.WorkloadTokenHeader, opts.WorkloadToken)
	resp, err := opts.HTTPClient.Do(req) //nolint:gosec // Requests go only to the configured control URL.
	if err != nil {
		return "", "", fmt.Errorf("pod: fetch artifact: %w", err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return "", "", fmt.Errorf("pod: fetch artifact: control plane returned %d", resp.StatusCode)
	}
	mode := artifactFileMode(boot.Runtime)
	dir, err := createStagingDir()
	if err != nil {
		return "", "", err
	}
	keep := false
	defer func() {
		if !keep {
			_ = os.RemoveAll(dir)
		}
	}()
	name := filepath.Base(filepath.FromSlash(boot.ArtifactRelPath))
	if name == "" || name == "." || name == string(filepath.Separator) {
		name = "artifact"
	}
	dest := filepath.Join(dir, name)
	dst, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode) //nolint:gosec // Destination is inside a private temp dir.
	if err != nil {
		return "", "", fmt.Errorf("pod: create staged artifact: %w", err)
	}
	limit := defaultMaxPodArtifactBytes
	if boot.ArtifactSizeBytes > 0 {
		if boot.ArtifactSizeBytes > limit {
			_ = dst.Close()
			return "", "", errors.New("pod: artifact exceeds maximum size")
		}
		limit = boot.ArtifactSizeBytes
	}
	hash := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(dst, hash), io.LimitReader(resp.Body, limit+1))
	if copyErr != nil {
		_ = dst.Close()
		return "", "", fmt.Errorf("pod: stream artifact: %w", copyErr)
	}
	if written > limit {
		_ = dst.Close()
		if boot.ArtifactSizeBytes > 0 && boot.ArtifactSizeBytes <= limit {
			return "", "", fmt.Errorf("pod: artifact digest/size mismatch: got %d bytes, want %d", written, boot.ArtifactSizeBytes)
		}
		return "", "", errors.New("pod: artifact exceeds maximum size")
	}
	if boot.ArtifactSizeBytes > 0 && written != boot.ArtifactSizeBytes {
		_ = dst.Close()
		return "", "", fmt.Errorf("pod: artifact size mismatch: got %d, want %d", written, boot.ArtifactSizeBytes)
	}
	actual := hex.EncodeToString(hash.Sum(nil))
	want := strings.ToLower(strings.TrimPrefix(strings.ToLower(strings.TrimSpace(boot.ArtifactDigest)), "sha256:"))
	if want == "" || actual != want {
		_ = dst.Close()
		return "", "", fmt.Errorf("pod: artifact digest mismatch: got %s", actual)
	}
	if err := dst.Sync(); err != nil {
		_ = dst.Close()
		return "", "", fmt.Errorf("pod: sync staged artifact: %w", err)
	}
	if err := dst.Close(); err != nil {
		return "", "", fmt.Errorf("pod: close staged artifact: %w", err)
	}
	if err := os.Chmod(dest, mode); err != nil {
		return "", "", fmt.Errorf("pod: chmod staged artifact: %w", err)
	}
	keep = true
	return dest, dir, nil
}

func artifactFileMode(runtimeKind string) os.FileMode {
	if runtimeKind == "go-pod" {
		return 0o700
	}
	return 0o644
}

func createStagingDir() (string, error) {
	dir, err := os.MkdirTemp("", "motherbase-artifact-*")
	if err != nil {
		return "", fmt.Errorf("pod: create artifact temp dir: %w", err)
	}
	return dir, nil
}

func (r *runner) run(ctx context.Context) error {
	ln, err := net.Listen("tcp", r.opts.ListenAddr)
	if err != nil {
		return fmt.Errorf("pod: listen binding proxy: %w", err)
	}
	_, portString, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		_ = ln.Close()
		return fmt.Errorf("pod: parse binding proxy address: %w", err)
	}
	if _, convErr := strconv.Atoi(portString); convErr != nil {
		_ = ln.Close()
		return fmt.Errorf("pod: parse binding proxy port: %w", convErr)
	}
	childPort, err := freeTCPPort()
	if err != nil {
		_ = ln.Close()
		return fmt.Errorf("pod: allocate child port: %w", err)
	}
	var probeLn net.Listener
	if r.opts.ProbeListen != "" {
		probeLn, err = net.Listen("tcp", r.opts.ProbeListen)
		if err != nil {
			_ = ln.Close()
			return fmt.Errorf("pod: listen probe: %w", err)
		}
	}
	r.childAddr = net.JoinHostPort("127.0.0.1", strconv.Itoa(childPort))
	targetURL := &url.URL{Scheme: "http", Host: r.childAddr}
	proxy := httputil.NewSingleHostReverseProxy(targetURL)
	proxy.FlushInterval = -1
	proxy.Transport = r.forwardClient.Transport
	proxy.ErrorHandler = func(w http.ResponseWriter, req *http.Request, proxyErr error) {
		r.logger.Debug("pod app proxy failed", "workload", r.opts.Workload, "error", proxyErr)
		writeError(w, http.StatusBadGateway, "workload unavailable")
	}
	r.appProxy = proxy
	r.proxyLn = ln
	r.proxySrv = &http.Server{
		Handler:           http.HandlerFunc(r.handleProxy),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       120 * time.Second,
		MaxHeaderBytes:    32 << 10,
		IdleTimeout:       120 * time.Second,
	}
	r.proxyDone = make(chan struct{})
	if probeLn != nil {
		r.probeLn = probeLn
		r.probeSrv = &http.Server{
			Handler:           r.probeHandler(),
			ReadHeaderTimeout: 5 * time.Second,
			ReadTimeout:       10 * time.Second,
			WriteTimeout:      10 * time.Second,
			MaxHeaderBytes:    32 << 10,
			IdleTimeout:       30 * time.Second,
		}
		r.probeDone = make(chan struct{})
	}
	go func() {
		defer close(r.proxyDone)
		if serveErr := r.proxySrv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			r.logger.Debug("pod binding proxy stopped", "workload", r.opts.Workload, "error", serveErr)
		}
	}()
	if r.probeSrv != nil {
		go func() {
			defer close(r.probeDone)
			if serveErr := r.probeSrv.Serve(probeLn); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
				r.logger.Debug("pod probe server stopped", "workload", r.opts.Workload, "error", serveErr)
			}
		}()
	}
	defer r.closeProxy()
	r.logger.Info("pod binding proxy listening", "workload", r.opts.Workload, "addr", ln.Addr().String())
	if r.probeSrv != nil {
		r.logger.Info("pod probe listening", "workload", r.opts.Workload, "addr", probeLn.Addr().String())
	}

	baseURL := "http://127.0.0.1:" + portString
	envList, err := buildChildEnv(r.opts.Workload, &r.boot, baseURL, r.boot.CapabilityToken, childPort, r.opts.ControlCAFile, r.combinedCAPath)
	if err != nil {
		return err
	}

	reaper, err := procutil.StartReaper()
	if err != nil {
		return fmt.Errorf("pod: start reaper: %w", err)
	}

	var cmd *exec.Cmd
	switch r.boot.Runtime {
	case "go-pod":
		cmd = exec.Command(r.artifactPath) //nolint:gosec // Artifact path is resolved under DataDir or fetched, then digest-verified.
	case "js-pod":
		cmd = exec.Command(r.opts.NodeBin, r.artifactPath) //nolint:gosec // NodeBin is trusted config; artifact is digest-verified.
	}
	cmd.Env = envList
	cmd.Dir = filepath.Dir(r.artifactPath)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("pod: stdout pipe: %w", err)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return fmt.Errorf("pod: stderr pipe: %w", err)
	}

	logs := newLogSender(&r.opts, r.logger)
	logs.start()
	type childStartResult struct {
		pid int
		err error
	}
	startCh := make(chan childStartResult, 1)
	childDone := make(chan struct{})
	go func() {
		// Pdeathsig fires when the creating OS thread exits, not the process.
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if startErr := cmd.Start(); startErr != nil {
			startCh <- childStartResult{err: startErr}
			return
		}
		startCh <- childStartResult{pid: cmd.Process.Pid}
		<-childDone
	}()
	startRes := <-startCh
	if startRes.err != nil {
		close(logs.ch)
		<-logs.done
		logs.cancel()
		return fmt.Errorf("pod: start child: %w", startRes.err)
	}
	defer close(childDone)
	pid := startRes.pid
	exitCh := reaper.Track(pid)
	r.logger.Info("pod child started", "workload", r.opts.Workload, "pid", pid, "port", childPort, "runtime", r.boot.Runtime)

	var readersWG sync.WaitGroup
	readersWG.Add(2)
	go func() {
		defer readersWG.Done()
		scanLines(stdoutPipe, func(line string) {
			r.emitLogLine(logs, "stdout", os.Stdout, line)
		})
	}()
	go func() {
		defer readersWG.Done()
		scanLines(stderrPipe, func(line string) {
			r.emitLogLine(logs, "stderr", os.Stderr, line)
		})
	}()

	stopReady := make(chan struct{})
	var readyWG sync.WaitGroup
	readyWG.Add(1)
	go func() {
		defer readyWG.Done()
		r.monitorReadiness(stopReady, childPort)
	}()

	stopMonitor := make(chan struct{})
	memCh := make(chan error, 1)
	var monitorWG sync.WaitGroup
	monitorWG.Add(1)
	go func() {
		defer monitorWG.Done()
		r.monitorMemory(stopMonitor, memCh)
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(sigCh)

	var (
		exitResult        procutil.Exit
		haveExit          bool
		exitErr           error
		childExited       bool
		memoryErr         error
		shutdownRequested bool
		forcedKill        bool
	)
	select {
	case exitResult = <-exitCh:
		haveExit = true
		childExited = true
		exitErr = exitResult.Err
	case <-ctx.Done():
		shutdownRequested = true
	case <-sigCh:
		shutdownRequested = true
	case memoryErr = <-memCh:
	}
	r.childExited.Store(true)
	r.ready.Store(false)

	switch {
	case memoryErr != nil:
		r.stopProxyAccepting()
		exitResult, haveExit, exitErr, childExited = waitChildExitTree(exitCh, r.opts.ShutdownTimeout)
		if !childExited {
			_ = killWrapperTree(syscall.SIGKILL)
			exitResult, haveExit, exitErr, childExited = waitChildExitTree(exitCh, 5*time.Second)
		}
	case shutdownRequested:
		select {
		case exitResult = <-exitCh:
			haveExit = true
			childExited = true
			exitErr = exitResult.Err
			r.childExited.Store(true)
		default:
		}
		if !childExited {
			r.stopProxyAccepting()
			_ = killWrapperTree(syscall.SIGTERM)
			var forcedBySignal bool
			exitResult, haveExit, childExited, forcedBySignal, exitErr = waitChildExitSignals(exitCh, sigCh, r.opts.ShutdownTimeout)
			if forcedBySignal {
				forcedKill = true
			}
			if !childExited {
				forcedKill = true
				_ = killWrapperTree(syscall.SIGKILL)
				exitResult, haveExit, exitErr, childExited = waitChildExitTree(exitCh, 5*time.Second)
			}
		}
		select {
		case merr := <-memCh:
			memoryErr = merr
		default:
		}
		if childExited {
			r.childExited.Store(true)
		}
	default:
		select {
		case merr := <-memCh:
			memoryErr = merr
		default:
		}
		r.stopProxyAccepting()
	}
	r.childExited.Store(true)
	r.ready.Store(false)

	_ = killWrapperTree(syscall.SIGKILL)
	_ = stdoutPipe.Close()
	_ = stderrPipe.Close()
	readersDone := make(chan struct{})
	go func() {
		readersWG.Wait()
		close(readersDone)
	}()
	readersTimer := time.NewTimer(2 * time.Second)
	select {
	case <-readersDone:
		readersTimer.Stop()
	case <-readersTimer.C:
		r.logger.Warn("pod: timed out waiting for output readers to exit", "workload", r.opts.Workload)
	}
	_ = cmd.Process.Release()

	close(stopReady)
	readyWG.Wait()
	close(stopMonitor)
	monitorWG.Wait()
	r.closeProxy()

	if childExited {
		close(logs.ch)
		flushTimer := time.NewTimer(r.opts.ShutdownTimeout)
		select {
		case <-logs.done:
			flushTimer.Stop()
		case <-flushTimer.C:
			logs.cancel()
			<-logs.done
		}
		logs.cancel()
	} else {
		logs.cancel()
	}

	if memoryErr != nil {
		return memoryErr
	}
	if !childExited {
		return fmt.Errorf("pod: child process did not exit after SIGKILL")
	}
	result := exitErrorFromStatus(exitResult, exitErr, haveExit)
	if forcedKill {
		if result == nil {
			result = &ExitError{Code: 137}
		}
		return fmt.Errorf("pod: child did not exit within %s: %w", r.opts.ShutdownTimeout, result)
	}
	return result
}

func (r *runner) monitorReadiness(stop <-chan struct{}, childPort int) {
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(childPort))
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			r.ready.Store(false)
			return
		case <-ticker.C:
			if r.childExited.Load() {
				r.ready.Store(false)
				continue
			}
			conn, err := net.DialTimeout("tcp", addr, 100*time.Millisecond)
			if err != nil {
				r.ready.Store(false)
				continue
			}
			_ = conn.Close()
			if !r.childExited.Load() {
				r.ready.Store(true)
			}
		}
	}
}

func (r *runner) emitLogLine(logs *logSender, stream string, out *os.File, line string) {
	logs.enqueue(protocol.LogLine{
		Timestamp: time.Now().UTC().Format(time.RFC3339Nano),
		Stream:    stream,
		Message:   line,
	})
	_, _ = out.WriteString(line + "\n")
}

func (r *runner) monitorMemory(stop <-chan struct{}, exceeded chan<- error) {
	limit := r.opts.MemoryLimitBytes
	if limit <= 0 {
		return
	}
	ticker := time.NewTicker(r.opts.PollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			rss := processTreeRSS()
			if rss > limit {
				memErr := fmt.Errorf("%w: rss=%d limit=%d", ErrMemoryLimitExceeded, rss, limit)
				r.logger.Warn("pod memory limit exceeded", "workload", r.opts.Workload, "rss_bytes", rss, "limit_bytes", limit)
				select {
				case exceeded <- memErr:
				default:
				}
				_ = killWrapperTree(syscall.SIGKILL)
				return
			}
		}
	}
}

func killWrapperTree(sig syscall.Signal) error {
	return killProcessTree(sig)
}

func waitChildExitTree(exitCh <-chan procutil.Exit, timeout time.Duration) (procutil.Exit, bool, error, bool) {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case exit := <-exitCh:
		return exit, true, exit.Err, true
	case <-timer.C:
		return procutil.Exit{}, false, nil, false
	}
}

func waitChildExitSignals(exitCh <-chan procutil.Exit, sigCh <-chan os.Signal, timeout time.Duration) (exit procutil.Exit, haveExit, childExited, forcedBySignal bool, err error) {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case exit = <-exitCh:
			return exit, true, true, false, exit.Err
		case <-sigCh:
			return procutil.Exit{}, false, false, true, nil
		case <-timer.C:
			return procutil.Exit{}, false, false, false, nil
		}
	}
}

func (r *runner) httpServers() []*http.Server {
	servers := make([]*http.Server, 0, 2)
	if r.proxySrv != nil {
		servers = append(servers, r.proxySrv)
	}
	if r.probeSrv != nil {
		servers = append(servers, r.probeSrv)
	}
	return servers
}

func (r *runner) stopProxyAccepting() {
	servers := r.httpServers()
	if len(servers) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	var wg sync.WaitGroup
	for _, srv := range servers {
		wg.Add(1)
		go func(server *http.Server) {
			defer wg.Done()
			_ = server.Shutdown(ctx)
		}(srv)
	}
	wg.Wait()
}

func (r *runner) closeProxy() {
	r.proxyCloseOnce.Do(func() {
		var wg sync.WaitGroup
		for _, srv := range r.httpServers() {
			wg.Add(1)
			go func(server *http.Server) {
				defer wg.Done()
				_ = server.Close()
			}(srv)
		}
		if r.proxyDone != nil {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-r.proxyDone
			}()
		}
		if r.probeDone != nil {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-r.probeDone
			}()
		}
		wg.Wait()
	})
}

func exitErrorFromStatus(exit procutil.Exit, err error, haveExit bool) error {
	if err != nil {
		return err
	}
	if !haveExit {
		return nil
	}
	status := exit.Status
	if status.Exited() {
		code := status.ExitStatus()
		if code == 0 {
			return nil
		}
		return &ExitError{Code: code}
	}
	if status.Signaled() {
		return &ExitError{Code: 128 + int(status.Signal())}
	}
	return &ExitError{Code: 1}
}

func normalizeOptions(opts *Options) error {
	if strings.TrimSpace(opts.Workload) == "" {
		return errors.New("pod: Workload is required")
	}
	if strings.TrimSpace(opts.DataDir) == "" {
		return errors.New("pod: DataDir is required")
	}
	if strings.TrimSpace(opts.ControlURL) == "" {
		return errors.New("pod: ControlURL is required")
	}
	controlURL, err := url.Parse(opts.ControlURL)
	if err != nil || (controlURL.Scheme != "http" && controlURL.Scheme != "https") || controlURL.Host == "" {
		return fmt.Errorf("pod: invalid ControlURL %q", opts.ControlURL)
	}
	if opts.WorkloadToken == "" {
		return errors.New("pod: WorkloadToken is required")
	}
	if opts.ListenAddr == "" {
		opts.ListenAddr = "127.0.0.1:0"
	}
	opts.ProbeListen = strings.TrimSpace(opts.ProbeListen)
	if opts.NodeBin == "" {
		opts.NodeBin = os.Getenv("MOTHERBASE_NODE_BIN")
	}
	if opts.NodeBin == "" {
		opts.NodeBin = "node"
	}
	if opts.ShutdownTimeout <= 0 {
		opts.ShutdownTimeout = 10 * time.Second
	}
	if opts.MemoryLimitBytes < 0 {
		opts.MemoryLimitBytes = 0
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = 100 * time.Millisecond
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.HTTPClient == nil {
		opts.HTTPClient = &http.Client{Timeout: 10 * time.Second}
	}
	if strings.TrimSpace(opts.ControlCAFile) != "" {
		client, caErr := controlCAPoolClient(opts.ControlCAFile, opts.HTTPClient.Timeout)
		if caErr != nil {
			return fmt.Errorf("pod: load control CA: %w", caErr)
		}
		opts.HTTPClient = client
	}
	dataDir, err := filepath.Abs(opts.DataDir)
	if err != nil {
		return fmt.Errorf("pod: resolve DataDir: %w", err)
	}
	if resolved, resolveErr := filepath.EvalSymlinks(dataDir); resolveErr == nil {
		dataDir = resolved
	}
	opts.DataDir = dataDir
	return nil
}

func freeTCPPort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer func() {
		_ = ln.Close()
	}()
	_, portString, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(portString)
}

// controlCAPoolClient returns a client whose TLS transport trusts the system
// roots plus the internal CA bundle at caFile, preserving the given timeout.
func controlCAPoolClient(caFile string, timeout time.Duration) (*http.Client, error) {
	pool, err := systemPlusCACAPool(caFile)
	if err != nil {
		return nil, err
	}
	transport, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, errors.New("default transport is not *http.Transport")
	}
	tlsTransport := transport.Clone()
	tlsTransport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12} //nolint:gosec // minimum TLS version is pinned explicitly
	return &http.Client{Timeout: timeout, Transport: tlsTransport}, nil
}

// systemPlusCACAPool returns a pool with the system roots plus the PEM CA
// certificates in caFile (additive: public CA verification is unaffected).
func systemPlusCACAPool(caFile string) (*x509.CertPool, error) {
	caPEM, err := os.ReadFile(caFile) //nolint:gosec // CA path comes from the readOnly mounted Secret volume.
	if err != nil {
		return nil, fmt.Errorf("read control CA file: %w", err)
	}
	if !pemIsCertificateBundle(caPEM) {
		return nil, fmt.Errorf("control CA file %s contains no PEM certificates", caFile)
	}
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	pool.AppendCertsFromPEM(caPEM)
	return pool, nil
}

func pemIsCertificateBundle(data []byte) bool {
	rest := data
	found := false
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type == "CERTIFICATE" {
			found = true
		}
	}
	return found
}

// writeCombinedCABundle writes the system root CA bundle followed by the
// internal CA to a single file and returns its path. Go children treat
// SSL_CERT_FILE as a full system-root replacement, so the file must contain
// both trust sets.
func writeCombinedCABundle(caFile string) (string, error) {
	caPEM, err := os.ReadFile(caFile) //nolint:gosec // CA path comes from the readOnly mounted Secret volume.
	if err != nil {
		return "", fmt.Errorf("read control CA file: %w", err)
	}
	if !pemIsCertificateBundle(caPEM) {
		return "", fmt.Errorf("control CA file %s contains no PEM certificates", caFile)
	}
	var systemPEM []byte
	for _, candidate := range systemCABundlePaths {
		data, readErr := os.ReadFile(candidate) //nolint:gosec // Fixed system CA bundle paths.
		if readErr == nil && len(data) > 0 {
			systemPEM = data
			break
		}
		if readErr != nil && !errors.Is(readErr, os.ErrNotExist) && len(systemPEM) == 0 {
			return "", fmt.Errorf("read system CA bundle %s: %w", candidate, readErr)
		}
	}
	if len(systemPEM) == 0 {
		return "", errors.New("no system CA bundle found (tried /etc/ssl/certs/ca-certificates.crt, /etc/pki/tls/certs/ca-bundle.crt, /etc/ssl/cert.pem)")
	}
	tmp, err := os.CreateTemp("", "motherbase-ca-bundle-*.pem")
	if err != nil {
		return "", fmt.Errorf("create combined CA bundle: %w", err)
	}
	bundlePath := tmp.Name()
	keep := false
	defer func() {
		if !keep {
			_ = os.Remove(bundlePath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("chmod combined CA bundle: %w", err)
	}
	bundle := append(append([]byte{}, systemPEM...), caPEM...)
	if _, err := tmp.Write(bundle); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("write combined CA bundle: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("close combined CA bundle: %w", err)
	}
	keep = true
	return bundlePath, nil
}

func fetchBootstrap(ctx context.Context, opts *Options) (protocol.PodBootstrap, error) {
	endpoint := strings.TrimRight(opts.ControlURL, "/") + protocol.PodBootstrapPath(opts.Workload)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, http.NoBody)
	if err != nil {
		return protocol.PodBootstrap{}, fmt.Errorf("pod: build bootstrap request: %w", err)
	}
	req.Header.Set(protocol.WorkloadTokenHeader, opts.WorkloadToken)
	resp, err := opts.HTTPClient.Do(req)
	if err != nil {
		return protocol.PodBootstrap{}, fmt.Errorf("pod: fetch bootstrap: %w", err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return protocol.PodBootstrap{}, fmt.Errorf("pod: fetch bootstrap: control plane returned %d", resp.StatusCode)
	}
	var boot protocol.PodBootstrap
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&boot); err != nil {
		return protocol.PodBootstrap{}, fmt.Errorf("pod: decode bootstrap: %w", err)
	}
	return boot, nil
}

func buildChildEnv(workload string, boot *protocol.PodBootstrap, baseURL, initialToken string, childPort int, controlCAFile, combinedCAPath string) ([]string, error) {
	env := make(map[string]string)
	for _, key := range []string{"PATH", "HOME", "TMPDIR"} {
		if value, ok := os.LookupEnv(key); ok {
			env[key] = value
		}
	}
	for key, value := range boot.Secrets {
		if !validEnvName(key) {
			return nil, fmt.Errorf("pod: invalid secret name %q", key)
		}
		if key == "PATH" || key == "HOME" || key == "TMPDIR" || key == protocol.PodChildPortEnv ||
			key == "MOTHERBASE_PORT" || strings.HasPrefix(key, "MOTHERBASE_") ||
			key == sslCertFileEnvName || key == nodeExtraCACertsEnvName {
			return nil, fmt.Errorf("pod: reserved secret name %q", key)
		}
		env[key] = value
	}
	env["MOTHERBASE_WORKLOAD"] = workload
	env["MOTHERBASE_GATEWAY_URL"] = boot.GatewayURL
	env["MOTHERBASE_CAPABILITY_TOKEN"] = initialToken
	env[protocol.PodChildPortEnv] = strconv.Itoa(childPort)
	env["MOTHERBASE_PORT"] = strconv.Itoa(childPort)
	if controlCAFile != "" {
		// SSL_CERT_FILE replaces the Go system roots, so it must point at the
		// combined system+internal bundle (both trust sets present).
		env[sslCertFileEnvName] = combinedCAPath
		env[nodeExtraCACertsEnvName] = controlCAFile
	}
	names := append([]string(nil), boot.BindingNames...)
	sort.Strings(names)
	for i, name := range names {
		if i > 0 && names[i-1] == name {
			continue
		}
		envName := protocol.BindingEnvName(name)
		if !validEnvName(envName) {
			return nil, fmt.Errorf("pod: invalid binding name %q", name)
		}
		env[envName] = baseURL + "/bindings/" + url.PathEscape(name)
	}
	keys := make([]string, 0, len(env))
	for key := range env {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	result := make([]string, 0, len(keys))
	for _, key := range keys {
		result = append(result, key+"="+env[key])
	}
	return result, nil
}

func validEnvName(name string) bool {
	return name != "" && !strings.ContainsAny(name, "=\x00")
}

func resolveArtifact(dataDir, rel string) (string, error) {
	if rel == "" || strings.ContainsRune(rel, 0) || filepath.IsAbs(rel) {
		return "", errors.New("invalid artifact path")
	}
	clean := filepath.Clean(filepath.FromSlash(rel))
	if clean == "." || clean == ".." || filepath.IsAbs(clean) ||
		strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", errors.New("invalid artifact path")
	}
	joined := filepath.Join(dataDir, clean)
	if !pathWithin(dataDir, joined) {
		return "", errors.New("invalid artifact path")
	}
	resolved, err := filepath.EvalSymlinks(joined)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", errors.New("artifact not found")
		}
		return "", err
	}
	baseResolved := dataDir
	if r, resolveErr := filepath.EvalSymlinks(dataDir); resolveErr == nil {
		baseResolved = r
	}
	if !pathWithin(baseResolved, resolved) {
		return "", errors.New("invalid artifact path")
	}
	info, err := os.Stat(resolved)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", errors.New("artifact not found")
		}
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("artifact is not a regular file")
	}
	return resolved, nil
}

func pathWithin(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !filepath.IsAbs(rel) &&
		!strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func verifyArtifactDigest(path, expected string) error {
	file, err := os.Open(path) //nolint:gosec // Path resolved under DataDir by resolveArtifact.
	if err != nil {
		return fmt.Errorf("pod: open artifact: %w", err)
	}
	defer func() {
		_ = file.Close()
	}()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return fmt.Errorf("pod: hash artifact: %w", err)
	}
	actual := hex.EncodeToString(hash.Sum(nil))
	want := strings.ToLower(strings.TrimSpace(expected))
	want = strings.TrimPrefix(want, "sha256:")
	if want == "" || actual != want {
		return fmt.Errorf("pod: artifact digest mismatch: got %s", actual)
	}
	return nil
}
