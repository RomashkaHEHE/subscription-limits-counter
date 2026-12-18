//go:build windows || linux || (darwin && cgo)

package agent

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"runtime"
	"strings"
	"time"

	"fyne.io/systray"
)

const TraySupported = true

var svcName = map[string]string{"claude": "Claude", "codex": "Codex"}

// RunTray runs the agent with a tray icon. Must be called on the main
// goroutine. Returns true if the binary should be restarted.
func RunTray(a *Agent) bool {
	var restart bool
	systray.Run(func() {
		systray.SetTitle("")
		systray.SetTooltip("slc")
		mName := systray.AddMenuItem(a.cfg.Name, "")
		mName.Disable()
		var lines []*systray.MenuItem
		for i := 0; i < 4; i++ {
			m := systray.AddMenuItem("", "")
			m.Disable()
			m.Hide()
			lines = append(lines, m)
		}
		systray.AddSeparator()
		mOpen := systray.AddMenuItem("Открыть панель", "")
		mQuit := systray.AddMenuItem("Выйти", "")

		refresh := func() {
			st, online := a.Status()
			name := a.cfg.Name
			if !online {
				name += " · нет связи"
			} else if a.paused() {
				name += " · пауза"
			}
			mName.SetTitle(name)
			var tip []string
			low := 100.0
			for i, m := range lines {
				if i >= len(st) {
					m.Hide()
					continue
				}
				s := st[i]
				t := fmt.Sprintf("%s %s: %.0f%%", svcName[s.Service], s.Kind, s.Left)
				if s.ResetAt > 0 {
					t += "  ·  сброс " + time.UnixMilli(s.ResetAt).Local().Format("02.01 15:04")
				}
				m.SetTitle(t)
				m.Show()
				tip = append(tip, fmt.Sprintf("%s %s %.0f%%", svcName[s.Service], s.Kind, s.Left))
				low = min(low, s.Left)
			}
			if len(tip) == 0 {
				tip = []string{"slc"}
			}
			systray.SetTooltip(strings.Join(tip, " · "))
			setIcon(low, online && len(st) > 0)
		}
		a.statusMu.Lock()
		a.onStatus = refresh
		a.statusMu.Unlock()
		refresh()

		go func() {
			for {
				select {
				case <-mOpen.ClickedCh:
					OpenURL(a.Dashboard())
				case <-mQuit.ClickedCh:
					a.Quit()
					return
				}
			}
		}()
		go func() {
			restart = a.Run()
			systray.Quit()
		}()
	}, func() {})
	return restart
}

var lastIcon string

func setIcon(left float64, active bool) {
	level := int(left/100*22 + 0.5)
	key := fmt.Sprint(level, active)
	if key == lastIcon {
		return
	}
	lastIcon = key
	if runtime.GOOS == "darwin" {
		b := drawIcon(level, active, color.NRGBA{0, 0, 0, 255})
		systray.SetTemplateIcon(b, b)
		return
	}
	b := drawIcon(level, active, color.NRGBA{235, 235, 235, 255})
	if runtime.GOOS == "windows" {
		b = pngToICO(b)
	}
	systray.SetIcon(b)
}

// drawIcon: a sharp-cornered gauge, filled to the share of limit left.
func drawIcon(level int, active bool, fg color.NRGBA) []byte {
	const n = 32
	img := image.NewNRGBA(image.Rect(0, 0, n, n))
	dim := fg
	dim.A = 110
	if !active {
		fg = dim
	}
	// frame: x 8..23, y 3..28
	for y := 3; y <= 28; y++ {
		for x := 8; x <= 23; x++ {
			edge := x <= 9 || x >= 22 || y <= 4 || y >= 27
			if edge {
				img.SetNRGBA(x, y, fg)
			}
		}
	}
	// fill from the bottom: inner y 6..25 (20 px), level 0..22 mapped
	h := level * 20 / 22
	for y := 25; y > 25-h; y-- {
		for x := 11; x <= 20; x++ {
			img.SetNRGBA(x, y, fg)
		}
	}
	var buf bytes.Buffer
	png.Encode(&buf, img)
	return buf.Bytes()
}

func pngToICO(p []byte) []byte {
	var b bytes.Buffer
	binary.Write(&b, binary.LittleEndian, []uint16{0, 1, 1})
	b.Write([]byte{32, 32, 0, 0})
	binary.Write(&b, binary.LittleEndian, []uint16{1, 32})
	binary.Write(&b, binary.LittleEndian, []uint32{uint32(len(p)), 22})
	b.Write(p)
	return b.Bytes()
}
