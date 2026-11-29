package apps

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"howett.net/plist"
)

// ---------- macOS ----------

func MacAppDirs() []string {
	h, _ := os.UserHomeDir()
	return []string{"/Applications", "/System/Applications", "/System/Applications/Utilities", "/Applications/Utilities",
		"/System/Cryptexes/App/System/Applications", filepath.Join(h, "Applications")}
}

// readInfo reads Contents/Info.plist, XML or binary. Values that aren't strings are dropped (like the
// TypeScript reader, which only looked at <string> values).
func readInfo(app string) map[string]string {
	b, err := os.ReadFile(filepath.Join(app, "Contents", "Info.plist"))
	if err != nil {
		return nil
	}
	var raw map[string]any
	if _, err := plist.Unmarshal(b, &raw); err != nil {
		return nil
	}
	out := map[string]string{}
	for k, v := range raw {
		if s, ok := v.(string); ok {
			out[k] = s
		}
	}
	return out
}

// DiscoverMac scans .app bundles; dirs nil = MacAppDirs().
func DiscoverMac(dirs []string) []AppEntry {
	if dirs == nil {
		dirs = MacAppDirs()
	}
	var out []AppEntry
	seen, bundles := map[string]bool{}, map[string]bool{}
	for _, dir := range dirs {
		ents, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range ents {
			if !strings.HasSuffix(e.Name(), ".app") {
				continue
			}
			p := filepath.Join(dir, e.Name())
			if seen[p] {
				continue
			}
			seen[p] = true
			info := readInfo(p)
			if info["LSUIElement"] == "1" || info["LSBackgroundOnly"] == "1" {
				continue
			}
			// The same app can appear under /Applications and a Cryptex path; keep the first.
			if id := info["CFBundleIdentifier"]; id != "" {
				if bundles[id] {
					continue
				}
				bundles[id] = true
			}
			name := info["CFBundleDisplayName"]
			if name == "" {
				name = info["CFBundleName"]
			}
			if name == "" {
				name = strings.TrimSuffix(e.Name(), ".app")
			}
			out = append(out, AppEntry{ID: p, Name: name, Keywords: []string{}, Launch: LaunchSpec{"open", []string{p}}, IconPath: p, Source: dir,
				Actions: []AppAction{{ID: "reveal", Title: "Reveal in Finder", Launch: LaunchSpec{"open", []string{"-R", p}}}}})
		}
	}
	return out
}

// ---------- Linux ----------

type LinuxEnv struct {
	XDGDataHome, XDGDataDirs, XDGCurrentDesktop, Lang, Home string
}

func LinuxEnvFromOS() LinuxEnv {
	h := os.Getenv("HOME")
	if h == "" {
		h, _ = os.UserHomeDir()
	}
	return LinuxEnv{os.Getenv("XDG_DATA_HOME"), os.Getenv("XDG_DATA_DIRS"), os.Getenv("XDG_CURRENT_DESKTOP"), os.Getenv("LANG"), h}
}

type LinuxOptions struct {
	Env      *LinuxEnv
	Terminal []string // launcher for Terminal=true entries; default xterm -e
	Dirs     []string // override scanned dirs (tests)
}

type section map[string]string

func ParseDesktopFile(text string) map[string]section {
	out := map[string]section{}
	var cur section
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		l := strings.TrimSpace(line)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		if strings.HasPrefix(l, "[") && strings.HasSuffix(l, "]") && len(l) > 2 {
			cur = section{}
			out[l[1:len(l)-1]] = cur
			continue
		}
		if eq := strings.IndexByte(l, '='); cur != nil && eq > 0 {
			cur[strings.TrimSpace(l[:eq])] = strings.TrimSpace(l[eq+1:])
		}
	}
	return out
}

// SplitExec splits an Exec value per the Desktop Entry spec (double quotes, backslash escapes).
func SplitExec(execLine string) []string {
	var out []string
	var cur strings.Builder
	inQ, has := false, false
	rs := []rune(execLine)
	for i := 0; i < len(rs); i++ {
		ch := rs[i]
		switch {
		case inQ:
			if ch == '\\' && i+1 < len(rs) {
				i++
				cur.WriteRune(rs[i])
			} else if ch == '"' {
				inQ = false
			} else {
				cur.WriteRune(ch)
			}
		case ch == '"':
			inQ, has = true, true
		case ch == ' ' || ch == '\t':
			if has || cur.Len() > 0 {
				out = append(out, cur.String())
			}
			cur.Reset()
			has = false
		default:
			cur.WriteRune(ch)
			has = true
		}
	}
	if has || cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

var fieldCodeRe = regexp.MustCompile(`^%[fFuUdDnNvm]$`)

// ExpandExec strips/expands Exec field codes and returns argv.
func ExpandExec(execLine, name, icon, path string) []string {
	out := []string{}
	for _, tok := range SplitExec(execLine) {
		if fieldCodeRe.MatchString(tok) {
			continue
		}
		if tok == "%i" {
			if icon != "" {
				out = append(out, "--icon", icon)
			}
			continue
		}
		var t strings.Builder
		rs := []rune(tok)
		for i := 0; i < len(rs); i++ {
			if rs[i] == '%' && i+1 < len(rs) {
				i++
				switch rs[i] {
				case '%':
					t.WriteRune('%')
				case 'c':
					t.WriteString(name)
				case 'k':
					t.WriteString(path)
				} // other codes embedded in a larger token are dropped
			} else {
				t.WriteRune(rs[i])
			}
		}
		if t.Len() > 0 || tok == `""` {
			out = append(out, t.String())
		}
	}
	return out
}

func localized(sec section, key, lang string) string {
	if lang != "" {
		l := strings.SplitN(lang, ".", 2)[0]
		short := strings.SplitN(l, "_", 2)[0]
		for _, k := range []string{key + "[" + l + "]", key + "[" + short + "]"} {
			if v := sec[k]; v != "" {
				return v
			}
		}
	}
	return sec[key]
}

func list(v string) []string {
	var out []string
	for _, s := range strings.Split(v, ";") {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

func EntryFromDesktop(id, path, text string, o LinuxOptions) *AppEntry {
	env := LinuxEnv{}
	if o.Env != nil {
		env = *o.Env
	}
	secs := ParseDesktopFile(text)
	d := secs["Desktop Entry"]
	if d == nil || d["Type"] != "Application" || d["NoDisplay"] == "true" || d["Hidden"] == "true" {
		return nil
	}
	desktops := list(strings.ReplaceAll(env.XDGCurrentDesktop, ":", ";"))
	if only := list(d["OnlyShowIn"]); len(only) > 0 && !slices.ContainsFunc(only, func(x string) bool { return slices.Contains(desktops, x) }) {
		return nil
	}
	if slices.ContainsFunc(list(d["NotShowIn"]), func(x string) bool { return slices.Contains(desktops, x) }) {
		return nil
	}
	name := localized(d, "Name", env.Lang)
	if name == "" || d["Exec"] == "" {
		return nil
	}
	term := o.Terminal
	if term == nil {
		term = []string{"xterm", "-e"}
	}
	build := func(execLine string) *LaunchSpec {
		argv := ExpandExec(execLine, name, d["Icon"], path)
		if len(argv) == 0 {
			return nil
		}
		if d["Terminal"] == "true" {
			argv = append(slices.Clone(term), argv...)
		}
		return &LaunchSpec{File: argv[0], Args: argv[1:]}
	}
	l := build(d["Exec"])
	if l == nil {
		return nil
	}
	actions := []AppAction{}
	for _, aid := range list(d["Actions"]) {
		a := secs["Desktop Action "+aid]
		if a == nil {
			continue
		}
		an := localized(a, "Name", env.Lang)
		if an == "" || a["Exec"] == "" {
			continue
		}
		if al := build(a["Exec"]); al != nil {
			actions = append(actions, AppAction{ID: aid, Title: an, Launch: *al})
		}
	}
	kw := append(list(localized(d, "Keywords", env.Lang)), list(d["GenericName"])...)
	if kw == nil {
		kw = []string{}
	}
	return &AppEntry{ID: id, Name: name, Keywords: kw, Launch: *l, Source: path, Actions: actions, IconPath: d["Icon"]}
}

func LinuxAppDirs(env LinuxEnv) []string {
	home := env.Home
	dataHome := env.XDGDataHome
	if dataHome == "" {
		dataHome = filepath.Join(home, ".local/share")
	}
	dd := env.XDGDataDirs
	if dd == "" {
		dd = "/usr/local/share:/usr/share"
	}
	out := []string{filepath.Join(dataHome, "applications")}
	for _, d := range strings.Split(dd, ":") {
		if d != "" {
			out = append(out, filepath.Join(d, "applications"))
		}
	}
	return append(out, filepath.Join(home, ".local/share/flatpak/exports/share/applications"),
		"/var/lib/flatpak/exports/share/applications", "/var/lib/snapd/desktop/applications")
}

func walk(dir, suffix string, skip func(string) bool) []string {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		p := filepath.Join(dir, e.Name())
		if e.IsDir() {
			out = append(out, walk(p, suffix, skip)...)
		} else if strings.HasSuffix(strings.ToLower(e.Name()), suffix) && (skip == nil || !skip(e.Name())) {
			out = append(out, p)
		}
	}
	return out
}

// DiscoverLinux scans dirs in priority order; the first file with a given desktop-file id wins.
func DiscoverLinux(o LinuxOptions) []AppEntry {
	if o.Env == nil {
		e := LinuxEnvFromOS()
		o.Env = &e
	}
	dirs := o.Dirs
	if dirs == nil {
		dirs = LinuxAppDirs(*o.Env)
	}
	seen := map[string]bool{}
	var out []AppEntry
	for _, dir := range dirs {
		files := walk(dir, ".desktop", nil)
		sort.Strings(files)
		for _, f := range files {
			rel, _ := filepath.Rel(dir, f)
			id := strings.ReplaceAll(filepath.ToSlash(rel), "/", "-")
			if seen[id] {
				continue
			}
			seen[id] = true
			text, err := os.ReadFile(f)
			if err != nil {
				continue
			}
			if e := EntryFromDesktop(id, f, string(text), o); e != nil {
				out = append(out, *e)
			}
		}
	}
	return out
}

var iconExt = []string{".png", ".svg", ".xpm"}

// ResolveLinuxIcon maps an icon name to a file via hicolor/pixmaps; "" means use a letter icon.
func ResolveLinuxIcon(icon string, dataDirs []string) string {
	if filepath.IsAbs(icon) {
		return icon
	}
	for _, base := range dataDirs {
		for _, size := range []string{"256x256", "128x128", "64x64", "48x48", "32x32", "scalable"} {
			for _, ext := range iconExt {
				if p := filepath.Join(base, "icons/hicolor", size, "apps", icon+ext); fileExists(p) {
					return p
				}
			}
		}
		for _, ext := range iconExt {
			if p := filepath.Join(base, "pixmaps", icon+ext); fileExists(p) {
				return p
			}
		}
	}
	return ""
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

// ---------- Windows ----------

func WinStartMenuDirs(getenv func(string) string) []string {
	var out []string
	if p := getenv("ProgramData"); p != "" {
		out = append(out, filepath.Join(p, "Microsoft", "Windows", "Start Menu", "Programs"))
	}
	if p := getenv("APPDATA"); p != "" {
		out = append(out, filepath.Join(p, "Microsoft", "Windows", "Start Menu", "Programs"))
	}
	return out
}

type StartApp struct{ Name, AppID string }

// ParseStartApps parses `Get-StartApps | ConvertTo-Json` output (object or array).
func ParseStartApps(text string) []StartApp {
	var v any
	if json.Unmarshal([]byte(strings.TrimPrefix(text, "\uFEFF")), &v) != nil {
		return nil
	}
	arr, ok := v.([]any)
	if !ok {
		arr = []any{v}
	}
	var out []StartApp
	for _, x := range arr {
		m, _ := x.(map[string]any)
		n, ok1 := m["Name"].(string)
		id, ok2 := m["AppID"].(string)
		if ok1 && ok2 {
			out = append(out, StartApp{n, id})
		}
	}
	return out
}

func realStartApps() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", "Get-StartApps | ConvertTo-Json -Compress")
	hideWindow(cmd)
	var out bytes.Buffer
	cmd.Stdout = &out
	err := cmd.Run()
	return out.String(), err
}

var uninstallRe = regexp.MustCompile(`(?i)uninstall`)

// DiscoverWindows lists Start Menu shortcuts plus packaged (UWP) apps from Get-StartApps.
// dirs nil = WinStartMenuDirs; startApps nil = skip packaged apps.
func DiscoverWindows(dirs []string, startApps func() (string, error)) []AppEntry {
	if dirs == nil {
		dirs = WinStartMenuDirs(os.Getenv)
	}
	var out []AppEntry
	names := map[string]bool{}
	for _, dir := range dirs {
		lnks := walk(dir, ".lnk", uninstallRe.MatchString)
		sort.Strings(lnks)
		for _, l := range lnks {
			b := filepath.Base(l)
			name := b[:len(b)-len(filepath.Ext(b))]
			names[strings.ToLower(name)] = true
			out = append(out, AppEntry{ID: l, Name: name, Keywords: []string{}, Launch: LaunchSpec{"explorer.exe", []string{l}}, IconPath: l, Source: dir, Actions: []AppAction{}})
		}
	}
	if startApps != nil {
		if text, err := startApps(); err == nil {
			for _, a := range ParseStartApps(text) {
				// Packaged apps have AppIDs like "Publisher.App_xxx!App"; classic entries are covered by .lnk files.
				if !strings.Contains(a.AppID, "!") || names[strings.ToLower(a.Name)] {
					continue
				}
				out = append(out, AppEntry{ID: "uwp:" + a.AppID, Name: a.Name, Keywords: []string{},
					Launch: LaunchSpec{"explorer.exe", []string{`shell:AppsFolder\` + a.AppID}}, Source: "uwp", Actions: []AppAction{}})
			}
		}
	}
	return out
}
