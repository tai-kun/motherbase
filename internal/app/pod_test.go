package app

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/tai-kun/motherbase/internal/runtime/pod"
)

func TestParsePodWrapperOptions(t *testing.T) {
	// Arrange
	baseEnv := map[string]string{
		"MOTHERBASE_CONTROL_URL":    "http://control:8080",
		"MOTHERBASE_WORKLOAD":       "demo",
		"MOTHERBASE_WORKLOAD_TOKEN": "token-value",
	}

	// Act
	defaults, err := ParsePodWrapperOptions(nil, getenvMap(baseEnv))

	// Assert
	if err != nil {
		t.Fatalf("ParsePodWrapperOptions(defaults) error = %v", err)
	}
	if defaults.DataDir != "./data" ||
		defaults.ControlURL != "http://control:8080" ||
		defaults.Workload != "demo" ||
		defaults.WorkloadToken != "token-value" ||
		defaults.NodeBin != "node" ||
		defaults.ShutdownTimeout != 10*time.Second ||
		defaults.MemoryLimitBytes != 0 {
		t.Fatalf("ParsePodWrapperOptions(defaults) = %+v", defaults)
	}

	// Arrange
	env := map[string]string{
		"MOTHERBASE_DATA_DIR":           "/data/env",
		"MOTHERBASE_CONTROL_URL":        "https://control.env:8443/",
		"MOTHERBASE_WORKLOAD":           "env-workload",
		"MOTHERBASE_WORKLOAD_TOKEN":     "env-token",
		"MOTHERBASE_NODE_BIN":           "/usr/bin/node-env",
		"MOTHERBASE_SHUTDOWN_TIMEOUT":   "25s",
		"MOTHERBASE_MEMORY_LIMIT_BYTES": "104857600",
	}

	// Act
	fromEnv, err := ParsePodWrapperOptions(nil, getenvMap(env))

	// Assert
	if err != nil {
		t.Fatalf("ParsePodWrapperOptions(env) error = %v", err)
	}
	if fromEnv.DataDir != "/data/env" ||
		fromEnv.ControlURL != "https://control.env:8443" ||
		fromEnv.Workload != "env-workload" ||
		fromEnv.WorkloadToken != "env-token" ||
		fromEnv.NodeBin != "/usr/bin/node-env" ||
		fromEnv.ShutdownTimeout != 25*time.Second ||
		fromEnv.MemoryLimitBytes != 104857600 {
		t.Fatalf("ParsePodWrapperOptions(env) = %+v", fromEnv)
	}

	// Act
	fromFlags, err := ParsePodWrapperOptions([]string{
		"--data-dir", "/data/flag",
		"--control-url", "http://control.flag:8080",
		"--workload", "flag-workload",
		"--node-bin", "/opt/node",
		"--shutdown-timeout", "5s",
		"--memory-limit-bytes", "123456",
	}, getenvMap(env))

	// Assert
	if err != nil {
		t.Fatalf("ParsePodWrapperOptions(flags) error = %v", err)
	}
	if fromFlags.DataDir != "/data/flag" ||
		fromFlags.ControlURL != "http://control.flag:8080" ||
		fromFlags.Workload != "flag-workload" ||
		fromFlags.WorkloadToken != "env-token" ||
		fromFlags.NodeBin != "/opt/node" ||
		fromFlags.ShutdownTimeout != 5*time.Second ||
		fromFlags.MemoryLimitBytes != 123456 {
		t.Fatalf("ParsePodWrapperOptions(flags) = %+v", fromFlags)
	}
}

func TestParsePodWrapperOptionsErrors(t *testing.T) {
	validEnv := func() map[string]string {
		return map[string]string{
			"MOTHERBASE_CONTROL_URL":    "http://control:8080",
			"MOTHERBASE_WORKLOAD":       "demo",
			"MOTHERBASE_WORKLOAD_TOKEN": "token",
		}
	}
	tests := []struct {
		name string
		args []string
		env  map[string]string
	}{
		{name: "missing control url", env: map[string]string{"MOTHERBASE_WORKLOAD": "demo", "MOTHERBASE_WORKLOAD_TOKEN": "token"}},
		{name: "invalid control url", env: func() map[string]string { m := validEnv(); m["MOTHERBASE_CONTROL_URL"] = "ftp://control"; return m }()},
		{name: "missing workload", env: map[string]string{"MOTHERBASE_CONTROL_URL": "http://control:8080", "MOTHERBASE_WORKLOAD_TOKEN": "token"}},
		{name: "missing token", env: map[string]string{"MOTHERBASE_CONTROL_URL": "http://control:8080", "MOTHERBASE_WORKLOAD": "demo"}},
		{name: "invalid shutdown env", env: func() map[string]string { m := validEnv(); m["MOTHERBASE_SHUTDOWN_TIMEOUT"] = "soon"; return m }()},
		{name: "invalid memory env", env: func() map[string]string { m := validEnv(); m["MOTHERBASE_MEMORY_LIMIT_BYTES"] = "lots"; return m }()},
		{name: "zero shutdown flag", args: []string{"--shutdown-timeout", "0s"}, env: validEnv()},
		{name: "negative shutdown flag", args: []string{"--shutdown-timeout", "-1s"}, env: validEnv()},
		{name: "negative memory flag", args: []string{"--memory-limit-bytes", "-1"}, env: validEnv()},
		{name: "empty data dir", args: []string{"--data-dir", ""}, env: validEnv()},
		{name: "unknown flag", args: []string{"--bogus"}, env: validEnv()},
		{name: "unexpected argument", args: []string{"extra"}, env: validEnv()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			_, err := ParsePodWrapperOptions(tt.args, getenvMap(tt.env))

			// Assert
			if err == nil {
				t.Fatalf("ParsePodWrapperOptions() expected error")
			}
		})
	}
}

func TestPodExitResult(t *testing.T) {
	// Arrange
	exitErr := &pod.ExitError{Code: 7}
	wrappedExitErr := fmt.Errorf("wrapped: %w", &pod.ExitError{Code: 137})
	otherErr := errors.New("wrapper failure")

	tests := []struct {
		name     string
		err      error
		wantCode int
		wantErr  error
	}{
		{name: "nil", err: nil, wantCode: 0},
		{name: "exit error", err: exitErr, wantCode: 7},
		{name: "wrapped exit error", err: wrappedExitErr, wantCode: 137},
		{name: "other error", err: otherErr, wantCode: 1, wantErr: otherErr},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			code, err := podExitResult(tt.err)

			// Assert
			if code != tt.wantCode {
				t.Fatalf("podExitResult() code = %d, want %d", code, tt.wantCode)
			}
			if tt.wantErr == nil && err != nil {
				t.Fatalf("podExitResult() error = %v, want nil", err)
			}
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Fatalf("podExitResult() error = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestRunPodWrapperCanceledBeforeStart(t *testing.T) {
	// Arrange
	opts := PodWrapperOptions{
		DataDir:         t.TempDir(),
		ControlURL:      "http://127.0.0.1:1",
		Workload:        "demo",
		WorkloadToken:   "token",
		NodeBin:         "node",
		ShutdownTimeout: 10 * time.Second,
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Act
	code, err := RunPodWrapper(ctx, opts)

	// Assert
	if code != 1 || err == nil {
		t.Fatalf("RunPodWrapper() = %d, %v, want 1, error", code, err)
	}
}
