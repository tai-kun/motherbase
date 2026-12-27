package app

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunHelpAndUsage(t *testing.T) {
	t.Run("top level help", func(t *testing.T) {
		// Arrange
		var stdout, stderr bytes.Buffer

		// Act
		code := Run(context.Background(), []string{"--help"}, &stdout, &stderr, getenvMap(nil))

		// Assert
		if code != 0 {
			t.Fatalf("Run(--help) code = %d, want 0", code)
		}
		if !strings.Contains(stdout.String(), "control") ||
			!strings.Contains(stdout.String(), "isolate-runner") ||
			!strings.Contains(stdout.String(), "pod-wrapper") {
			t.Fatalf("stdout = %q", stdout.String())
		}
		if stderr.Len() != 0 {
			t.Fatalf("stderr = %q, want empty", stderr.String())
		}
	})

	t.Run("short help", func(t *testing.T) {
		// Arrange
		var stdout, stderr bytes.Buffer

		// Act
		code := Run(context.Background(), []string{"-h"}, &stdout, &stderr, getenvMap(nil))

		// Assert
		if code != 0 || !strings.Contains(stdout.String(), "Usage: motherbase") {
			t.Fatalf("Run(-h) = %d, stdout=%q", code, stdout.String())
		}
	})

	t.Run("no subcommand", func(t *testing.T) {
		// Arrange
		var stdout, stderr bytes.Buffer

		// Act
		code := Run(context.Background(), nil, &stdout, &stderr, getenvMap(nil))

		// Assert
		if code != 2 {
			t.Fatalf("Run() code = %d, want 2", code)
		}
		if !strings.Contains(stderr.String(), "subcommand is required") || !strings.Contains(stderr.String(), "Usage: motherbase") {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})

	t.Run("unknown subcommand", func(t *testing.T) {
		// Arrange
		var stdout, stderr bytes.Buffer

		// Act
		code := Run(context.Background(), []string{"mystery"}, &stdout, &stderr, getenvMap(nil))

		// Assert
		if code != 2 {
			t.Fatalf("Run(mystery) code = %d, want 2", code)
		}
		if !strings.Contains(stderr.String(), "unknown subcommand") || !strings.Contains(stderr.String(), "mystery") {
			t.Fatalf("stderr = %q", stderr.String())
		}
	})
}

func TestRunRoleHelp(t *testing.T) {
	tests := []struct {
		role     string
		contains []string
	}{
		{role: "control", contains: []string{"-data-dir", "-control-url", "-public-url"}},
		{role: "isolate-runner", contains: []string{"-internal-secret", "-workerd-bin"}},
		{role: "pod-wrapper", contains: []string{"-workload", "-shutdown-timeout", "-memory-limit-bytes"}},
	}
	for _, tt := range tests {
		t.Run(tt.role, func(t *testing.T) {
			// Arrange
			var stdout, stderr bytes.Buffer

			// Act
			code := Run(context.Background(), []string{tt.role, "--help"}, &stdout, &stderr, getenvMap(nil))

			// Assert
			if code != 0 {
				t.Fatalf("Run(%s --help) code = %d, want 0", tt.role, code)
			}
			if !strings.Contains(stdout.String(), "Usage: motherbase "+tt.role) {
				t.Fatalf("stdout = %q", stdout.String())
			}
			for _, want := range tt.contains {
				if !strings.Contains(stdout.String(), want) {
					t.Fatalf("stdout missing %q: %s", want, stdout.String())
				}
			}
			if stderr.Len() != 0 {
				t.Fatalf("stderr = %q, want empty", stderr.String())
			}
		})
	}
}

func TestRunParseErrors(t *testing.T) {
	tests := []struct {
		name     string
		args     []string
		env      map[string]string
		contains string
	}{
		{name: "control bad flag", args: []string{"control", "--bogus"}, contains: "bogus"},
		{name: "isolate missing secret", args: []string{"isolate-runner"}, contains: "internal-secret"},
		{
			name:     "pod missing token",
			args:     []string{"pod-wrapper", "--control-url", "http://127.0.0.1:8080", "--workload", "demo"},
			contains: "MOTHERBASE_WORKLOAD_TOKEN",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			var stdout, stderr bytes.Buffer

			// Act
			code := Run(context.Background(), tt.args, &stdout, &stderr, getenvMap(tt.env))

			// Assert
			if code != 2 {
				t.Fatalf("Run() code = %d, want 2; stderr = %s", code, stderr.String())
			}
			if !strings.Contains(stderr.String(), tt.contains) {
				t.Fatalf("stderr = %q, want %q", stderr.String(), tt.contains)
			}
		})
	}
}

func TestRunControlRuntimeError(t *testing.T) {
	// Arrange
	var stdout, stderr bytes.Buffer
	args := []string{
		"control",
		"--data-dir", t.TempDir(),
		"--listen", "127.0.0.1:0",
		"--control-url", "http://127.0.0.1:18080",
		"--public-url", "http://localhost:18080",
		"--kubeconfig", filepath.Join(t.TempDir(), "missing-kubeconfig"),
	}
	env := map[string]string{
		"MOTHERBASE_INTERNAL_SECRET": "internal-secret",
		"MOTHERBASE_BOOTSTRAP_TOKEN": "bootstrap-token",
	}

	// Act
	code := Run(context.Background(), args, &stdout, &stderr, getenvMap(env))

	// Assert
	if code != 1 {
		t.Fatalf("Run() code = %d, want 1; stderr = %s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "control:") || !strings.Contains(stderr.String(), "kubeconfig") {
		t.Fatalf("stderr = %q, want control kubeconfig error", stderr.String())
	}
}
