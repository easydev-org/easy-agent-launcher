// easy-agent-launcher is the local lifecycle manager for easy-agent: it
// downloads/updates the core + resource-service binaries, starts core (with
// embedded SQLite + NATS) first, then every configured resource service, keeps
// them healthy, tails their logs, and stops them cleanly. Core and the resource
// services are separate processes; the launcher is never part of the agent
// runtime.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/easydev-org/easy-agent-launcher/internal/launcher"
)

func main() {
	var (
		dataDir = flag.String("data", os.Getenv("EASY_AGENT_HOME"), "data directory (default ~/.easy-agent)")
		cfgPath = flag.String("config", "", "config file (default <data>/config.json; created with defaults when missing)")
		asJSON  = flag.Bool("json", false, "machine-readable output where supported")
	)
	flag.Usage = usage
	flag.Parse()
	args := flag.Args()
	if len(args) == 0 {
		usage()
		os.Exit(2)
	}
	cmd := args[0]
	if *dataDir == "" {
		*dataDir = launcher.DefaultDataDir()
	}
	if *cfgPath == "" {
		*cfgPath = filepath.Join(*dataDir, "config.json")
	}
	code := run(cmd, args[1:], *dataDir, *cfgPath, *asJSON)
	os.Exit(code)
}

func usage() {
	fmt.Fprintf(os.Stderr, `easy-agent-launcher %s — local orchestrator for easy-agent core + resource services

Usage: easy-agent-launcher [--data DIR] [--config FILE] [--json] <command> [args]

Commands:
  up [--wait 30s]           start core then every configured resource service; wait until healthy
  down                      stop every component (resource services first, core last)
  status                    show the running instance (pids, ports, versions)
  logs [component] [-f]     show/tail component logs (default:tail core and all components)
  doctor                    check binaries, ports, browser, LLM gateway, sandbox, webui, recent errors
  install --catalog FILE|URL [component...]   download/verify/extract catalog components into <data>/bin
  update [--catalog FILE|URL] [component...]  install catalog versions, then restart if running
  open                      print the web UI URL (and open the browser when supported)
  reset --yes               stop and delete the profile data directory
  version                   print launcher version

Config: <data>/config.json (JSON). Fields: data_dir, addr, nats_port, llm_base_url, llm_api_key,
model, language, sandbox (auto|bwrap|none), core{binary,args}, components[{name,binary,args,port,env}],
webui_dir, open_webui, extra_env. Args placeholders: {nats} {files} {data} {firefox} {chrome} {port}.
`, version)
}

const version = "0.0.1"

func run(cmd string, args []string, dataDir, cfgPath string, asJSON bool) int {
	mgr, err := launcher.NewManager(cfgPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "config:", err)
		return 1
	}
	switch cmd {
	case "version":
		fmt.Println("easy-agent-launcher", version)
		return 0
	case "up":
		return cmdUp(mgr, args, asJSON)
	case "down":
		if err := mgr.StopAll(); err != nil {
			fmt.Fprintln(os.Stderr, "down:", err)
			return 1
		}
		fmt.Println("stopped")
		return 0
	case "status":
		return cmdStatus(mgr, asJSON)
	case "logs":
		return cmdLogs(mgr, args)
	case "doctor":
		return cmdDoctor(mgr, asJSON)
	case "install", "update":
		return cmdInstall(mgr, cmd, args)
	case "open":
		return cmdOpen(mgr)
	case "reset":
		yes := false
		for _, a := range args {
			if a == "--yes" || a == "-y" {
				yes = true
			}
		}
		if !yes {
			fmt.Fprintln(os.Stderr, "reset deletes", mgr.Layout().DataDir, "— pass --yes to confirm")
			return 2
		}
		_ = mgr.StopAll()
		if err := os.RemoveAll(mgr.Layout().DataDir); err != nil {
			fmt.Fprintln(os.Stderr, "reset:", err)
			return 1
		}
		fmt.Println("removed", mgr.Layout().DataDir)
		return 0
	default:
		fmt.Fprintln(os.Stderr, "unknown command", cmd)
		usage()
		return 2
	}
}

func cmdUp(mgr *launcher.Manager, args []string, asJSON bool) int {
	wait := 30 * time.Second
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--wait":
			if i+1 < len(args) {
				if d, err := time.ParseDuration(args[i+1]); err == nil {
					wait = d
				}
				i++
			}
		}
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	info, err := mgr.StartAll(ctx, wait)
	if err != nil {
		fmt.Fprintln(os.Stderr, "up:", err)
		return 1
	}
	if asJSON {
		b, _ := json.MarshalIndent(info, "", "  ")
		fmt.Println(string(b))
	} else {
		fmt.Printf("easy-agent is up (sandbox=%s)\n", info.Sandbox)
		fmt.Printf("  core   %s  pid=%d\n", info.Addr, info.PIDs["core"])
		for _, c := range mgr.Config().Components {
			if pid := info.PIDs[c.Name]; pid > 0 {
				fmt.Printf("  %-14s pid=%d port=%d\n", c.Name, pid, c.Port)
			}
		}
		if info.WebUIURL != "" {
			fmt.Printf("  webui  %s\n", info.WebUIURL)
		}
		fmt.Printf("  data   %s\n", info.DataDir)
		if mgr.Config().OpenWebUI && info.WebUIURL != "" {
			openBrowser(info.WebUIURL)
		}
	}
	// Stay resident until interrupted OR until another process removes run.json
	// (e.g. `easy-agent-launcher down` run from a different shell). Children are
	// detached in their own process groups; the death pipe / job object ties
	// their lifetime to this process.
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			_ = mgr.StopAll()
			return 0
		case <-tick.C:
			if cur, _ := mgr.Status(); cur == nil {
				// run.json removed (external `down`) — children were stopped
				// already; just exit.
				mgr.CloseDeathPipe()
				return 0
			}
		}
	}
}

func cmdStatus(mgr *launcher.Manager, asJSON bool) int {
	inst, err := mgr.Status()
	if err != nil {
		fmt.Fprintln(os.Stderr, "status:", err)
		return 1
	}
	if inst == nil {
		if asJSON {
			fmt.Println(`{"running":false}`)
		} else {
			fmt.Println("not running")
		}
		return 0
	}
	if asJSON {
		b, _ := json.MarshalIndent(inst, "", "  ")
		fmt.Println(string(b))
		return 0
	}
	fmt.Printf("running: launcher pid=%d started=%s sandbox=%s\n", inst.PID, inst.StartedAt, inst.Sandbox)
	fmt.Printf("  core   %s nats=%d pid=%d\n", inst.Addr, inst.NATSPort, inst.PIDs["core"])
	for _, c := range mgr.Config().Components {
		if pid := inst.PIDs[c.Name]; pid > 0 {
			fmt.Printf("  %-14s pid=%d port=%d\n", c.Name, pid, c.Port)
		}
	}
	return 0
}

func cmdLogs(mgr *launcher.Manager, args []string) int {
	follow := false
	var names []string
	for _, a := range args {
		if a == "-f" || a == "--follow" {
			follow = true
		} else if !strings.HasPrefix(a, "-") {
			names = append(names, a)
		}
	}
	if len(names) == 0 {
		names = append(names, "core")
		for _, c := range mgr.Config().Components {
			names = append(names, c.Name)
		}
	}
	fmt.Fprintln(os.Stderr, "note: live `logs -f` requires `tail`; using tail -F")
	for _, n := range names {
		p := filepath.Join(mgr.Layout().LogDir, n+".log")
		tailArgs := []string{"-n", "200"}
		if follow {
			tailArgs = append(tailArgs, "-F")
		}
		tailArgs = append(tailArgs, p)
		if _, err := exec.LookPath("tail"); err == nil {
			c := exec.Command("tail", tailArgs...)
			c.Stdout = os.Stdout
			c.Stderr = os.Stderr
			if follow {
				_ = c.Run()
			} else {
				_ = c.Run()
			}
		} else {
			raw, _ := os.ReadFile(p)
			os.Stdout.Write(raw)
		}
	}
	return 0
}

func cmdDoctor(mgr *launcher.Manager, asJSON bool) int {
	res := mgr.Doctor()
	bad := 0
	if asJSON {
		b, _ := json.MarshalIndent(res, "", "  ")
		fmt.Println(string(b))
	} else {
		for _, r := range res {
			mark := "ok  "
			if !r.OK {
				mark = "FAIL"
				bad++
			}
			fmt.Printf("[%s] %-20s %s\n", mark, r.Name, r.Detail)
		}
	}
	if bad > 0 {
		return 1
	}
	return 0
}

func cmdInstall(mgr *launcher.Manager, cmd string, args []string) int {
	catSrc := ""
	var names []string
	for i := 0; i < len(args); i++ {
		if args[i] == "--catalog" && i+1 < len(args) {
			catSrc = args[i+1]
			i++
		} else if !strings.HasPrefix(args[i], "-") {
			names = append(names, args[i])
		}
	}
	if catSrc == "" {
		catSrc = filepath.Join(mgr.Layout().DataDir, "catalog.json")
	}
	if _, err := os.Stat(catSrc); err != nil && !strings.HasPrefix(catSrc, "http") {
		fmt.Fprintf(os.Stderr, "%s: catalog %s not found (use --catalog FILE|URL)\n", cmd, catSrc)
		return 1
	}
	cat, err := launcher.LoadCatalog(catSrc)
	if err != nil {
		fmt.Fprintln(os.Stderr, cmd+":", err)
		return 1
	}
	if len(names) == 0 {
		for n := range cat.Components {
			names = append(names, n)
		}
		sort.Strings(names)
	}
	for _, n := range names {
		dest, err := mgr.InstallComponent(cat, n)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s %s: %v\n", cmd, n, err)
			return 1
		}
		fmt.Printf("installed %s -> %s\n", n, dest)
	}
	if cmd == "update" {
		if inst, _ := mgr.Status(); inst != nil && inst.PID > 0 {
			fmt.Println("restarting running instance…")
			_ = mgr.StopAll()
			ctx := context.Background()
			out, err := launchUp(mgr, ctx)
			if err != nil {
				fmt.Fprintln(os.Stderr, "restart:", err)
				return 1
			}
			fmt.Println("restarted:", out)
		}
	}
	return 0
}

func launchUp(mgr *launcher.Manager, ctx context.Context) (string, error) {
	// re-exec ourselves with `up` detached so the new launcher owns the instance
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	cmd := exec.Command(exe, "--data", mgr.Layout().DataDir, "--config", mgr.ConfigPath(), "up", "--wait", "30s")
	cmd.Env = append(os.Environ(), "EASY_AGENT_LAUNCH_DETACHED=1")
	setDetached(cmd)
	if err := cmd.Start(); err != nil {
		return "", err
	}
	time.Sleep(1500 * time.Millisecond)
	inst, _ := mgr.Status()
	if inst == nil {
		return "", fmt.Errorf("new launcher did not start (see logs in %s)", mgr.Layout().LogDir)
	}
	return fmt.Sprintf("launcher pid %d", inst.PID), nil
}

func cmdOpen(mgr *launcher.Manager) int {
	u := mgr.Config().CoreFilesURL() + "/webui/"
	fmt.Println(u)
	openBrowser(u)
	return 0
}

func openBrowser(url string) {
	switch runtime.GOOS {
	case "darwin":
		_ = exec.Command("open", url).Start()
	case "windows":
		_ = exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
	default:
		if _, err := exec.LookPath("xdg-open"); err == nil {
			_ = exec.Command("xdg-open", url).Start()
		}
	}
}
