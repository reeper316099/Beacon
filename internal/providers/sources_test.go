package providers

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ncruces/go-sqlite3"

	"beacon/internal/core"
	"beacon/internal/jsonstore"
)

func writeTree(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for rel, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func fixture(t *testing.T) string {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{
		"home/Documents/report final.pdf":             "x",
		"home/Documents/notes.md":                     "# Title\nhello preview",
		"home/Projects/app/src/index.ts":              "x",
		"home/Projects/app/node_modules/dep/index.js": "x",
		"home/Projects/app/.git/config":               "x",
		"home/Projects/app/dist/out.js":               "x",
		"home/Projects/app/.gitignore":                "dist\n*.log\n# c\n",
		"home/Projects/app/debug.log":                 "x",
		"home/Library/Caches/junk.bin":                "x",
	})
	return dir
}

func rel(dir string, es []FileEntry) []string {
	var out []string
	for _, e := range es {
		out = append(out, filepath.ToSlash(strings.TrimPrefix(e.Path, dir+string(filepath.Separator))))
	}
	slices.Sort(out)
	return out
}

func TestCrawl(t *testing.T) {
	dir := fixture(t)
	base := CrawlOptions{Roots: []string{filepath.Join(dir, "home")}, Ignore: MakeIgnore(nil, nil), MaxFiles: 1000}
	got := rel(dir, Crawl(context.Background(), base))
	if !slices.Contains(got, "home/Documents/report final.pdf") || !slices.Contains(got, "home/Projects/app/src/index.ts") {
		t.Fatal(got)
	}
	for _, p := range got {
		if regexp.MustCompile(`node_modules|\.git|Library|junk`).MatchString(p) {
			t.Fatal("not skipped:", p)
		}
	}
	g := base
	g.Gitignore = true
	for _, p := range rel(dir, Crawl(context.Background(), g)) {
		if strings.HasSuffix(p, "debug.log") || strings.Contains(p, "/dist") {
			t.Fatal("gitignore:", p)
		}
	}
	if !slices.ContainsFunc(got, func(p string) bool { return strings.HasSuffix(p, "debug.log") }) {
		t.Fatal("debug.log without gitignore")
	}
	if len(ParseGitignore("/build\n*.tmp\n!keep\n").Globs) != 1 {
		t.Fatal("gitignore parse")
	}
	c := base
	c.MaxFiles = 3
	if n := len(Crawl(context.Background(), c)); n != 3 {
		t.Fatal("cap", n)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if n := len(Crawl(ctx, base)); n != 0 {
		t.Fatal("cancel", n)
	}
	var seen []int
	p := base
	p.OnProgress = func(n int) { seen = append(seen, n) }
	Crawl(context.Background(), p)
	if len(seen) == 0 {
		t.Fatal("progress")
	}
}

func search(e *core.SearchEngine, q string) (out []core.ResultItem) {
	var mu sync.Mutex
	e.Search(context.Background(), q, func(b core.Batch) { mu.Lock(); out = append(out, b.Items...); mu.Unlock() })
	return
}

func TestFilesProvider(t *testing.T) {
	dir := fixture(t)
	idx := &FileIndex{}
	idx.Rebuild(CrawlOptions{Roots: []string{filepath.Join(dir, "home")}, Ignore: MakeIgnore(nil, nil), MaxFiles: 1000})
	cfg := FilesConfig{Source: "builtin", MaxFiles: 1000}
	e := core.NewEngine(core.EngineOptions{})
	e.Register(NewFiles(idx, func() FilesConfig { return cfg }, nil, nil))
	if r := search(e, "report"); len(r) == 0 || r[0].Title != "report final.pdf" {
		t.Fatal(r)
	}
	var titles []string
	for _, i := range search(e, "index ext:ts") {
		titles = append(titles, i.Title)
	}
	if !reflect.DeepEqual(titles, []string{"index.ts"}) {
		t.Fatal(titles)
	}
	for _, i := range search(e, "app type:folder in:Projects") {
		if i.Kind != "folder" {
			t.Fatal(i)
		}
	}
	n := search(e, "notes")[0]
	if n.Preview == nil || !strings.Contains(n.Preview.Value, "hello preview") || n.Primary.Kind != "open" {
		t.Fatal(n)
	}
	var ids []string
	for _, a := range n.Actions {
		ids = append(ids, a.ID)
	}
	if !reflect.DeepEqual(ids, []string{"reveal", "copy", "terminal"}) {
		t.Fatal(ids)
	}
	idx.Add("/x/new-file.txt", false)
	if len(idx.Search("new-file", 5, 0)) != 1 {
		t.Fatal("add")
	}
	idx.Remove("/x/new-file.txt")
	if len(idx.Search("new-file", 5, 0)) != 0 {
		t.Fatal("remove")
	}
	f := filepath.Join(dir, "cache", "index.txt")
	idx.Save(f)
	idx2 := &FileIndex{}
	if !idx2.Load(f) || idx2.Len() != idx.Len() {
		t.Fatal("round trip")
	}
	if (&FileIndex{}).Load(filepath.Join(dir, "nope")) {
		t.Fatal("load missing")
	}
	es := []FileHit{{Path: "/a/b.PDF"}, {Path: "/a/docs", IsDir: true}}
	if len(ApplyFilters(es, map[string]string{"ext": "pdf"})) != 1 || len(ApplyFilters(es, map[string]string{"type": "folder"})) != 1 {
		t.Fatal("filters")
	}
	if !strings.Contains(TextPreview(filepath.Join(dir, "home/Documents/notes.md"), 2048), "Title") ||
		TextPreview(filepath.Join(dir, "home/Documents/report final.pdf"), 2048) != "" {
		t.Fatal("preview")
	}
}

type staticSource struct{ paths []string }

func (s staticSource) ID() string                                            { return "spotlight" }
func (s staticSource) Available() bool                                       { return true }
func (s staticSource) Search(context.Context, string, int) ([]string, error) { return s.paths, nil }

func TestExternalSources(t *testing.T) {
	var calls [][]string
	ex := func(_ context.Context, f string, a ...string) (string, error) {
		calls = append(calls, append([]string{f}, a...))
		return "/a/one\n/a/two\n", nil
	}
	nasty := "x\"; rm -rf / && $(id) `y`"
	if r, _ := MdfindSource(ex).Search(context.Background(), nasty, 10); !reflect.DeepEqual(r, []string{"/a/one", "/a/two"}) {
		t.Fatal(r)
	}
	LocateSource(ex).Search(context.Background(), nasty, 10)
	EverythingSource(ex).Search(context.Background(), nasty, 10)
	if !reflect.DeepEqual(calls[0], []string{"mdfind", "-name", nasty}) ||
		!reflect.DeepEqual(calls[1][1:], []string{"-i", "-b", "-l", "10", "--", nasty}) ||
		!reflect.DeepEqual(calls[2][1:], []string{"-n", "10", nasty}) {
		t.Fatal(calls)
	}
	dir := fixture(t)
	src := staticSource{[]string{filepath.Join(dir, "home/Documents/notes.md"), filepath.Join(dir, "home/Documents/report final.pdf")}}
	e := core.NewEngine(core.EngineOptions{})
	e.Register(NewFiles(&FileIndex{}, func() FilesConfig { return FilesConfig{Source: "spotlight", MaxFiles: 1} },
		map[string]FileSource{"spotlight": src}, nil))
	r := search(e, "f anything ext:pdf")
	if len(r) != 1 || r[0].Title != "report final.pdf" {
		t.Fatal(r)
	}
}

func TestSsh(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{
		"ssh/config":            "Include conf.d/*.conf\nHost *\n  User nobody\nHost prod web1\n  HostName 10.0.0.5\n  User deploy\n  Port 2222\n  IdentityFile ~/.ssh/id_ed25519\nHost bad;alias \"quoted host\"\nHost !neg dev-*\nHost lab\n  HostName=lab.local\n",
		"ssh/conf.d/extra.conf": "Host extra\n  HostName extra.example\n",
		"ssh/known_hosts":       "github.com,140.82.1.1 ssh-ed25519 AAAA\n|1|hashed|hash ssh-rsa AAAA\n[example.org]:2222 ssh-rsa AAAA\n",
	})
	hosts := ParseSshConfig(filepath.Join(dir, "ssh/config"))
	var aliases []string
	for _, h := range hosts {
		aliases = append(aliases, h.Alias)
	}
	slices.Sort(aliases)
	if !reflect.DeepEqual(aliases, []string{"lab", "prod", "web1"}) {
		t.Fatal(aliases)
	}
	for _, h := range hosts {
		if h.Alias == "prod" && (h.HostName != "10.0.0.5" || h.User != "deploy" || h.Port != "2222") {
			t.Fatal(h)
		}
		if h.Alias == "lab" && h.HostName != "lab.local" {
			t.Fatal(h)
		}
	}
	if k := ParseKnownHosts(filepath.Join(dir, "ssh/known_hosts")); !reflect.DeepEqual(k, []string{"github.com", "140.82.1.1", "example.org"}) {
		t.Fatal(k)
	}
	writeTree(t, dir, map[string]string{"ssh/abs": "Include " + filepath.Join(dir, "ssh/conf.d/*.conf") + "\nHost a\n"})
	aliases = nil
	for _, h := range ParseSshConfig(filepath.Join(dir, "ssh/abs")) {
		aliases = append(aliases, h.Alias)
	}
	slices.Sort(aliases)
	if !reflect.DeepEqual(aliases, []string{"a", "extra"}) {
		t.Fatal(aliases)
	}
	if r, _ := TerminalRun("windows", []string{"ssh", "prod"}, TerminalConfig{}); !reflect.DeepEqual(r, Run{File: "wt.exe", Args: []string{"ssh", "prod"}}) {
		t.Fatal(r)
	}
	if r, _ := TerminalRun("linux", []string{"ssh", "prod"}, TerminalConfig{Command: []string{"kitty"}}); !reflect.DeepEqual(r, Run{File: "kitty", Args: []string{"ssh", "prod"}}) {
		t.Fatal(r)
	}
	if r, _ := TerminalRun("darwin", []string{"ssh", "prod"}, TerminalConfig{}); r.File != "osascript" {
		t.Fatal(r)
	}
	for _, bad := range []string{"a b", `x";do shell script "id`, "$(id)", "a;b"} {
		if _, err := TerminalRun("darwin", []string{"ssh", bad}, TerminalConfig{}); err == nil {
			t.Fatal("accepted", bad)
		}
	}
	if r := TerminalHere("linux", "/tmp/a b", TerminalConfig{Command: []string{"kitty"}}); !reflect.DeepEqual(r, Run{File: "kitty", Args: []string{}, Cwd: "/tmp/a b"}) {
		t.Fatal(r)
	}
	if r := TerminalHere("darwin", "/Users/example/My Dir", TerminalConfig{}); !reflect.DeepEqual(r.Args, []string{"-a", "Terminal", "/Users/example/My Dir"}) {
		t.Fatal(r)
	}
	if _, err := os.Stat("/usr/bin/true"); err == nil {
		p := NewSsh(filepath.Join(dir, "ssh/config"), func() TerminalConfig { return TerminalConfig{Command: []string{"true"}} }, false)
		p.GOOS = "linux"
		e := core.NewEngine(core.EngineOptions{})
		e.Register(p)
		if r := search(e, "ssh prod"); len(r) == 0 || r[0].Title != "prod" {
			t.Fatal(r)
		}
		if err := p.Activate(context.Background(), "ssh:prod", "", &core.Context{Now: time.Now}); err != nil {
			t.Fatal(err)
		}
		if err := p.Activate(context.Background(), "ssh:prod", "nope", &core.Context{Now: time.Now}); err == nil {
			t.Fatal("unknown action accepted")
		}
	}
}

func TestBookmarks(t *testing.T) {
	chrome := `{"roots":{"bookmark_bar":{"type":"folder","name":"Bar","children":[{"type":"url","name":"Example","url":"https://example.com/"},{"type":"folder","name":"Dev","children":[{"type":"url","name":"MDN","url":"https://developer.mozilla.org/"}]}]},"other":{"type":"folder","name":"Other","children":[{"type":"url","name":"Evil","url":"javascript:alert(1)"}]}}}`
	b := ParseChromiumBookmarks([]byte(chrome))
	if len(b) != 3 || b[0].Title != "Example" || b[1].Title != "MDN" || b[2].Title != "Evil" || b[1].Folder != "Bar/Dev" {
		t.Fatal(b)
	}
	if ParseChromiumBookmarks([]byte("not json")) != nil {
		t.Fatal("bad json")
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "places.sqlite")
	db, err := sqlite3.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`CREATE TABLE moz_places (id INTEGER PRIMARY KEY, url TEXT); CREATE TABLE moz_bookmarks (id INTEGER PRIMARY KEY, type INTEGER, fk INTEGER, title TEXT);
		INSERT INTO moz_places VALUES (1,'https://firefox.example/a'),(2,'place:folder=1');
		INSERT INTO moz_bookmarks VALUES (1,1,1,'FF Bookmark'),(2,2,NULL,'folder'),(3,1,2,'place query');`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if ff, err := ReadFirefoxBookmarks(file); err != nil || !reflect.DeepEqual(ff, []Bookmark{{Title: "FF Bookmark", URL: "https://firefox.example/a"}}) {
		t.Fatal(ff, err)
	}
	h := filepath.Join(dir, "fakehome")
	base := filepath.Join(h, ".config/google-chrome")
	writeTree(t, base, map[string]string{"Default/Bookmarks": chrome, "Profile 2/Bookmarks": chrome})
	profiles := DiscoverBookmarkProfiles("linux", h)
	if len(profiles) != 2 || profiles[0].ID != "chrome:Default" || profiles[1].ID != "chrome:Profile 2" {
		t.Fatal(profiles)
	}
	cfg := jsonstore.New(jsonstore.Options[BookmarkConfig]{Path: filepath.Join(dir, "bm.json"), Defaults: func() BookmarkConfig { return BookmarkConfig{Enabled: []string{}} }})
	p := NewBookmarks(cfg, func() []BookmarkProfile { return profiles }, nil)
	e := core.NewEngine(core.EngineOptions{})
	e.Register(p)
	setup := search(e, "bm ")
	for _, i := range setup {
		if !strings.HasPrefix(i.ID, "enable:") {
			t.Fatal("read before opt-in", i)
		}
	}
	if err := p.Activate(context.Background(), setup[0].ID, "", &core.Context{Now: time.Now}); err != nil {
		t.Fatal(err)
	}
	if r := search(e, "bm mdn"); len(r) == 0 || r[0].Title != "MDN" {
		t.Fatal(r)
	}
	for _, i := range search(e, "bm evil") {
		if i.Title == "Evil" {
			t.Fatal("javascript: URL kept")
		}
	}
}
