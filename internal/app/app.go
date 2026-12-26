// Package app is the production composition root for the multi-role motherbase binary.
package app

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
)

const topUsage = `Usage: motherbase <command> [flags]

Commands:
  control         Run the control plane server
  isolate-runner  Run the isolate runtime server
  pod-wrapper     Run a pod workload wrapper

Run "motherbase <command> --help" for role-specific flags.
`

const (
	exitOK      = 0
	exitFailure = 1
	exitUsage   = 2
)

// Run executes the motherbase multi-role binary and returns its process exit code.
func Run(ctx context.Context, args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	if ctx == nil {
		ctx = context.Background()
	}
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	if getenv == nil {
		getenv = os.Getenv
	}
	if len(args) == 0 {
		_, _ = fmt.Fprintln(stderr, "error: subcommand is required")
		_, _ = fmt.Fprintln(stderr)
		_, _ = fmt.Fprint(stderr, topUsage)
		return exitUsage
	}
	if isHelpArg(args[0]) {
		_, _ = fmt.Fprint(stdout, topUsage)
		return exitOK
	}

	role := args[0]
	roleArgs := args[1:]
	switch role {
	case "control":
		if hasHelpArg(roleArgs) {
			printControlHelp(stdout)
			return exitOK
		}
		opts, err := ParseControlOptions(roleArgs, getenv)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "control: %v\n", err)
			return exitUsage
		}
		runCtx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
		defer stop()
		if err := RunControl(runCtx, opts); err != nil {
			_, _ = fmt.Fprintf(stderr, "control: %v\n", err)
			return exitFailure
		}
		return exitOK
	case "isolate-runner":
		if hasHelpArg(roleArgs) {
			printIsolateRunnerHelp(stdout)
			return exitOK
		}
		opts, err := ParseIsolateRunnerOptions(roleArgs, getenv)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "isolate-runner: %v\n", err)
			return exitUsage
		}
		runCtx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
		defer stop()
		if err := RunIsolateRunner(runCtx, opts); err != nil {
			_, _ = fmt.Fprintf(stderr, "isolate-runner: %v\n", err)
			return exitFailure
		}
		return exitOK
	case "pod-wrapper":
		if hasHelpArg(roleArgs) {
			printPodWrapperHelp(stdout)
			return exitOK
		}
		opts, err := ParsePodWrapperOptions(roleArgs, getenv)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "pod-wrapper: %v\n", err)
			return exitUsage
		}
		runCtx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
		defer stop()
		code, err := RunPodWrapper(runCtx, opts)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "pod-wrapper: %v\n", err)
			if code == exitOK {
				code = exitFailure
			}
		}
		return code
	default:
		_, _ = fmt.Fprintf(stderr, "error: unknown subcommand %q\n\n", role)
		_, _ = fmt.Fprint(stderr, topUsage)
		return exitUsage
	}
}

func isHelpArg(arg string) bool {
	return arg == "-h" || arg == "--help"
}

func hasHelpArg(args []string) bool {
	for _, arg := range args {
		if isHelpArg(arg) {
			return true
		}
	}
	return false
}

func emptyGetenv(string) string {
	return ""
}

func printControlHelp(w io.Writer) {
	var opts ControlOptions
	printHelp(w, "control", func(fs *flag.FlagSet) error {
		return bindControlFlags(fs, &opts, emptyGetenv)
	})
}

func printIsolateRunnerHelp(w io.Writer) {
	var opts IsolateRunnerOptions
	printHelp(w, "isolate-runner", func(fs *flag.FlagSet) error {
		bindIsolateRunnerFlags(fs, &opts, emptyGetenv)
		return nil
	})
}

func printPodWrapperHelp(w io.Writer) {
	var opts PodWrapperOptions
	printHelp(w, "pod-wrapper", func(fs *flag.FlagSet) error {
		return bindPodWrapperFlags(fs, &opts, emptyGetenv)
	})
}

func printHelp(w io.Writer, role string, register func(*flag.FlagSet) error) {
	fs := flag.NewFlagSet(role, flag.ContinueOnError)
	fs.SetOutput(w)
	fs.Usage = func() {
		_, _ = fmt.Fprintf(w, "Usage: motherbase %s [flags]\n\nOptions:\n", role)
		fs.PrintDefaults()
	}
	if err := register(fs); err != nil {
		_, _ = fmt.Fprintf(w, "error: %v\n", err)
		return
	}
	_ = fs.Parse([]string{"--help"})
}
