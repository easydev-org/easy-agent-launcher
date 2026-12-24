package launcher

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDefaultConfigRoundTrip(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.CoreAddr() != "127.0.0.1:8080" || cfg.CoreNATSURL() != "nats://127.0.0.1:4222" {
		t.Fatalf("defaults: %+v", cfg)
	}
	if _, err := os.Stat(cfgPath); err != nil {
		t.Fatalf("default config should be written: %v", err)
	}
	cfg.NATSPort = 4555
	cfg.LLMBaseURL = "http://x"
	if err := SaveConfig(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	got, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if got.NATSPort != 4555 || got.LLMBaseURL != "http://x" {
		t.Fatalf("roundtrip: %+v", got)
	}
	if got.Sandbox == "" {
		t.Fatal("sandbox default")
	}
}

func TestExpandAndRoles(t *testing.T) {
	l := NewLayout(t.TempDir())
	cfg := DefaultConfig()
	cfg.DataDir = l.DataDir
	m := &Manager{cfg: cfg, layout: l}
	r := m.roles()
	if r["nats"] != "nats://127.0.0.1:4222" || r["files"] != "http://127.0.0.1:8080" {
		t.Fatalf("roles: %+v", r)
	}
	args := expandArgs([]string{"-nats", "{nats}", "-files-url", "{files}"}, r)
	if args[1] != "nats://127.0.0.1:4222" || args[3] != "http://127.0.0.1:8080" {
		t.Fatalf("expandArgs: %v", args)
	}
	if r["workspaces"] == "" || r["openvmm"] == "" || r["workspace_kernel"] == "" || r["workspace_initrd"] == "" {
		t.Fatalf("workspace roles: %+v", r)
	}
}

func TestFindBinaryLayout(t *testing.T) {
	l := NewLayout(t.TempDir())
	_ = os.MkdirAll(filepath.Join(l.BinDir, "foo", "1.2.3"), 0700)
	bin := filepath.Join(l.BinDir, "foo", "1.2.3", "foo")
	_ = os.WriteFile(bin, []byte("#!/bin/sh\n"), 0755)
	_ = os.Symlink(filepath.Join(l.BinDir, "foo", "1.2.3"), filepath.Join(l.BinDir, "foo", "current"))
	p, err := l.FindBinary("foo", "foo")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(p, "current") {
		t.Fatalf("binary path: %s", p)
	}
	if _, err := l.FindBinary("nope", "nope-nope"); err == nil {
		t.Fatal("expected error for missing binary")
	}
}

func TestInstanceFileAndStatus(t *testing.T) {
	l := NewLayout(t.TempDir())
	m := &Manager{cfg: DefaultConfig(), layout: l}
	if inst, _ := m.Status(); inst != nil {
		t.Fatal("should be empty")
	}
	inst := Instance{PID: 4242, PIDs: map[string]int{"core": 1}, DataDir: l.DataDir, Addr: "127.0.0.1:8080", NATSPort: 4222, Sandbox: "none"}
	if err := m.writeInstance(inst); err != nil {
		t.Fatal(err)
	}
	got, err := m.Status()
	if err != nil || got == nil || got.PID != 4242 || got.PIDs["core"] != 1 {
		t.Fatalf("status: %+v %v", got, err)
	}
	b, _ := json.Marshal(got)
	if !strings.Contains(string(b), "4242") {
		t.Fatal("json")
	}
}

func TestBwrapArgsShape(t *testing.T) {
	l := NewLayout(t.TempDir())
	m := &Manager{cfg: DefaultConfig(), layout: l}
	args := m.bwrapArgs("web-res", "/bin/web-res", []string{"-nats", "nats://127.0.0.1:4222"})
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "--ro-bind / /") || !strings.Contains(joined, "--tmpfs /tmp") || !strings.Contains(joined, "-- /bin/web-res") {
		t.Fatalf("bwrap args: %s", joined)
	}
	if !strings.Contains(joined, l.DataDir) {
		t.Fatalf("data dir should be writable: %s", joined)
	}
}

func TestCatalogInstallLocalTgz(t *testing.T) {
	// build a tiny tar.gz with a top-level dir (strip=1)
	src := t.TempDir()
	root := filepath.Join(src, "pkg-1")
	_ = os.MkdirAll(root, 0700)
	_ = os.WriteFile(filepath.Join(root, "web-res"), []byte("#!/bin/sh\necho hi\n"), 0755)
	archive := filepath.Join(src, "web-res.tar.gz")
	if err := makeTarGz(archive, root); err != nil {
		t.Fatal(err)
	}
	sum, _ := fileSHA256(archive)
	catPath := filepath.Join(src, "catalog.json")
	cat := Catalog{Components: map[string]CatalogComponent{
		"web-res": {Version: "1.0.0", Binary: "web-res", Assets: map[string]CatalogAsset{
			osKey(): {URL: archive, SHA256: sum, Strip: "1"},
		}},
	}}
	b, _ := json.Marshal(cat)
	_ = os.WriteFile(catPath, b, 0600)
	loaded, err := LoadCatalog(catPath)
	if err != nil {
		t.Fatal(err)
	}
	l := NewLayout(t.TempDir())
	m := &Manager{cfg: DefaultConfig(), layout: l}
	dest, err := m.InstallComponent(loaded, "web-res")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(dest, filepath.Join("web-res", "1.0.0")) {
		t.Fatalf("dest: %s", dest)
	}
	if _, err := os.Stat(filepath.Join(dest, "web-res")); err != nil {
		t.Fatalf("extracted binary missing: %v", err)
	}
	if p, err := l.FindBinary("web-res", "web-res"); err != nil || !strings.Contains(p, "current") {
		t.Fatalf("FindBinary after install: %q %v", p, err)
	}
	// bad checksum must fail and not disturb the installed version
	cat.Components["web-res"].Assets[osKey()] = CatalogAsset{URL: archive, SHA256: strings.Repeat("0", 64), Strip: "1"}
	badCat := filepath.Join(src, "bad.json")
	b2, _ := json.Marshal(cat)
	_ = os.WriteFile(badCat, b2, 0600)
	loaded2, _ := LoadCatalog(badCat)
	m2 := &Manager{cfg: DefaultConfig(), layout: NewLayout(t.TempDir())}
	err = nil
	_, err = m2.InstallComponent(loaded2, "web-res")
	if err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("expected sha mismatch, got %v", err)
	}
}

func TestDoctorReportsMissingBinary(t *testing.T) {
	l := NewLayout(t.TempDir())
	cfg := DefaultConfig()
	cfg.DataDir = l.DataDir
	cfg.LLMBaseURL = ""
	m := &Manager{cfg: cfg, layout: l}
	res := m.Doctor()
	var sawCore, sawSandbox bool
	for _, r := range res {
		if r.Name == "core_binary" {
			sawCore = true
			if r.OK {
				t.Fatal("core binary should not be found in empty dir")
			}
		}
		if r.Name == "sandbox" {
			sawSandbox = true
		}
	}
	if !sawCore || !sawSandbox {
		t.Fatalf("doctor missing checks: %+v", res)
	}
}

func TestWaitHealthyTimeout(t *testing.T) {
	m := &Manager{cfg: DefaultConfig(), layout: NewLayout(t.TempDir())}
	start := time.Now()
	err := m.waitHealthy("127.0.0.1:1", "/healthz", 300*time.Millisecond, 0)
	if err == nil {
		t.Fatal("expected timeout")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("waitHealthy took too long: %s", time.Since(start))
	}
}
