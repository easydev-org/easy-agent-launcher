// Test child process for the lifecycle e2e test: it serves /healthz on the
// given address, writes its own pid, and spawns a long-lived grandchild (to
// verify the whole process tree dies when the launcher is killed).
package main

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func arg(name string) string {
	for i, a := range os.Args {
		if a == name && i+1 < len(os.Args) {
			return os.Args[i+1]
		}
		if strings.HasPrefix(a, name+"=") {
			return strings.TrimPrefix(a, name+"=")
		}
	}
	return ""
}

func main() {
	watchParentDeath()
	listen := arg("-listen")
	pidfile := arg("-pidfile")
	gcfile := arg("-gcpidfile")

	// grandchild: sleeps forever, records its pid
	if arg("-grandchild") != "" {
		_ = os.WriteFile(arg("-grandchild"), []byte(strconv.Itoa(os.Getpid())), 0600)
		for {
			time.Sleep(time.Hour)
		}
	}
	if listen == "" {
		fmt.Fprintln(os.Stderr, "missing -listen")
		os.Exit(2)
	}
	if pidfile != "" {
		_ = os.WriteFile(pidfile, []byte(strconv.Itoa(os.Getpid())), 0600)
	}
	if gcfile != "" {
		exe, _ := os.Executable()
		// The grandchild inherits our process group (Unix) / Job (Windows) and
		// therefore dies with us; on Unix, when we get the death-pipe EOF we
		// kill our whole process group (which includes the grandchild).
		cmd := exec.Command(exe, "-grandchild", gcfile)
		if err := cmd.Start(); err == nil {
			go func() { _ = cmd.Wait() }()
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"child":true"}`))
	})
	srv := &http.Server{Addr: listen, Handler: mux}
	go func() {
		// signals are not handled: we rely on the lifetime mechanism only
		sig := make(chan os.Signal, 1)
		signal.Notify(sig)
		<-sig
	}()
	if err := srv.ListenAndServe(); err != nil {
		fmt.Fprintln(os.Stderr, "listen:", err)
		os.Exit(1)
	}
	_ = time.Now()
	_ = filepath.Base
}
