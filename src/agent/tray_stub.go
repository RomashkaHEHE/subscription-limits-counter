//go:build !(windows || linux || (darwin && cgo))

package agent

const TraySupported = false

// RunTray without tray support just runs the agent.
func RunTray(a *Agent) bool { return a.Run() }
