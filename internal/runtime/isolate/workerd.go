package isolate

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/tai-kun/motherbase/internal/runtime/protocol"
)

const (
	workerdCompatibilityDate = "2026-12-17"
	workerdReadyTimeout      = 5 * time.Second
	workerdMemoryPoll        = 100 * time.Millisecond
	maxWorkerdLogLine        = 64 << 10
	workerdExitWait          = 2 * time.Second
	workerdCPUPoll           = 10 * time.Millisecond
)

var (
	errResponseTooLarge = errors.New("response too large")
	errCPULimitExceeded = errors.New("cpu limit exceeded")
)

type workerdSlot struct {
	mu        sync.Mutex
	workload  string
	configKey string
	proc      *workerdProcess
	lastUsed  time.Time
}

type workerdProcess struct {
	pid      int
	addr     string
	workload string
	exited   chan struct{}

	signalMu sync.Mutex
	exitErr  error
	reaped   bool
}

func (p *workerdProcess) alive() bool {
	select {
	case <-p.exited:
		return false
	default:
		return true
	}
}

func (p *workerdProcess) kill() {
	p.signalMu.Lock()
	defer p.signalMu.Unlock()
	if p.reaped {
		return
	}
	_ = killProcessTree(p.pid, syscall.SIGKILL)
}

func (p *workerdProcess) error() error {
	p.signalMu.Lock()
	defer p.signalMu.Unlock()
	return p.exitErr
}

func (s *Server) slotForWorkload(workload string) *workerdSlot {
	s.workerdMu.Lock()
	slot := s.slots[workload]
	if slot == nil {
		slot = &workerdSlot{workload: workload, lastUsed: time.Now()}
		s.slots[workload] = slot
	}
	s.workerdMu.Unlock()
	s.evictExcessWorkerdSlots(workload)
	return slot
}

func (s *Server) evictExcessWorkerdSlots(keep string) {
	type candidate struct {
		workload string
		slot     *workerdSlot
		lastUsed time.Time
	}
	s.workerdMu.Lock()
	if len(s.slots) <= s.opts.MaxWorkerdSlots {
		s.workerdMu.Unlock()
		return
	}
	candidates := make([]candidate, 0, len(s.slots))
	for workload, slot := range s.slots {
		if workload == keep {
			continue
		}
		slot.mu.Lock()
		lastUsed := slot.lastUsed
		slot.mu.Unlock()
		candidates = append(candidates, candidate{workload: workload, slot: slot, lastUsed: lastUsed})
	}
	s.workerdMu.Unlock()
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].lastUsed.Equal(candidates[j].lastUsed) {
			return candidates[i].workload < candidates[j].workload
		}
		return candidates[i].lastUsed.Before(candidates[j].lastUsed)
	})
	for _, candidate := range candidates {
		s.workerdMu.Lock()
		if len(s.slots) <= s.opts.MaxWorkerdSlots {
			s.workerdMu.Unlock()
			break
		}
		if s.slots[candidate.workload] != candidate.slot {
			s.workerdMu.Unlock()
			continue
		}
		delete(s.slots, candidate.workload)
		s.workerdMu.Unlock()
		s.retireWorkerdSlot(candidate.slot, true)
	}
}

func (s *Server) retireWorkerdSlot(slot *workerdSlot, wait bool) {
	slot.mu.Lock()
	proc := slot.proc
	slot.proc = nil
	slot.configKey = ""
	slot.mu.Unlock()
	if proc != nil {
		if proc.alive() {
			proc.kill()
		}
		if wait {
			waitWorkerdExit(proc)
		}
	}
}

func (s *Server) discardWorkerd(slot *workerdSlot, proc *workerdProcess) {
	slot.mu.Lock()
	if slot.proc == proc {
		slot.proc = nil
		slot.configKey = ""
	}
	slot.mu.Unlock()
	proc.kill()
}

func (s *Server) touchWorkerdSlot(slot *workerdSlot) {
	slot.mu.Lock()
	slot.lastUsed = time.Now()
	slot.mu.Unlock()
}

func (s *Server) evictIdleWorkerd(now time.Time) {
	s.workerdMu.Lock()
	snapshot := make(map[string]*workerdSlot, len(s.slots))
	for workload, slot := range s.slots {
		snapshot[workload] = slot
	}
	s.workerdMu.Unlock()
	for workload, slot := range snapshot {
		slot.mu.Lock()
		if now.Sub(slot.lastUsed) < s.opts.WorkerdIdleTTL {
			slot.mu.Unlock()
			continue
		}
		proc := slot.proc
		slot.proc = nil
		slot.configKey = ""
		slot.mu.Unlock()
		s.workerdMu.Lock()
		if s.slots[workload] == slot {
			delete(s.slots, workload)
		}
		s.workerdMu.Unlock()
		if proc != nil {
			proc.kill()
			waitWorkerdExit(proc)
		}
	}
}

func (s *Server) workerdEvictor() {
	defer close(s.evictDone)
	interval := s.opts.WorkerdIdleTTL / 2
	if interval > 30*time.Second {
		interval = 30 * time.Second
	}
	if interval < 5*time.Millisecond {
		interval = 5 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-s.baseCtx.Done():
			return
		case now := <-ticker.C:
			s.evictIdleWorkerd(now)
		}
	}
}

func (s *Server) killAllWorkerd() {
	s.workerdMu.Lock()
	slots := make([]*workerdSlot, 0, len(s.slots))
	for workload, slot := range s.slots {
		slots = append(slots, slot)
		delete(s.slots, workload)
	}
	s.workerdMu.Unlock()
	for _, slot := range slots {
		slot.mu.Lock()
		proc := slot.proc
		slot.proc = nil
		slot.configKey = ""
		slot.mu.Unlock()
		if proc != nil {
			proc.kill()
		}
	}
}

func (s *Server) ensureWorkerd(ctx context.Context, slot *workerdSlot, configKey string, cfg *protocol.IsolateRuntimeConfig, artifactPath string) (*workerdProcess, error) {
	slot.mu.Lock()
	defer slot.mu.Unlock()
	if slot.proc != nil {
		if slot.configKey == configKey && slot.proc.alive() {
			slot.lastUsed = time.Now()
			return slot.proc, nil
		}
		old := slot.proc
		slot.proc = nil
		slot.configKey = ""
		if old.alive() {
			old.kill()
		}
		waitWorkerdExit(old)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	proc, err := s.startWorkerd(ctx, slot, cfg, artifactPath)
	if err != nil {
		return nil, err
	}
	slot.proc = proc
	slot.configKey = configKey
	slot.lastUsed = time.Now()
	return proc, nil
}

func (s *Server) startWorkerd(ctx context.Context, slot *workerdSlot, cfg *protocol.IsolateRuntimeConfig, artifactPath string) (*workerdProcess, error) {
	artifact, err := os.ReadFile(artifactPath) //nolint:gosec // Artifact path is resolved under DataDir or runtime artifact cache before dispatch.
	if err != nil {
		return nil, fmt.Errorf("read artifact: %w", err)
	}
	port, err := freePort()
	if err != nil {
		return nil, err
	}
	session := newBindingSession(s, cfg)
	nonce, err := s.registerSession(session)
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(s.runtimeDir, "workerd-*")
	if err != nil {
		s.unregisterSession(nonce)
		return nil, err
	}
	cleanupOnError := func() {
		_ = os.RemoveAll(dir)
		s.unregisterSession(nonce)
	}
	if err := os.WriteFile(filepath.Join(dir, "worker.js"), artifact, 0o600); err != nil { //nolint:gosec // Written inside a private per-process temp dir.
		cleanupOnError()
		return nil, err
	}
	configText := buildWorkerdConfig(cfg, nonce, s.proxyPort, port)
	if err := os.WriteFile(filepath.Join(dir, "config.capnp"), []byte(configText), 0o600); err != nil {
		cleanupOnError()
		return nil, err
	}

	//nolint:gosec // WorkerdBin comes from trusted runner options; arguments are constant.
	cmd := exec.Command(s.opts.WorkerdBin, "serve", "config.capnp", "config")
	cmd.Dir = dir
	cmd.Env = minimalWorkerdEnv(dir)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cleanupOnError()
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		cleanupOnError()
		return nil, err
	}
	type workerdStartResult struct {
		proc *workerdProcess
		err  error
	}
	startCh := make(chan workerdStartResult, 1)
	s.procWG.Add(1)
	go func() {
		defer s.procWG.Done()
		// Pdeathsig fires when the creating OS thread exits, not the process.
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if startErr := cmd.Start(); startErr != nil {
			cleanupOnError()
			startCh <- workerdStartResult{err: startErr}
			return
		}
		proc := &workerdProcess{
			pid:      cmd.Process.Pid,
			addr:     net.JoinHostPort("127.0.0.1", strconv.Itoa(port)),
			workload: cfg.Workload,
			exited:   make(chan struct{}),
		}
		var readers sync.WaitGroup
		readers.Add(2)
		go func() {
			defer readers.Done()
			scanProcessLines(stdout, func(line string) {
				s.logger.Debug("workerd stdout", "workload", cfg.Workload, "line", line)
			})
		}()
		go func() {
			defer readers.Done()
			scanProcessLines(stderr, func(line string) {
				s.logger.Warn("workerd stderr", "workload", cfg.Workload, "line", line)
			})
		}()
		startCh <- workerdStartResult{proc: proc}

		waitErr := cmd.Wait()
		proc.signalMu.Lock()
		proc.exitErr = waitErr
		proc.reaped = true
		proc.signalMu.Unlock()
		_ = stdout.Close()
		_ = stderr.Close()
		readers.Wait()
		_ = os.RemoveAll(dir)
		s.unregisterSession(nonce)
		close(proc.exited)
	}()
	startRes := <-startCh
	if startRes.err != nil {
		return nil, startRes.err
	}
	proc := startRes.proc
	memLimit := cfg.MemoryLimitBytes
	if memLimit <= 0 {
		memLimit = s.opts.MemoryLimitBytes
	}
	s.procWG.Add(1)
	go func() {
		defer s.procWG.Done()
		s.monitorWorkerd(slot, proc, memLimit)
	}()

	deadline := time.NewTimer(workerdReadyTimeout)
	defer deadline.Stop()
	for {
		select {
		case <-proc.exited:
			return nil, workerdStartupExitError(proc)
		case <-ctx.Done():
			proc.kill()
			waitWorkerdExit(proc)
			return nil, ctx.Err()
		case <-deadline.C:
			proc.kill()
			waitWorkerdExit(proc)
			return nil, errors.New("workerd readiness timeout")
		default:
		}
		conn, dialErr := net.DialTimeout("tcp", proc.addr, 100*time.Millisecond)
		if dialErr == nil {
			_ = conn.Close()
			break
		}
		select {
		case <-proc.exited:
			return nil, workerdStartupExitError(proc)
		case <-ctx.Done():
			proc.kill()
			waitWorkerdExit(proc)
			return nil, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
	return proc, nil
}

func workerdStartupExitError(proc *workerdProcess) error {
	if err := proc.error(); err != nil {
		return fmt.Errorf("workerd exited during startup: %w", err)
	}
	return errors.New("workerd exited during startup")
}

func waitWorkerdExit(proc *workerdProcess) {
	timer := time.NewTimer(workerdExitWait)
	defer timer.Stop()
	select {
	case <-proc.exited:
	case <-timer.C:
	}
}

func (s *Server) monitorWorkerd(slot *workerdSlot, proc *workerdProcess, limit int64) {
	if limit <= 0 {
		return
	}
	ticker := time.NewTicker(workerdMemoryPoll)
	defer ticker.Stop()
	for {
		select {
		case <-proc.exited:
			return
		case <-ticker.C:
			rss, err := processTreeRSS(proc.pid)
			if err != nil {
				continue
			}
			if rss > limit {
				s.logger.Warn("workerd memory limit exceeded", "workload", proc.workload, "rss_bytes", rss, "limit_bytes", limit)
				proc.kill()
				s.discardWorkerd(slot, proc)
				return
			}
		}
	}
}

func (s *Server) handleWorkerd(ctx context.Context, w http.ResponseWriter, r *http.Request, cfg *protocol.IsolateRuntimeConfig, artifactPath string, timeout time.Duration, configKey string) {
	slot := s.slotForWorkload(cfg.Workload)
	timeoutCtx, cancelTimeout := context.WithTimeout(ctx, timeout)
	defer cancelTimeout()
	reqCtx, cancelCause := context.WithCancelCause(timeoutCtx)
	defer cancelCause(nil)
	proc, err := s.ensureWorkerd(reqCtx, slot, configKey, cfg, artifactPath)
	if err != nil {
		if errors.Is(reqCtx.Err(), context.DeadlineExceeded) {
			writeError(w, http.StatusGatewayTimeout, "request timeout")
			return
		}
		if errors.Is(reqCtx.Err(), context.Canceled) {
			if r.Context().Err() == nil {
				writeError(w, http.StatusGatewayTimeout, "request canceled")
			}
			return
		}
		s.logger.Warn("start workerd failed", "workload", cfg.Workload, "error", err)
		writeError(w, http.StatusBadGateway, "runtime unavailable")
		return
	}
	defer s.touchWorkerdSlot(slot)
	cpuLimitMs := cfg.CPUMs
	if cpuLimitMs <= 0 {
		cpuLimitMs = defaultIsolateCPUMs
	}
	var cpuExceeded atomic.Bool
	cpuDone := make(chan struct{})
	var cpuWG sync.WaitGroup
	cpuWG.Add(1)
	go func() {
		defer cpuWG.Done()
		s.watchWorkerdCPU(slot, proc, cpuLimitMs, &cpuExceeded, cancelCause, cpuDone)
	}()
	defer func() {
		close(cpuDone)
		cpuWG.Wait()
	}()

	requestPath := r.URL.EscapedPath()
	if requestPath == "" {
		requestPath = "/"
	}
	target := "http://" + proc.addr + requestPath
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	outReq, err := http.NewRequestWithContext(reqCtx, r.Method, target, r.Body) //nolint:gosec // Target is the per-process workerd loopback address.
	if err != nil {
		writeError(w, http.StatusBadGateway, "runtime request failed")
		return
	}
	outReq.ContentLength = r.ContentLength
	copyRequestHeaders(outReq.Header, r.Header, false)
	resp, err := s.forwardClient.Do(outReq) //nolint:gosec // Forwards only to the per-process workerd loopback address.
	if err != nil {
		s.handleWorkerdTransportFailure(slot, proc, reqCtx, r, w, err, &cpuExceeded)
		return
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	if cpuExceeded.Load() {
		writeError(w, http.StatusServiceUnavailable, "cpu limit exceeded")
		return
	}

	maxResponse := cfg.MaxResponseBytes
	if maxResponse <= 0 {
		maxResponse = s.opts.MaxResponseBytes
	}
	if resp.ContentLength > maxResponse {
		s.logger.Warn("workerd response exceeded limit", "workload", cfg.Workload, "limit_bytes", maxResponse)
		writeError(w, http.StatusBadGateway, "response too large")
		return
	}
	copyResponseHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	if r.Method == http.MethodHead {
		return
	}
	if _, copyErr := copyResponseStream(w, resp.Body, maxResponse); copyErr != nil {
		if cpuExceeded.Load() {
			s.logger.Warn("workerd cpu limit exceeded during response", "workload", cfg.Workload)
			panic(http.ErrAbortHandler)
		}
		if errors.Is(copyErr, errResponseTooLarge) {
			s.logger.Warn("workerd response exceeded limit", "workload", cfg.Workload, "limit_bytes", maxResponse)
			_ = resp.Body.Close()
			panic(http.ErrAbortHandler)
		}
		if reqCtx.Err() == nil && r.Context().Err() == nil {
			s.logger.Debug("workerd response stream interrupted", "workload", cfg.Workload, "error", copyErr)
		}
	}
}

type boundedFlushingWriter struct {
	w        http.ResponseWriter
	flusher  http.Flusher
	max      int64
	written  int64
	exceeded bool
}

func (b *boundedFlushingWriter) Write(p []byte) (int, error) {
	if b.max > 0 && b.written+int64(len(p)) > b.max {
		remaining := b.max - b.written
		if remaining > 0 {
			n, err := b.w.Write(p[:remaining])
			b.written += int64(n)
			if b.flusher != nil {
				b.flusher.Flush()
			}
			if err != nil {
				return n, err
			}
		}
		b.exceeded = true
		return len(p), errResponseTooLarge
	}
	n, err := b.w.Write(p)
	b.written += int64(n)
	if b.flusher != nil && n > 0 {
		b.flusher.Flush()
	}
	return n, err
}

func copyResponseStream(w http.ResponseWriter, body io.Reader, maxBytes int64) (int64, error) {
	flusher, _ := w.(http.Flusher)
	writer := &boundedFlushingWriter{w: w, flusher: flusher, max: maxBytes}
	_, err := io.CopyBuffer(writer, body, make([]byte, 32<<10))
	return writer.written, err
}

func (s *Server) handleWorkerdTransportFailure(slot *workerdSlot, proc *workerdProcess, reqCtx context.Context, r *http.Request, w http.ResponseWriter, err error, cpuExceeded *atomic.Bool) {
	if cpuExceeded != nil && cpuExceeded.Load() {
		writeError(w, http.StatusServiceUnavailable, "cpu limit exceeded")
		return
	}
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
		return
	}
	if !proc.alive() {
		s.discardWorkerd(slot, proc)
	}
	if reqCtx.Err() != nil {
		if errors.Is(reqCtx.Err(), context.DeadlineExceeded) {
			writeError(w, http.StatusGatewayTimeout, "request timeout")
			return
		}
		if r.Context().Err() == nil {
			writeError(w, http.StatusGatewayTimeout, "request canceled")
		}
		return
	}
	s.logger.Warn("workerd request failed", "workload", proc.workload, "error", err)
	writeError(w, http.StatusBadGateway, "runtime request failed")
}

func (s *Server) watchWorkerdCPU(slot *workerdSlot, proc *workerdProcess, limitMs int64, exceeded *atomic.Bool, cancel context.CancelCauseFunc, done <-chan struct{}) {
	baseline, err := processCPUTime(proc.pid)
	if err != nil {
		return
	}
	ticker := time.NewTicker(workerdCPUPoll)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			return
		case <-proc.exited:
			return
		case <-ticker.C:
			used, readErr := processCPUTime(proc.pid)
			if readErr != nil {
				if !proc.alive() {
					return
				}
				continue
			}
			delta := used - baseline
			if delta < 0 {
				baseline = used
				continue
			}
			if delta.Milliseconds() >= limitMs {
				exceeded.Store(true)
				s.logger.Warn("workerd cpu limit exceeded", "workload", proc.workload, "cpu_ms", delta.Milliseconds(), "limit_ms", limitMs)
				proc.kill()
				s.discardWorkerd(slot, proc)
				cancel(errCPULimitExceeded)
				return
			}
		}
	}
}

func scanProcessLines(reader io.Reader, emit func(string)) {
	br := bufio.NewReaderSize(reader, 4096)
	var buf []byte
	truncated := false
	for {
		chunk, err := br.ReadSlice('\n')
		if !truncated {
			remaining := maxWorkerdLogLine - len(buf)
			if remaining > 0 {
				if len(chunk) > remaining {
					buf = append(buf, chunk[:remaining]...)
					truncated = true
				} else {
					buf = append(buf, chunk...)
				}
			} else if len(chunk) > 0 {
				truncated = true
			}
		}
		if err == nil {
			line := strings.TrimRight(strings.TrimSuffix(string(buf), "\n"), "\r")
			emit(line)
			buf = buf[:0]
			truncated = false
			continue
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if len(buf) > 0 {
			line := strings.TrimRight(strings.TrimSuffix(string(buf), "\n"), "\r")
			emit(line)
		}
		return
	}
}

func minimalWorkerdEnv(dir string) []string {
	env := []string{"HOME=" + dir, "TMPDIR=" + dir}
	if path := os.Getenv("PATH"); path != "" {
		env = append(env, "PATH="+path)
	}
	return env
}

func freePort() (int, error) {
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

func buildWorkerdConfig(cfg *protocol.IsolateRuntimeConfig, nonce string, proxyPort, workerdPort int) string {
	bindings := make(map[string]string, len(cfg.Env)+len(cfg.Secrets)+len(cfg.BindingNames)+1)
	for name, value := range cfg.Env {
		bindings[name] = value
	}
	for name, value := range cfg.Secrets {
		bindings[name] = value
	}
	bindings["MOTHERBASE_WORKLOAD"] = cfg.Workload
	names := append([]string(nil), cfg.BindingNames...)
	sort.Strings(names)
	for i, name := range names {
		if i > 0 && names[i-1] == name {
			continue
		}
		bindings[protocol.BindingEnvName(name)] = fmt.Sprintf("http://127.0.0.1:%d/bindings/%s/%s", proxyPort, nonce, url.PathEscape(name))
	}
	keys := make([]string, 0, len(bindings))
	for name := range bindings {
		keys = append(keys, name)
	}
	sort.Strings(keys)

	var b strings.Builder
	b.WriteString("using Workerd = import \"/workerd/workerd.capnp\";\n")
	b.WriteString("const config :Workerd.Config = (\n")
	b.WriteString("  services = [\n")
	b.WriteString("    (name = \"main\", worker = (\n")
	b.WriteString("      modules = [(name = \"worker.js\", esModule = embed \"worker.js\")],\n")
	b.WriteString("      compatibilityDate = \"")
	b.WriteString(workerdCompatibilityDate)
	b.WriteString("\",\n")
	b.WriteString("      bindings = [\n")
	for _, name := range keys {
		b.WriteString("        (name = ")
		b.WriteString(capnpQuote(name))
		b.WriteString(", text = ")
		b.WriteString(capnpQuote(bindings[name]))
		b.WriteString("),\n")
	}
	b.WriteString("      ],\n")
	// Egress allow rules are not supported by the M1 runtime; all outbound traffic goes through
	// the binding proxy, which only serves registered binding routes (deny semantics).
	b.WriteString("      globalOutbound = \"bindingsProxy\")),\n")
	b.WriteString("    (name = \"bindingsProxy\", external = (address = \"")
	fmt.Fprintf(&b, "127.0.0.1:%d", proxyPort)
	b.WriteString("\", http = ())),\n")
	b.WriteString("  ],\n")
	b.WriteString("  sockets = [\n")
	b.WriteString("    (name = \"http\", address = \"")
	fmt.Fprintf(&b, "127.0.0.1:%d", workerdPort)
	b.WriteString("\", http = (), service = \"main\"),\n")
	b.WriteString("  ]);\n")
	return b.String()
}

func capnpQuote(value string) string {
	var b strings.Builder
	b.Grow(len(value) + 2)
	b.WriteByte('"')
	for value != "" {
		r, size := utf8.DecodeRuneInString(value)
		if r == utf8.RuneError && size == 1 {
			fmt.Fprintf(&b, "\\x%02x", value[0])
			value = value[1:]
			continue
		}
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, "\\x%02x", r)
			} else {
				b.WriteRune(r)
			}
		}
		value = value[size:]
	}
	b.WriteByte('"')
	return b.String()
}
