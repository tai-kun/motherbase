//go:build linux

package pod

import (
	"os"
	"syscall"

	"github.com/tai-kun/motherbase/internal/runtime/procutil"
)

func processTreeRSS() int64 {
	return procutil.RSS(procutil.Descendants(os.Getpid()))
}

func killProcessTree(sig syscall.Signal) error {
	return procutil.KillDescendants(os.Getpid(), sig)
}
