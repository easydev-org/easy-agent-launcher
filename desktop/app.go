//go:build desktop

// Package main is the Wails desktop shell: it shows the easy-agent web UI in a
// native WebView window and is the lifecycle root for every service. Children
// are spawned through the launcher Manager, so they inherit its lifetime
// binding (death pipe on Unix, Job Object on Windows, bwrap sandbox on Linux).
package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/easydev-org/easy-agent-launcher/internal/launcher"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

type DesktopApp struct {
	ctx     context.Context
	mgr     *launcher.Manager
	cfgPath string
	started bool
	lastErr string
}

func NewDesktopApp(cfgPath string) (*DesktopApp, error) {
	mgr, err := launcher.NewManager(cfgPath)
	if err != nil {
		return nil, err
	}
	return &DesktopApp{mgr: mgr, cfgPath: mgr.ConfigPath()}, nil
}

func (a *DesktopApp) startup(ctx context.Context) {
	a.ctx = ctx
	// start core + resource services (idempotent if already running)
	if err := a.Up(); err != nil {
		a.lastErr = err.Error()
	} else {
		// let the splash page redirect to the running web UI
		runtime.EventsEmit(ctx, "ready", a.webURL())
	}
}

// beforeExit runs when the user quits the app (tray Quit / Cmd+Q / window close
// depending on platform options): stop every supervised service first.
func (a *DesktopApp) beforeExit(windowName string) bool {
	_ = a.Down()
	return true
}

func (a *DesktopApp) shutdown(ctx context.Context) {
	_ = a.Down()
}

func (*DesktopApp) domReady(ctx context.Context) {}

type Info struct {
	Running  bool              `json:"running"`
	Addr     string            `json:"addr"`
	WebURL   string            `json:"web_url"`
	DataDir  string            `json:"data_dir"`
	Sandbox  string            `json:"sandbox"`
	PIDs     map[string]int    `json:"pids,omitempty"`
	Versions map[string]string `json:"versions,omitempty"`
	Error    string            `json:"error,omitempty"`
}

func (a *DesktopApp) webURL() string {
	return a.mgr.Config().CoreFilesURL() + "/webui/"
}

func (a *DesktopApp) webURLPrefix() string {
	return strings.TrimRight(a.mgr.Config().CoreFilesURL(), "/") + "/webui"
}

// Info is bound to the splash page (window.go.main.App.Info()).
func (a *DesktopApp) Info() Info {
	inst, _ := a.mgr.Status()
	info := Info{Addr: a.mgr.Config().CoreAddr(), WebURL: a.webURL(), DataDir: a.mgr.Layout().DataDir,
		Sandbox: a.mgr.SandboxMode(), Error: a.lastErr}
	if inst != nil && inst.PID > 0 && launcher.PortFree(0) == nil {
		info.Running = true
		info.PIDs = inst.PIDs
	}
	if a.mgr.Config().CoreAddr() != "" && launcher.HTTPHealthy(a.mgr.Config().CoreAddr(), "/healthz", time.Second) {
		info.Running = true
	}
	return info
}

// Up starts (or verifies) the whole stack; bound to the UI/tray.
func (a *DesktopApp) Up() error {
	if a.mgr.Config().CoreAddr() != "" && launcher.HTTPHealthy(a.mgr.Config().CoreAddr(), "/healthz", 800*time.Millisecond) {
		a.started = true
		a.lastErr = ""
		return nil
	}
	_, err := a.mgr.StartAll(a.ctxOrBackground(), 45*time.Second)
	if err != nil {
		a.lastErr = err.Error()
		return err
	}
	a.started = true
	a.lastErr = ""
	return nil
}

func (a *DesktopApp) ctxOrBackground() context.Context {
	if a.ctx != nil {
		return a.ctx
	}
	return context.Background()
}

// Down stops every service (resource services first, core last).
func (a *DesktopApp) Down() error {
	a.started = false
	return a.mgr.StopAll()
}

// PageDown stops the services unless the web UI console itself is being shown
// (the splash page calls it before navigating away; the console page must NOT
// trigger it).
func (a *DesktopApp) PageDown() error {
	if a.showingConsole() {
		return nil
	}
	return a.Down()
}

func (a *DesktopApp) showingConsole() bool {
	if a.ctx == nil {
		return false
	}
	u, err := runtime.URL(a.ctx)
	if err != nil {
		return false
	}
	return strings.HasPrefix(u, a.webURLPrefix())
}

// Restart restarts the whole stack (tray: 重启服务).
func (a *DesktopApp) Restart() error {
	_ = a.Down()
	time.Sleep(300 * time.Millisecond)
	if err := a.Up(); err != nil {
		return err
	}
	if a.ctx != nil {
		runtime.WindowSetURL(a.ctx, a.webURL())
	}
	return nil
}

// Status returns the running instance record.
func (a *DesktopApp) Status() (*launcher.Instance, error) { return a.mgr.Status() }

// Doctor returns diagnostics for the local profile.
func (a *DesktopApp) Doctor() []launcher.CheckResult { return a.mgr.Doctor() }

// Update installs newer catalog components and restarts if running.
func (a *DesktopApp) Update(catalog string) ([]string, error) {
	if catalog == "" {
		catalog = filepath.Join(a.mgr.Layout().DataDir, "catalog.json")
	}
	cat, err := launcher.LoadCatalog(catalog)
	if err != nil {
		return nil, err
	}
	var names []string
	for n := range cat.Components {
		names = append(names, n)
	}
	sort.Strings(names)
	var out []string
	for _, n := range names {
		dest, err := a.mgr.InstallComponent(cat, n)
		if err != nil {
			return out, fmt.Errorf("%s: %w", n, err)
		}
		out = append(out, n+" -> "+dest)
	}
	wasRunning := a.started
	if wasRunning {
		_ = a.Down()
		if err := a.Up(); err != nil {
			return out, err
		}
	}
	return out, nil
}

// OpenLogs opens the logs directory in the OS file manager.
func (a *DesktopApp) OpenLogs() {
	dir := a.mgr.Layout().LogDir
	switch runtime.GOOS {
	case "windows":
		_ = exec.Command("explorer", dir).Start()
	case "darwin":
		_ = exec.Command("open", dir).Start()
	default:
		if _, err := exec.LookPath("xdg-open"); err == nil {
			_ = exec.Command("xdg-open", dir).Start()
		}
	}
}

// OpenWebUI opens the web UI in the system browser (useful if the WebView has
// issues with a page).
func (a *DesktopApp) OpenWebUI() {
	u := a.webURL()
	switch runtime.GOOS {
	case "windows":
		_ = exec.Command("rundll32", "url.dll,FileProtocolHandler", u).Start()
	case "darwin":
		_ = exec.Command("open", u).Start()
	default:
		if _, err := exec.LookPath("xdg-open"); err == nil {
			_ = exec.Command("xdg-open", u).Start()
		}
	}
}

// Quit stops the services and exits the desktop app.
func (a *DesktopApp) Quit() {
	_ = a.Down()
	if a.ctx != nil {
		runtime.Quit(a.ctx)
	} else {
		os.Exit(0)
	}
}
