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
// hash of the OS machine id is sent.
func MachineID() string {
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
	if raw == "" {
		return ""
	}
	h := sha256.Sum256([]byte("slc-machine:" + strings.ToLower(raw)))
	return hex.EncodeToString(h[:16])
}
