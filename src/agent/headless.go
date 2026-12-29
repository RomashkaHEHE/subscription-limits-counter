package agent

import (
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
)

// Headless installs run on servers under systemd. The binary lives inside the
// instance's data directory, the only place the service may write to
// (ProtectSystem=strict), so it can replace itself on update; the config
// keeps the instance and all options, so nothing is lost across updates.

// ServiceName is the suggested systemd unit name of the installation.
func ServiceName() string { return autostartName("-") }

// InstallBinary copies the running executable into the data directory unless
// it already runs from there, and returns the path to use from now on.
func InstallBinary() (string, error) {
	src := exePath()
	name := "slc-agent"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	dst := filepath.Join(DataDir(), name)
	if src == "" {
		return "", fmt.Errorf("unknown executable path")
	}
	if same(src, dst) {
		return dst, nil
	}
	in, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer in.Close()
	os.MkdirAll(DataDir(), 0o700)
	tmp := dst + ".new"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return "", err
	}
	_, err = io.Copy(out, in)
	out.Close()
	if err != nil {
		os.Remove(tmp)
		return "", err
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return "", err
	}
	return dst, nil
}

func same(a, b string) bool {
	sa, err1 := os.Stat(a)
	sb, err2 := os.Stat(b)
	return err1 == nil && err2 == nil && os.SameFile(sa, sb)
}

// SystemdUnit renders a hardened unit for this installation. Environment
// variables that locate the agents' logs are carried over from the shell the
// setup ran in.
func SystemdUnit(exe string) string {
	dir := DataDir()
	home, _ := os.UserHomeDir()
	var uname, gname string
	if u, err := user.Current(); err == nil {
		uname = u.Username
		if g, err := user.LookupGroupId(u.Gid); err == nil {
			gname = g.Name
		}
	}
	var b strings.Builder
	w := func(f string, a ...any) { fmt.Fprintf(&b, f+"\n", a...) }
	w("[Unit]")
	if selInstance != "" {
		w("Description=SLC agent (%s)", selInstance)
	} else {
		w("Description=SLC agent")
	}
	w("After=network-online.target")
	w("Wants=network-online.target")
	w("")
	w("[Service]")
	if uname != "" {
		w("User=%s", uname)
	}
	if gname != "" {
		w("Group=%s", gname)
	}
	if home != "" {
		w("WorkingDirectory=%s", home)
		w("Environment=HOME=%s", home)
	}
	for _, k := range []string{"CODEX_HOME", "CLAUDE_CONFIG_DIR", "XDG_DATA_HOME"} {
		if v := os.Getenv(k); v != "" {
			w("Environment=%s=%s", k, v)
		}
	}
	w("ExecStart=%s run --data-dir %s", systemdQuote(exe), systemdQuote(dir))
	w("Restart=on-failure")
	w("RestartSec=10")
	w("UMask=0077")
	w("NoNewPrivileges=yes")
	w("PrivateTmp=yes")
	w("ProtectSystem=strict")
	if underHome(home) {
		w("ProtectHome=read-only") // the logs to watch are in the home directory
	} else {
		w("ProtectHome=yes")
	}
	w("ReadWritePaths=%s", systemdQuote(dir))
	w("MemoryMax=128M")
	w("")
	w("[Install]")
	w("WantedBy=multi-user.target")
	return b.String()
}

func underHome(home string) bool {
	return home == "/root" || strings.HasPrefix(home, "/root/") || strings.HasPrefix(home, "/home/") || strings.HasPrefix(home, "/run/user/")
}

func systemdQuote(s string) string {
	if !strings.ContainsAny(s, " \t\"'\\") {
		return s
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}
