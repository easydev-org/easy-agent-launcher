package launcher

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Layout holds the on-disk layout of one profile.
type Layout struct {
	DataDir  string
	BinDir   string // <data>/bin/<component>/<version>/ + <component>/current symlink
	LogDir   string
	RunFile  string // <data>/run.json
	LockFile string // <data>/run.lock
	Config   string
}

func NewLayout(dataDir string) Layout {
	if dataDir == "" {
		dataDir = DefaultDataDir()
	}
	dataDir, _ = filepath.Abs(dataDir)
	return Layout{
		DataDir:  dataDir,
		BinDir:   filepath.Join(dataDir, "bin"),
		LogDir:   filepath.Join(dataDir, "logs"),
		RunFile:  filepath.Join(dataDir, "run.json"),
		LockFile: filepath.Join(dataDir, "run.lock"),
		Config:   filepath.Join(dataDir, "config.json"),
	}
}

func (l Layout) Ensure() error {
	for _, d := range []string{l.DataDir, l.BinDir, l.LogDir} {
		if err := os.MkdirAll(d, 0700); err != nil {
			return err
		}
	}
	return nil
}

// FindBinary resolves a component binary: if path-like use as-is; otherwise
// look in <data>/bin/<name>/current/<binary>, then $PATH.
func (l Layout) FindBinary(name, binary string) (string, error) {
	if binary == "" {
		binary = name
	}
	if strings.ContainsAny(binary, `/\`) {
		if _, err := os.Stat(binary); err == nil {
			return binary, nil
		}
		return "", fmt.Errorf("binary %q not found", binary)
	}
	candidates := []string{
		filepath.Join(l.BinDir, name, "current", binary),
		filepath.Join(l.DataDir, "bin", binary),
	}
	if own, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(own), binary), filepath.Join(filepath.Dir(own), "bin", binary))
	}
	if p, err := execLookPath(binary); err == nil {
		candidates = append(candidates, p)
	}
	for _, c := range candidates {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c, nil
		}
	}
	return "", fmt.Errorf("binary %q not found (looked in %s and PATH)", binary, l.BinDir)
}

func execLookPath(file string) (string, error) {
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		p := filepath.Join(dir, file)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, nil
		}
		if st, err := os.Stat(p + ".exe"); err == nil && !st.IsDir() {
			return p + ".exe", nil
		}
	}
	return "", fmt.Errorf("not in PATH")
}
