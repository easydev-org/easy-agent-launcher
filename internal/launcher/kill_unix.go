//go:build !windows

package launcher

import (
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
	return err == nil || err == syscall.EPERM
}
