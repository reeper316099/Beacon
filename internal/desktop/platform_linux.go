//go:build linux

package desktop

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"time"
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

type clipReader struct {
	started bool
	last    string
}

func newClipReader() *clipReader { return &clipReader{} }

// clipCmd builds a clipboard command: wl-paste on Wayland, xclip on X11. ok is false when the tool
// isn't installed. text prints the clipboard's text; otherwise it lists the copy's types.
func clipCmd(ctx context.Context, text bool) (cmd *exec.Cmd, ok bool) {
	wayland := os.Getenv("WAYLAND_DISPLAY") != ""
	name := "xclip"
	if wayland {
		name = "wl-paste"
	}
	if _, err := exec.LookPath(name); err != nil {
		return nil, false
	}
	switch {
	case wayland && text:
		return exec.CommandContext(ctx, name, "--no-newline"), true
	case wayland:
		return exec.CommandContext(ctx, name, "--list-types"), true
	case text:
		return exec.CommandContext(ctx, name, "-selection", "clipboard", "-o"), true
	default:
		return exec.CommandContext(ctx, name, "-selection", "clipboard", "-t", "TARGETS", "-o"), true
	}
}

// read reads the clipboard text with wl-paste or xclip, and reports a change when it differs from the
// last read. The first read only sets the baseline (whatever was there before Beacon started isn't
// recorded). Only without either tool does the caller fall back to the toolkit (and compare the text
// itself).
// concealed means the copy carries the KDE/KeePassXC password-manager hint.
func (r *clipReader) read(bool) clipState {
	// A clipboard owner that never answers must not stall the watcher.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd, ok := clipCmd(ctx, true)
	if !ok {
		return clipState{changed: true}
	}
	// An error means the clipboard is empty or holds no text (e.g. an image): treat it as "".
	out, err := cmd.Output()
	text := ""
	if err == nil {
		text = string(out)
	}
	first := !r.started
	r.started = true
	if first || text == r.last {
		r.last = text
		return clipState{}
	}
	r.last = text
	concealed := false
	if cmd, ok := clipCmd(ctx, false); ok {
		out, err := cmd.Output()
		concealed = err == nil && strings.Contains(strings.ToLower(string(out)), "x-kde-passwordmanagerhint")
	}
	return clipState{changed: true, text: text, hasText: true, concealed: concealed}
}

func setClipboardPNG([]byte) error { return errors.New("copying images is not supported on Linux yet") }
