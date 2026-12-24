//go:build windows

package launcher

import (
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

// stopProcess terminates the process and everything below it (the launcher's
// job object also enforces this when the launcher exits).
func stopProcess(pid int, wait time.Duration) {
	if pid <= 0 {
		return
	}
	h, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return
	}
	defer windows.CloseHandle(h)
	// SIGTERM equivalent on Windows: Ctrl-Break isn't deliverable without a
	// console, so TerminateProcess directly (after a brief grace period for
	// graceful shutdown hooks is not available cross-process).
	_ = windows.TerminateProcess(h, 1)
	_, _ = windows.WaitForSingleObject(h, 3000)
	_ = wait
	_ = syscall.Getpid()
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	return code == 259 // STILL_ACTIVE
}
