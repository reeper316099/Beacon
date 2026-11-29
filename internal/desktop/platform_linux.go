//go:build linux

package desktop

import (
	"errors"
	"os"
	"os/exec"
	"strings"
)

func cursorDIP() (x, y int, ok bool) { return 0, 0, false }

const cursorIsPhysical = false

type clipState struct {
	changed   bool
	text      string
	hasText   bool
	png       []byte
	concealed bool
}

type clipReader struct{}

func newClipReader() *clipReader { return &clipReader{} }

// read can't see changes on its own on Linux (the caller compares text); it reports whether the
// current copy carries the KDE/KeePassXC password-manager hint, using wl-paste or xclip when present.
func (r *clipReader) read(bool) clipState {
	var out []byte
	var err error
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		out, err = exec.Command("wl-paste", "--list-types").Output()
	} else {
		out, err = exec.Command("xclip", "-selection", "clipboard", "-t", "TARGETS", "-o").Output()
	}
	return clipState{changed: true, concealed: err == nil && strings.Contains(strings.ToLower(string(out)), "x-kde-passwordmanagerhint")}
}

func setClipboardPNG([]byte) error { return errors.New("copying images is not supported on Linux yet") }
