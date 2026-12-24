package launcher

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Config describes one local easy-agent deployment ("profile"): the core
// service plus the resource-service components it orchestrates.
type Config struct {
	DataDir    string            `json:"data_dir,omitempty"`  // default ~/.easy-agent
	Addr       string            `json:"addr,omitempty"`      // core HTTP listen (default 127.0.0.1:8080)
	NATSPort   int               `json:"nats_port,omitempty"` // embedded NATS port for core (default 4222)
	LLMBaseURL string            `json:"llm_base_url,omitempty"`
	LLMAPIKey  string            `json:"llm_api_key,omitempty"`
	Model      string            `json:"model,omitempty"`
	Language   string            `json:"language,omitempty"` // default agent working language: zh|en
	Sandbox    string            `json:"sandbox,omitempty"`  // auto|bwrap|none (default auto)
	Core       Component         `json:"core,omitempty"`
	Components []Component       `json:"components,omitempty"`
	WebUI      string            `json:"webui_dir,omitempty"`
	OpenWebUI  bool              `json:"open_webui,omitempty"`
	ExtraEnv   map[string]string `json:"extra_env,omitempty"`
}

// Component is one supervised process (a resource service, or an optional
// browser asset directory).
type Component struct {
	Name    string            `json:"name"`
	Binary  string            `json:"binary"` // path or name searched in <data>/bin/<name>/current + PATH
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Port    int               `json:"port,omitempty"`
	Enabled *bool             `json:"enabled,omitempty"`
	// HealthPath is the HTTP health path on 127.0.0.1:<port> (default /healthz).
	HealthPath string `json:"health_path,omitempty"`
	// Sandbox overrides Config.Sandbox for this component ("none" to opt out).
	Sandbox string `json:"sandbox,omitempty"`
}

func DefaultDataDir() string {
	if d := os.Getenv("EASY_AGENT_HOME"); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ".easy-agent"
	}
	return filepath.Join(home, ".easy-agent")
}

// DefaultConfig returns the default local profile. Placeholders in Args are
// expanded per run: {nats}, {files}, {data}, {firefox}, {chrome}, {port},
// {openvmm}, {workspace_kernel}, {workspace_initrd}, {workspaces}.
func DefaultConfig() Config {
	return Config{
		DataDir:  DefaultDataDir(),
		Addr:     "127.0.0.1:8080",
		NATSPort: 4222,
		Sandbox:  "auto",
		Language: "en",
		Core:     Component{Name: "core", Binary: "easy-agent"},
		Components: []Component{
			{
				Name: "web-res", Binary: "web-res", Port: 8093,
				Args: []string{"-addr", "127.0.0.1:{port}", "-nats", "{nats}"},
			},
			{
				Name: "playwright-res", Binary: "playwright-res", Port: 8094,
				Args: []string{
					"-addr", "127.0.0.1:{port}", "-nats", "{nats}", "-files-url", "{files}",
					"-browser", "firefox", "-browser-binary", "{firefox}", "-browser-port", "9310",
				},
			},
			{
				// OpenVMM microVM workspace backend (Linux KVM / Windows WHP / macOS arm64 HVF).
				// Needs the openvmm binary + guest kernel/initrd; set them under
				// <data>/vm/ or via OPENVMM_BIN / WORKSPACE_KERNEL / WORKSPACE_INITRD.
				Name: "workspace-res", Binary: "workspace-res", Port: 8090,
				Args: []string{
					"-addr", "127.0.0.1:{port}", "-nats", "{nats}", "-files-url", "{files}",
					"-root", "{workspaces}", "-openvmm", "{openvmm}",
					"-kernel", "{workspace_kernel}", "-initrd", "{workspace_initrd}",
				},
			},
		},
	}
}

// LoadConfig reads path (or writes+returns defaults when missing and path is
// the default location).
func LoadConfig(path string) (Config, error) {
	if path == "" {
		path = filepath.Join(DefaultDataDir(), "config.json")
	}
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		cfg := DefaultConfig()
		if dir := filepath.Dir(path); dir != "" {
			_ = os.MkdirAll(dir, 0700)
		}
		if werr := SaveConfig(path, cfg); werr != nil {
			return cfg, nil // still usable with defaults
		}
		return cfg, nil
	}
	if err != nil {
		return Config{}, err
	}
	cfg := DefaultConfig()
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return Config{}, fmt.Errorf("parse %s: %w", path, err)
	}
	if cfg.DataDir == "" {
		cfg.DataDir = DefaultDataDir()
	}
	if cfg.Sandbox == "" {
		cfg.Sandbox = "auto"
	}
	return cfg, nil
}

func SaveConfig(path string, cfg Config) error {
	b, _ := json.MarshalIndent(cfg, "", "  ")
	return os.WriteFile(path, append(b, '\n'), 0600)
}

func (c Config) CoreAddr() string {
	if c.Addr == "" {
		return "127.0.0.1:8080"
	}
	return c.Addr
}

func (c Config) CoreFilesURL() string {
	a := c.CoreAddr()
	if strings.HasPrefix(a, ":") {
		return "http://127.0.0.1" + a
	}
	return "http://" + a
}

func (c Config) CoreNATSURL() string {
	port := c.NATSPort
	if port == 0 {
		port = 4222
	}
	return fmt.Sprintf("nats://127.0.0.1:%d", port)
}

func (c Component) IsEnabled() bool {
	return c.Enabled == nil || *c.Enabled
}
