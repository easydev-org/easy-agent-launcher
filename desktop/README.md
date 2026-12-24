# easy-agent desktop (Wails)

Desktop shell for easy-agent, living inside the launcher repository. The Wails
app (`desktop/`) is the **lifecycle root**:

- shows a splash page in the native WebView (WebView2 / WKWebView / WebKitGTK),
  starts the launcher stack (`core` → resource services), then redirects the
  WebView to `http://<core>/webui/`;
- keeps a system tray (open console / restart services / open logs dir / quit);
- single-instance lock (second launch focuses the first window);
- on quit (tray “退出（停止所有服务）”, Cmd+Q, window close) it runs `launcher
  down` (resource services first, core last) **before** the process exits;
- if the desktop process is killed or crashes (`kill -9`, TerminateProcess,
  power loss), the children still die automatically because they were spawned
  through the launcher Manager: death pipe on Unix (`EASY_AGENT_DEATH_FD`,
  EOF → child kills its process group), Job Object `KILL_ON_JOB_CLOSE` on
  Windows, `bwrap --die-with-parent --unshare-pid` on Linux when sandbox is on.

## Build

Wails uses the system WebView, so Linux builds need the WebKitGTK/GTK dev
packages (CGO is required for the desktop binary; the core launcher CLI stays
`CGO_ENABLED=0`):

```sh
# Linux
sudo apt-get install -y libgtk-3-dev libwebkit2gtk-4.1-dev pkg-config build-essential
# macOS / Windows: Xcode CLT / MSVC (WebView2 runtime ships with Win10+)

# Option A: wails CLI
go install github.com/wailsapp/wails/v2/cmd/wails@v2.10.1
cd desktop && wails build

# Option B: plain go build (uses the embedded splash page; no npm needed)
# Wails requires the "production" tag; on Linux with webkit2gtk-4.1 add webkit2_41
cd desktop && CGO_ENABLED=1 go build -tags "desktop production webkit2_41" -o ../bin/easy-agent-desktop .
# macOS/Windows: -tags "desktop production"
```

Note: the window needs a graphics session (X11/Wayland on Linux, Aqua on macOS,
desktop session on Windows); in a headless container `wails.Run` exits with
`failed to init GTK` — that is the environment, not a build problem.

`frontend/dist/index.html` is an embedded splash page (no Node toolchain
required). The desktop shell drives the launcher Go library directly — no
separate `easy-agent-launcher` process is needed; it is the same process tree
(`desktop → core / resource services → browser`).

## Config

Uses the same profile config as the CLI: `<data>/config.json`, e.g.:

```json
{
  "data_dir": "~/.easy-agent",
  "addr": "127.0.0.1:8080",
  "nats_port": 4222,
  "llm_base_url": "https://.../v4/ai",
  "model": "tal-coding/deepseek-v4.1-flash",
  "sandbox": "auto",
  "components": [
    {"name": "web-res", "binary": "web-res", "port": 8093,
     "args": ["-addr", "127.0.0.1:{port}", "-nats", "{nats}"]}
  ],
  "webui_dir": "~/.easy-agent/webui"
}
```

`desktop -data DIR` / `-config FILE` selects a profile. The core binary is
resolved like the CLI (`<data>/bin/core/current/easy-agent`, next to the
desktop binary, or `PATH`), and `webui_dir` points at the webui `dist`
directory (or place `dist` under `<data>/webui`).

## Notes

- The splash page calls `PageDown` on `beforeunload`; it is a no-op once the
  WebView shows the console page, so navigation inside the console never stops
  services.
- `macOS` App Sandbox would forbid spawning processes and listening on
  localhost; distribute the desktop build signed + notarized without App
  Sandbox (or move services into XPC, out of scope).
- `Windows`: WebView2 runtime is required (bundled by the installer or
  bootstrapped by Tauri/Wails tooling); the launcher Job Object covers all
  spawned services.
