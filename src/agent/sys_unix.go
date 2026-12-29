//go:build darwin || linux

package agent

import (
	"os"
	"os/exec"
	"syscall"
)

func persistentEnv(name string) (string, bool) { return "", false }

// RestartSelf replaces the process image in place (same PID, so launchd
// keeps tracking it).
func RestartSelf() {
	exe := exePath()
	args := append([]string{exe}, RunArgs()...)
	if err := syscall.Exec(exe, args, os.Environ()); err != nil {
		os.Exit(1)
	}
}

func StartDetached(exe string) error {
	cmd := exec.Command(exe, RunArgs()...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	devnull, _ := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = devnull, devnull, devnull
	return cmd.Start()
}

func windowsMachineGUID() string { return "" }
