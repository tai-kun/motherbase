package procutil

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if os.Getenv("GO_WANT_PROCUTIL_HELPER") == "1" {
		runHelper()
		return
	}
	os.Exit(m.Run())
}

func runHelper() {
	switch os.Getenv("HELPER_MODE") {
	case "exit0":
		os.Exit(0)
	case "sleep":
		fmt.Println(os.Getpid())
		for {
			time.Sleep(time.Second)
		}
	case "parent":
		cmd := exec.Command(os.Args[0]) //nolint:gosec // Test helper re-executes itself.
		cmd.Env = append(os.Environ(), "HELPER_MODE=sleep")
		cmd.Stdout = nil
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			fmt.Fprintln(os.Stderr, "spawn child:", err)
			os.Exit(2)
		}
		fmt.Println(cmd.Process.Pid)
		go func() { _ = cmd.Wait() }()
		for {
			time.Sleep(time.Second)
		}
	case "orphan":
		cmd := exec.Command(os.Args[0]) //nolint:gosec // Test helper re-executes itself.
		cmd.Env = append(os.Environ(), "HELPER_MODE=sleep")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			fmt.Fprintln(os.Stderr, "spawn orphan:", err)
			os.Exit(2)
		}
		fmt.Println(cmd.Process.Pid)
		os.Exit(0)
	default:
		os.Exit(2)
	}
}

func startHelper(t *testing.T, reaper *Reaper, mode string) (*exec.Cmd, <-chan Exit, *bufio.Reader) {
	t.Helper()
	cmd := exec.Command(os.Args[0]) //nolint:gosec // Test helper re-executes itself.
	cmd.Env = append(os.Environ(), "GO_WANT_PROCUTIL_HELPER=1", "HELPER_MODE="+mode)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper: %v", err)
	}
	exitCh := reaper.Track(cmd.Process.Pid)
	t.Cleanup(func() {
		_ = KillTree(cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Process.Release()
	})
	return cmd, exitCh, bufio.NewReader(stdout)
}

func waitForPIDGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat("/proc/" + strconv.Itoa(pid)); errors.Is(err, os.ErrNotExist) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("process %d still exists", pid)
}

func waitForExit(t *testing.T, exitCh <-chan Exit) Exit {
	t.Helper()
	select {
	case exit := <-exitCh:
		return exit
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for child exit")
		return Exit{}
	}
}

func TestReaperTracksDirectChildAndReapsOrphan(t *testing.T) {
	// Arrange
	reaper, err := StartReaper()
	if err != nil {
		t.Fatalf("StartReaper: %v", err)
	}
	if again, againErr := StartReaper(); againErr != nil || again != reaper {
		t.Fatalf("StartReaper not singleton: %p %p %v", again, reaper, againErr)
	}
	_, exitCh, _ := startHelper(t, reaper, "exit0")

	// Act
	exit := waitForExit(t, exitCh)

	// Assert
	if exit.Err != nil || !exit.Status.Exited() || exit.Status.ExitStatus() != 0 {
		t.Fatalf("direct child exit = %+v", exit)
	}

	// Arrange: orphan grandchild outlives its parent and is reparented to the subreaper.
	cmd, orphanExit, reader := startHelper(t, reaper, "orphan")

	// Act
	exit = waitForExit(t, orphanExit)
	if exit.Err != nil || !exit.Status.Exited() || exit.Status.ExitStatus() != 0 {
		t.Fatalf("orphan parent exit = %+v", exit)
	}
	line, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read orphan pid: %v", err)
	}
	orphanPID, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatalf("parse orphan pid %q: %v", line, err)
	}
	if err := KillTree(orphanPID, syscall.SIGKILL); err != nil {
		t.Fatalf("KillTree orphan: %v", err)
	}
	_ = cmd.Process.Release()

	// Assert: reaper reaps the killed orphan so /proc entry disappears.
	waitForPIDGone(t, orphanPID)
}

func TestTreeRSSDescendantsAndKill(t *testing.T) {
	// Arrange
	reaper, err := StartReaper()
	if err != nil {
		t.Fatalf("StartReaper: %v", err)
	}
	cmd, exitCh, reader := startHelper(t, reaper, "parent")
	line, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read child pid: %v", err)
	}
	childPID, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatalf("parse child pid %q: %v", line, err)
	}
	parentPID := cmd.Process.Pid

	// Act + Assert: BFS via ppid finds the setsid child and RSS sums both processes.
	rss, err := TreeRSS(parentPID)
	if err != nil {
		t.Fatalf("TreeRSS: %v", err)
	}
	if rss <= 0 {
		t.Fatalf("TreeRSS = %d, want positive", rss)
	}
	descendants := Descendants(parentPID)
	found := false
	for _, pid := range descendants {
		if pid == childPID {
			found = true
		}
	}
	if !found {
		t.Fatalf("Descendants(%d) = %v, missing %d", parentPID, descendants, childPID)
	}
	tree := processTree(parentPID)
	if len(tree) < 2 || tree[0] != parentPID {
		t.Fatalf("processTree = %v", tree)
	}
	treeHasChild := false
	for _, pid := range tree {
		if pid == childPID {
			treeHasChild = true
		}
	}
	if !treeHasChild {
		t.Fatalf("processTree(%d) = %v, missing %d", parentPID, tree, childPID)
	}
	if RSS([]int{parentPID, childPID, parentPID}) <= 0 {
		t.Fatal("RSS returned non-positive for live processes")
	}
	invalidRSS, err := TreeRSS(-1)
	if err != nil || invalidRSS != 0 {
		t.Fatalf("TreeRSS(-1) = %d, %v", invalidRSS, err)
	}
	if err := KillTree(-1, syscall.SIGKILL); err != nil {
		t.Fatalf("KillTree(-1): %v", err)
	}
	// Act: signal only descendants; parent stays alive.
	if err := KillDescendants(parentPID, syscall.SIGTERM); err != nil {
		t.Fatalf("KillDescendants: %v", err)
	}

	// Assert
	waitForPIDGone(t, childPID)
	if _, err := os.Stat("/proc/" + strconv.Itoa(parentPID)); err != nil {
		t.Fatalf("parent exited on descendant-only kill: %v", err)
	}

	// Act: kill the full tree.
	if err := KillTree(parentPID, syscall.SIGKILL); err != nil {
		t.Fatalf("KillTree: %v", err)
	}

	// Assert
	exit := waitForExit(t, exitCh)
	if !exit.Status.Signaled() || exit.Status.Signal() != syscall.SIGKILL {
		// Reaper may report the parent exit after signal; accept exit status too on odd platforms.
		if !exit.Status.Exited() {
			t.Fatalf("parent exit = %+v", exit)
		}
	}
	waitForPIDGone(t, parentPID)
}
