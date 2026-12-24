package launcher

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// CheckResult is one doctor check.
type CheckResult struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

// Doctor runs environment/dependency diagnostics for a profile.
func (m *Manager) Doctor() []CheckResult {
	var out []CheckResult
	add := func(name string, ok bool, detail string) {
		out = append(out, CheckResult{Name: name, OK: ok, Detail: detail})
	}
	add("os", true, runtime.GOOS+"/"+runtime.GOARCH)
	add("data_dir", dirWritable(m.layout.DataDir), m.layout.DataDir)

	// core binary + version
	if bin, err := m.layout.FindBinary("core", m.cfg.Core.Binary); err != nil {
		add("core_binary", false, err.Error())
	} else {
		add("core_binary", true, bin+" ("+versionOf(bin)+")")
	}

	// installing port availability for core (only if not already running)
	inst, _ := m.Status()
	running := inst != nil && inst.PID > 0 && processAlive(inst.PID)
	if running {
		add("core_http", httpHealthy(m.cfg.CoreAddr(), "/healthz", time.Second), m.cfg.CoreAddr())
		for name, pid := range inst.PIDs {
			add("process:"+name, processAlive(pid), fmt.Sprintf("pid %d", pid))
		}
	} else {
		host, portStr, err := net.SplitHostPort(m.cfg.CoreAddr())
		if err == nil {
			p := atoiDefault(portStr, 8080)
			ok := portFree(p)
			add("core_port", ok, fmt.Sprintf("%s:%d free=%v", host, p, ok))
		}
		add("nats_port", portFree(atoiDefault(fmt.Sprint(m.cfg.NATSPort), 4222)), fmt.Sprintf("127.0.0.1:%d", m.cfg.NATSPort))
	}

	// components: binaries, ports, browser assets
	for _, comp := range m.cfg.Components {
		if !comp.IsEnabled() {
			continue
		}
		if bin, err := m.layout.FindBinary(comp.Name, comp.Binary); err != nil {
			add("component:"+comp.Name, false, err.Error())
		} else {
			add("component:"+comp.Name, true, bin+" ("+versionOf(bin)+")")
		}
		if comp.Port > 0 && !running && !portFree(comp.Port) {
			add("port:"+comp.Name, false, fmt.Sprintf("127.0.0.1:%d in use", comp.Port))
		}
	}
	// firefox binary (default browser backend)
	ff := m.roles()["firefox"]
	if ff == "firefox" {
		if p, err := exec.LookPath("firefox"); err == nil {
			add("firefox", true, p)
		} else {
			add("firefox", false, "not found: install Firefox or set FIREFOX_BIN / -browser-binary")
		}
	} else {
		_, err := os.Stat(ff)
		add("firefox", err == nil, ff)
	}
	// workspace VM backend (OpenVMM) — informational: only checked when the
	// workspace-res component is enabled.
	for _, comp := range m.cfg.Components {
		if comp.Name != "workspace-res" || !comp.IsEnabled() {
			continue
		}
		roles := m.roles()
		if p, err := exec.LookPath(roles["openvmm"]); err == nil {
			add("openvmm", true, p)
		} else if _, serr := os.Stat(roles["openvmm"]); serr == nil {
			add("openvmm", true, roles["openvmm"])
		} else {
			add("openvmm", false, "not found: put openvmm at <data>/bin/openvmm/current or set OPENVMM_BIN")
		}
		for _, k := range []string{"workspace_kernel", "workspace_initrd"} {
			if _, err := os.Stat(roles[k]); err != nil {
				add(k, false, roles[k]+" missing (set WORKSPACE_KERNEL / WORKSPACE_INITRD or place under <data>/vm/)")
			} else {
				add(k, true, roles[k])
			}
		}
		switch runtime.GOOS + "/" + runtime.GOARCH {
		case "linux/amd64", "linux/arm64", "darwin/arm64", "windows/amd64", "windows/arm64":
			add("workspace_vm", true, "openvmm "+runtime.GOOS+"/"+runtime.GOARCH)
		case "darwin/amd64":
			add("workspace_vm", false, "Intel Mac is not a supported target (OpenVMM supports macOS arm64 only)")
		default:
			add("workspace_vm", false, "unsupported target "+runtime.GOOS+"/"+runtime.GOARCH)
		}
	}
	// sandbox availability
	add("sandbox", true, m.SandboxMode()+" (config="+m.cfg.Sandbox+")")

	// LLM gateway reachability (optional)
	if m.cfg.LLMBaseURL != "" {
		c := &httpClientTimeout{3 * time.Second}
		ok, detail := c.probe(m.cfg.LLMBaseURL)
		add("llm_gateway", ok, detail)
	} else {
		add("llm_gateway", false, "LLM_BASE_URL not configured (set llm_base_url in config.json)")
	}
	if m.cfg.LLMAPIKey == "" {
		add("llm_api_key", false, "not configured (set llm_api_key or LLM_API_KEY env)")
	} else {
		add("llm_api_key", true, "configured")
	}

	// webui bundle
	if wd := m.webuiDir(); wd != "" {
		add("webui", true, wd)
	} else {
		add("webui", false, "no webui dist found (put dist under <data>/webui or set webui_dir)")
	}

	// logs dir writable
	add("logs_dir", dirWritable(m.layout.LogDir), m.layout.LogDir)
	// recent errors (last lines containing ERROR/panic)
	if tail := lastErrors(filepath.Join(m.layout.LogDir, "core.log")); tail != "" {
		add("core_log_errors", false, tail)
	}
	return out
}

type httpClientTimeout struct{ d time.Duration }

func (h *httpClientTimeout) probe(url string) (bool, string) {
	if !strings.HasPrefix(url, "http") {
		url = "http://" + url
	}
	c := newHTTPClient(h.d)
	// Any HTTP response (even 4xx like a 501 for GET on a POST-only LLM
	// endpoint) means the gateway is reachable; only 5xx/network errors fail.
	resp, err := c.Get(url)
	if err != nil {
		return false, err.Error()
	}
	defer resp.Body.Close()
	return resp.StatusCode < 500, fmt.Sprintf("%s -> %s", url, resp.Status)
}

func dirWritable(dir string) bool {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return false
	}
	f, err := os.CreateTemp(dir, ".wtest-*")
	if err != nil {
		return false
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return true
}

func lastErrors(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		return ""
	}
	lines := strings.Split(string(raw), "\n")
	start := len(lines) - 200
	if start < 0 {
		start = 0
	}
	var hits []string
	for _, ln := range lines[start:] {
		low := strings.ToLower(ln)
		if strings.Contains(low, "error") || strings.Contains(low, "panic") {
			hits = append(hits, strings.TrimSpace(ln))
		}
	}
	if len(hits) == 0 {
		return ""
	}
	if len(hits) > 3 {
		hits = hits[len(hits)-3:]
	}
	return strings.Join(hits, " | ")
}

func atoiDefault(s string, d int) int {
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return d
		}
		n = n*10 + int(r-'0')
	}
	if n == 0 {
		return d
	}
	return n
}

func newHTTPClient(d time.Duration) *http.Client {
	return &http.Client{Timeout: d}
}
