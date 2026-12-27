package hostmonitor_test

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/tai-kun/motherbase/internal/hostmonitor"
)

func writeProcFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
}

func baseProcFiles() map[string]string {
	return map[string]string{
		"stat":    "cpu  100 0 50 850 0 0 0 0 0 0\ncpu0 50 0 25 425 0 0 0 0 0 0\n",
		"meminfo": "MemTotal:       1000 kB\nMemFree:         100 kB\nMemAvailable:    400 kB\nBuffers:          50 kB\nCached:          150 kB\n",
		"loadavg": "0.50 0.25 0.10 1/100 1234\n",
		"uptime":  "3600.75 7200.00\n",
	}
}

func TestSampleFakeProcAndCPUDelta(t *testing.T) {
	// Arrange
	procDir := t.TempDir()
	writeProcFiles(t, procDir, baseProcFiles())
	fixedNow := time.Date(2026, 8, 9, 10, 11, 12, 345, time.UTC)
	collector := hostmonitor.New(hostmonitor.Options{
		ProcRoot: procDir,
		DiskPath: t.TempDir(),
		Now:      func() time.Time { return fixedNow },
	})

	// Act
	first, err := collector.Sample(context.Background())

	// Assert
	if err != nil {
		t.Fatalf("Sample() first error = %v", err)
	}
	if first.CPUPercent != 0 {
		t.Errorf("first CPUPercent = %v, want 0", first.CPUPercent)
	}
	if first.CPUCount <= 0 {
		t.Errorf("CPUCount = %d, want > 0", first.CPUCount)
	}
	if first.MemoryTotalBytes != 1000*1024 || first.MemoryUsedBytes != 600*1024 {
		t.Errorf("memory = %d/%d, want total 1024000 used 614400", first.MemoryUsedBytes, first.MemoryTotalBytes)
	}
	if first.Load1 != 0.5 || first.Load5 != 0.25 || first.Load15 != 0.1 {
		t.Errorf("load = %v/%v/%v", first.Load1, first.Load5, first.Load15)
	}
	if first.UptimeSeconds != 3600 {
		t.Errorf("UptimeSeconds = %d, want 3600", first.UptimeSeconds)
	}
	if first.CollectedAt != "2026-08-09T10:11:12.000000345Z" {
		t.Errorf("CollectedAt = %q", first.CollectedAt)
	}
	if first.DiskTotalBytes == 0 || first.DiskUsedBytes > first.DiskTotalBytes {
		t.Errorf("disk = used %d total %d", first.DiskUsedBytes, first.DiskTotalBytes)
	}

	// Act: increase total by 200, idle by 130 (35% busy)
	writeProcFiles(t, procDir, map[string]string{
		"stat": "cpu  150 0 70 980 0 0 0 0 0 0\n",
	})
	second, err := collector.Sample(context.Background())

	// Assert
	if err != nil {
		t.Fatalf("Sample() second error = %v", err)
	}
	if math.Abs(second.CPUPercent-35) > 0.0001 {
		t.Errorf("second CPUPercent = %v, want 35", second.CPUPercent)
	}

	// Act: idle only increase (0% busy)
	writeProcFiles(t, procDir, map[string]string{
		"stat": "cpu  150 0 70 1000 0 0 0 0 0 0\n",
	})
	third, err := collector.Sample(context.Background())
	if err != nil {
		t.Fatalf("Sample() third error = %v", err)
	}
	if third.CPUPercent != 0 {
		t.Errorf("third CPUPercent = %v, want 0", third.CPUPercent)
	}

	// Act: counters reset lower (underflow protection)
	writeProcFiles(t, procDir, map[string]string{
		"stat": "cpu  10 0 5 20 0 0 0 0 0 0\n",
	})
	reset, err := collector.Sample(context.Background())
	if err != nil {
		t.Fatalf("Sample() reset error = %v", err)
	}
	if reset.CPUPercent != 0 {
		t.Errorf("reset CPUPercent = %v, want 0", reset.CPUPercent)
	}
}

func TestSampleMemAvailableFallbackAndClamp(t *testing.T) {
	// Arrange
	procDir := t.TempDir()
	writeProcFiles(t, procDir, map[string]string{
		"stat":    "cpu 10 0 10 80\n",
		"meminfo": "MemTotal: 1000 kB\nMemFree: 200 kB\nBuffers: 100 kB\nCached: 300 kB\n",
		"loadavg": "1.0 2.0 3.0\n",
		"uptime":  "10\n",
	})
	collector := hostmonitor.New(hostmonitor.Options{
		ProcRoot: procDir,
		DiskPath: t.TempDir(),
	})

	// Act
	metrics, err := collector.Sample(context.Background())

	// Assert
	if err != nil {
		t.Fatalf("Sample() error = %v", err)
	}
	if metrics.MemoryTotalBytes != 1000*1024 {
		t.Errorf("MemoryTotalBytes = %d", metrics.MemoryTotalBytes)
	}
	if metrics.MemoryUsedBytes != 400*1024 {
		t.Errorf("MemoryUsedBytes = %d, want %d", metrics.MemoryUsedBytes, 400*1024)
	}

	// Act: available exceeds total
	writeProcFiles(t, procDir, map[string]string{
		"meminfo": "MemTotal: 100 kB\nMemAvailable: 200 kB\n",
	})
	clamped, err := collector.Sample(context.Background())

	// Assert
	if err != nil {
		t.Fatalf("Sample() clamp error = %v", err)
	}
	if clamped.MemoryUsedBytes != 0 {
		t.Errorf("clamped MemoryUsedBytes = %d, want 0", clamped.MemoryUsedBytes)
	}
}

func TestSampleCPUDeltaWithIOWait(t *testing.T) {
	// Arrange
	procDir := t.TempDir()
	files := baseProcFiles()
	files["stat"] = "cpu 100 0 50 700 100 0 0 0\n"
	writeProcFiles(t, procDir, files)
	collector := hostmonitor.New(hostmonitor.Options{
		ProcRoot: procDir,
		DiskPath: t.TempDir(),
	})
	if _, err := collector.Sample(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Act: delta total 200, iowait delta 200 -> idle delta 200 => 0% busy
	writeProcFiles(t, procDir, map[string]string{
		"stat": "cpu 100 0 50 700 300 0 0 0\n",
	})
	metrics, err := collector.Sample(context.Background())

	// Assert
	if err != nil {
		t.Fatalf("Sample() error = %v", err)
	}
	if metrics.CPUPercent != 0 {
		t.Errorf("CPUPercent = %v, want 0 with iowait included as idle", metrics.CPUPercent)
	}
}

func TestSampleErrors(t *testing.T) {
	valid := baseProcFiles()
	cases := []struct {
		name     string
		mutate   func(files map[string]string)
		diskPath string
		ctx      context.Context
	}{
		{name: "missing stat", mutate: func(f map[string]string) { delete(f, "stat") }},
		{name: "bad stat", mutate: func(f map[string]string) { f["stat"] = "cpu x 0 0 0\n" }},
		{name: "no cpu line", mutate: func(f map[string]string) { f["stat"] = "intr 1\n" }},
		{name: "short stat", mutate: func(f map[string]string) { f["stat"] = "cpu 1 2\n" }},
		{name: "missing meminfo", mutate: func(f map[string]string) { delete(f, "meminfo") }},
		{name: "meminfo missing total", mutate: func(f map[string]string) { f["meminfo"] = "MemAvailable: 10 kB\n" }},
		{name: "meminfo bad value", mutate: func(f map[string]string) { f["meminfo"] = "MemTotal: lots kB\n" }},
		{name: "missing loadavg", mutate: func(f map[string]string) { delete(f, "loadavg") }},
		{name: "short loadavg", mutate: func(f map[string]string) { f["loadavg"] = "0.1 0.2\n" }},
		{name: "bad loadavg", mutate: func(f map[string]string) { f["loadavg"] = "0.1 nope 0.3\n" }},
		{name: "nan loadavg", mutate: func(f map[string]string) { f["loadavg"] = "NaN 0.2 0.3\n" }},
		{name: "missing uptime", mutate: func(f map[string]string) { delete(f, "uptime") }},
		{name: "empty uptime", mutate: func(f map[string]string) { f["uptime"] = "\n" }},
		{name: "bad uptime", mutate: func(f map[string]string) { f["uptime"] = "abc\n" }},
		{name: "negative uptime", mutate: func(f map[string]string) { f["uptime"] = "-1\n" }},
		{name: "disk error", diskPath: filepath.Join(t.TempDir(), "does-not-exist")},
		{name: "canceled context", ctx: func() context.Context { c, cancel := context.WithCancel(context.Background()); cancel(); return c }()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			procDir := t.TempDir()
			files := make(map[string]string, len(valid))
			for k, v := range valid {
				files[k] = v
			}
			if tc.mutate != nil {
				tc.mutate(files)
			}
			writeProcFiles(t, procDir, files)
			diskPath := tc.diskPath
			if diskPath == "" {
				diskPath = t.TempDir()
			}
			collector := hostmonitor.New(hostmonitor.Options{
				ProcRoot: procDir,
				DiskPath: diskPath,
			})
			ctx := tc.ctx
			if ctx == nil {
				ctx = context.Background()
			}

			// Act
			_, err := collector.Sample(ctx)

			// Assert
			if err == nil {
				t.Fatal("Sample() error = nil, want error")
			}
		})
	}
}

func TestCollectorConcurrentSamples(t *testing.T) {
	// Arrange
	procDir := t.TempDir()
	writeProcFiles(t, procDir, baseProcFiles())
	collector := hostmonitor.New(hostmonitor.Options{
		ProcRoot: procDir,
		DiskPath: t.TempDir(),
	})
	var wg sync.WaitGroup

	// Act
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 10 {
				metrics, err := collector.Sample(context.Background())
				if err != nil {
					t.Errorf("Sample() error = %v", err)
					return
				}
				if metrics.CPUPercent < 0 || metrics.CPUPercent > 100 || math.IsNaN(metrics.CPUPercent) {
					t.Errorf("CPUPercent out of range: %v", metrics.CPUPercent)
				}
			}
		}()
	}
	wg.Wait()

	// Assert
	if _, err := os.Stat(filepath.Join(procDir, "stat")); err != nil {
		t.Fatalf("stat file disappeared: %v", err)
	}
}

func TestSampleRealProc(t *testing.T) {
	// Arrange
	if _, err := os.Stat("/proc/stat"); err != nil {
		t.Skip("/proc/stat not available")
	}
	collector := hostmonitor.New(hostmonitor.Options{DiskPath: t.TempDir()})

	// Act
	metrics, err := collector.Sample(context.Background())

	// Assert
	if err != nil {
		t.Fatalf("Sample() error = %v", err)
	}
	if metrics.CPUCount <= 0 || metrics.MemoryTotalBytes == 0 || metrics.DiskTotalBytes == 0 || metrics.Hostname == "" {
		t.Errorf("unexpected real metrics: %+v", metrics)
	}
	if metrics.CPUPercent != 0 || metrics.DiskUsedBytes > metrics.DiskTotalBytes || metrics.MemoryUsedBytes > metrics.MemoryTotalBytes {
		t.Errorf("invalid real metrics: %+v", metrics)
	}
	if _, err := time.Parse(time.RFC3339Nano, metrics.CollectedAt); err != nil {
		t.Errorf("CollectedAt = %q: %v", metrics.CollectedAt, err)
	}
}
