package launcher

import (
	"encoding/json"
	"fmt"
	"os"
	"time"
)

// SpawnResult reports one spawned process (used by the desktop shell and lib
// consumers, which manage the launcher's children directly).
type SpawnResult struct {
	PID int
}

// SpawnApp starts one process managed by this launcher instance. It attaches
// the lifetime mechanism (death pipe on Unix / Job Object on Windows, or bwrap
// sandbox) and redirects stdout/stderr to <data>/logs/<name>.log.
//
// Passing an empty sandbox uses the configured mode ("auto" → bwrap if usable).
func (m *Manager) SpawnApp(name, binary string, args []string, env map[string]string, sandbox string) (int, error) {
	if sandbox == "" {
		sandbox = m.SandboxMode()
	}
	return m.spawn(name, binary, args, env, sandbox)
}

// WaitHealthy polls http://<addr><path> until the service reports healthy, the
// process exits, or the timeout passes.
func (m *Manager) WaitHealthy(addr, path string, wait time.Duration, pid int) error {
	return m.waitHealthy(addr, path, wait, pid)
}

// FreePort returns a free TCP port (or verifies preferred when > 0).
func FreePort(preferred int) (int, error) { return freePort(preferred) }

// PortFree reports whether 127.0.0.1:port is bindable.
func PortFree(port int) bool { return portFree(port) }

// HTTPHealthy probes an HTTP health endpoint.
func HTTPHealthy(addr, path string, timeout time.Duration) bool {
	return httpHealthy(addr, path, timeout)
}

// CloseDeathPipe makes every death-pipe-attached child exit immediately.
func (m *Manager) CloseDeathPipe() { m.closeDeathPipe() }

// ExpandArgs expands {nats}/{files}/... placeholders using the manager's roles.
func (m *Manager) ExpandArgs(args []string) []string {
	return expandArgs(args, m.roles())
}

// ErrAlreadyRunning is returned when another launcher instance is alive.
var ErrAlreadyRunning = fmt.Errorf("another launcher is already running")

// ReadInstance reads <dataDir>/run.json (""/nil when the profile is not running).
func ReadInstance(dataDir string) (*Instance, error) {
	l := NewLayout(dataDir)
	raw, err := os.ReadFile(l.RunFile)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var inst Instance
	if err := json.Unmarshal(raw, &inst); err != nil {
		return nil, err
	}
	return &inst, nil
}
