package agent

import (
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows/registry"
)

const runKey = `Software\Microsoft\Windows\CurrentVersion\Run`

func runName() string { return autostartName("-") }

// commandLine quotes arguments for CreateProcess.
func commandLine(exe string, args []string) string {
	s := syscall.EscapeArg(exe)
	for _, a := range args {
		s += " " + syscall.EscapeArg(a)
	}
	return s
}

// persistentEnv reads user, then machine environment from the registry, so
// variables set after the agent started are seen too.
func persistentEnv(name string) (string, bool) {
	for _, k := range []struct {
		root registry.Key
		path string
	}{
		{registry.CURRENT_USER, `Environment`},
		{registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`},
	} {
		key, err := registry.OpenKey(k.root, k.path, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		v, _, err := key.GetStringValue(name)
		key.Close()
		if err == nil && v != "" {
			return v, true
		}
	}
	return "", false
}

func installAutostart(exe string) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	return k.SetStringValue(runName(), commandLine(exe, RunArgs()))
}

func removeAutostart() {
	if k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.SET_VALUE); err == nil {
		k.DeleteValue(runName())
		k.Close()
	}
}

const (
	detachedProcess        = 0x00000008
	createNewProcessGroup  = 0x00000200
	createBreakawayFromJob = 0x01000000
)

// StartDetached launches `exe run` independent of the current process.
func StartDetached(exe string) error {
	cmd := exec.Command(exe, RunArgs()...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: detachedProcess | createNewProcessGroup}
	return cmd.Start()
}

// RestartSelf starts the (possibly updated) binary and exits.
func RestartSelf() {
	if err := StartDetached(exePath()); err == nil {
		os.Exit(0)
	}
	os.Exit(1)
}

// StartAfterSetup: on Windows the installer script starts the agent itself
// (PowerShell's Start-Process -Wait would otherwise wait for it forever).
func StartAfterSetup(exe string) error { return nil }

func OpenURL(u string) {
	exec.Command("rundll32", "url.dll,FileProtocolHandler", u).Start()
}

func windowsMachineGUID() string {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Cryptography`, registry.QUERY_VALUE|registry.WOW64_64KEY)
	if err != nil {
		return ""
	}
	defer k.Close()
	v, _, _ := k.GetStringValue("MachineGuid")
	return v
}
