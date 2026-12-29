package agent

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

func launchLabel() string {
	return "uk.slc." + strings.ReplaceAll(autostartName("."), "slc-agent", "agent")
}

func plistPath() string {
	return filepath.Join(homeDir(), "Library", "LaunchAgents", launchLabel()+".plist")
}

func installAutostart(exe string) error {
	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>%s</string>
  <key>ProgramArguments</key><array>%s</array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>
  <key>ProcessType</key><string>Interactive</string>
  <key>LimitLoadToSessionType</key><string>Aqua</string>
</dict>
</plist>
`, launchLabel(), progArgs(exe))
	os.MkdirAll(filepath.Dir(plistPath()), 0o755)
	return os.WriteFile(plistPath(), []byte(plist), 0o644)
}

func progArgs(exe string) string {
	s := "<string>" + xmlEscape(exe) + "</string>"
	for _, a := range RunArgs() {
		s += "<string>" + xmlEscape(a) + "</string>"
	}
	return s
}

func xmlEscape(s string) string {
	r := ""
	for _, c := range s {
		switch c {
		case '&':
			r += "&amp;"
		case '<':
			r += "&lt;"
		case '>':
			r += "&gt;"
		default:
			r += string(c)
		}
	}
	return r
}

func removeAutostart() {
	exec.Command("launchctl", "bootout", "gui/"+strconv.Itoa(os.Getuid())+"/"+launchLabel()).Run()
	os.Remove(plistPath())
}

// StartAfterSetup (re)loads the LaunchAgent, which starts the agent.
func StartAfterSetup(exe string) error {
	domain := "gui/" + strconv.Itoa(os.Getuid())
	exec.Command("launchctl", "bootout", domain+"/"+launchLabel()).Run()
	if err := exec.Command("launchctl", "bootstrap", domain, plistPath()).Run(); err != nil {
		return StartDetached(exe)
	}
	return nil
}

func OpenURL(u string) { exec.Command("open", u).Start() }
