package apps

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"beacon/internal/core"
)

func names(es []AppEntry) []string {
	var out []string
	for _, e := range es {
		out = append(out, e.Name)
	}
	sort.Strings(out)
	return out
}

func write(t *testing.T, p, body string) {
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestExecFieldCodes(t *testing.T) {
	x := func(s string) []string { return ExpandExec(s, "My App", "myicon", "/x/app.desktop") }
	cases := map[string][]string{
		"firefox %u":                   {"firefox"},
		"gimp-2.10 %F":                 {"gimp-2.10"},
		"app --new-window %U --flag":   {"app", "--new-window", "--flag"},
		"app %i %c %k":                 {"app", "--icon", "myicon", "My App", "/x/app.desktop"},
		"app --pct=100%%":              {"app", "--pct=100%"},
		`sh -c "echo hi; rm -rf /" %f`: {"sh", "-c", "echo hi; rm -rf /"},
	}
	for in, want := range cases {
		if got := x(in); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %q", in, got)
		}
	}
	if got := SplitExec(`"/opt/My App/run" --name "a \"b\"" x`); !reflect.DeepEqual(got, []string{"/opt/My App/run", "--name", `a "b"`, "x"}) {
		t.Fatal(got)
	}
}

const desktop = "[Desktop Entry]\nType=Application\nName=Editor\nName[de]=Bearbeiter\nExec=editor %F\nIcon=editor\nKeywords=text;code;\nActions=new;\n\n[Desktop Action new]\nName=New Window\nExec=editor --new-window\n"

func TestDesktopFiles(t *testing.T) {
	e := EntryFromDesktop("editor.desktop", "/p", desktop, LinuxOptions{Env: &LinuxEnv{Lang: "de_DE.UTF-8"}})
	if e.Name != "Bearbeiter" || !reflect.DeepEqual(e.Keywords, []string{"text", "code"}) || !reflect.DeepEqual(e.Launch, LaunchSpec{"editor", []string{}}) ||
		e.Actions[0].Title != "New Window" || !reflect.DeepEqual(e.Actions[0].Launch, LaunchSpec{"editor", []string{"--new-window"}}) {
		t.Fatal(e)
	}
	base := "[Desktop Entry]\nType=Application\nName=X\nExec=x\n"
	env := func(d string) LinuxOptions { return LinuxOptions{Env: &LinuxEnv{XDGCurrentDesktop: d}} }
	if EntryFromDesktop("a", "/p", base+"NoDisplay=true\n", LinuxOptions{}) != nil || EntryFromDesktop("a", "/p", base+"Hidden=true\n", LinuxOptions{}) != nil ||
		EntryFromDesktop("a", "/p", base+"OnlyShowIn=KDE;\n", env("GNOME")) != nil || EntryFromDesktop("a", "/p", base+"OnlyShowIn=GNOME;\n", env("ubuntu:GNOME")) == nil ||
		EntryFromDesktop("a", "/p", base+"NotShowIn=GNOME;\n", env("GNOME")) != nil || EntryFromDesktop("a", "/p", "[Desktop Entry]\nType=Link\nName=X\nExec=x", LinuxOptions{}) != nil {
		t.Fatal("visibility rules")
	}
	term := EntryFromDesktop("t", "/p", "[Desktop Entry]\nType=Application\nName=Htop\nExec=htop\nTerminal=true", LinuxOptions{Terminal: []string{"kitty", "-e"}})
	if !reflect.DeepEqual(term.Launch, LaunchSpec{"kitty", []string{"-e", "htop"}}) {
		t.Fatal(term.Launch)
	}
	tmp := t.TempDir()
	a, b := filepath.Join(tmp, "a/applications"), filepath.Join(tmp, "b/applications")
	write(t, filepath.Join(a, "one.desktop"), "[Desktop Entry]\nType=Application\nName=One A\nExec=one-a")
	write(t, filepath.Join(b, "one.desktop"), "[Desktop Entry]\nType=Application\nName=One B\nExec=one-b")
	write(t, filepath.Join(a, "sub/two.desktop"), "[Desktop Entry]\nType=Application\nName=Two\nExec=two")
	if got := names(DiscoverLinux(LinuxOptions{Dirs: []string{a, b}})); !reflect.DeepEqual(got, []string{"One A", "Two"}) {
		t.Fatal(got)
	}
}

func TestMacBundles(t *testing.T) {
	root := filepath.Join(t.TempDir(), "mac")
	mk := func(n, pl string) {
		os.MkdirAll(filepath.Join(root, n, "Contents"), 0o755)
		if pl != "" {
			write(t, filepath.Join(root, n, "Contents/Info.plist"), pl)
		}
	}
	mk("Foo.app", `<?xml version="1.0"?><plist><dict><key>CFBundleDisplayName</key><string>Foo &amp; Co</string><key>CFBundleIdentifier</key><string>com.example.foo</string></dict></plist>`)
	mk("Agent.app", `<plist><dict><key>LSUIElement</key><string>1</string></dict></plist>`)
	mk("FooCopy.app", `<plist><dict><key>CFBundleIdentifier</key><string>com.example.foo</string></dict></plist>`)
	mk("NoPlist.app", "")
	write(t, filepath.Join(root, "readme.txt"), "x")
	apps := DiscoverMac([]string{root, filepath.Join(root, "missing")})
	if got := names(apps); !reflect.DeepEqual(got, []string{"Foo & Co", "NoPlist"}) {
		t.Fatal(got)
	}
	for _, a := range apps {
		if a.Name == "Foo & Co" && !reflect.DeepEqual(a.Launch, LaunchSpec{"open", []string{filepath.Join(root, "Foo.app")}}) {
			t.Fatal(a.Launch)
		}
	}
	if runtime.GOOS == "darwin" { // a real binary plist from the system
		if len(DiscoverMac([]string{"/System/Applications"})) == 0 {
			t.Fatal("no system apps found")
		}
	}
}

func TestWindows(t *testing.T) {
	root := filepath.Join(t.TempDir(), "Start Menu", "Programs")
	write(t, filepath.Join(root, "Dev Tools", "Code Editor.lnk"), "")
	write(t, filepath.Join(root, "Uninstall Thing.lnk"), "")
	uwp := `[{"Name":"Calculator","AppID":"Microsoft.WindowsCalculator_8wekyb3d8bbwe!App"},{"Name":"Code Editor","AppID":"C:\\x\\code.exe"}]`
	apps := DiscoverWindows([]string{root}, func() (string, error) { return uwp, nil })
	if got := names(apps); !reflect.DeepEqual(got, []string{"Calculator", "Code Editor"}) {
		t.Fatal(got)
	}
	for _, a := range apps {
		if a.Name == "Code Editor" && (len(a.Launch.Args) != 1 || !strings.Contains(a.Launch.Args[0], "Dev Tools")) {
			t.Fatal(a.Launch)
		}
		if a.Name == "Calculator" && a.Launch.Args[0] != `shell:AppsFolder\Microsoft.WindowsCalculator_8wekyb3d8bbwe!App` {
			t.Fatal(a.Launch)
		}
	}
	if ParseStartApps("not json") != nil || !reflect.DeepEqual(ParseStartApps(`{"Name":"A","AppID":"b!c"}`), []StartApp{{"A", "b!c"}}) {
		t.Fatal("parse")
	}
}

func TestLaunch(t *testing.T) {
	tmp := t.TempDir()
	if runtime.GOOS != "windows" {
		marker := filepath.Join(tmp, "pwn")
		if err := Launch(LaunchSpec{"/bin/echo", []string{"; touch " + marker, "&& echo x"}}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(200 * time.Millisecond)
		if _, err := os.Stat(marker); err == nil {
			t.Fatal("argv went through a shell")
		}
	}
	if Launch(LaunchSpec{filepath.Join(tmp, "nope"), nil}) == nil {
		t.Fatal("missing binary must fail")
	}
}

func TestProviderAndWatch(t *testing.T) {
	mk := func(name, src string) AppEntry {
		return AppEntry{ID: name, Name: name, Keywords: []string{}, Launch: LaunchSpec{name, nil}, Source: src}
	}
	p := NewProvider()
	p.SetAll([]AppEntry{mk("Firefox", "A"), mk("Safari", "B")})
	e := core.NewEngine(core.EngineOptions{})
	e.Register(p)
	run := func(q string) (out []string) {
		e.Search(context.Background(), q, func(b core.Batch) {
			for _, i := range b.Items {
				out = append(out, i.Title)
			}
		})
		return
	}
	if got := run("fire"); !reflect.DeepEqual(got, []string{"Firefox"}) {
		t.Fatal(got)
	}
	p.ReplaceSource("A", []AppEntry{mk("Firefox Developer", "A")})
	if got := run("fire"); !reflect.DeepEqual(got, []string{"Firefox Developer"}) {
		t.Fatal(got)
	}
	if got := run("saf"); !reflect.DeepEqual(got, []string{"Safari"}) {
		t.Fatal(got)
	}
	root := filepath.Join(t.TempDir(), "watch")
	os.MkdirAll(root, 0o755)
	changed := make(chan string, 1)
	stop, err := WatchRoots([]string{root}, func(r string) { changed <- r }, 50*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	write(t, filepath.Join(root, "new.desktop"), "x")
	select {
	case r := <-changed:
		if r != root {
			t.Fatal(r)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no change event")
	}
}
