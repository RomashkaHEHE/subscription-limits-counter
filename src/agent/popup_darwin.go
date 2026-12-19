//go:build darwin && cgo

package agent

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework Cocoa -framework WebKit
#include <stdlib.h>
void slcPopupCreate(char *html);
void slcPopupToggle(void);
void slcPopupState(char *js);
*/
import "C"

type macPopup struct{ a *Agent }

var macAgent *Agent

func newPopup(a *Agent) (trayPopup, error) {
	macAgent = a
	C.slcPopupCreate(C.CString(popupHTML())) // the callee frees the strings
	p := &macPopup{a}
	p.Update()
	return p, nil
}

func (p *macPopup) Toggle() {
	p.Update()
	C.slcPopupToggle()
}

func (p *macPopup) Update() { C.slcPopupState(C.CString(p.a.popupJS())) }

//export slcPopupMessage
func slcPopupMessage(msg *C.char) {
	s := C.GoString(msg)
	go macAgent.popupAction(s)
}
