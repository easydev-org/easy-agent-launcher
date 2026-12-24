//go:build !windows

package launcher

import (
	"os"
	"os/exec"
)

// deathPipe lazily creates the launcher→children lifetime pipe. Every child
// inherits the read end as fd 3 (EASY_AGENT_DEATH_FD=3). The launcher keeps the
// write end open for its whole life; if the launcher exits for ANY reason
// (including SIGKILL), the kernel closes the write end, every child's read sees
// EOF and the child kills its own process group. This is the portable
// parent-death mechanism on Linux/macOS without kernel support.
func (m *Manager) deathPipe() (*os.File, error) {
	m.deathMu.Lock()
	defer m.deathMu.Unlock()
	if m.deathR != nil {
		return m.deathR, nil
	}
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	m.deathR, m.deathW = r, w
	return r, nil
}

// attachLifetime wires the death pipe into the child command. For bwrap
// sandboxes we skip it: bwrap's --die-with-parent (PR_SET_PDEATHSIG on the
// launcher) plus --unshare-pid already kills the sandboxed tree when the
// launcher dies, and bwrap would not necessarily forward fd 3.
func (m *Manager) attachLifetime(cmd *exec.Cmd, env map[string]string, sandbox string) error {
	if sandbox == "bwrap" {
		return nil
	}
	r, err := m.deathPipe()
	if err != nil {
		return err
	}
	cmd.ExtraFiles = []*os.File{r} // becomes fd 3 in the child
	env["EASY_AGENT_DEATH_FD"] = "3"
	return nil
}

// CloseDeathPipe closes the launcher's write end, which immediately makes every
// child's death watcher fire (used during shutdown after SIGTERM was sent).
func (m *Manager) closeDeathPipe() {
	m.deathMu.Lock()
	defer m.deathMu.Unlock()
	if m.deathW != nil {
		_ = m.deathW.Close()
		m.deathW = nil
	}
	if m.deathR != nil {
		_ = m.deathR.Close()
		m.deathR = nil
	}
}
