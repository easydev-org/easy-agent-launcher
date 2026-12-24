//go:build !windows

package launcher

import "syscall"

// detachAttrs puts each supervised process in its own process group so it
// survives the launcher's shell and can be signalled as a group.
func detachAttrs() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}
