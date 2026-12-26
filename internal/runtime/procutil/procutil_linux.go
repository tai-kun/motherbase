//go:build linux

// Package procutil provides Linux process-tree helpers and a child subreaper.
package procutil

import (
	"bytes"
	"errors"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const prSetChildSubreaper = 36

// Exit is the result of waiting for a direct child process.
type Exit struct {
	Pid    int
	Status syscall.WaitStatus
	Err    error
}

// Reaper owns wait4(-1) for the process, dispatching direct child exits and reaping orphans.
type Reaper struct {
	mu      sync.Mutex
	tracks  map[int]chan Exit
	pending map[int]Exit
}

var (
	reaperOnce sync.Once
	reaperErr  error
	reaper     *Reaper
)

// StartReaper enables subreaper mode for the current process and starts the shared wait4 reaper once.
func StartReaper() (*Reaper, error) {
	reaperOnce.Do(func() {
		_, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, prSetChildSubreaper, 1, 0)
		if errno != 0 {
			reaperErr = errno
			return
		}
		reaper = &Reaper{
			tracks:  make(map[int]chan Exit),
			pending: make(map[int]Exit),
		}
		go reaper.loop()
	})
	if reaperErr != nil {
		return nil, reaperErr
	}
	return reaper, nil
}

// Track registers pid as a direct child whose exit should be delivered on the returned channel.
func (r *Reaper) Track(pid int) <-chan Exit {
	ch := make(chan Exit, 1)
	r.mu.Lock()
	defer r.mu.Unlock()
	if pending, ok := r.pending[pid]; ok {
		delete(r.pending, pid)
		ch <- pending
		return ch
	}
	r.tracks[pid] = ch
	return ch
}

func (r *Reaper) loop() {
	for {
		var status syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &status, 0, nil)
		if err != nil {
			if errors.Is(err, syscall.EINTR) {
				continue
			}
			if errors.Is(err, syscall.ECHILD) {
				time.Sleep(5 * time.Millisecond)
				continue
			}
			time.Sleep(5 * time.Millisecond)
			continue
		}
		if pid <= 0 {
			continue
		}
		r.dispatch(Exit{Pid: pid, Status: status})
	}
}

func (r *Reaper) dispatch(exit Exit) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ch, ok := r.tracks[exit.Pid]; ok {
		delete(r.tracks, exit.Pid)
		ch <- exit
		return
	}
	if len(r.pending) >= 256 {
		for pid := range r.pending {
			delete(r.pending, pid)
			if len(r.pending) < 128 {
				break
			}
		}
	}
	r.pending[exit.Pid] = exit
}

type procInfo struct {
	pid  int
	ppid int
	pgrp int
}

func listProcesses() []procInfo {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	result := make([]procInfo, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		if name == "" || name[0] < '0' || name[0] > '9' {
			continue
		}
		pid, convErr := strconv.Atoi(name)
		if convErr != nil || pid <= 0 {
			continue
		}
		info, ok := readProcStat(pid)
		if !ok {
			continue
		}
		result = append(result, info)
	}
	return result
}

func readProcStat(pid int) (procInfo, bool) {
	statData, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat") //nolint:gosec // Path derived from numeric /proc entries.
	if err != nil {
		return procInfo{}, false
	}
	closeParen := bytes.LastIndexByte(statData, ')')
	if closeParen < 0 || closeParen+2 > len(statData) {
		return procInfo{}, false
	}
	fields := strings.Fields(string(statData[closeParen+2:]))
	if len(fields) < 3 {
		return procInfo{}, false
	}
	ppid, err := strconv.Atoi(fields[1])
	if err != nil {
		return procInfo{}, false
	}
	pgrp, err := strconv.Atoi(fields[2])
	if err != nil {
		return procInfo{}, false
	}
	return procInfo{pid: pid, ppid: ppid, pgrp: pgrp}, true
}

type treeNode struct {
	pid   int
	depth int
}

func descendantNodes(root int) []treeNode {
	if root <= 0 {
		return nil
	}
	processes := listProcesses()
	children := make(map[int][]int, len(processes))
	for _, p := range processes {
		children[p.ppid] = append(children[p.ppid], p.pid)
	}
	for ppid := range children {
		sort.Ints(children[ppid])
	}
	seen := map[int]struct{}{root: {}}
	queue := []treeNode{{pid: root, depth: 0}}
	var result []treeNode
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		for _, child := range children[current.pid] {
			if _, ok := seen[child]; ok {
				continue
			}
			seen[child] = struct{}{}
			node := treeNode{pid: child, depth: current.depth + 1}
			result = append(result, node)
			queue = append(queue, node)
		}
	}
	return result
}

// Descendants returns all strict descendants of root ordered parent-before-child.
func Descendants(root int) []int {
	nodes := descendantNodes(root)
	result := make([]int, 0, len(nodes))
	for _, node := range nodes {
		result = append(result, node.pid)
	}
	return result
}

func processTree(root int) []int {
	nodes := descendantNodes(root)
	result := make([]int, 0, len(nodes)+1)
	result = append(result, root)
	for _, node := range nodes {
		result = append(result, node.pid)
	}
	return result
}

// TreeRSS returns the sum of resident memory in bytes for root and all unique descendants.
func TreeRSS(root int) (int64, error) {
	if root <= 0 {
		return 0, nil
	}
	if _, err := os.ReadDir("/proc"); err != nil {
		return 0, err
	}
	return RSS(processTree(root)), nil
}

// RSS returns the sum of resident memory in bytes for the unique pids.
func RSS(pids []int) int64 {
	pageSize := int64(os.Getpagesize())
	seen := make(map[int]struct{}, len(pids))
	var total int64
	for _, pid := range pids {
		if pid <= 0 {
			continue
		}
		if _, ok := seen[pid]; ok {
			continue
		}
		seen[pid] = struct{}{}
		statmData, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/statm") //nolint:gosec // Path derived from numeric /proc entries.
		if err != nil {
			continue
		}
		fields := strings.Fields(string(statmData))
		if len(fields) < 2 {
			continue
		}
		pages, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil || pages < 0 {
			continue
		}
		total += pages * pageSize
	}
	return total
}

// KillTree sends sig to all descendants deepest-first and then to root, also signaling process groups.
func KillTree(root int, sig syscall.Signal) error {
	if root <= 0 {
		return nil
	}
	nodes := descendantNodes(root)
	sort.SliceStable(nodes, func(i, j int) bool {
		return nodes[i].depth > nodes[j].depth
	})
	selfPgrp, _ := syscall.Getpgid(os.Getpid())
	var firstErr error
	signalPID := func(pid int) {
		if pid <= 0 || pid == os.Getpid() {
			return
		}
		err := syscall.Kill(pid, sig)
		if err != nil && !errors.Is(err, syscall.ESRCH) && firstErr == nil {
			firstErr = err
		}
	}
	for _, node := range nodes {
		signalPID(node.pid)
	}
	if info, ok := readProcStat(root); ok && info.pgrp > 0 && info.pgrp != selfPgrp {
		if err := syscall.Kill(-info.pgrp, sig); err != nil && !errors.Is(err, syscall.ESRCH) && firstErr == nil {
			firstErr = err
		}
	}
	signalPID(root)
	return firstErr
}

// KillDescendants sends sig to all strict descendants of root deepest-first plus descendant process groups.
func KillDescendants(root int, sig syscall.Signal) error {
	if root <= 0 {
		return nil
	}
	nodes := descendantNodes(root)
	sort.SliceStable(nodes, func(i, j int) bool {
		return nodes[i].depth > nodes[j].depth
	})
	selfPgrp, _ := syscall.Getpgid(os.Getpid())
	var firstErr error
	for _, node := range nodes {
		if node.pid == os.Getpid() {
			continue
		}
		if err := syscall.Kill(node.pid, sig); err != nil && !errors.Is(err, syscall.ESRCH) && firstErr == nil {
			firstErr = err
		}
		if info, ok := readProcStat(node.pid); ok && info.pgrp == node.pid && info.pgrp != selfPgrp {
			if err := syscall.Kill(-info.pgrp, sig); err != nil && !errors.Is(err, syscall.ESRCH) && firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}
