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
	return filepath.Join(d, "autostart", autostartName("-")+".desktop")
}

func installAutostart(exe string) error {
	os.MkdirAll(filepath.Dir(autostartPath()), 0o755)
	cmd := fmt.Sprintf("%q", exe)
	for _, a := range RunArgs() {
		cmd += " " + fmt.Sprintf("%q", a)
	}
	return os.WriteFile(autostartPath(), []byte(fmt.Sprintf("[Desktop Entry]\nType=Application\nName=%s\nExec=%s\nX-GNOME-Autostart-enabled=true\nNoDisplay=true\n", autostartName("-"), cmd)), 0o644)
}

func removeAutostart() { os.Remove(autostartPath()) }

func StartAfterSetup(exe string) error { return StartDetached(exe) }

func OpenURL(u string) { exec.Command("xdg-open", u).Start() }
