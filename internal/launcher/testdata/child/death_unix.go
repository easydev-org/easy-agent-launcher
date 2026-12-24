//go:build !windows

package main

import (
	"os"
	"strconv"
	"syscall"
)

// watchParentDeath mirrors arp.WatchParentDeath: when the launcher (which
// holds the pipe's write end) exits, read returns EOF and the child kills its
// whole process group (itself + grandchildren).
func watchParentDeath() {
	fdStr := os.Getenv("EASY_AGENT_DEATH_FD")
	if fdStr == "" {
		return
	}
	n, err := strconv.Atoi(fdStr)
	if err != nil || n < 3 {
		return
	}
	f := os.NewFile(uintptr(n), "death")
	if f == nil {
		return
	}
	go func() {
		buf := make([]byte, 1)
		for {
			_, err := f.Read(buf)
			if err != nil {
				break
			}
		}
		_ = syscall.Kill(-os.Getpid(), syscall.SIGKILL)
		os.Exit(1)
	}()
}
