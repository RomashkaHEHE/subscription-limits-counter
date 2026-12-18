package agent

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

func autostartPath() string {
	d := os.Getenv("XDG_CONFIG_HOME")
	if d == "" {
		d = filepath.Join(homeDir(), ".config")
	}
	return filepath.Join(d, "autostart", "slc-agent.desktop")
}

func installAutostart(exe string) error {
	os.MkdirAll(filepath.Dir(autostartPath()), 0o755)
	return os.WriteFile(autostartPath(), []byte(fmt.Sprintf("[Desktop Entry]\nType=Application\nName=slc-agent\nExec=\"%s\" run\nX-GNOME-Autostart-enabled=true\nNoDisplay=true\n", exe)), 0o644)
}

func removeAutostart() { os.Remove(autostartPath()) }

func StartAfterSetup(exe string) error { return StartDetached(exe) }

func OpenURL(u string) { exec.Command("xdg-open", u).Start() }
