package launcher

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"
)

// TestLifecycleKill is the cross-platform e2e check for the "launcher dies =>
// every child dies" guarantee:
//   - Linux/macOS: children inherit the launcher's death pipe; launcher is
//     SIGKILLed and children kill their process group on EOF.
//   - Windows: children are in the launcher's Job Object (KILL_ON_JOB_CLOSE);
//     launcher is TerminateProcess'd and the OS kills the job.
//
// It builds the launcher CLI and a tiny test child (serving /healthz and
// spawning a grandchild), starts `up` with sandbox=none, waits for both
// processes + grandchildren to be alive, kills the launcher hard, and requires
// every PID to be gone.
func TestLifecycleKill(t *testing.T) {
	if runtime.GOOS == "js" {
		t.Skip("no exec on js")
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	launcherBin := filepath.Join(tmp, "easy-agent-launcher")
	if runtime.GOOS == "windows" {
		launcherBin += ".exe"
	}
	childBin := filepath.Join(tmp, "child")
	if runtime.GOOS == "windows" {
		childBin += ".exe"
	}
	build := func(out, pkg string) {
		t.Helper()
		cmd := exec.Command("go", "build", "-o", out, pkg)
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go build %s: %v\n%s", pkg, err, b)
		}
	}
	build(launcherBin, "./cmd/easy-agent-launcher")
	build(childBin, "./internal/launcher/testdata/child")

	corePort := mustFreePort(t)
	compPort := mustFreePort(t)
	dataDir := filepath.Join(tmp, "profile")
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		t.Fatal(err)
	}
	corePID := filepath.Join(dataDir, "core.pid")
	coreGC := filepath.Join(dataDir, "core.gc.pid")
	compPID := filepath.Join(dataDir, "comp.pid")
	compGC := filepath.Join(dataDir, "comp.gc.pid")
	cfg := Config{
		DataDir:  dataDir,
		Addr:     fmt.Sprintf("127.0.0.1:%d", corePort),
		NATSPort: mustFreePort(t),
		Sandbox:  "none",
		Core: Component{Name: "core", Binary: childBin,
			Args: []string{"-listen", fmt.Sprintf("127.0.0.1:%d", corePort), "-pidfile", corePID, "-gcpidfile", coreGC}},
		Components: []Component{{
			Name: "web-res", Binary: childBin, Port: compPort, HealthPath: "/healthz",
			Args: []string{"-listen", "127.0.0.1:{port}", "-pidfile", compPID, "-gcpidfile", compGC},
		}},
	}
	cfgPath := filepath.Join(dataDir, "config.json")
	if err := SaveConfig(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(launcherBin, "--data", dataDir, "--config", cfgPath, "up", "--wait", "20s")
	outFile, _ := os.Create(filepath.Join(tmp, "launcher.out"))
	cmd.Stdout = outFile
	cmd.Stderr = outFile
	if err := cmd.Start(); err != nil {
		t.Fatalf("start launcher: %v", err)
	}
	_ = outFile.Close() // child keeps its own handle; release ours (Windows file lock)
	defer func() { _ = os.Remove(filepath.Join(tmp, "launcher.out")) }()
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	}()

	waitPID := func(path string, d time.Duration) int {
		deadline := time.Now().Add(d)
		for time.Now().Before(deadline) {
			if b, err := os.ReadFile(path); err == nil {
				if n, err := strconv.Atoi(string(b)); err == nil && n > 0 {
					return n
				}
			}
			time.Sleep(100 * time.Millisecond)
		}
		return 0
	}
	cpid := waitPID(corePID, 20*time.Second)
	wpid := waitPID(compPID, 20*time.Second)
	cgc := waitPID(coreGC, 20*time.Second)
	wgc := waitPID(compGC, 20*time.Second)
	if cpid == 0 || wpid == 0 || cgc == 0 || wgc == 0 {
		b, _ := os.ReadFile(filepath.Join(tmp, "launcher.out"))
		t.Fatalf("children did not start: core=%d web=%d coregc=%d webgc=%d\nlauncher: %s", cpid, wpid, cgc, wgc, b)
	}
	// wait for health endpoints
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if HTTPHealthy(fmt.Sprintf("127.0.0.1:%d", corePort), "/healthz", 500*time.Millisecond) &&
			HTTPHealthy(fmt.Sprintf("127.0.0.1:%d", compPort), "/healthz", 500*time.Millisecond) {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	var inst *Instance
	dl := time.Now().Add(10 * time.Second)
	for time.Now().Before(dl) {
		inst, _ = ReadInstance(dataDir)
		if inst != nil && inst.PID > 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if inst == nil || inst.PID == 0 {
		b, _ := os.ReadFile(filepath.Join(tmp, "launcher.out"))
		t.Fatalf("run.json missing/invalid: %+v\nlauncher: %s", inst, b)
	}
	// all should be alive before the kill
	for name, pid := range map[string]int{"core": cpid, "web": wpid, "core.gc": cgc, "web.gc": wgc, "launcher": cmd.Process.Pid} {
		if !processAlive(pid) {
			out, _ := os.ReadFile(filepath.Join(tmp, "launcher.out"))
			r := NewLayout(dataDir)
			for _, n := range []string{"core", "web-res"} {
				if lb, err := os.ReadFile(filepath.Join(r.LogDir, n+".log")); err == nil {
					out = append(out, []byte("\n--- "+n+".log ---\n"+string(lb))...)
				}
			}
			t.Fatalf("%s pid %d should be alive before kill\nlauncher: %s", name, pid, out)
		}
	}

	// hard-kill the launcher only (no graceful down).
	if err := cmd.Process.Kill(); err != nil {
		t.Fatalf("kill launcher: %v", err)
	}
	_, _ = cmd.Process.Wait()

	// every descendant must disappear without any cooperation from the launcher.
	deadline = time.Now().Add(10 * time.Second)
	alive := []int{}
	for {
		alive = alive[:0]
		for _, pid := range []int{cpid, wpid, cgc, wgc} {
			if processAlive(pid) {
				alive = append(alive, pid)
			}
		}
		if len(alive) == 0 {
			break
		}
		if time.Now().After(deadline) {
			out, _ := os.ReadFile(filepath.Join(tmp, "launcher.out"))
			r := NewLayout(dataDir)
			for _, n := range []string{"core", "web-res"} {
				if lb, err := os.ReadFile(filepath.Join(r.LogDir, n+".log")); err == nil {
					out = append(out, []byte("\n--- "+n+".log ---\n"+string(lb))...)
				}
			}
			for _, pid := range alive {
				stopProcess(pid, time.Second)
			}
			t.Fatalf("children still alive %v after launcher killed\noutput: %s", alive, out)
		}
		time.Sleep(150 * time.Millisecond)
	}
	t.Logf("OK: launcher %d killed; core=%d web=%d gc=%d,%d all exited", cmd.Process.Pid, cpid, wpid, cgc, wgc)
}

func mustFreePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}
