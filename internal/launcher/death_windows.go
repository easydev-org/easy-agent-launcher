//go:build windows

package launcher

import (
	"os"
	"os/exec"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	jobOnce   sync.Once
	jobHandle windows.Handle
	jobErr    error
)

// launcherJob lazily creates one Job Object with
// JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE: when the launcher process exits for any
// reason (including crash/kill), the OS terminates every process still assigned
// to the job — components, browser children, everything.
func launcherJob() (windows.Handle, error) {
	jobOnce.Do(func() {
		h, err := windows.CreateJobObject(nil, nil)
		if err != nil {
			jobErr = err
			return
		}
		info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
			BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{
				LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
			},
		}
		if _, err := windows.SetInformationJobObject(h, windows.JobObjectExtendedLimitInformation,
			uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
			_ = windows.CloseHandle(h)
			jobErr = err
			return
		}
		jobHandle = h
	})
	return jobHandle, jobErr
}

func (m *Manager) attachLifetime(cmd *exec.Cmd, env map[string]string, sandbox string) error {
	job, err := launcherJob()
	if err != nil {
		return err
	}
	// AssignProcessToJobObject needs a process handle; exec.Cmd.Start does not
	// expose it, so mark the command to be created suspended? Simpler: assign
	// immediately after Start via AssignLifetime(pid) called from spawn.
	_ = job
	return nil
}

// AssignLifetime adds a just-started process to the launcher job. Called right
// after cmd.Start on Windows. A race window exists between Start and Assign;
// the narrow it as much as possible, and accept that the death pipe is not
// available on Windows.
func (m *Manager) AssignLifetime(pid int) error {
	job, err := launcherJob()
	if err != nil {
		return err
	}
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	return windows.AssignProcessToJobObject(job, h)
}

func (m *Manager) closeDeathPipe() {}

var _ = os.Getpid
