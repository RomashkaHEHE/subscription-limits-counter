package agent

import (
	"os"
	"path/filepath"
)

func InstallAutostart(exe string) error { return installAutostart(exe) }

// Uninstall removes autostart, config and state of the selected
// installation only; the binary stays in place.
func Uninstall() {
	removeAutostart()
	os.Remove(configPath())
	os.Remove(statePath())
	os.Remove(filepath.Join(DataDir(), "agent.log"))
	os.Remove(filepath.Join(DataDir(), "agent.log.1"))
	os.Remove(filepath.Join(DataDir(), "control.sock"))
}

// DetectSummary describes found agents for the setup output.
func DetectSummary(hosts []string) []string {
	d := detect(hosts)
	var out []string
	add := func(name string, installed, ours bool, host string) {
		switch {
		case !installed:
			out = append(out, name+": не найден (подключится сам после установки)")
		case ours:
			out = append(out, name+": найден, учитывается ("+host+")")
		default:
			out = append(out, name+": найден, но смотрит на "+host+" — не учитывается")
		}
	}
	if d.Claude != nil {
		add("Claude Code", true, d.Claude.Ours, d.Claude.Host)
	} else {
		add("Claude Code", false, false, "")
	}
	if d.Codex != nil {
		add("Codex", true, d.Codex.Ours, d.Codex.Host)
	} else {
		add("Codex", false, false, "")
	}
	return out
}
