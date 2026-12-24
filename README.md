# easy-agent-launcher

Local lifecycle manager / orchestrator for **easy-agent**. It runs the core
service and the resource services as **separate, supervised processes** on one
machine (Linux, macOS, Windows), so a user only runs one command:

```sh
easy-agent-launcher up      # starts core (embedded SQLite + NATS + HTTP + files + webui),
                             # then every configured resource service, waits until healthy
easy-agent-launcher status  # pids / ports / versions of the running profile
easy-agent-launcher logs -f # tail every component log
easy-agent-launcher doctor  # check binaries, ports, firefox, LLM gateway, sandbox, webui
easy-agent-launcher down    # stop resource services first, core last
easy-agent-launcher update  # install catalog versions, restart if running
```

The launcher is **not** part of the agent runtime: core and resource services
still talk only over NATS (ARP) and the public file API. In Kubernetes you run
core / resource-service images directly and do not use the launcher.

## Layout

```
~/.easy-agent/            (EASY_AGENT_HOME / --data)
  config.json             profile config (created with defaults on first load)
  bin/<name>/<version>/   installed component binaries (catalog installs/updates)
  bin/<name>/current      symlink to the active version
  logs/<name>.log         per-component stdout/stderr (appended)
  run.json                running instance (launcher pid, component pids, ports, versions)
  run.lock                single-instance lock (launcher pid)
  catalog.json            optional component catalog for `install`/`update`
  easy-agent.db, nats/, files/   core data (written by core, not the launcher)
```

## Config (`<data>/config.json`)

```json
{
  "data_dir": "/home/me/.easy-agent",
  "addr": "127.0.0.1:8080",
  "nats_port": 4222,
  "llm_base_url": "https://.../v4/ai",
  "llm_api_key": "...",
  "model": "tal-coding/deepseek-v4.1-flash",
  "language": "zh",
  "sandbox": "auto",
  "core": { "name": "core", "binary": "easy-agent" },
  "components": [
    { "name": "web-res", "binary": "web-res", "port": 8093,
      "args": ["-addr", "127.0.0.1:{port}", "-nats", "{nats}"] },
    { "name": "playwright-res", "binary": "playwright-res", "port": 8094,
      "args": ["-addr", "127.0.0.1:{port}", "-nats", "{nats}", "-files-url", "{files}",
               "-browser", "firefox", "-browser-binary", "{firefox}", "-browser-port", "9310"] }
  ],
  "webui_dir": "~/.easy-agent/webui",
  "open_webui": true,
  "extra_env": {}
}
```

- Binary resolution: a path is used as-is; otherwise `<data>/bin/<name>/current/<binary>`,
  then the directory next to the launcher, then `$PATH`.
- Args placeholders expanded at start: `{nats}` (`nats://127.0.0.1:<nats_port>`),
  `{files}` (`http://<addr>`), `{data}`, `{firefox}`, `{chrome}`, `{port}` (the
  component's port).
- Each component receives `EASY_AGENT_ROLE=resource`, `EASY_AGENT_NATS`,
  `EASY_AGENT_FILES`; core gets `EASY_AGENT_ROLE=core`, `EASY_AGENT_DATA`,
  `EASY_AGENT_SANDBOX`.
- Browser services default to **Firefox native WebDriver BiDi** (no driver
  executable). Point `{firefox}` at a Firefox binary via `FIREFOX_BIN` or
  `<data>/bin/firefox/current/firefox`.

## Start / stop semantics

1. Resolve and validate ports (configured port must be free; `0` = auto).
2. Start **core** with `-addr <addr> -data <data_dir> -nats-port <nats_port>` plus
   LLM flags and `-webui-dir` when a webui bundle is found; poll `GET /healthz`
   until healthy (the process exiting early fails the startup).
3. Start every enabled component in order; poll `127.0.0.1:<port>/healthz` when
   the component declares a port / `health_path`.
4. Write `run.json`; the launcher stays resident until Ctrl-C / SIGTERM and then
   runs `down` (resource services first, core last; SIGTERM then SIGKILL after 5s).
5. `up` refuses to start when another launcher is alive for the same data dir.

## Sandboxing (`sandbox`: `auto|bwrap|none`)

On Linux, when **bubblewrap** is usable (probed with a real namespace creation;
containers/CI that deny user namespaces automatically fall back to `none`), each
resource service is wrapped:

```
bwrap --die-with-parent --unshare-pid --unshare-ipc --unshare-uts \
      --proc /proc --dev /dev --tmpfs /tmp \
      --ro-bind / / --bind <data_dir> <data_dir> -- <binary> <args…>
```

Read-only root filesystem, private `/proc`, `/dev`, `/tmp`, own process group;
only the launcher data dir is writable. Per-component override:
`"sandbox": "none"` in the component. Core is not wrapped (it owns its data dir
and must bind the embedded NATS port). On macOS/Windows the launcher runs
components unsandboxed (per-OS light isolation: own process group / job object).

## Install / update from a catalog

```json
{
  "components": {
    "core": { "version": "0.0.11", "binary": "easy-agent",
              "assets": { "linux/amd64": { "url": "https://.../easy-agent_linux_amd64", "sha256": "..." } } },
    "firefox": { "version": "latest", "binary": "firefox",
                 "assets": { "linux/amd64": { "url": "https://download.mozilla.org/?product=firefox-latest-ssl&os=linux64&lang=en-US", "strip_components": "1" } } }
  }
}
```

- `easy-agent-launcher install --catalog catalog.json [name…]` downloads,
  verifies sha256 (when given), extracts (`zip`, `tar.gz`/`tgz`, `tar.xz`,
  `tar`; `strip_components`), installs under `<data>/bin/<name>/<version>/` and
  switches `current` atomically. Existing installed versions are reused.
- `easy-agent-launcher update [--catalog …] [name…]` installs newer versions and
  restarts a running instance (re-execs `up` detached).
- Catalog URLs may be relative/local paths (offline installs) or http(s).

## Release assets

Build binaries as single static executables (`CGO_ENABLED=0 go build`) for the
5 supported targets `linux/amd64`, `linux/arm64`, `darwin/arm64`,
`windows/amd64`, `windows/arm64` and publish them plus a `catalog.json` (with
sha256) in the release. Intel Mac (`darwin/amd64`) is not a target (the
workspace VM backend is OpenVMM, which only supports macOS on Apple Silicon).

## Desktop app (Wails)

`desktop/` is a Wails v2 shell (same repo) that shows the web UI in a native
WebView window, runs as a tray app, and is the lifecycle root for all
services. Build: `make build-desktop` (see `desktop/README.md` for platform
prereqs). When the desktop process exits (gracefully or killed), every child
process exits — same death-pipe / Job Object / bwrap guarantees as the CLI.

## Development

```sh
CGO_ENABLED=0 go test ./...
make build    # bin/easy-agent-launcher
```
