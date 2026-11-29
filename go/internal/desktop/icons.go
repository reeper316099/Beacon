package desktop

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"howett.net/plist"

	"beacon/internal/apps"
)

var pngMagic = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}

// icnsPNG picks a PNG image of about 128 px from an .icns file (modern icns files store PNGs).
func icnsPNG(b []byte) []byte {
	if len(b) < 8 || string(b[:4]) != "icns" {
		return nil
	}
	pref := map[string]int{"ic07": 1, "ic12": 2, "ic13": 3, "ic08": 4, "ic14": 5, "ic09": 6, "ic10": 7, "ic11": 8, "icp6": 9}
	best, bestRank := []byte(nil), 1<<30
	for off := 8; off+8 <= len(b); {
		typ := string(b[off : off+4])
		n := int(binary.BigEndian.Uint32(b[off+4 : off+8]))
		if n < 8 || off+n > len(b) {
			break
		}
		data := b[off+8 : off+n]
		if r, ok := pref[typ]; ok && r < bestRank && bytes.HasPrefix(data, pngMagic) {
			best, bestRank = data, r
		}
		off += n
	}
	return best
}

func macAppIcon(app string) []byte {
	raw, err := os.ReadFile(filepath.Join(app, "Contents", "Info.plist"))
	if err != nil {
		return nil
	}
	var info map[string]any
	if _, err := plist.Unmarshal(raw, &info); err != nil {
		return nil
	}
	name, _ := info["CFBundleIconFile"].(string)
	if name == "" {
		name, _ = info["CFBundleIconName"].(string)
	}
	if name == "" {
		return nil
	}
	if filepath.Ext(name) == "" {
		name += ".icns"
	}
	b, err := os.ReadFile(filepath.Join(app, "Contents", "Resources", filepath.Base(name)))
	if err != nil {
		return nil
	}
	return icnsPNG(b)
}

func linuxIcon(name string) (string, []byte) {
	dirs := []string{filepath.Join(os.Getenv("HOME"), ".local", "share")}
	dd := os.Getenv("XDG_DATA_DIRS")
	if dd == "" {
		dd = "/usr/local/share:/usr/share"
	}
	dirs = append(dirs, strings.Split(dd, ":")...)
	p := apps.ResolveLinuxIcon(name, dirs)
	if p == "" {
		return "", nil
	}
	b, err := os.ReadFile(p)
	if err != nil || len(b) > 2<<20 {
		return "", nil
	}
	if strings.HasSuffix(p, ".svg") {
		return "image/svg+xml", b
	}
	if bytes.HasPrefix(b, pngMagic) {
		return "image/png", b
	}
	return "", nil
}

var (
	iconMu    sync.Mutex
	iconCache = map[string]string{}
)

// AppIcon returns a data: URL for an app's icon, or "" (the UI then shows a letter icon).
func AppIcon(path string) string {
	if path == "" || len(path) > 4096 {
		return ""
	}
	iconMu.Lock()
	if v, ok := iconCache[path]; ok {
		iconMu.Unlock()
		return v
	}
	iconMu.Unlock()
	url := ""
	switch {
	case runtime.GOOS == "darwin" && strings.HasSuffix(path, ".app"):
		if png := macAppIcon(path); png != nil {
			url = "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
		}
	case runtime.GOOS == "linux":
		if mime, b := linuxIcon(path); b != nil {
			url = "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(b)
		}
	}
	iconMu.Lock()
	iconCache[path] = url
	iconMu.Unlock()
	return url
}
