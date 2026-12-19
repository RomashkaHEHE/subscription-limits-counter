//go:build windows

package agent

import (
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/jchv/go-webview2/pkg/edge"
	"github.com/jchv/go-webview2/webviewloader"
	"golang.org/x/sys/windows"
)

var (
	user32  = windows.NewLazySystemDLL("user32.dll")
	shcore  = windows.NewLazySystemDLL("shcore.dll")
	ole32   = windows.NewLazySystemDLL("ole32.dll")
	kernel3 = windows.NewLazySystemDLL("kernel32.dll")

	pRegisterClassExW             = user32.NewProc("RegisterClassExW")
	pCreateWindowExW              = user32.NewProc("CreateWindowExW")
	pDefWindowProcW               = user32.NewProc("DefWindowProcW")
	pGetMessageW                  = user32.NewProc("GetMessageW")
	pTranslateMessage             = user32.NewProc("TranslateMessage")
	pDispatchMessageW             = user32.NewProc("DispatchMessageW")
	pPostThreadMessageW           = user32.NewProc("PostThreadMessageW")
	pSetWindowPos                 = user32.NewProc("SetWindowPos")
	pShowWindow                   = user32.NewProc("ShowWindow")
	pDestroyWindow                = user32.NewProc("DestroyWindow")
	pSetForegroundWindow          = user32.NewProc("SetForegroundWindow")
	pGetCursorPos                 = user32.NewProc("GetCursorPos")
	pMonitorFromPoint             = user32.NewProc("MonitorFromPoint")
	pGetMonitorInfoW              = user32.NewProc("GetMonitorInfoW")
	pSetThreadDpiAwarenessContext = user32.NewProc("SetThreadDpiAwarenessContext")
	pGetDpiForMonitor             = shcore.NewProc("GetDpiForMonitor")
	pCoInitializeEx               = ole32.NewProc("CoInitializeEx")
	pGetCurrentThreadId           = kernel3.NewProc("GetCurrentThreadId")
	pGetModuleHandleW             = kernel3.NewProc("GetModuleHandleW")
	pSetTimer                     = user32.NewProc("SetTimer")
	pKillTimer                    = user32.NewProc("KillTimer")
	pGetForegroundWindow          = user32.NewProc("GetForegroundWindow")
	pGetWindowThreadProcessId     = user32.NewProc("GetWindowThreadProcessId")
	pAttachThreadInput            = user32.NewProc("AttachThreadInput")
	pGetAsyncKeyState             = user32.NewProc("GetAsyncKeyState")
	pGetWindowRect                = user32.NewProc("GetWindowRect")
	pLoadCursorW                  = user32.NewProc("LoadCursorW")
	pCreateSolidBrush             = windows.NewLazySystemDLL("gdi32.dll").NewProc("CreateSolidBrush")
)

const (
	wmSize       = 0x0005
	wmActivate   = 0x0006
	wmClose      = 0x0010
	wmTimer      = 0x0113
	wmApp        = 0x8000 + 7
	wsPopup      = 0x80000000
	wsExTopmost  = 0x00000008
	wsExTool     = 0x00000080
	csDropShadow = 0x00020000
	swHide       = 0
	swpShow      = 0x0040
	popupWidth   = 300

	timerWatch   = 1
	timerRelease = 2
)

type wndClassEx struct {
	Size, Style                        uint32
	WndProc                            uintptr
	ClsExtra, WndExtra                 int32
	Instance, Icon, Cursor, Background uintptr
	MenuName, ClassName                *uint16
	IconSm                             uintptr
}

type wmsg struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      struct{ X, Y int32 }
	_       uint32
}

type rect struct{ L, T, R, B int32 }

type monitorInfo struct {
	Size          uint32
	Monitor, Work rect
	Flags         uint32
}

type winPopup struct {
	a   *Agent
	tid uintptr
	cls *uint16
	ins uintptr

	// UI thread only
	hwnd     uintptr
	web      *edge.Chromium
	loading  bool
	showNext bool
	h        int // page height, CSS px
	visible  bool
	hiddenAt time.Time
	hadFocus bool

	mu sync.Mutex
	q  []func()
}

var thePopup *winPopup

// The web view costs a few hundred MB while it exists, so it is created on a
// click and destroyed this long (ms) after the window was closed.
var releaseAfter uintptr = 60 * 1000

// newPopup starts the UI thread of the tray window. It fails when the
// WebView2 runtime is missing; the caller then falls back to a menu.
func newPopup(a *Agent) (trayPopup, error) {
	if _, err := webviewloader.GetInstalledVersion(); err != nil {
		return nil, err
	}
	p := &winPopup{a: a, h: 260}
	thePopup = p
	started := make(chan struct{})
	go p.thread(started)
	<-started
	return p, nil
}

func (p *winPopup) thread(started chan<- struct{}) {
	runtime.LockOSThread()
	pCoInitializeEx.Call(0, 2)
	if pSetThreadDpiAwarenessContext.Find() == nil {
		pSetThreadDpiAwarenessContext.Call(^uintptr(3)) // PER_MONITOR_AWARE_V2 (-4)
	}
	p.tid, _, _ = pGetCurrentThreadId.Call()
	p.ins, _, _ = pGetModuleHandleW.Call(0)
	p.cls, _ = windows.UTF16PtrFromString("slcPopup")
	cur, _, _ := pLoadCursorW.Call(0, 32512)
	bg, _, _ := pCreateSolidBrush.Call(0x0b0a0a)
	wc := wndClassEx{
		Style:      csDropShadow,
		WndProc:    windows.NewCallback(popupProc),
		Instance:   p.ins,
		Cursor:     cur,
		Background: bg,
		ClassName:  p.cls,
	}
	wc.Size = uint32(unsafe.Sizeof(wc))
	pRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	close(started)

	var m wmsg
	for {
		r, _, _ := pGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			return
		}
		if m.Hwnd == 0 && m.Message == wmApp {
			p.runQueue()
			continue
		}
		pTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		pDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
}

func (p *winPopup) runQueue() {
	p.mu.Lock()
	q := p.q
	p.q = nil
	p.mu.Unlock()
	for _, f := range q {
		f()
	}
}

func (p *winPopup) dispatch(f func()) {
	p.mu.Lock()
	p.q = append(p.q, f)
	p.mu.Unlock()
	pPostThreadMessageW.Call(p.tid, wmApp, 0, 0)
}

// create makes the window and the web view; the window is shown once the
// page reports its height.
func (p *winPopup) create() bool {
	title, _ := windows.UTF16PtrFromString("slc")
	p.hwnd, _, _ = pCreateWindowExW.Call(wsExTopmost|wsExTool, uintptr(unsafe.Pointer(p.cls)), uintptr(unsafe.Pointer(title)),
		wsPopup, 0, 0, popupWidth, uintptr(p.h), 0, 0, p.ins, 0)
	if p.hwnd == 0 {
		return false
	}
	web := edge.NewChromium()
	web.DataPath = filepath.Join(DataDir(), "webview")
	web.MessageCallback = p.onMessage
	p.loading = true
	ok := web.Embed(p.hwnd) // pumps messages until ready; queued work waits
	p.loading = false
	if !ok {
		pDestroyWindow.Call(p.hwnd)
		p.hwnd = 0
		return false
	}
	p.web = web
	if c := web.GetController(); c != nil {
		if c2 := c.GetICoreWebView2Controller2(); c2 != nil {
			c2.PutDefaultBackgroundColor(edge.COREWEBVIEW2_COLOR{A: 255, R: 10, G: 10, B: 11})
		}
	}
	if s, err := web.GetSettings(); err == nil {
		s.PutAreDefaultContextMenusEnabled(false)
		s.PutAreDevToolsEnabled(false)
		s.PutIsZoomControlEnabled(false)
		s.PutIsStatusBarEnabled(false)
		s.PutAreBrowserAcceleratorKeysEnabled(false)
		s.PutIsPinchZoomEnabled(false)
	}
	web.Resize()
	web.NavigateToString(popupHTML())
	return true
}

// release destroys the window; the web view's processes exit with it.
func (p *winPopup) release() {
	if p.hwnd == 0 || p.visible {
		return
	}
	pKillTimer.Call(p.hwnd, timerRelease)
	h := p.hwnd
	p.hwnd, p.web, p.showNext = 0, nil, false
	pDestroyWindow.Call(h)
}

func popupProc(hwnd, msg, wp, lp uintptr) uintptr {
	p := thePopup
	if p != nil && hwnd == p.hwnd {
		switch msg {
		case wmActivate:
			if wp&0xFFFF == 0 {
				p.watch()
			}
			return 0
		case wmSize:
			if p.web != nil {
				p.web.Resize()
			}
			return 0
		case wmClose:
			p.hide()
			return 0
		case wmTimer:
			if wp == timerRelease {
				p.release()
			} else {
				p.watch()
			}
			return 0
		}
	}
	r, _, _ := pDefWindowProcW.Call(hwnd, msg, wp, lp)
	return r
}

// onMessage runs on the UI thread.
func (p *winPopup) onMessage(msg string) {
	if p.web == nil && !p.loading {
		return
	}
	switch {
	case msg == "ready":
		p.web.Eval(p.a.popupJS())
	case msg == "hide":
		p.hide()
	case strings.HasPrefix(msg, "h:"):
		h, err := strconv.Atoi(msg[2:])
		if err != nil || h < 40 || h > 2000 {
			return
		}
		p.h = h
		if p.showNext {
			p.showNext = false
			p.show()
		} else if p.visible {
			p.place()
		}
	default:
		if msg == "open" {
			p.hide()
		}
		go p.a.popupAction(msg)
	}
}

func (p *winPopup) show() {
	p.visible = true
	p.place()
	p.web.Show()
	p.web.Resize()
	p.hadFocus = false
	p.focus()
	p.web.Focus()
	pKillTimer.Call(p.hwnd, timerRelease)
	pSetTimer.Call(p.hwnd, timerWatch, 100, 0)
}

func (p *winPopup) hide() {
	p.showNext = false
	if !p.visible {
		return
	}
	p.visible = false
	p.hiddenAt = time.Now()
	pKillTimer.Call(p.hwnd, timerWatch)
	pShowWindow.Call(p.hwnd, swHide)
	p.web.Hide()
	pSetTimer.Call(p.hwnd, timerRelease, releaseAfter, 0)
}

// watch hides the window once it loses focus, or on a click outside of it
// when Windows did not let it take focus in the first place.
func (p *winPopup) watch() {
	if !p.visible {
		return
	}
	fg, _, _ := pGetForegroundWindow.Call()
	if fg == p.hwnd {
		p.hadFocus = true
		return
	}
	if p.hadFocus {
		p.hide()
		return
	}
	l, _, _ := pGetAsyncKeyState.Call(0x01)
	r, _, _ := pGetAsyncKeyState.Call(0x02)
	if (l|r)&0x8000 == 0 {
		return
	}
	var pt struct{ X, Y int32 }
	var wr rect
	pGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	pGetWindowRect.Call(p.hwnd, uintptr(unsafe.Pointer(&wr)))
	if pt.X < wr.L || pt.X >= wr.R || pt.Y < wr.T || pt.Y >= wr.B {
		p.hide()
	}
}

// focus brings the window to the foreground; attaching to the input of the
// current foreground thread lifts the focus-stealing restriction.
func (p *winPopup) focus() {
	fg, _, _ := pGetForegroundWindow.Call()
	ft, _, _ := pGetWindowThreadProcessId.Call(fg, 0)
	if ft != 0 && ft != p.tid {
		pAttachThreadInput.Call(p.tid, ft, 1)
		defer pAttachThreadInput.Call(p.tid, ft, 0)
	}
	pSetForegroundWindow.Call(p.hwnd)
}

// place sizes and positions the window next to the cursor (the tray icon),
// inside the work area of that monitor.
func (p *winPopup) place() {
	var pt struct{ X, Y int32 }
	pGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	mon, _, _ := pMonitorFromPoint.Call(uintptr(uint32(pt.X))|uintptr(uint32(pt.Y))<<32, 2)
	mi := monitorInfo{}
	mi.Size = uint32(unsafe.Sizeof(mi))
	pGetMonitorInfoW.Call(mon, uintptr(unsafe.Pointer(&mi)))
	dpi := uint32(96)
	if pGetDpiForMonitor.Find() == nil {
		var dx, dy uint32
		if r, _, _ := pGetDpiForMonitor.Call(mon, 0, uintptr(unsafe.Pointer(&dx)), uintptr(unsafe.Pointer(&dy))); r == 0 && dx > 0 {
			dpi = dx
		}
	}
	sc := func(v int) int32 { return int32((v*int(dpi) + 48) / 96) }
	w, h := sc(popupWidth), sc(p.h)
	gap := sc(8)
	wa := mi.Work
	x := pt.X - w/2
	y := pt.Y - h - gap
	if pt.Y < wa.T { // taskbar at the top
		y = wa.T + gap
	}
	if pt.X > wa.R { // taskbar on the right
		x = wa.R - w - gap
	}
	if pt.X < wa.L { // taskbar on the left
		x = wa.L + gap
	}
	x = max(wa.L+gap, min(x, wa.R-w-gap))
	y = max(wa.T+gap, min(y, wa.B-h-gap))
	pSetWindowPos.Call(p.hwnd, ^uintptr(0), uintptr(x), uintptr(y), uintptr(w), uintptr(h), swpShow)
}

func (p *winPopup) Toggle() {
	p.dispatch(func() {
		if p.visible {
			p.hide()
			return
		}
		// A click on the tray icon first deactivates (hides) the window;
		// don't reopen it for that same click.
		if time.Since(p.hiddenAt) < 300*time.Millisecond || p.loading || p.showNext {
			return
		}
		if p.web == nil {
			if !p.create() {
				OpenURL(p.a.Dashboard())
				return
			}
			p.showNext = true // when the page reports its height
			return
		}
		p.web.Eval(p.a.popupJS())
		p.show()
	})
}

func (p *winPopup) Update() {
	p.dispatch(func() {
		if p.web != nil {
			p.web.Eval(p.a.popupJS())
		}
	})
}
