package agent

import (
	"bufio"
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/BurntSushi/toml"

	"slc/internal/proto"
)

// Where requests of an agent go is decided from its configuration at the
// moment the usage is seen, so switching providers back and forth is handled
// per session: usage counts only while the agent points at our provider.

type route struct {
	Host      string
	KeyPrefix string
}

func keyPrefix(k string) string {
	k = strings.TrimSpace(k)
	if len(k) > 11 {
		return k[:11]
	}
	return ""
}

func hostOf(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

func homeDir() string { h, _ := os.UserHomeDir(); return h }

// Explicit locations from the config (setup --codex-home/--claude-home), and
// for headless installs the service environment wins over shell rc files.
var (
	envMu        sync.Mutex
	codexHomeCfg string
	claudeDirCfg string
	headlessEnv  bool
)

func setEnvOverrides(c *Config) {
	envMu.Lock()
	codexHomeCfg, claudeDirCfg, headlessEnv = c.CodexHome, c.ClaudeHome, c.Headless
	envMu.Unlock()
}

func claudeDir() string {
	envMu.Lock()
	d := claudeDirCfg
	envMu.Unlock()
	if d != "" {
		return d
	}
	if d := userEnv("CLAUDE_CONFIG_DIR"); d != "" {
		return d
	}
	return filepath.Join(homeDir(), ".claude")
}

func codexHome() string {
	envMu.Lock()
	d := codexHomeCfg
	envMu.Unlock()
	if d != "" {
		return d
	}
	if d := userEnv("CODEX_HOME"); d != "" {
		return d
	}
	return filepath.Join(homeDir(), ".codex")
}

// ---- small TTL cache: configs are re-read at most every few seconds ----

type cached struct {
	at time.Time
	r  route
}

var (
	routeMu    sync.Mutex
	routeCache = map[string]cached{}
)

func cachedRoute(key string, f func() route) route {
	routeMu.Lock()
	c, ok := routeCache[key]
	routeMu.Unlock()
	if ok && time.Since(c.at) < 5*time.Second {
		return c.r
	}
	r := f()
	routeMu.Lock()
	routeCache[key] = cached{time.Now(), r}
	routeMu.Unlock()
	return r
}

// ---- Claude Code ----

type claudeSettings struct {
	Env map[string]string `json:"env"`
}

func readClaudeEnv(path string) map[string]string {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var s claudeSettings
	if json.Unmarshal(b, &s) != nil {
		return nil
	}
	return s.Env
}

func managedClaudeSettings() string {
	switch runtime.GOOS {
	case "windows":
		return `C:\Program Files\ClaudeCode\managed-settings.json`
	case "darwin":
		return "/Library/Application Support/ClaudeCode/managed-settings.json"
	default:
		return "/etc/claude-code/managed-settings.json"
	}
}

// claudeRoute resolves where Claude Code started in cwd sends requests,
// following Claude Code's settings precedence, then the user's environment.
func claudeRoute(cwd string) route {
	return cachedRoute("claude|"+cwd, func() route {
		files := []string{managedClaudeSettings()}
		if cwd != "" {
			files = append(files, filepath.Join(cwd, ".claude", "settings.local.json"), filepath.Join(cwd, ".claude", "settings.json"))
		}
		files = append(files, filepath.Join(claudeDir(), "settings.json"))
		var base, key string
		for _, f := range files {
			env := readClaudeEnv(f)
			if base == "" {
				base = env["ANTHROPIC_BASE_URL"]
			}
			if key == "" {
				key = env["ANTHROPIC_AUTH_TOKEN"]
				if key == "" {
					key = env["ANTHROPIC_API_KEY"]
				}
			}
		}
		if base == "" {
			base = userEnv("ANTHROPIC_BASE_URL")
		}
		if key == "" {
			key = userEnv("ANTHROPIC_AUTH_TOKEN")
			if key == "" {
				key = userEnv("ANTHROPIC_API_KEY")
			}
		}
		h := hostOf(base)
		if h == "" {
			h = "api.anthropic.com"
		}
		return route{Host: h, KeyPrefix: keyPrefix(key)}
	})
}

// ---- Codex ----

type codexConfig struct {
	ModelProvider  string `toml:"model_provider"`
	ModelProviders map[string]struct {
		BaseURL     string `toml:"base_url"`
		EnvKey      string `toml:"env_key"`
		BearerToken string `toml:"experimental_bearer_token"`
	} `toml:"model_providers"`
}

func readCodexConfig() *codexConfig {
	var c codexConfig
	if _, err := toml.DecodeFile(filepath.Join(codexHome(), "config.toml"), &c); err != nil {
		return nil
	}
	return &c
}

// codexRoute resolves the host of a Codex model provider by name ("" = the
// configured default).
func codexRoute(provider string) route {
	return cachedRoute("codex|"+provider, func() route {
		c := readCodexConfig()
		if provider == "" && c != nil {
			provider = c.ModelProvider
		}
		if provider == "" || provider == "openai" {
			if b := userEnv("OPENAI_BASE_URL"); b != "" {
				return route{Host: hostOf(b)}
			}
			return route{Host: "api.openai.com"}
		}
		if c == nil {
			return route{Host: "unknown"}
		}
		p, ok := c.ModelProviders[provider]
		if !ok {
			return route{Host: "unknown"}
		}
		key := p.BearerToken
		if key == "" && p.EnvKey != "" {
			key = userEnv(p.EnvKey)
		}
		return route{Host: hostOf(p.BaseURL), KeyPrefix: keyPrefix(key)}
	})
}

// ---- user environment (persistent, not the agent's own snapshot) ----

var (
	shellEnvMu sync.Mutex
	shellEnvAt time.Time
	shellEnv   map[string]string
)

// userEnv returns a variable as a newly started terminal would see it.
func userEnv(name string) string {
	envMu.Lock()
	headless := headlessEnv
	envMu.Unlock()
	if headless {
		if v := os.Getenv(name); v != "" {
			return v
		}
	}
	if v, ok := persistentEnv(name); ok {
		return v
	}
	if runtime.GOOS != "windows" {
		shellEnvMu.Lock()
		if time.Since(shellEnvAt) > 30*time.Second {
			shellEnv = parseShellRCs()
			shellEnvAt = time.Now()
		}
		v, ok := shellEnv[name]
		shellEnvMu.Unlock()
		if ok {
			return v
		}
		if runtime.GOOS == "darwin" {
			if out, err := exec.Command("launchctl", "getenv", name).Output(); err == nil {
				if v := strings.TrimSpace(string(out)); v != "" {
					return v
				}
			}
		}
	}
	return os.Getenv(name)
}

// parseShellRCs picks `export NAME=value` lines from common shell rc files.
func parseShellRCs() map[string]string {
	out := map[string]string{}
	h := homeDir()
	for _, f := range []string{".profile", ".bash_profile", ".bashrc", ".zprofile", ".zshenv", ".zshrc", ".config/fish/config.fish"} {
		fh, err := os.Open(filepath.Join(h, f))
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(fh)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if strings.HasPrefix(line, "#") {
				continue
			}
			var rest string
			switch {
			case strings.HasPrefix(line, "export "):
				rest = strings.TrimSpace(line[7:])
			case strings.HasPrefix(line, "set -gx "):
				rest = strings.TrimSpace(line[8:])
				if i := strings.IndexByte(rest, ' '); i > 0 {
					rest = rest[:i] + "=" + strings.TrimSpace(rest[i+1:])
				}
			default:
				continue
			}
			k, v, ok := strings.Cut(rest, "=")
			if !ok {
				continue
			}
			v = strings.Trim(strings.TrimSpace(v), `"'`)
			if strings.ContainsAny(v, "$`") {
				continue
			}
			out[strings.TrimSpace(k)] = v
		}
		fh.Close()
	}
	return out
}

// ---- detection, shown on the dashboard ----

func detect(hosts []string) *proto.Detect {
	d := &proto.Detect{}
	if st, err := os.Stat(claudeDir()); err == nil && st.IsDir() {
		r := claudeRoute(homeDir())
		d.Claude = &proto.Route{Installed: true, Host: r.Host, KeyPrefix: r.KeyPrefix, Ours: hostIn(r.Host, hosts)}
	}
	if st, err := os.Stat(codexHome()); err == nil && st.IsDir() {
		r := codexRoute("")
		d.Codex = &proto.Route{Installed: true, Host: r.Host, KeyPrefix: r.KeyPrefix, Ours: hostIn(r.Host, hosts)}
	}
	return d
}

func hostIn(h string, hosts []string) bool {
	for _, x := range hosts {
		if strings.EqualFold(x, h) {
			return true
		}
	}
	return false
}
