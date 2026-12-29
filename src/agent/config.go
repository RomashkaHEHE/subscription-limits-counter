// Package agent is the device-side monitor. It tails the local logs of
// Claude Code and Codex, keeps only usage numbers of requests that went to
// the monitored provider, and streams them to the server.
package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"
)

// Version is set at build time: -ldflags "-X slc/agent.Version=v1.2.3".
var Version = "dev"

// Config is written by `slc-agent setup`.
type Config struct {
	Server   string `json:"server"`
	DeviceID int64  `json:"device_id"`
	Token    string `json:"token"`
	Name     string `json:"name"`
	Tray     bool   `json:"tray"`
	Backfill bool   `json:"backfill"`
	Since    int64  `json:"since"` // unix ms of installation: older events are history
	Salt     string `json:"salt"`  // local secret for session hashes; never sent

	// Several agents on one computer: see instance.go.
	Instance string `json:"instance,omitempty"` // part of the machine id: separate device per instance
	Control  string `json:"control,omitempty"`  // control address override: "unix:/path" or "127.0.0.1:port"
	// Headless: a server install run by systemd (no tray, no autostart, the
	// service environment is authoritative).
	Headless   bool   `json:"headless,omitempty"`
	CodexHome  string `json:"codex_home,omitempty"`  // overrides CODEX_HOME
	ClaudeHome string `json:"claude_home,omitempty"` // overrides CLAUDE_CONFIG_DIR

	// Cached from the server so the agent works offline after a restart.
	ProviderHosts []string `json:"provider_hosts"`
	DashboardURL  string   `json:"dashboard_url"`
	Paused        bool     `json:"paused"`
}

// baseDataDir is the default data directory of this OS user.
func baseDataDir() string {
	home, _ := os.UserHomeDir()
	switch runtime.GOOS {
	case "windows":
		if d := os.Getenv("LOCALAPPDATA"); d != "" {
			return filepath.Join(d, "slc")
		}
		return filepath.Join(home, "AppData", "Local", "slc")
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "slc")
	default:
		if d := os.Getenv("XDG_DATA_HOME"); d != "" {
			return filepath.Join(d, "slc")
		}
		return filepath.Join(home, ".local", "share", "slc")
	}
}

func configPath() string { return filepath.Join(DataDir(), "config.json") }
func statePath() string  { return filepath.Join(DataDir(), "state.json") }

func LoadConfig() (*Config, error) {
	b, err := os.ReadFile(configPath())
	if err != nil {
		return nil, err
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, err
	}
	return &c, nil
}

var cfgMu sync.Mutex

func (c *Config) Save() error {
	cfgMu.Lock()
	defer cfgMu.Unlock()
	return writeFileAtomic(configPath(), c, 0o600)
}

func writeFileAtomic(path string, v any, mode os.FileMode) error {
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	os.MkdirAll(filepath.Dir(path), 0o700)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func nowMs() int64 { return time.Now().UnixMilli() }
