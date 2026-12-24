package launcher

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Instance is the persisted run state of a running profile (read by `status`,
// `down`, `doctor`).
type Instance struct {
	PID       int               `json:"pid"` // launcher pid
	PIDs      map[string]int    `json:"pids"`
	DataDir   string            `json:"data_dir"`
	Addr      string            `json:"addr"`
	NATSPort  int               `json:"nats_port"`
	StartedAt string            `json:"started_at"`
	Sandbox   string            `json:"sandbox"` // bwrap|none
	Config    string            `json:"config"`
	Env       map[string]string `json:"env,omitempty"`
}

// RunInfo is returned by `up` after everything is healthy.
type RunInfo struct {
	Instance
	FilesURL string            `json:"files_url"`
	WebUIURL string            `json:"webui_url,omitempty"`
	Versions map[string]string `json:"versions,omitempty"`
}

type Manager struct {
	cfgPath string
	cfg     Config
	layout  Layout

	deathMu sync.Mutex
	deathR  *os.File
	deathW  *os.File
}

func NewManager(cfgPath string) (*Manager, error) {
	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		return nil, err
	}
	if cfgPath == "" {
		cfgPath = filepath.Join(cfg.DataDir, "config.json")
	}
	l := NewLayout(cfg.DataDir)
	if err := l.Ensure(); err != nil {
		return nil, err
	}
	return &Manager{cfgPath: cfgPath, cfg: cfg, layout: l}, nil
}

func (m *Manager) Layout() Layout     { return m.layout }
func (m *Manager) Config() Config     { return m.cfg }
func (m *Manager) ConfigPath() string { return m.cfgPath }

// SandboxMode resolves "auto": bwrap when the executable exists and works.
func (m *Manager) SandboxMode() string {
	mode := strings.ToLower(m.cfg.Sandbox)
	if mode == "" || mode == "auto" {
		if bwrapWorks() {
			return "bwrap"
		}
		return "none"
	}
	return mode
}

var (
	bwrapOnce sync.Once
	bwrapOK   bool
)

// bwrapWorks probes whether bubblewrap can create a namespace here (container
// runtimes often deny user namespaces).
func bwrapWorks() bool {
	bwrapOnce.Do(func() {
		if runtime.GOOS != "linux" {
			return
		}
		bin, err := exec.LookPath("bwrap")
		if err != nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, "--ro-bind", "/", "/", "--dev", "/dev", "--proc", "/proc", "--unshare-pid", "true")
		bwrapOK = cmd.Run() == nil
	})
	return bwrapOK
}

// expand replaces {nats}, {files}, {data}, {firefox}, {chrome}, {port}.
func expand(s string, repl map[string]string) string {
	for k, v := range repl {
		s = strings.ReplaceAll(s, "{"+k+"}", v)
	}
	return s
}

// findPort picks the configured port, or a free one when 0.
func freePort(preferred int) (int, error) {
	if preferred > 0 {
		if portFree(preferred) {
			return preferred, nil
		}
		return 0, fmt.Errorf("port %d is already in use", preferred)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

func portFree(p int) bool {
	l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p))
	if err != nil {
		return false
	}
	l.Close()
	return true
}

func httpHealthy(addr, path string, timeout time.Duration) bool {
	if path == "" {
		path = "/healthz"
	}
	host := addr
	if strings.HasPrefix(host, ":") {
		host = "127.0.0.1" + host
	}
	c := &http.Client{Timeout: timeout}
	resp, err := c.Get("http://" + host + path)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return resp.StatusCode < 300
}

// StartAll starts core, waits for its health, then every enabled component.
func (m *Manager) StartAll(ctx context.Context, wait time.Duration) (*RunInfo, error) {
	if inst, _ := m.Status(); inst != nil && inst.PID > 0 && processAlive(inst.PID) {
		return nil, fmt.Errorf("already running (launcher pid %d, data dir %s)", inst.PID, m.layout.DataDir)
	}
	if err := m.acquireLock(); err != nil {
		return nil, err
	}
	info := &RunInfo{}
	info.PID = os.Getpid()
	info.PIDs = map[string]int{}
	info.DataDir = m.layout.DataDir
	info.Addr = m.cfg.CoreAddr()
	info.NATSPort = m.cfg.NATSPort
	if info.NATSPort == 0 {
		info.NATSPort = 4222
	}
	info.StartedAt = time.Now().Format(time.RFC3339)
	info.Sandbox = m.SandboxMode()
	info.Config = m.cfgPath
	info.FilesURL = m.cfg.CoreFilesURL()
	info.Versions = map[string]string{}
	if m.cfg.WebUI != "" || findWebUI(m.layout) != "" {
		info.WebUIURL = m.cfg.CoreFilesURL() + "/webui/"
	}

	roles := m.roles()
	fail := func(err error) (*RunInfo, error) {
		_ = m.StopAll()
		return nil, err
	}

	coreEnv := map[string]string{
		"EASY_AGENT_ROLE":    "core",
		"EASY_AGENT_DATA":    m.layout.DataDir,
		"EASY_AGENT_SANDBOX": info.Sandbox,
	}
	for k, v := range m.cfg.ExtraEnv {
		coreEnv[k] = expand(v, roles)
	}
	coreBin, err := m.layout.FindBinary("core", m.cfg.Core.Binary)
	if err != nil {
		return fail(fmt.Errorf("core: %w", err))
	}
	info.Versions["core"] = versionOf(coreBin)
	coreArgs := []string{"-addr", info.Addr, "-data", m.layout.DataDir, "-nats-port", strconv.Itoa(info.NATSPort)}
	if m.cfg.LLMBaseURL != "" {
		coreArgs = append(coreArgs, "-llm-base", m.cfg.LLMBaseURL)
	}
	if m.cfg.LLMAPIKey != "" {
		coreArgs = append(coreArgs, "-llm-key", m.cfg.LLMAPIKey)
	}
	if m.cfg.Model != "" {
		coreArgs = append(coreArgs, "-model", m.cfg.Model)
	}
	if wd := m.webuiDir(); wd != "" {
		coreArgs = append(coreArgs, "-webui-dir", wd)
	}
	coreArgs = append(coreArgs, m.cfg.Core.Args...)
	coreArgs = expandArgs(coreArgs, roles)
	pid, err := m.spawn("core", coreBin, coreArgs, coreEnv, "none") // core itself needs no bwrap (it manages its data dir)
	if err != nil {
		return fail(fmt.Errorf("start core: %w", err))
	}
	info.PIDs["core"] = pid
	if err := m.waitHealthy(info.Addr, "/healthz", wait, pid); err != nil {
		return fail(fmt.Errorf("core did not become healthy on %s: %w", info.Addr, err))
	}

	for _, comp := range m.cfg.Components {
		if !comp.IsEnabled() {
			continue
		}
		port := comp.Port
		if port > 0 && !portFree(port) {
			return fail(fmt.Errorf("component %s: port %d is already in use", comp.Name, port))
		}
		if port == 0 {
			p, perr := freePort(0)
			if perr != nil {
				return fail(fmt.Errorf("component %s: %w", comp.Name, perr))
			}
			port = p
		}
		roles["port"] = strconv.Itoa(port)
		args := make([]string, len(comp.Args))
		copy(args, comp.Args)
		args = expandArgs(args, roles)
		env := map[string]string{
			"EASY_AGENT_ROLE":  "resource",
			"EASY_AGENT_NATS":  roles["nats"],
			"EASY_AGENT_FILES": roles["files"],
		}
		for k, v := range comp.Env {
			env[k] = expand(v, roles)
		}
		for k, v := range m.cfg.ExtraEnv {
			env[k] = expand(v, roles)
		}
		bin, berr := m.layout.FindBinary(comp.Name, comp.Binary)
		if berr != nil {
			return fail(fmt.Errorf("component %s: %w", comp.Name, berr))
		}
		info.Versions[comp.Name] = versionOf(bin)
		mode := info.Sandbox
		if comp.Sandbox != "" {
			mode = comp.Sandbox
			if mode == "auto" {
				mode = info.Sandbox
			}
		}
		pid, err := m.spawn(comp.Name, bin, args, env, mode)
		if err != nil {
			return fail(fmt.Errorf("start %s: %w", comp.Name, err))
		}
		info.PIDs[comp.Name] = pid
		if comp.Port > 0 || comp.HealthPath != "" {
			if err := m.waitHealthy(fmt.Sprintf("127.0.0.1:%d", port), comp.HealthPath, wait, pid); err != nil {
				return fail(fmt.Errorf("component %s did not become healthy on :%d: %w", comp.Name, port, err))
			}
		}
	}

	if err := m.writeInstance(info.Instance); err != nil {
		return fail(err)
	}
	return info, nil
}

func expandArgs(args []string, repl map[string]string) []string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = expand(a, repl)
	}
	return out
}

func (m *Manager) roles() map[string]string {
	firefox := os.Getenv("FIREFOX_BIN")
	if firefox == "" {
		firefox = filepath.Join(m.layout.BinDir, "firefox", "current", "firefox")
	}
	if _, err := os.Stat(firefox); err != nil {
		firefox = "firefox"
	}
	chrome := os.Getenv("CHROME_BIN")
	if chrome == "" {
		chrome = filepath.Join(m.layout.BinDir, "chrome", "current", "chrome")
	}
	if _, err := os.Stat(chrome); err != nil {
		chrome = "google-chrome"
	}
	openvmm := os.Getenv("OPENVMM_BIN")
	if openvmm == "" {
		openvmm = filepath.Join(m.layout.BinDir, "openvmm", "current", "openvmm")
		if runtime.GOOS == "windows" {
			openvmm += ".exe"
		}
	}
	if _, err := os.Stat(openvmm); err != nil {
		openvmm = "openvmm"
	}
	vmDir := filepath.Join(m.layout.DataDir, "vm")
	wsKernel := os.Getenv("WORKSPACE_KERNEL")
	if wsKernel == "" {
		wsKernel = filepath.Join(vmDir, "kernel")
	}
	wsInitrd := os.Getenv("WORKSPACE_INITRD")
	if wsInitrd == "" {
		wsInitrd = filepath.Join(vmDir, "initrd.gz")
	}
	return map[string]string{
		"nats":             m.cfg.CoreNATSURL(),
		"files":            m.cfg.CoreFilesURL(),
		"data":             m.layout.DataDir,
		"firefox":          firefox,
		"chrome":           chrome,
		"port":             "",
		"openvmm":          openvmm,
		"workspace_kernel": wsKernel,
		"workspace_initrd": wsInitrd,
		"workspaces":       filepath.Join(m.layout.DataDir, "workspaces"),
	}
}

func (m *Manager) webuiDir() string {
	if m.cfg.WebUI != "" {
		return expand(m.cfg.WebUI, m.roles())
	}
	return findWebUI(m.layout)
}

var webuiCandidates = []string{"webui", filepath.Join("webui", "dist"), filepath.Join("ea-webui", "dist")}

func findWebUI(l Layout) string {
	for _, c := range webuiCandidates {
		p := filepath.Join(l.DataDir, c)
		if st, err := os.Stat(filepath.Join(p, "index.html")); err == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}

// waitHealthy polls http://<addr><path> until it reports healthy, the process
// exits, or the timeout passes.
func (m *Manager) waitHealthy(addr, path string, wait time.Duration, pid int) error {
	if wait <= 0 {
		wait = 20 * time.Second
	}
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		if httpHealthy(addr, path, 800*time.Millisecond) {
			return nil
		}
		if pid > 0 && !processAlive(pid) {
			return fmt.Errorf("process exited during startup")
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("timeout after %s", wait)
}
