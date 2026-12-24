package launcher

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// spawn starts one supervised process. Its stdout/stderr go to
// <data>/logs/<name>.log. On Linux with sandbox mode "bwrap" it is wrapped in
// bubblewrap with a read-only root, isolated /tmp and /dev, and only its own
// data dirs writable.
func (m *Manager) spawn(name, binary string, args []string, env map[string]string, sandbox string) (int, error) {
	logPath := filepath.Join(m.layout.LogDir, name+".log")
	lf, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return 0, err
	}
	cmdPath := binary
	cmdArgs := args
	if sandbox == "bwrap" && runtime.GOOS == "linux" {
		bw, err := exec.LookPath("bwrap")
		if err != nil {
			_ = lf.Close()
			return 0, fmt.Errorf("bwrap not found: %w", err)
		}
		cmdPath = bw
		cmdArgs = m.bwrapArgs(name, binary, args)
	}
	cmd := exec.Command(cmdPath, cmdArgs...)
	cmd.Stdout = lf
	cmd.Stderr = lf
	cmd.Stdin = nil
	cmd.Dir = m.layout.DataDir
	cmd.Env = buildEnv(env)
	cmd.SysProcAttr = detachAttrs()
	// Keep the child's stdout/stderr on the log file, and close our copies of
	// inherited fds so the child does not hold the launcher's pipes open.
	cmd.ExtraFiles = nil
	if err := cmd.Start(); err != nil {
		_ = lf.Close()
		return 0, err
	}
	_ = lf.Close()
	pid := cmd.Process.Pid
	go func() { _ = cmd.Wait() }()
	return pid, nil
}

// bwrapArgs builds the bubblewrap isolation for a component: read-only root,
// private /proc, /dev, /tmp, bind of the launcher data dir (writable), and
// user/pid namespace isolation.
func (m *Manager) bwrapArgs(name, binary string, args []string) []string {
	out := []string{
		"--die-with-parent",
		"--unshare-pid", "--unshare-ipc", "--unshare-uts",
		"--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp",
		"--ro-bind", "/", "/",
		"--bind", m.layout.DataDir, m.layout.DataDir,
	}
	out = append(out, "--", binary)
	out = append(out, args...)
	return out
}

func buildEnv(override map[string]string) []string {
	seen := map[string]bool{}
	env := make([]string, 0, len(os.Environ())+len(override))
	for _, kv := range os.Environ() {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if _, over := override[k]; over {
			seen[k] = true
			env = append(env, kv)
			continue
		}
		if k == "EASY_AGENT_ROLE" || k == "EASY_AGENT_SANDBOX" || k == "EASY_AGENT_NATS" || k == "EASY_AGENT_FILES" {
			continue
		}
		env = append(env, kv)
	}
	for k, v := range override {
		if !seen[k] {
			env = append(env, k+"="+v)
			seen[k] = true
		}
	}
	return env
}

func (m *Manager) acquireLock() error {
	if inst, _ := m.Status(); inst != nil && inst.PID > 0 && inst.PID != os.Getpid() && processAlive(inst.PID) {
		return fmt.Errorf("another launcher is running (pid %d)", inst.PID)
	}
	return os.WriteFile(m.layout.LockFile, []byte(strconv.Itoa(os.Getpid())), 0600)
}

func (m *Manager) writeInstance(inst Instance) error {
	b, _ := json.MarshalIndent(inst, "", "  ")
	return os.WriteFile(m.layout.RunFile, append(b, '\n'), 0600)
}

// Status reads the persisted instance state.
func (m *Manager) Status() (*Instance, error) {
	raw, err := os.ReadFile(m.layout.RunFile)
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

// StopAll stops every component recorded in run.json (components first, core
// last) and removes the run file/lock.
func (m *Manager) StopAll() error {
	inst, err := m.Status()
	if err != nil || inst == nil {
		_ = os.Remove(m.layout.LockFile)
		return err
	}
	order := []string{"core"}
	for _, c := range m.cfg.Components {
		order = append([]string{c.Name}, order...)
	}
	for name := range inst.PIDs {
		found := false
		for _, o := range order {
			if o == name {
				found = true
			}
		}
		if !found {
			order = append([]string{name}, order...)
		}
	}
	for _, name := range order {
		if pid := inst.PIDs[name]; pid > 0 {
			stopProcess(pid, 5*time.Second)
		}
	}
	_ = os.Remove(m.layout.RunFile)
	_ = os.Remove(m.layout.LockFile)
	return nil
}

// StopAllFromFile stops a running profile discovered via its run.json (used by
// `easy-agent-launcher down` from a different process).
func StopAllFromFile(dataDir string) error {
	l := NewLayout(dataDir)
	raw, err := os.ReadFile(l.RunFile)
	if err != nil {
		return err
	}
	var inst Instance
	if err := json.Unmarshal(raw, &inst); err != nil {
		return err
	}
	// components first, core last
	order := []string{"core"}
	for name := range inst.PIDs {
		if name != "core" {
			order = append([]string{name}, order...)
		}
	}
	for _, name := range order {
		if pid := inst.PIDs[name]; pid > 0 {
			stopProcess(pid, 5*time.Second)
		}
	}
	_ = os.Remove(l.RunFile)
	_ = os.Remove(l.LockFile)
	return nil
}

func stopProcess(pid int, wait time.Duration) {
	if pid <= 0 || !processAlive(pid) {
		return
	}
	_ = syscall.Kill(pid, syscall.SIGTERM)
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		if !processAlive(pid) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	time.Sleep(100 * time.Millisecond)
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

func versionOf(binary string) string {
	out, err := exec.Command(binary, "-version").CombinedOutput()
	if err == nil {
		s := strings.TrimSpace(string(out))
		if i := strings.IndexByte(s, '\n'); i > 0 {
			s = s[:i]
		}
		if s != "" {
			return s
		}
	}
	if st, err := os.Stat(binary); err == nil {
		return fmt.Sprintf("mtime:%s", st.ModTime().UTC().Format(time.RFC3339))
	}
	return ""
}
