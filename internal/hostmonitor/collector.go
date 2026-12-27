// Package hostmonitor collects host resource usage metrics from procfs and
// statfs.
package hostmonitor

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Metrics is a point-in-time snapshot of host resource usage.
type Metrics struct {
	CPUPercent       float64
	CPUCount         int
	MemoryTotalBytes uint64
	MemoryUsedBytes  uint64
	DiskTotalBytes   uint64
	DiskUsedBytes    uint64
	Load1            float64
	Load5            float64
	Load15           float64
	UptimeSeconds    uint64
	Hostname         string
	CollectedAt      string
}

const (
	hostProcRootEnv = "MOTHERBASE_HOST_PROC_ROOT"
	defaultProcRoot = "/proc"
)

// Options configures a Collector. Zero values use system defaults.
type Options struct {
	ProcRoot string
	DiskPath string
	Now      func() time.Time
}

// Collector samples host metrics while retaining previous CPU counters.
type Collector struct {
	procRoot         string
	diskPath         string
	now              func() time.Time
	lastProcRootWarn string

	mu          sync.Mutex
	havePrevCPU bool
	prevTotal   uint64
	prevIdle    uint64
}

// New creates a Collector applying default options.
func New(opts Options) *Collector {
	if opts.DiskPath == "" {
		opts.DiskPath = "."
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Collector{
		procRoot: opts.ProcRoot,
		diskPath: opts.DiskPath,
		now:      opts.Now,
	}
}

// Sample collects a metrics snapshot. The first call reports CPUPercent 0;
// subsequent calls compute CPU usage from the delta since the previous call.
func (c *Collector) Sample(ctx context.Context) (Metrics, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return Metrics{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Metrics{}, err
	}

	procRoot := c.resolveProcRoot()
	total, idle, err := readCPUStat(filepath.Join(procRoot, "stat"))
	if err != nil {
		return Metrics{}, err
	}
	memTotal, memUsed, err := readMemInfo(filepath.Join(procRoot, "meminfo"))
	if err != nil {
		return Metrics{}, err
	}
	load1, load5, load15, err := readLoadAvg(filepath.Join(procRoot, "loadavg"))
	if err != nil {
		return Metrics{}, err
	}
	uptime, err := readUptime(filepath.Join(procRoot, "uptime"))
	if err != nil {
		return Metrics{}, err
	}
	diskTotal, diskUsed, err := readDisk(c.diskPath)
	if err != nil {
		return Metrics{}, err
	}
	hostname, err := os.Hostname()
	if err != nil {
		return Metrics{}, fmt.Errorf("hostmonitor: hostname: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return Metrics{}, err
	}

	cpuPercent := c.cpuPercent(total, idle)
	return Metrics{
		CPUPercent:       cpuPercent,
		CPUCount:         runtime.NumCPU(),
		MemoryTotalBytes: memTotal,
		MemoryUsedBytes:  memUsed,
		DiskTotalBytes:   diskTotal,
		DiskUsedBytes:    diskUsed,
		Load1:            load1,
		Load5:            load5,
		Load15:           load15,
		UptimeSeconds:    uptime,
		Hostname:         hostname,
		CollectedAt:      c.now().UTC().Format(time.RFC3339Nano),
	}, nil
}

func (c *Collector) resolveProcRoot() string {
	fallback := c.procRoot
	if fallback == "" {
		fallback = defaultProcRoot
	}
	envRoot := strings.TrimSpace(os.Getenv(hostProcRootEnv))
	if envRoot == "" {
		c.lastProcRootWarn = ""
		return fallback
	}
	//nolint:gosec // MOTHERBASE_HOST_PROC_ROOT is operator-provided deployment configuration (same trust level as other MOTHERBASE_* env vars); used read-only for procfs stats.
	info, err := os.Stat(envRoot)
	if err == nil && info.IsDir() {
		c.lastProcRootWarn = ""
		return envRoot
	}
	reason := "not a directory"
	if err != nil {
		reason = err.Error()
	}
	warnKey := envRoot + "\x00" + reason + "\x00" + fallback
	if c.lastProcRootWarn != warnKey {
		c.lastProcRootWarn = warnKey
		slog.Default().Warn(
			"hostmonitor: host proc root unavailable; using fallback",
			"env", hostProcRootEnv,
			"path", envRoot,
			"fallback", fallback,
			"reason", reason,
		)
	}
	return fallback
}

func (c *Collector) cpuPercent(total, idle uint64) float64 {
	if !c.havePrevCPU {
		c.havePrevCPU = true
		c.prevTotal = total
		c.prevIdle = idle
		return 0
	}
	prevTotal, prevIdle := c.prevTotal, c.prevIdle
	c.prevTotal = total
	c.prevIdle = idle
	if total < prevTotal || idle < prevIdle {
		return 0
	}
	deltaTotal := total - prevTotal
	deltaIdle := idle - prevIdle
	if deltaTotal == 0 {
		return 0
	}
	if deltaIdle > deltaTotal {
		deltaIdle = deltaTotal
	}
	percent := float64(deltaTotal-deltaIdle) / float64(deltaTotal) * 100
	if percent < 0 {
		return 0
	}
	if percent > 100 {
		return 100
	}
	return percent
}

//nolint:gosec // ProcRoot is an explicit configuration path
func readProcFile(path string) ([]byte, error) {
	return os.ReadFile(path)
}

func readCPUStat(path string) (total, idle uint64, err error) {
	data, err := readProcFile(path)
	if err != nil {
		return 0, 0, fmt.Errorf("hostmonitor: read stat: %w", err)
	}
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "cpu ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 5 {
			return 0, 0, fmt.Errorf("hostmonitor: parse stat: insufficient cpu fields")
		}
		limit := len(fields)
		if limit > 9 {
			limit = 9
		}
		values := make([]uint64, 0, limit-1)
		for _, token := range fields[1:limit] {
			value, parseErr := strconv.ParseUint(token, 10, 64)
			if parseErr != nil {
				return 0, 0, fmt.Errorf("hostmonitor: parse stat: %w", parseErr)
			}
			values = append(values, value)
		}
		for _, value := range values {
			total += value
		}
		idle = values[3]
		if len(values) > 4 {
			idle += values[4]
		}
		return total, idle, nil
	}
	if err := scanner.Err(); err != nil {
		return 0, 0, fmt.Errorf("hostmonitor: scan stat: %w", err)
	}
	return 0, 0, errors.New("hostmonitor: parse stat: aggregate cpu line not found")
}

func readMemInfo(path string) (totalBytes, usedBytes uint64, err error) {
	data, err := readProcFile(path)
	if err != nil {
		return 0, 0, fmt.Errorf("hostmonitor: read meminfo: %w", err)
	}
	values := make(map[string]uint64)
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	for scanner.Scan() {
		line := scanner.Text()
		key, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			continue
		}
		value, parseErr := strconv.ParseUint(fields[0], 10, 64)
		if parseErr != nil {
			return 0, 0, fmt.Errorf("hostmonitor: parse meminfo %s: %w", key, parseErr)
		}
		if len(fields) > 1 && strings.EqualFold(fields[1], "kB") {
			if value > math.MaxUint64/1024 {
				return 0, 0, fmt.Errorf("hostmonitor: meminfo %s overflow", key)
			}
			value *= 1024
		}
		values[strings.TrimSpace(key)] = value
	}
	if err := scanner.Err(); err != nil {
		return 0, 0, fmt.Errorf("hostmonitor: scan meminfo: %w", err)
	}
	total, ok := values["MemTotal"]
	if !ok {
		return 0, 0, errors.New("hostmonitor: parse meminfo: MemTotal missing")
	}
	available, ok := values["MemAvailable"]
	if !ok {
		available = saturatingAdd(values["MemFree"], values["Buffers"], values["Cached"])
	}
	if available > total {
		available = total
	}
	return total, total - available, nil
}

func saturatingAdd(values ...uint64) uint64 {
	var sum uint64
	for _, value := range values {
		if value > math.MaxUint64-sum {
			return math.MaxUint64
		}
		sum += value
	}
	return sum
}

func readLoadAvg(path string) (load1, load5, load15 float64, err error) {
	data, err := readProcFile(path)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("hostmonitor: read loadavg: %w", err)
	}
	fields := strings.Fields(string(data))
	if len(fields) < 3 {
		return 0, 0, 0, errors.New("hostmonitor: parse loadavg: insufficient fields")
	}
	loads := make([]float64, 3)
	for i := range loads {
		value, parseErr := strconv.ParseFloat(fields[i], 64)
		if parseErr != nil || math.IsNaN(value) || math.IsInf(value, 0) {
			return 0, 0, 0, fmt.Errorf("hostmonitor: parse loadavg: invalid value %q", fields[i])
		}
		loads[i] = value
	}
	return loads[0], loads[1], loads[2], nil
}

func readUptime(path string) (uint64, error) {
	data, err := readProcFile(path)
	if err != nil {
		return 0, fmt.Errorf("hostmonitor: read uptime: %w", err)
	}
	fields := strings.Fields(string(data))
	if len(fields) == 0 {
		return 0, errors.New("hostmonitor: parse uptime: empty file")
	}
	value, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return 0, fmt.Errorf("hostmonitor: parse uptime: invalid value %q", fields[0])
	}
	return uint64(value), nil
}

func readDisk(path string) (totalBytes, usedBytes uint64, err error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return 0, 0, fmt.Errorf("hostmonitor: statfs: %w", err)
	}
	if stat.Bsize <= 0 {
		return 0, 0, errors.New("hostmonitor: statfs: invalid block size")
	}
	blockSize := uint64(stat.Bsize)
	blocks := uint64(stat.Blocks)
	free := uint64(stat.Bfree)
	totalBytes = blocks * blockSize
	if free > blocks {
		free = blocks
	}
	usedBytes = (blocks - free) * blockSize
	return totalBytes, usedBytes, nil
}
