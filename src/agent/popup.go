package agent

import (
	"embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"slc/internal/proto"
)

//go:embed ui/popup.html ui/fonts/*.woff2
var uiFS embed.FS

const (
	rangeLatin    = "U+0000-00FF, U+0131, U+0152-0153, U+02BB-02BC, U+02C6, U+02DA, U+02DC, U+0304, U+0308, U+0329, U+2000-206F, U+20AC, U+2122, U+2191, U+2193, U+2212, U+2215, U+FEFF, U+FFFD"
	rangeCyrillic = "U+0301, U+0400-045F, U+0490-0491, U+04B0-04B1, U+2116"
)

// popupHTML is the tray window page with the IBM Plex fonts inlined, so it
// needs neither network nor files.
func popupHTML() string {
	page, _ := uiFS.ReadFile("ui/popup.html")
	var css strings.Builder
	face := func(family, file, rng string, weight int) {
		b, err := uiFS.ReadFile("ui/fonts/" + file)
		if err != nil {
			return
		}
		fmt.Fprintf(&css, "@font-face{font-family:'%s';font-weight:%d;src:url(data:font/woff2;base64,%s) format('woff2');unicode-range:%s}\n",
			family, weight, base64.StdEncoding.EncodeToString(b), rng)
	}
	for _, w := range []int{400, 500, 600} {
		face("IBM Plex Sans", fmt.Sprintf("ibm-plex-sans-latin-%d.woff2", w), rangeLatin, w)
		face("IBM Plex Sans", fmt.Sprintf("ibm-plex-sans-cyrillic-%d.woff2", w), rangeCyrillic, w)
	}
	face("IBM Plex Mono", "ibm-plex-mono-latin-400.woff2", rangeLatin, 400)
	return strings.Replace(string(page), "/*FONTS*/", css.String(), 1)
}

// trayPopup is the window opened by a click on the tray icon.
type trayPopup interface {
	Toggle() // show near the tray icon, or hide
	Update() // state changed
}

type popupState struct {
	Name   string             `json:"name"`
	Online bool               `json:"online"`
	Paused bool               `json:"paused"`
	Lines  []proto.StatusLine `json:"lines"`
}

func (a *Agent) popupJS() string {
	st, online := a.Status()
	cfgMu.Lock()
	name := a.cfg.Name
	cfgMu.Unlock()
	b, _ := json.Marshal(popupState{Name: name, Online: online, Paused: a.paused(), Lines: st})
	return "render(" + string(b) + ")"
}

// popupAction handles a message posted by the page. Window-level messages
// ("ready", "h:…", "hide") are handled by the platform code.
func (a *Agent) popupAction(msg string) {
	switch msg {
	case "open":
		OpenURL(a.Dashboard())
	case "quit":
		a.Quit()
	}
}
