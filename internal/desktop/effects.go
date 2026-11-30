package desktop

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/services/notifications"

	"beacon/internal/providers"
)

var deepLinkSchemes = []string{"lorekeeper", "cipherkeep", "worldloom", "classpad"}

// effects performs the side effects providers ask for. Only a fixed set of capabilities; URLs are
// scheme-checked.
type effects struct {
	s *shell
}

func (f effects) e2e(kind string, payload any) bool {
	if !f.s.e2e {
		return false
	}
	b, _ := json.Marshal(map[string]any{"kind": kind, "payload": payload})
	f.s.appendLine(filepath.Join(f.s.o.DataDir, "runtime", "e2e-actions.jsonl"), b)
	return true
}

func (f effects) Copy(text string) error {
	if len(text) >= 1_000_000 {
		return errors.New("too large to copy")
	}
	if !f.s.app.Clipboard.SetText(text) {
		return errors.New("could not write the clipboard")
	}
	return nil
}

func (f effects) ReadClipboard() (string, error) {
	t, _ := f.s.app.Clipboard.Text()
	return t, nil
}

func (f effects) OpenURL(raw string) error {
	if f.e2e("openUrl", raw) {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return errors.New("only http(s) URLs")
	}
	return f.s.app.Browser.OpenURL(u.String())
}

// OpenDeepLink opens the user's own apps (lorekeeper://, ...); never arbitrary URLs.
func (f effects) OpenDeepLink(raw string) error {
	if f.e2e("openDeepLink", raw) {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || !slices.Contains(deepLinkSchemes, u.Scheme) {
		return errors.New("not one of your apps' links")
	}
	return osOpen(u.String())
}

func (f effects) OpenPath(p string) error {
	if f.e2e("openPath", p) {
		return nil
	}
	if !filepath.IsAbs(p) {
		return errors.New("not an absolute path")
	}
	return osOpen(p)
}

func (f effects) Reveal(p string) error {
	if f.e2e("reveal", p) {
		return nil
	}
	if !filepath.IsAbs(p) {
		return errors.New("not an absolute path")
	}
	var r providers.Run
	switch runtime.GOOS {
	case "darwin":
		r = providers.Run{File: "open", Args: []string{"-R", p}}
	case "windows":
		r = providers.Run{File: "explorer.exe", Args: []string{"/select," + p}}
	default:
		r = providers.Run{File: "xdg-open", Args: []string{filepath.Dir(p)}}
	}
	return providers.SpawnArgv(r, false)
}

// osOpen opens a path or URL with the default application (argv, never a shell).
func osOpen(target string) error {
	var r providers.Run
	switch runtime.GOOS {
	case "darwin":
		r = providers.Run{File: "open", Args: []string{target}}
	case "windows":
		r = providers.Run{File: "rundll32.exe", Args: []string{"url.dll,FileProtocolHandler", target}}
	default:
		r = providers.Run{File: "xdg-open", Args: []string{target}}
	}
	return providers.SpawnArgv(r, false)
}

func (f effects) Notify(title, body string) error { f.s.notify(title, body); return nil }

var imageHashRe = regexp.MustCompile(`^[0-9a-f]{16}$`)

func (f effects) CopyImage(hash string) error {
	if !imageHashRe.MatchString(hash) {
		return errors.New("bad image id")
	}
	b, err := os.ReadFile(filepath.Join(f.s.imagesDir(), hash+".png"))
	if err != nil {
		return err
	}
	return setClipboardPNG(b)
}

func (f effects) BindHotkey(accel, providerID, itemID, title string) error {
	err := f.s.hotkeys.bind(accel, providerID, itemID, title)
	if err != nil {
		f.s.notify("Hotkey not set", err.Error())
	} else {
		f.s.notify("Hotkey set", accel+" → "+title)
	}
	return nil
}

// ---------- notifications ----------

var notifyOnce sync.Once

func (s *shell) notify(title, body string) {
	if s.e2e {
		b, _ := json.Marshal(map[string]any{"kind": "notify", "payload": map[string]string{"title": title, "body": body}})
		s.appendLine(filepath.Join(s.o.DataDir, "runtime", "e2e-actions.jsonl"), b)
		return
	}
	if s.notifier != nil {
		notifyOnce.Do(func() { s.notifier.RequestNotificationAuthorization() })
		err := s.notifier.SendNotification(notifications.NotificationOptions{ID: time.Now().Format("150405.000000"), Title: title, Body: body})
		if err == nil {
			return
		}
	}
	// Unbundled builds (development) can't use the notification centre: fall back to the OS tool. The
	// text is passed as arguments, never as script.
	switch runtime.GOOS {
	case "darwin":
		exec.Command("osascript", "-e", "on run argv", "-e", "display notification (item 2 of argv) with title (item 1 of argv)", "-e", "end run", title, body).Start()
	case "linux":
		exec.Command("notify-send", "--", title, body).Start()
	}
}

// ---------- clipboard history ----------

const maxImageBytes = 5 << 20

func (s *shell) imagesDir() string { return filepath.Join(s.o.DataDir, "data", "clipboard", "images") }

// watchClipboard polls the system clipboard (there is no change event). Nothing leaves this machine.
func (s *shell) watchClipboard() {
	// Each platform's reader ignores whatever was on the clipboard before Beacon started. The toolkit's
	// clipboard is only a fallback (Windows, or Linux without wl-paste/xclip): on GTK 4 it can't be read
	// from this goroutine reliably.
	r := newClipReader()
	lastText, lastImage := "", ""
	// In end-to-end runs only, say what the watcher sees (sizes and states, never the text).
	debug := func(string, ...any) {}
	if os.Getenv("BEACON_E2E") == "1" {
		debug = func(f string, a ...any) { fmt.Fprintf(os.Stderr, "clipboard watcher: "+f+"\n", a...) }
	}
	debug("started")
	t := time.NewTicker(600 * time.Millisecond)
	go func() {
		defer t.Stop()
		for range t.C {
			if s.settingsData().ClipboardPaused {
				continue
			}
			st := r.read(true)
			if !st.changed {
				continue
			}
			debug("change: hasText=%v len=%d concealed=%v png=%d", st.hasText, len(st.text), st.concealed, len(st.png))
			text := st.text
			if !st.hasText && runtime.GOOS != "darwin" {
				text, _ = s.app.Clipboard.Text()
			}
			if text != "" {
				if text != lastText {
					lastText = text
					e := s.be.Clip.AddText(text, st.concealed)
					debug("recorded=%v", e != nil)
					if e != nil {
						s.be.Engine.Invalidate() // an open `cb ` query shows the new copy
					}
				}
				continue
			}
			lastText = ""
			if len(st.png) == 0 || len(st.png) > maxImageBytes {
				continue
			}
			sum := sha256.Sum256(st.png)
			h := hex.EncodeToString(sum[:])[:16]
			if h == lastImage {
				continue
			}
			lastImage = h
			if !st.concealed {
				os.MkdirAll(s.imagesDir(), 0o700)
				os.WriteFile(filepath.Join(s.imagesDir(), h+".png"), st.png, 0o600)
			}
			if s.be.Clip.AddImage(h, len(st.png), st.concealed) != nil {
				s.be.Engine.Invalidate()
			}
		}
	}()
}

func (s *shell) deleteImages(hashes []string) {
	for _, h := range hashes {
		if imageHashRe.MatchString(h) {
			os.Remove(filepath.Join(s.imagesDir(), h+".png"))
		}
	}
}

// ---------- per-item global hotkeys (config/hotkeys.json) ----------

type hotkeyTarget struct {
	ProviderID string `json:"providerId"`
	ItemID     string `json:"itemId"`
	Title      string `json:"title"`
}

type itemHotkeys struct {
	s    *shell
	file string
	mu   sync.Mutex
	data map[string]hotkeyTarget
}

var accelRe = regexp.MustCompile(`^[A-Za-z0-9+]+$`)

func (h *itemHotkeys) load() {
	h.data = map[string]hotkeyTarget{}
	if b, err := os.ReadFile(h.file); err == nil {
		json.Unmarshal(b, &h.data)
	}
	for accel, t := range h.data {
		t := t
		h.s.app.GlobalShortcut.Register(accel, func() { h.s.be.ActivateDirect(t.ProviderID, t.ItemID) })
	}
}

func (h *itemHotkeys) bind(accel, providerID, itemID, title string) error {
	a := strings.TrimSpace(accel)
	if !accelRe.MatchString(a) || !strings.Contains(a, "+") {
		return errors.New("“" + accel + "” is not a valid shortcut (example: Ctrl+Alt+F)")
	}
	if strings.EqualFold(a, h.s.settingsData().Hotkey) {
		return errors.New(a + " is already Beacon's own shortcut")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, mine := h.data[a]; h.s.app.GlobalShortcut.IsRegistered(a) && !mine {
		return errors.New(a + " is already in use")
	}
	h.s.app.GlobalShortcut.Unregister(a)
	if err := h.s.app.GlobalShortcut.Register(a, func() { h.s.be.ActivateDirect(providerID, itemID) }); err != nil {
		return errors.New(a + " couldn't be registered (another app may own it)")
	}
	h.data[a] = hotkeyTarget{providerID, itemID, title}
	b, _ := json.MarshalIndent(h.data, "", "  ")
	os.MkdirAll(filepath.Dir(h.file), 0o755)
	return os.WriteFile(h.file, b, 0o644)
}

// ---------- tray icon ----------

// trayIcon is a generated ring icon (no bundled trademark art): black + alpha, so macOS can template it.
func trayIcon(size int) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	c := float64(size-1) / 2
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			d := math.Hypot(float64(x)-c, float64(y)-c)
			ring := math.Max(0, math.Min(1, 1-math.Abs(d-float64(size)*0.32)/(float64(size)*0.1)))
			dot := math.Max(0, math.Min(1, float64(size)*0.1+0.5-d))
			img.SetNRGBA(x, y, color.NRGBA{A: uint8(math.Round(255 * math.Max(ring, dot)))})
		}
	}
	var buf bytes.Buffer
	png.Encode(&buf, img)
	return buf.Bytes()
}
