//go:build linux

package isolate

import (
	"bytes"
	"errors"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/tai-kun/motherbase/internal/runtime/procutil"
)

func killProcessTree(pid int, sig syscall.Signal) error {
	return procutil.KillTree(pid, sig)
}

func processTreeRSS(pid int) (int64, error) {
	return procutil.TreeRSS(pid)
}

// Linux reports /proc/<pid>/stat CPU times in 100 Hz clock ticks on supported targets.
func processCPUTime(pid int) (time.Duration, error) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat") //nolint:gosec // Path derived from numeric pid.
	if err != nil {
		return 0, err
	}
	closeParen := bytes.LastIndexByte(data, ')')
	if closeParen < 0 || closeParen+2 > len(data) {
		return 0, errors.New("invalid proc stat format")
	}
	fields := strings.Fields(string(data[closeParen+2:]))
	if len(fields) < 13 {
		return 0, errors.New("proc stat missing cpu fields")
	}
	userTicks, err := strconv.ParseInt(fields[11], 10, 64)
	if err != nil || userTicks < 0 {
		return 0, errors.New("invalid proc stat user ticks")
	}
	systemTicks, err := strconv.ParseInt(fields[12], 10, 64)
	if err != nil || systemTicks < 0 {
		return 0, errors.New("invalid proc stat system ticks")
	}
	const maxTicks = int64((1<<63 - 1) / (10 * time.Millisecond))
	if userTicks > maxTicks || systemTicks > maxTicks-userTicks {
		return time.Duration(1<<63 - 1), nil
	}
	return time.Duration(userTicks+systemTicks) * 10 * time.Millisecond, nil
}
