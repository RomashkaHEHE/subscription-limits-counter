package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
)

var ioregUUID = regexp.MustCompile(`"IOPlatformUUID" = "([0-9A-Fa-f-]+)"`)

// MachineID identifies this computer (not the user account) so reinstalling
// the agent updates the same device instead of adding a duplicate. Only a
// hash of the OS machine id is sent. Named instances hash their name in, so
// each is a device of its own and reinstalling one keeps that device.
func MachineID(instance string) string {
	return machineHash(machineRaw(), instance)
}

// machineHash: "slc-machine:<raw>" for the default instance (unchanged since
// the first release) and "slc-machine:<instance>:<raw>" for named ones; the
// latter is also what hand-made per-project builds used, so they migrate to
// the official build without becoming new devices.
func machineHash(raw, instance string) string {
	if raw == "" {
		return ""
	}
	prefix := "slc-machine:"
	if instance != "" {
		prefix += instance + ":"
	}
	h := sha256.Sum256([]byte(prefix + strings.ToLower(raw)))
	return hex.EncodeToString(h[:16])
}

func machineRaw() string {
	raw := ""
	switch runtime.GOOS {
	case "windows":
		raw = windowsMachineGUID()
	case "darwin":
		if out, err := exec.Command("ioreg", "-rd1", "-c", "IOPlatformExpertDevice").Output(); err == nil {
			if m := ioregUUID.FindSubmatch(out); m != nil {
				raw = string(m[1])
			}
		}
	default:
		for _, p := range []string{"/etc/machine-id", "/var/lib/dbus/machine-id"} {
			if b, err := os.ReadFile(p); err == nil {
				raw = strings.TrimSpace(string(b))
				break
			}
		}
	}
	return raw
}
