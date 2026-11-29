package scripts

import (
	"context"
	"encoding/json"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"beacon/internal/core"
	"beacon/internal/jsonstore"
)

func TestHeader(t *testing.T) {
	py := ParseHeader("#!/usr/bin/env python3\n# @beacon.title Backup home lab\n# @beacon.desc Rsync configs to NAS\n# @beacon.keyword bk\n# @beacon.icon 💾\n# @beacon.output copy\n# @beacon.timeout 60\n# @beacon.confirm true\n# @beacon.os linux,macos\n")
	if py.Title != "Backup home lab" || py.Desc != "Rsync configs to NAS" || py.Keyword != "bk" || py.Icon != "💾" || py.Output != "copy" ||
		py.TimeoutSec != 60 || !py.Confirm || !reflect.DeepEqual(py.OS, []string{"linux", "macos"}) {
		t.Fatal(py)
	}
	for in, want := range map[string]string{"// @beacon.title JS one\n": "JS one", "-- @beacon.title Lua\n": "Lua", "REM @beacon.title Batch\n": "Batch",
		":: @beacon.title Batch2\n": "Batch2", "/* @beacon.title Block */\n": "Block", "; @beacon.title Ini\n": "Ini"} {
		if got := ParseHeader(in).Title; got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
	if n := ParseHeader(`print("no header")`); n.Output != "inline" || len(n.Args) != 0 || n.Confirm || n.SaveOutput {
		t.Fatal(n)
	}
	m := ParseHeader("# @beacon.output sideways\n# @beacon.timeout abc\n# @beacon.arg nonsense\n# @beacon.ssh bad host\n# @beacon.unknown x\n")
	if m.Output != "inline" || len(m.Args) != 0 || m.TimeoutSec != 0 || m.SSH != "" {
		t.Fatal(m)
	}
	str := func(s string) *string { return &s }
	if a, _ := ParseArgSpec(`target:choice(nas,usb)=nas  "Where to?"`); !reflect.DeepEqual(a, ArgSpec{Name: "target", Type: "choice", Choices: []string{"nas", "usb"}, Optional: true, Default: str("nas"), Prompt: "Where to?"}) {
		t.Fatal(a)
	}
	if a, _ := ParseArgSpec(`note:text?  "Optional note"`); a.Name != "note" || !a.Optional || a.Prompt != "Optional note" {
		t.Fatal(a)
	}
	if a, _ := ParseArgSpec("pw:secret"); a.Type != "secret" || a.Optional {
		t.Fatal(a)
	}
	if a, _ := ParseArgSpec("n:number=5"); a.Default == nil || *a.Default != "5" {
		t.Fatal(a)
	}
	for _, ty := range []string{"file", "folder", "clipboard", "selection", "text"} {
		if a, ok := ParseArgSpec("a:" + ty); !ok || a.Type != ty {
			t.Fatal(ty)
		}
	}
	for _, bad := range []string{"x:choice()", "x:bogus", "no type"} {
		if _, ok := ParseArgSpec(bad); ok {
			t.Fatal(bad)
		}
	}
	sc, ok := ParseSidecar([]byte(`{"title":"Side","keyword":"sc","output":"list","args":["q:text"],"timeout":5}`))
	if !ok || sc.Title != "Side" || sc.Keyword != "sc" || sc.Output != "list" || sc.TimeoutSec != 5 || len(sc.Args) != 1 {
		t.Fatal(sc)
	}
	if _, ok := ParseSidecar([]byte("{bad")); ok {
		t.Fatal("bad sidecar")
	}
	specs := []ArgSpec{}
	for _, s := range []string{"target:choice(nas,usb)", "note:text?", "pw:secret"} {
		a, _ := ParseArgSpec(s)
		specs = append(specs, a)
	}
	if got := AssignTyped(specs, []string{"nas", "weekly", "run"}); !reflect.DeepEqual(got, map[string]string{"target": "nas", "note": "weekly run"}) {
		t.Fatal(got)
	}
}

func TestArgs(t *testing.T) {
	var specs []ArgSpec
	for _, s := range []string{"t:choice(a,b)", "n:number?", "p:folder?", "s:secret", "c:clipboard"} {
		a, _ := ParseArgSpec(s)
		specs = append(specs, a)
	}
	clip := func() string { return "CLIPVAL" }
	r := ResolveArgs(specs, ArgInput{Given: map[string]string{"t": "a", "s": "hunter2"}, Clipboard: clip})
	if !r.OK || !reflect.DeepEqual(r.Argv, []string{"a", "", "", "hunter2", "CLIPVAL"}) {
		t.Fatal(r)
	}
	if ResolveArgs(specs, ArgInput{Given: map[string]string{"t": "a"}, Clipboard: clip}).OK {
		t.Fatal("missing secret")
	}
	if b := ResolveArgs(specs, ArgInput{Given: map[string]string{"t": "z", "s": "x"}, Clipboard: clip}); b.OK || !strings.Contains(b.Error, "one of") {
		t.Fatal(b)
	}
	if ResolveArgs(specs, ArgInput{Given: map[string]string{"t": "a", "n": "abc", "s": "x"}, Clipboard: clip}).OK ||
		ResolveArgs(specs, ArgInput{Given: map[string]string{"t": "a", "p": "relative", "s": "x"}, Clipboard: clip}).OK {
		t.Fatal("validation")
	}
}

func TestAnsi(t *testing.T) {
	cases := map[string]string{
		"\x1b[31mred\x1b[0m":                      "\x1b[31mred\x1b[0m",
		"a\x1b[2Jb\x1b[10;5Hc\x1b[?25ld":          "abcd",
		"\x1b]0;evil title\x07x":                  "x",
		"\x1b]52;c;AAAA\x1b\\x":                   "x",
		"\x1b]8;;http://evil\x07link\x1b]8;;\x07": "link",
		"\x1bPdevice control\x1b\\ok":             "ok",
		"a\x07b\x00c\x08d\x7fe":                   "abcde",
		"x\r\ny\rz":                               "x\ny\nz",
		"\u009b2Jhi":                              "2Jhi",
		"bad\x1b[31;2Jsgr?":                       "badsgr?",
	}
	for in, want := range cases {
		if got := Clean(in); got != want {
			t.Errorf("%q: %q want %q", in, got, want)
		}
	}
	var s AnsiSanitizer
	out := s.Push("ok\x1b[3") + s.Push("1mred\x1b]0;ti") + s.Push("tle\x07done") + s.Flush()
	if out != "ok\x1b[31mreddone" {
		t.Fatalf("%q", out)
	}
	r := rand.New(rand.NewSource(1))
	for i := 0; i < 500; i++ {
		b := make([]rune, 80)
		for j := range b {
			b[j] = rune(r.Intn(300))
		}
		var a AnsiSanitizer
		a.Push(string(b[:40]))
		a.Push(string(b[40:]))
		a.Flush()
	}
}

// node is the interpreter the tests use for .js scripts, like the TypeScript tests do.
func node(t *testing.T) string {
	p, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	return p
}

func run(t *testing.T, o RunOptions) (RunResult, map[string]string) {
	var mu sync.Mutex
	out := map[string]string{}
	o.OnOutput = func(s, text string) { mu.Lock(); out[s] += text; mu.Unlock() }
	if o.Env == nil {
		o.Env = BuildEnv(nil, nil, nil, runtime.GOOS, nil)
	}
	if o.Timeout == 0 {
		o.Timeout = 10 * time.Second
	}
	if o.MaxOutput == 0 {
		o.MaxOutput = 1_000_000
	}
	r := RunProcess(o).Wait()
	return r, out
}

func TestRunProcess(t *testing.T) {
	n := node(t)
	r, out := run(t, RunOptions{File: n, Args: []string{"-e", `console.log("out1"); console.error("err1"); process.exit(3)`}})
	if r.ExitCode == nil || *r.ExitCode != 3 || out["stdout"] != "out1\n" || out["stderr"] != "err1\n" {
		t.Fatal(r, out)
	}
	nasty := []string{"a b", `q"uote'`, "; touch pwned", "&& echo x", "$(id)", "`id`"}
	_, out = run(t, RunOptions{File: n, Args: append([]string{"-e", "console.log(JSON.stringify(process.argv.slice(1)))"}, nasty...)})
	var got []string
	json.Unmarshal([]byte(out["stdout"]), &got)
	if !reflect.DeepEqual(got, nasty) {
		t.Fatal(got)
	}
	r, out = run(t, RunOptions{File: n, MaxOutput: 1000, Args: []string{"-e", `for(let i=0;i<5000;i++)console.log("line "+i)`}})
	all := out["stdout"] + out["stderr"]
	if !r.Truncated || !strings.Contains(all, "[output truncated]") || len(all) > 1200 {
		t.Fatal(r, len(all))
	}
	r, _ = run(t, RunOptions{File: n, Timeout: 300 * time.Millisecond, Grace: 200 * time.Millisecond, Args: []string{"-e", "setInterval(()=>{},1000)"}})
	if !r.TimedOut || (r.ExitCode != nil && *r.ExitCode == 0) {
		t.Fatal(r)
	}
	if runtime.GOOS != "windows" {
		marker := filepath.Join(t.TempDir(), "grandchild.pid")
		script := `const {spawn}=require('child_process');const c=spawn(process.execPath,['-e','setInterval(()=>{},1000)'],{stdio:'ignore'});require('fs').writeFileSync(` + strconv.Quote(marker) + `,String(c.pid));setInterval(()=>{},1000)`
		p := RunProcess(RunOptions{File: n, Args: []string{"-e", script}, Env: BuildEnv(nil, nil, nil, runtime.GOOS, nil), Timeout: 10 * time.Second, MaxOutput: 1000, Grace: 300 * time.Millisecond, OnOutput: func(string, string) {}})
		time.Sleep(700 * time.Millisecond)
		p.Cancel()
		if res := p.Wait(); !res.Cancelled {
			t.Fatal(res)
		}
		b, _ := os.ReadFile(marker)
		pid, _ := strconv.Atoi(string(b))
		time.Sleep(300 * time.Millisecond)
		if pid == 0 || exec.Command("kill", "-0", strconv.Itoa(pid)).Run() == nil {
			t.Fatal("grandchild survived", pid)
		}
	}
	var msgs []ControlMessage
	_, out = run(t, RunOptions{File: n, OnControl: func(m ControlMessage) { msgs = append(msgs, m) },
		Args: []string{"-e", `console.log("@@beacon "+JSON.stringify({type:"notify",title:"hi"}));console.log("@@beacon {bad");console.log("visible")`}})
	if !reflect.DeepEqual(msgs, []ControlMessage{{"type": "notify", "title": "hi"}}) || out["stdout"] != "visible\n" {
		t.Fatal(msgs, out)
	}
	env := map[string]string{"BEACON_API_TOKEN": "tok-secret", "ELECTRON_RUN_AS_NODE": "1", "MY_ALLOWED": "yes", "SOME_OTHER_SECRET": "nope"}
	getenv := func(k string) (string, bool) {
		if v, ok := env[k]; ok {
			return v, true
		}
		return os.LookupEnv(k)
	}
	_, out = run(t, RunOptions{File: n, Env: BuildEnv([]string{"MY_ALLOWED", "BEACON_API_TOKEN"}, nil, getenv, runtime.GOOS, nil), Args: []string{"-e", "console.log(JSON.stringify(process.env))"}})
	if !strings.Contains(out["stdout"], `"MY_ALLOWED":"yes"`) || regexp.MustCompile(`tok-secret|nope|ELECTRON|BEACON_API`).MatchString(out["stdout"]) {
		t.Fatal(out)
	}
	dir := filepath.Join(t.TempDir(), "with space")
	os.MkdirAll(dir, 0o755)
	f := filepath.Join(dir, "sp ace.js")
	os.WriteFile(f, []byte(`console.log("spaced ok")`), 0o644)
	if _, out = run(t, RunOptions{File: n, Args: []string{f}, Cwd: dir}); out["stdout"] != "spaced ok\n" {
		t.Fatal(out)
	}
}

func TestInterpreter(t *testing.T) {
	find := func(b string) string {
		if slices.Contains([]string{"python3", "node", "bash", "pwsh"}, b) {
			return "/bin/" + b
		}
		return ""
	}
	if s := ParseShebang("#!/usr/bin/env -S node --flag\n"); !reflect.DeepEqual(s, []string{"node", "--flag"}) {
		t.Fatal(s)
	}
	check := func(path, head string, cfg InterpreterConfig, exe bool, goos string, file string, wantErr string) {
		in, err := ResolveInterpreter(path, head, cfg, exe, goos, find)
		if wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), wantErr) {
				t.Errorf("%s: want error %q, got %v %v", path, wantErr, in, err)
			}
			return
		}
		if err != nil || in.File != file {
			t.Errorf("%s: %v %v", path, in, err)
		}
	}
	check("/s/a.py", "#!/usr/bin/env node\n", InterpreterConfig{}, false, "linux", "node", "")
	check("/s/a.py", "", InterpreterConfig{ByExt: map[string]string{".py": "python3 -u"}}, false, "linux", "/bin/python3", "")
	check("/s/a.sh", "", InterpreterConfig{}, false, "linux", "/bin/bash", "")
	check("/s/a.ps1", "", InterpreterConfig{}, false, "linux", "/bin/pwsh", "")
	check("/s/a.ts", "", InterpreterConfig{}, false, "linux", "", "TypeScript")
	check("/s/a.rb", "", InterpreterConfig{}, false, "linux", "", "no interpreter")
	check("/s/tool", "", InterpreterConfig{}, true, "linux", "/s/tool", "")
	check(`C:\s\a.bat`, "", InterpreterConfig{}, false, "windows", "cmd.exe", "")
	if ShQuote(`it's; rm -rf /`) != `'it'\''s; rm -rf /'` {
		t.Fatal(ShQuote(`it's; rm -rf /`))
	}
}

func TestTrust(t *testing.T) {
	dir := t.TempDir()
	tr := &Trust{File: jsonstore.New(jsonstore.Options[TrustFile]{Path: filepath.Join(dir, "trust.json"), Defaults: func() TrustFile { return TrustFile{} }}), SnapshotDir: filepath.Join(dir, "snap")}
	v1, v2 := "echo one\necho two\n", "echo one\necho changed\necho three\n"
	h1, h2 := HashContent([]byte(v1)), HashContent([]byte(v2))
	if tr.IsTrusted("/x.sh", h1) || tr.Review("/x.sh", v1).Kind != "new" {
		t.Fatal("fresh")
	}
	tr.Trust("/x.sh", h1, v1)
	if !tr.IsTrusted("/x.sh", h1) || tr.IsTrusted("/x.sh", h2) {
		t.Fatal("trust")
	}
	rev := tr.Review("/x.sh", v2)
	if rev.Kind != "changed" || !strings.Contains(rev.Text, "- echo two") || !strings.Contains(rev.Text, "+ echo changed") || DiffLines("a\nb", "a\nb", 400) != "" {
		t.Fatal(rev)
	}
}

type fx struct {
	mu     sync.Mutex
	copied []string
	notes  []string
}

func (f *fx) Copy(s string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.copied = append(f.copied, s)
	return nil
}
func (f *fx) OpenURL(string) error { return nil }
func (f *fx) Notify(t, b string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.notes = append(f.notes, t+"|"+b)
	return nil
}
func (f *fx) ReadClipboard() (string, error)     { return "CLIP", nil }
func (f *fx) OpenPath(string) error              { return nil }
func (f *fx) OpenDeepLink(string) error          { return nil }
func (f *fx) Reveal(string) error                { return nil }
func (f *fx) CopyImage(string) error             { return nil }
func (f *fx) BindHotkey(_, _, _, _ string) error { return nil }

type collector struct {
	mu  sync.Mutex
	evs []Event
}

func (c *collector) post(e Event) { c.mu.Lock(); c.evs = append(c.evs, e); c.mu.Unlock() }
func (c *collector) list() []Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.evs)
}
func (c *collector) outs(stream string) string {
	s := ""
	for _, e := range c.list() {
		if e["ev"] == "out" && (stream == "" || e["stream"] == stream) {
			s += e["text"].(string)
		}
	}
	return s
}

func TestManager(t *testing.T) {
	node(t)
	dir := t.TempDir()
	sdir := filepath.Join(dir, "scripts")
	w := func(rel, body string) {
		p := filepath.Join(sdir, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(body), 0o644)
	}
	w("hello.js", "#!/usr/bin/env node\n// @beacon.title Hello\n// @beacon.keyword hi\n// @beacon.arg who:text=world \"Who?\"\nconsole.log(\"hello \" + process.argv[2]); console.error(\"warn!\")\n")
	w("tools/secret.js", "// @beacon.title Secret\n// @beacon.arg pw:secret\nconsole.log(\"len=\"+process.argv[2].length)\n")
	w("copyme.js", "// @beacon.title CopyMe\n// @beacon.output copy\nconsole.log(\"copied text\")\n")
	w("failing.js", "// @beacon.title Failing\n// @beacon.output silent\nprocess.exit(4)\n")
	w("confirmme.js", "// @beacon.title ConfirmMe\n// @beacon.confirm true\nconsole.log(\"confirmed run\")\n")
	w("lister.js", "// @beacon.title Lister\n// @beacon.keyword ls\n// @beacon.output list\nconst q=process.argv[2]||\"\";console.log(JSON.stringify({title:\"Result for \"+q,subtitle:\"sub\",value:\"val-\"+q}));console.log(\"garbage line\");console.log(JSON.stringify({title:\"Second\",action:\"url\",value:\"https://example.com\"}));console.log(\"{bad\")\n")
	w("tool.beacon.json", "{}")
	w("noext", "#!/usr/bin/env node\nconsole.log(\"shebang script\")\n")
	os.Chmod(filepath.Join(sdir, "noext"), 0o755)
	w("plain.txt", "not a script")
	cfg := DefaultConfig()
	cfg.Folders = []Folder{{Path: sdir}}
	cfg.History = true
	var cfgMu sync.Mutex
	getCfg := func() Config { cfgMu.Lock(); defer cfgMu.Unlock(); return cfg }
	entries := Scan(cfg, runtime.GOOS)
	var entMu sync.Mutex
	getEntries := func() []Entry { entMu.Lock(); defer entMu.Unlock(); return entries }
	tr := &Trust{File: jsonstore.New(jsonstore.Options[TrustFile]{Path: filepath.Join(dir, "trust.json"), Defaults: func() TrustFile { return TrustFile{} }}), SnapshotDir: filepath.Join(dir, "snap")}
	effects := &fx{}
	hist := filepath.Join(dir, "history.jsonl")
	m := NewManager(Deps{Config: getCfg, Entries: getEntries, Trust: tr, Effects: func() core.Effects { return effects }, HistoryFile: hist})
	find := func(title string) Entry {
		for _, e := range getEntries() {
			if e.Title == title {
				return e
			}
		}
		t.Fatal("no script", title)
		return Entry{}
	}
	var titles []string
	for _, e := range entries {
		titles = append(titles, e.Title)
	}
	if !slices.Contains(titles, "Hello") || slices.Contains(titles, "plain") || find("Secret").Group != "tools" || find("Hello").ID != ScriptID(filepath.Join(sdir, "hello.js")) {
		t.Fatal(titles)
	}
	if (runtime.GOOS == "windows") == slices.Contains(titles, "noext") {
		t.Fatal("noext handling", titles)
	}
	trustRun := func(e Entry) {
		c := &collector{}
		m.Run("t0", RunRequest{ScriptID: e.ID}, c.post)
		ev := c.list()[0]
		if ev["ev"] != "confirm" {
			t.Fatal(ev)
		}
		m.Run("t1", RunRequest{ScriptID: e.ID, TrustHash: ev["hash"].(string), Confirmed: true}, func(Event) {})
	}
	hello := find("Hello")
	c := &collector{}
	m.Run("r1", RunRequest{ScriptID: hello.ID}, c.post)
	if ev := c.list()[0]; ev["ev"] != "confirm" || ev["needsTrust"] != true || ev["title"] != "Hello" {
		t.Fatal(ev)
	}
	hash := c.list()[0]["hash"].(string)
	c = &collector{}
	m.Run("r2", RunRequest{ScriptID: hello.ID, TrustHash: hash, Confirmed: true, Args: map[string]string{"who": "Ada"}}, c.post)
	if c.outs("stdout") != "hello Ada\n" || c.outs("stderr") != "warn!\n" {
		t.Fatal(c.list())
	}
	if last := c.list()[len(c.list())-1]; last["ev"] != "exit" || last["exitCode"] != float64(0) {
		t.Fatal(last)
	}
	c = &collector{}
	m.Run("r3", RunRequest{ScriptID: hello.ID}, c.post)
	if c.list()[0]["ev"] == "confirm" || !strings.Contains(c.outs(""), "hello world\n") {
		t.Fatal(c.list())
	}
	orig, _ := os.ReadFile(hello.Path)
	os.WriteFile(hello.Path, []byte(strings.Replace(string(orig), `console.log("hello "`, `console.log("HELLO CHANGED "`, 1)), 0o644)
	c = &collector{}
	m.Run("r4", RunRequest{ScriptID: hello.ID}, c.post)
	ev := c.list()[0]
	if ev["ev"] != "confirm" || !strings.Contains(ev["reasons"].([]string)[0], "changed") || ev["review"].(Review).Kind != "changed" ||
		!strings.Contains(ev["review"].(Review).Text, `+ console.log("HELLO CHANGED "`) {
		t.Fatal(ev)
	}
	os.WriteFile(hello.Path, append(orig, []byte("\n// edited\n")...), 0o644)
	c = &collector{}
	m.Run("r6", RunRequest{ScriptID: hello.ID, Confirmed: true, TrustHash: "deadbeef"}, c.post)
	if c.list()[0]["ev"] != "confirm" {
		t.Fatal("stale hash accepted")
	}
	os.WriteFile(hello.Path, orig, 0o644)

	sec := find("Secret")
	c = &collector{}
	m.Run("s0", RunRequest{ScriptID: sec.ID}, c.post)
	hash = c.list()[0]["hash"].(string)
	c = &collector{}
	m.Run("s1", RunRequest{ScriptID: sec.ID, TrustHash: hash, Confirmed: true}, c.post)
	if c.list()[0]["ev"] != "need-args" {
		t.Fatal(c.list())
	}
	c = &collector{}
	m.Run("s2", RunRequest{ScriptID: sec.ID, Args: map[string]string{"pw": "hunter2-TOP-SECRET"}}, c.post)
	if c.outs("") != "len=18\n" {
		t.Fatal(c.list())
	}
	c = &collector{}
	m.Run("s3", RunRequest{ScriptID: sec.ID}, c.post)
	b, _ := json.Marshal(c.list())
	if c.list()[0]["ev"] != "need-args" || strings.Contains(string(b), "hunter2") {
		t.Fatal(c.list())
	}
	h, _ := os.ReadFile(hist)
	if strings.Contains(string(h), "hunter2") || strings.Contains(string(h), `"output"`) {
		t.Fatal(string(h))
	}
	for _, title := range []string{"CopyMe", "Failing", "ConfirmMe"} {
		trustRun(find(title))
	}
	if !slices.Contains(effects.copied, "copied text") || !slices.ContainsFunc(effects.notes, func(n string) bool { return strings.HasPrefix(n, "Failing|") && strings.Contains(n, "4") }) {
		t.Fatal(effects.copied, effects.notes)
	}
	c = &collector{}
	m.Run("m2", RunRequest{ScriptID: find("ConfirmMe").ID}, c.post)
	if ev := c.list()[0]; ev["ev"] != "confirm" || !strings.Contains(strings.Join(ev["reasons"].([]string), " "), "confirmation") {
		t.Fatal(ev)
	}
	h, _ = os.ReadFile(hist)
	lines := strings.Split(strings.TrimSpace(string(h)), "\n")
	var first map[string]any
	json.Unmarshal([]byte(lines[0]), &first)
	var keys []string
	for k := range first {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if len(lines) <= 3 || !reflect.DeepEqual(keys, []string{"exit", "ms", "script", "ts"}) {
		t.Fatal(lines)
	}

	w("sleeper.js", "// @beacon.title Sleeper\nsetInterval(()=>{},1000)\n")
	entMu.Lock()
	entries = Scan(getCfg(), runtime.GOOS)
	entMu.Unlock()
	sl := find("Sleeper")
	c = &collector{}
	m.Run("c0", RunRequest{ScriptID: sl.ID}, c.post)
	hash = c.list()[0]["hash"].(string)
	c1 := &collector{}
	done := make(chan struct{})
	go func() {
		m.Run("c1", RunRequest{ScriptID: sl.ID, TrustHash: hash, Confirmed: true}, c1.post)
		close(done)
	}()
	time.Sleep(500 * time.Millisecond)
	if m.Running() != 1 {
		t.Fatal("running", m.Running())
	}
	cfgMu.Lock()
	cfg.Concurrency = 1
	cfgMu.Unlock()
	c2 := &collector{}
	m.Run("c2", RunRequest{ScriptID: sl.ID}, c2.post)
	if ev := c2.list()[0]; ev["ev"] != "error" || !strings.Contains(ev["message"].(string), "too many") {
		t.Fatal(ev)
	}
	m.Cancel("c1")
	<-done
	if last := c1.list()[len(c1.list())-1]; last["ev"] != "exit" || last["cancelled"] != true || m.Running() != 0 {
		t.Fatal(last)
	}
	cfgMu.Lock()
	cfg.Concurrency = 4
	cfgMu.Unlock()

	if got := ParseJSONLines("{\"title\":\"a\"}\nnope\n{\"x\":1}\n{\"title\":\"b\",\"value\":\"v\"}", 100); len(got) != 2 || got[0].Title != "a" || *got[1].Value != "v" {
		t.Fatal(got)
	}
	cfgFile := jsonstore.New(jsonstore.Options[Config]{Path: filepath.Join(dir, "sc.json"), Defaults: getCfg})
	sp := NewProvider(m, getEntries, cfgFile, filepath.Join(dir, "newscripts"), func() {})
	pc := &core.Context{Now: time.Now, Effects: effects}
	e := core.NewEngine(core.EngineOptions{Ctx: pc})
	e.Register(sp)
	search := func(q string) (out []core.ResultItem) {
		var mu sync.Mutex
		e.Search(context.Background(), q, func(b core.Batch) { mu.Lock(); out = append(out, b.Items...); mu.Unlock() })
		return
	}
	if r := search("ls hello"); len(r) == 0 || !strings.Contains(r[0].Title, "Review & trust") {
		t.Fatal(r)
	}
	trustRun(find("Lister"))
	items := search("ls hello")
	if len(items) != 2 || items[0].Title != "Result for hello" || items[1].Title != "Second" ||
		items[0].Primary.Kind != core.KindCopy || !strings.Contains(string(mustJSON(items[0].Primary.Payload)), "val-hello") ||
		items[1].Primary.Kind != core.KindURL || !strings.Contains(string(mustJSON(items[1].Primary.Payload)), "https://example.com") {
		t.Fatal(items)
	}

	ok := m.RunHeadless(hello.Path, []string{"CLI"})
	if !ok.OK || *ok.ExitCode != 0 || !strings.Contains(ok.Output, "hello CLI") {
		t.Fatal(ok)
	}
	if r := m.RunHeadless(hello.Path, nil); !strings.Contains(r.Output, "hello world") {
		t.Fatal(r)
	}
	if !m.RunHeadless(hello.Path, []string{"a", "extra"}).OK {
		t.Fatal("extra args")
	}
	w("untrusted.js", "// @beacon.title Untrusted\nconsole.log(\"x\")\n")
	entMu.Lock()
	entries = Scan(getCfg(), runtime.GOOS)
	entMu.Unlock()
	if r := m.RunHeadless("Untrusted", nil); r.OK || !strings.Contains(r.Error, "not trusted") {
		t.Fatal(r)
	}
	if !strings.Contains(m.RunHeadless("ConfirmMe", nil).Error, "confirmation") || !strings.Contains(m.RunHeadless("nope", nil).Error, "no script") {
		t.Fatal("headless guards")
	}

	reloaded := 0
	cf2 := jsonstore.New(jsonstore.Options[Config]{Path: filepath.Join(dir, "sc2.json"), Defaults: func() Config { c := getCfg(); c.Folders = []Folder{}; return c }})
	sp2 := NewProvider(m, getEntries, cf2, filepath.Join(dir, "fresh"), func() { reloaded++ })
	e2 := core.NewEngine(core.EngineOptions{Ctx: pc})
	e2.Register(sp2)
	var o []core.ResultItem
	e2.Search(context.Background(), "script new py My Tool", func(b core.Batch) { o = append(o, b.Items...) })
	if !strings.Contains(o[0].Title, "My Tool") {
		t.Fatal(o)
	}
	if err := sp2.Activate(context.Background(), o[0].ID, "", pc); err != nil {
		t.Fatal(err)
	}
	text, _ := os.ReadFile(filepath.Join(dir, "fresh", "My-Tool.py"))
	if !strings.Contains(string(text), "@beacon.title    My Tool") || reloaded != 1 {
		t.Fatal(string(text), reloaded)
	}
	if err := sp2.Activate(context.Background(), o[0].ID, "", pc); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatal(err)
	}
	var bad []core.ResultItem
	e2.Search(context.Background(), "script new py ../../evil", func(b core.Batch) { bad = append(bad, b.Items...) })
	if err := sp2.Activate(context.Background(), bad[0].ID, "", pc); err == nil || !strings.Contains(err.Error(), "simple name") {
		t.Fatal(err)
	}

	wdir := filepath.Join(dir, "watched")
	os.MkdirAll(wdir, 0o755)
	fired := make(chan struct{}, 1)
	stop, _ := Watch([]string{wdir}, func() { fired <- struct{}{} }, 50*time.Millisecond)
	defer stop()
	os.WriteFile(filepath.Join(wdir, "new.sh"), []byte("#!/bin/sh\necho hi\n"), 0o644)
	select {
	case <-fired:
	case <-time.After(3 * time.Second):
		t.Fatal("watcher did not fire")
	}
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }
