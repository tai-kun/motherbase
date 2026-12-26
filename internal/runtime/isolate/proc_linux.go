//go:build linux

package isolate

import (
	"syscall"

	"github.com/tai-kun/motherbase/internal/runtime/procutil"
)

func killProcessTree(pid int, sig syscall.Signal) error {
	return procutil.KillTree(pid, sig)
}

func processTreeRSS(pid int) (int64, error) {
	return procutil.TreeRSS(pid)
}
