//go:build linux

package agent

import "errors"

func newPopup(a *Agent) (trayPopup, error) { return nil, errors.New("no popup on this platform") }
