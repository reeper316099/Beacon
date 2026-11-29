//go:build windows

package desktop

import (
	"errors"
	"syscall"
	"unsafe"
)

var (
	user32                 = syscall.NewLazyDLL("user32.dll")
	procGetCursorPos       = user32.NewProc("GetCursorPos")
	procGetClipboardSeq    = user32.NewProc("GetClipboardSequenceNumber")
	procRegisterClipFormat = user32.NewProc("RegisterClipboardFormatW")
	procIsClipFormatAvail  = user32.NewProc("IsClipboardFormatAvailable")
	excludeFormat, histFmt uintptr
)

func init() {
	name, _ := syscall.UTF16PtrFromString("ExcludeClipboardContentFromMonitorProcessing")
	excludeFormat, _, _ = procRegisterClipFormat.Call(uintptr(unsafe.Pointer(name)))
	h, _ := syscall.UTF16PtrFromString("CanIncludeInClipboardHistory")
	histFmt, _, _ = procRegisterClipFormat.Call(uintptr(unsafe.Pointer(h)))
}

// cursorDIP returns the mouse position; on Windows it is in physical pixels (the caller converts).
func cursorDIP() (x, y int, ok bool) {
	var p struct{ X, Y int32 }
	r, _, _ := procGetCursorPos.Call(uintptr(unsafe.Pointer(&p)))
	return int(p.X), int(p.Y), r != 0
}

const cursorIsPhysical = true

type clipState struct {
	changed   bool
	text      string
	hasText   bool
	png       []byte
	concealed bool
}

type clipReader struct{ last uintptr }

func newClipReader() *clipReader {
	n, _, _ := procGetClipboardSeq.Call()
	return &clipReader{last: n}
}

// read reports whether the clipboard changed and whether the copy is marked as secret (password
// managers set ExcludeClipboardContentFromMonitorProcessing). The text itself is read by the caller.
func (r *clipReader) read(bool) clipState {
	n, _, _ := procGetClipboardSeq.Call()
	if n == r.last {
		return clipState{}
	}
	r.last = n
	concealed := false
	if excludeFormat != 0 {
		if a, _, _ := procIsClipFormatAvail.Call(excludeFormat); a != 0 {
			concealed = true
		}
	}
	return clipState{changed: true, concealed: concealed}
}

func setClipboardPNG([]byte) error {
	return errors.New("copying images is not supported on Windows yet")
}
