package hostmonitor_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tai-kun/motherbase/internal/hostmonitor"
)

const hostProcRootEnv = "MOTHERBASE_HOST_PROC_ROOT"

func requireHostProcRootEnvUnset(t *testing.T) {
	t.Helper()
	t.Setenv(hostProcRootEnv, "sentinel-to-restore-original-value")
	if err := os.Unsetenv(hostProcRootEnv); err != nil {
		t.Fatalf("unset %s: %v", hostProcRootEnv, err)
	}
}

func distinctiveProcFiles() map[string]string {
	return map[string]string{
		"stat":    "cpu  100 0 50 850 0 0 0 0 0 0\ncpu0 50 0 25 425 0 0 0 0 0 0\n",
		"meminfo": "MemTotal:       12345 kB\nMemFree:         100 kB\nMemAvailable:    400 kB\nBuffers:          50 kB\nCached:          150 kB\n",
		"loadavg": "7.25 6.50 5.75 1/100 1234\n",
		"uptime":  "12345.5 24691.0\n",
	}
}

func TestHostProcRootEnvUsedWhenSetAndDirectoryExists(t *testing.T) {
	// Arrange
	procDir := t.TempDir()
	writeProcFiles(t, procDir, distinctiveProcFiles())
	t.Setenv(hostProcRootEnv, procDir)
	collector := hostmonitor.New(hostmonitor.Options{
		DiskPath: t.TempDir(),
		Now:      func() time.Time { return time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC) },
	})

	// Act
	metrics, err := collector.Sample(context.Background())

	// Assert
	if err != nil {
		t.Fatalf("Sample() error = %v", err)
	}
	if metrics.MemoryTotalBytes != 12345*1024 {
		t.Errorf("MemoryTotalBytes = %d, want %d from %s fixture", metrics.MemoryTotalBytes, 12345*1024, procDir)
	}
	if metrics.Load1 != 7.25 || metrics.Load5 != 6.5 || metrics.Load15 != 5.75 {
		t.Errorf("load = %v/%v/%v, want 7.25/6.5/5.75 from %s fixture", metrics.Load1, metrics.Load5, metrics.Load15, procDir)
	}
	if metrics.UptimeSeconds != 12345 {
		t.Errorf("UptimeSeconds = %d, want 12345 from %s fixture", metrics.UptimeSeconds, procDir)
	}
}

func TestHostProcRootEnvFallsBackToProc(t *testing.T) {
	cases := []struct {
		name string
		env  func(t *testing.T)
	}{
		{name: "env unset", env: requireHostProcRootEnvUnset},
		{name: "env empty", env: func(t *testing.T) { t.Setenv(hostProcRootEnv, "") }},
		{name: "env directory missing", env: func(t *testing.T) {
			t.Setenv(hostProcRootEnv, filepath.Join(t.TempDir(), "does-not-exist"))
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			tc.env(t)
			collector := hostmonitor.New(hostmonitor.Options{
				DiskPath: t.TempDir(),
			})

			// Act
			metrics, err := collector.Sample(context.Background())

			// Assert
			if err != nil {
				t.Fatalf("Sample() error = %v", err)
			}
			if metrics.MemoryTotalBytes == 0 || metrics.UptimeSeconds == 0 {
				t.Errorf("fallback /proc metrics not collected: %+v", metrics)
			}
		})
	}
}
