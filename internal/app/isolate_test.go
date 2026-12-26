package app

import (
	"context"
	"strings"
	"testing"
)

func TestParseIsolateRunnerOptions(t *testing.T) {
	// Arrange
	env := map[string]string{
		"MOTHERBASE_DATA_DIR":        "/data/env",
		"MOTHERBASE_LISTEN":          "127.0.0.1:9082",
		"MOTHERBASE_CONTROL_URL":     "http://control.env:8080/",
		"MOTHERBASE_INTERNAL_SECRET": "env-secret",
		"MOTHERBASE_WORKERD_BIN":     "/usr/bin/workerd-env",
		"MOTHERBASE_RUNTIME_DIR":     "/runtime/env",
	}

	// Act
	fromEnv, err := ParseIsolateRunnerOptions(nil, getenvMap(env))

	// Assert
	if err != nil {
		t.Fatalf("ParseIsolateRunnerOptions(env) error = %v", err)
	}
	if fromEnv.DataDir != "/data/env" ||
		fromEnv.Listen != "127.0.0.1:9082" ||
		fromEnv.ControlURL != "http://control.env:8080" ||
		fromEnv.InternalSecret != "env-secret" ||
		fromEnv.WorkerdBin != "/usr/bin/workerd-env" ||
		fromEnv.RuntimeDir != "/runtime/env" {
		t.Fatalf("ParseIsolateRunnerOptions(env) = %+v", fromEnv)
	}

	// Act
	fromFlags, err := ParseIsolateRunnerOptions([]string{
		"--data-dir", "/data/flag",
		"--listen", "127.0.0.1:9182",
		"--control-url", "http://control.flag:8080",
		"--internal-secret", "flag-secret",
		"--workerd-bin", "/opt/workerd",
		"--runtime-dir", "/runtime/flag",
	}, getenvMap(env))

	// Assert
	if err != nil {
		t.Fatalf("ParseIsolateRunnerOptions(flags) error = %v", err)
	}
	if fromFlags.DataDir != "/data/flag" ||
		fromFlags.Listen != "127.0.0.1:9182" ||
		fromFlags.ControlURL != "http://control.flag:8080" ||
		fromFlags.InternalSecret != "flag-secret" ||
		fromFlags.WorkerdBin != "/opt/workerd" ||
		fromFlags.RuntimeDir != "/runtime/flag" {
		t.Fatalf("ParseIsolateRunnerOptions(flags) = %+v", fromFlags)
	}

	// Act
	defaults, err := ParseIsolateRunnerOptions(nil, getenvMap(map[string]string{
		"MOTHERBASE_INTERNAL_SECRET": "secret",
	}))

	// Assert
	if err != nil {
		t.Fatalf("ParseIsolateRunnerOptions(defaults) error = %v", err)
	}
	if defaults.DataDir != "./data" ||
		defaults.Listen != ":8082" ||
		defaults.ControlURL != "http://motherbase-control:8080" ||
		defaults.InternalSecret != "secret" ||
		defaults.WorkerdBin != "workerd" ||
		defaults.RuntimeDir != "" {
		t.Fatalf("ParseIsolateRunnerOptions(defaults) = %+v", defaults)
	}
}

func TestParseIsolateRunnerOptionsErrors(t *testing.T) {
	tests := []struct {
		name string
		args []string
		env  map[string]string
	}{
		{name: "missing secret"},
		{name: "whitespace secret", env: map[string]string{"MOTHERBASE_INTERNAL_SECRET": "   "}},
		{name: "unknown flag", args: []string{"--bogus"}, env: map[string]string{"MOTHERBASE_INTERNAL_SECRET": "secret"}},
		{name: "unexpected argument", args: []string{"extra"}, env: map[string]string{"MOTHERBASE_INTERNAL_SECRET": "secret"}},
		{name: "empty data dir", args: []string{"--data-dir", ""}, env: map[string]string{"MOTHERBASE_INTERNAL_SECRET": "secret"}},
		{name: "empty listen", args: []string{"--listen", ""}, env: map[string]string{"MOTHERBASE_INTERNAL_SECRET": "secret"}},
		{name: "invalid control url", args: []string{"--control-url", "ftp://control"}, env: map[string]string{"MOTHERBASE_INTERNAL_SECRET": "secret"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			_, err := ParseIsolateRunnerOptions(tt.args, getenvMap(tt.env))

			// Assert
			if err == nil {
				t.Fatalf("ParseIsolateRunnerOptions() expected error")
			}
		})
	}
}

func TestRunIsolateRunnerCanceledContext(t *testing.T) {
	// Arrange
	opts := IsolateRunnerOptions{
		DataDir:        t.TempDir(),
		Listen:         "127.0.0.1:0",
		ControlURL:     "http://127.0.0.1:18080",
		InternalSecret: "internal-secret",
		WorkerdBin:     "workerd",
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Act
	err := RunIsolateRunner(ctx, opts)

	// Assert
	if err != nil {
		t.Fatalf("RunIsolateRunner() error = %v", err)
	}
}

func TestRunIsolateRunnerListenError(t *testing.T) {
	// Arrange
	opts := IsolateRunnerOptions{
		DataDir:        t.TempDir(),
		Listen:         "bad-address",
		ControlURL:     "http://127.0.0.1:18080",
		InternalSecret: "internal-secret",
		WorkerdBin:     "workerd",
	}

	// Act
	err := RunIsolateRunner(context.Background(), opts)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "listen") {
		t.Fatalf("RunIsolateRunner() error = %v, want listen error", err)
	}
}
