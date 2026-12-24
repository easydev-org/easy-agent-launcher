//go:build !windows

package launcher

import (
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// stopProcess sends SIGTERM to the child's process group (children were started
// with Setpgid, so the group also contains their browser subprocesses), waits,
// then SIGKILLs the group.
func stopProcess(pid int, wait time.Duration) {
	if pid <= 0 || !processAlive(pid) {
		return
	}
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	_ = syscall.Kill(pid, syscall.SIGTERM)
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		if !processAlive(pid) {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	time.Sleep(100 * time.Millisecond)
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	if err != nil && err != syscall.EPERM {
		return false
	}
	// A zombie (already exited, waiting to be reaped) is not alive.
	if st, rerr := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat"); rerr == nil {
		s := string(st)
		if i := strings.LastIndexByte(s, ')'); i >= 0 && i+2 < len(s) {
			if s[i+2] == 'Z' || s[i+2] == 'X' {
				return false
			}
		}
	}
	return true
}
