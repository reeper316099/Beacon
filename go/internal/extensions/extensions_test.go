package extensions

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if os.Getenv("BEACON_TEST_EXT_CHILD") == "1" {
		ChildMain()
	}
	os.Exit(m.Run())
}

func manifest(over map[string]any) []byte {
	m := map[string]any{"id": "demo", "name": "Demo", "version": "1.0.0", "apiVersion": 1, "main": "index.js",
		"commands": []any{map[string]any{"keyword": "dm", "title": "Demo"}}, "permissions": []any{}}
	for k, v := range over {
		m[k] = v
	}
	b, _ := json.Marshal(m)
	return b
}

func TestManifest(t *testing.T) {
	m, err := ParseManifest(manifest(map[string]any{"permissions": []string{"clipboard.read", "notifications", "storage", "fs.read:/tmp/data", "exec:git,/usr/bin/curl", "network:api.example.com,*.example.org"}}))
	if err != nil || len(m.Permissions) != 6 || DescribePermission(m.Permissions[3]) != "Read files under /tmp/data" {
		t.Fatal(m, err)
	}
	bad := []map[string]any{
		{"main": "../../etc/passwd.js"}, {"main": "/abs/path.js"}, {"main": "index.txt"}, {"id": "../evil"}, {"id": "A"},
		{"apiVersion": 2}, {"version": "latest"}, {"permissions": []string{"root"}}, {"permissions": []string{"fs.read:/"}},
		{"permissions": []string{"fs.read:relative/path"}}, {"permissions": []string{"fs.write:/tmp/../etc"}}, {"permissions": []string{"fs.read:/tmp/./data"}},
		{"permissions": []string{"fs.read:/tmp//data"}}, {"permissions": []string{"fs.read://"}}, {"permissions": []string{"exec:"}},
		{"permissions": []string{"exec:rm -rf /; x"}}, {"permissions": []string{"network:evil.com/path"}}, {"permissions": []string{"network:"}},
		{"permissions": slices.Repeat([]string{"storage"}, 30)}, {"commands": []any{map[string]any{"keyword": "a b", "title": "x"}}}, {"extra": "field"},
	}
	for _, b := range bad {
		if _, err := ParseManifest(manifest(b)); err == nil {
			t.Error("accepted", b)
		}
	}
	if _, err := ParseManifest([]byte("{nope")); err == nil {
		t.Error("bad json")
	}
	if _, err := ParseManifest([]byte(strings.Repeat("x", 70_000))); err == nil {
		t.Error("too large")
	}
	if _, ok := ParsePermission(`fs.read:C:\`); ok {
		t.Error("whole drive")
	}
}

func perms(ss ...string) []Permission {
	var out []Permission
	for _, s := range ss {
		p, _ := ParsePermission(s)
		out = append(out, p)
	}
	return out
}

func TestGrants(t *testing.T) {
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	os.MkdirAll(filepath.Join(dir, "allowed"), 0o755)
	os.MkdirAll(filepath.Join(dir, "secret"), 0o755)
	symlinkOK := os.Symlink(filepath.Join(dir, "secret"), filepath.Join(dir, "allowed", "link")) == nil
	none := NewGrants(nil, nil)
	for _, o := range []Op{{Op: "clipboard.read"}, {Op: "clipboard.write"}, {Op: "notify"}, {Op: "storage"}, {Op: "fs.read", Path: "/etc/hosts"}, {Op: "exec", File: "ls"}, {Op: "fetch", URL: "https://example.com"}} {
		if !regexp.MustCompile(`needs|permission|outside`).MatchString(none.Check(o)) {
			t.Error("allowed without grant", o)
		}
	}
	x := NewGrants(perms("clipboard.read", "notifications"), nil)
	if x.Check(Op{Op: "clipboard.read"}) != "" || x.Check(Op{Op: "clipboard.write"}) == "" || x.Check(Op{Op: "notify"}) != "" {
		t.Fatal("simple")
	}
	fsg := NewGrants(perms("fs.read:"+filepath.Join(dir, "allowed")), nil)
	if fsg.Check(Op{Op: "fs.read", Path: filepath.Join(dir, "allowed", "file.txt")}) != "" {
		t.Fatal("inside")
	}
	for _, p := range []string{filepath.Join(dir, "secret"), filepath.Join(dir, "allowed", "..", "secret")} {
		if fsg.Check(Op{Op: "fs.read", Path: p}) == "" {
			t.Error("outside allowed", p)
		}
	}
	if symlinkOK && fsg.Check(Op{Op: "fs.read", Path: filepath.Join(dir, "allowed", "link")}) == "" {
		t.Error("symlink escape")
	}
	if fsg.Check(Op{Op: "fs.write", Path: filepath.Join(dir, "allowed", "f")}) == "" {
		t.Error("read != write")
	}
	os.MkdirAll(filepath.Join(dir, "allowed-evil"), 0o755)
	if fsg.Check(Op{Op: "fs.read", Path: filepath.Join(dir, "allowed-evil")}) == "" {
		t.Error("prefix trick")
	}
	n := NewGrants(perms("exec:git", "network:api.example.com,*.cdn.test"), nil)
	for o, ok := range map[Op]bool{
		{Op: "exec", File: "git"}: true, {Op: "exec", File: "rm"}: false, {Op: "exec", File: "/bin/git"}: false,
		{Op: "fetch", URL: "https://api.example.com/v1"}: true, {Op: "fetch", URL: "https://evil.com"}: false,
		{Op: "fetch", URL: "https://api.example.com.evil.com"}: false, {Op: "fetch", URL: "https://a.cdn.test/x"}: true,
		{Op: "fetch", URL: "https://cdn.test/x"}: false, {Op: "fetch", URL: "file:///etc/passwd"}: false,
	} {
		if (n.Check(o) == "") != ok {
			t.Error(o, n.Check(o))
		}
	}
}

func mkSandbox(t *testing.T, code string, calls *[][2]string) *Sandbox {
	var mu sync.Mutex
	s, err := NewSandbox(SandboxOptions{Code: code, OnCall: func(op, args string) string {
		mu.Lock()
		*calls = append(*calls, [2]string{op, args})
		mu.Unlock()
		b, _ := json.Marshal(map[string]any{"ok": true, "value": "host:" + op})
		return string(b)
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func TestSandbox(t *testing.T) {
	var calls [][2]string
	s := mkSandbox(t, `module.exports = { query: async (q) => [{ id: "1", title: "Hi " + q.text }], echo: (a, b, ctx) => ({ a, b, hasCtx: typeof ctx }) }`, &calls)
	if v, err := s.Invoke("query", []any{map[string]any{"text": "x"}}); err != nil || !reflect.DeepEqual(v, []any{map[string]any{"id": "1", "title": "Hi x"}}) {
		t.Fatal(v, err)
	}
	if v, _ := s.Invoke("echo", []any{1, "two"}); !reflect.DeepEqual(v, map[string]any{"a": 1.0, "b": "two", "hasCtx": "object"}) {
		t.Fatal(v)
	}
	s = mkSandbox(t, `module.exports = { go: async (_x, ctx) => (await ctx.clipboard.read()) + "|" + (await ctx.storage.get("k")) }`, &calls)
	if v, err := s.Invoke("go", []any{nil}); v != "host:clipboard.read|host:storage.get" {
		t.Fatal(v, err)
	}
	attempts := []string{"typeof process", "typeof require", "typeof Buffer", "typeof fetch", "typeof XMLHttpRequest", "typeof globalThis.__call",
		`this.constructor.constructor("return typeof process")()`, `(async()=>{}).constructor("return typeof process")()`,
		`Object.getPrototypeOf(ctx).constructor.constructor("return typeof process")()`, "typeof WebAssembly", "typeof setTimeout"}
	var wrapped []string
	for _, a := range attempts {
		wrapped = append(wrapped, `(() => { try { return `+a+` } catch (e) { return "blocked" } })()`)
	}
	s = mkSandbox(t, "module.exports = { probe: async (_x, ctx) => ["+strings.Join(wrapped, ",")+"] }", &calls)
	v, err := s.Invoke("probe", []any{nil})
	r, _ := v.([]any)
	if err != nil || len(r) != len(attempts) {
		t.Fatal(v, err)
	}
	for i := 0; i < 6; i++ {
		if r[i] != "undefined" {
			t.Error(attempts[i], r[i])
		}
	}
	for i := 6; i < 9; i++ {
		if r[i] == "object" || r[i] == "function" {
			t.Error("escape:", attempts[i], r[i])
		}
	}
	if r[6] != "undefined" || (r[8] != "undefined" && r[8] != "blocked") || r[9] != "undefined" || r[10] != "undefined" {
		t.Fatal(r)
	}
	s = mkSandbox(t, `module.exports = { t: async (_x, ctx) => { "use strict"; try { ctx.clipboard.read = () => "pwned"; ctx.evil = 1; } catch (e) {} return [typeof ctx.evil, await ctx.clipboard.read()] } }`, &calls)
	if v, _ := s.Invoke("t", []any{nil}); !reflect.DeepEqual(v, []any{"undefined", "host:clipboard.read"}) {
		t.Fatal(v)
	}
	b, err := NewSandbox(SandboxOptions{Code: `module.exports = { loop: () => { while (true) {} }, bomb: () => { const a = []; for (;;) a.push(new Array(1e6).fill(1)) }, boom: () => { throw new Error("bad thing") } }`,
		OnCall: func(string, string) string { return "{}" }, InvokeTimeout: 300 * time.Millisecond, MemoryLimit: 8 << 20})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	st := time.Now()
	if _, err := b.Invoke("loop", nil); err == nil || time.Since(st) > 3*time.Second {
		t.Fatal("loop", err)
	}
	if _, err := b.Invoke("bomb", nil); err == nil {
		t.Fatal("bomb")
	}
	if _, err := b.Invoke("boom", nil); err == nil || !strings.Contains(err.Error(), "bad thing") {
		t.Fatal(err)
	}
	if _, err := b.Invoke("nothing", nil); err == nil || !strings.Contains(err.Error(), "does not implement") {
		t.Fatal(err)
	}
	if _, err := NewSandbox(SandboxOptions{Code: "module.exports = {", OnCall: func(string, string) string { return "{}" }}); err == nil || !strings.Contains(err.Error(), "failed to load") {
		t.Fatal(err)
	}
}

// ---- host + runner wired through an in-memory transport ----

type memPort struct {
	mu   sync.Mutex
	peer func(map[string]any)
	cb   func(map[string]any)
	dead *atomic.Bool
}

func (p *memPort) Send(m map[string]any) {
	p.mu.Lock()
	peer := p.peer
	p.mu.Unlock()
	if !p.dead.Load() && peer != nil {
		b, _ := json.Marshal(m) // round-trip like the real JSON-lines transport
		var c map[string]any
		json.Unmarshal(b, &c)
		go peer(c)
	}
}
func (p *memPort) OnMessage(cb func(map[string]any)) { p.mu.Lock(); p.cb = cb; p.mu.Unlock() }

type memProc struct {
	host, child *memPort
	mu          sync.Mutex
	onExit      func(int)
	dead        atomic.Bool
}

func newMemProc() *memProc {
	m := &memProc{}
	m.host = &memPort{dead: &m.dead}
	m.child = &memPort{dead: &m.dead}
	m.host.peer = func(msg map[string]any) { m.child.mu.Lock(); cb := m.child.cb; m.child.mu.Unlock(); cb(msg) }
	m.child.peer = func(msg map[string]any) { m.host.mu.Lock(); cb := m.host.cb; m.host.mu.Unlock(); cb(msg) }
	Serve(m.child, 32<<20)
	return m
}

func (m *memProc) Send(msg map[string]any)           { m.host.Send(msg) }
func (m *memProc) OnMessage(cb func(map[string]any)) { m.host.OnMessage(cb) }
func (m *memProc) OnExit(cb func(int))               { m.mu.Lock(); m.onExit = cb; m.mu.Unlock() }
func (m *memProc) Kill()                             { m.dead.Store(true) }
func (m *memProc) exit(code int) {
	m.dead.Store(true)
	m.mu.Lock()
	cb := m.onExit
	m.mu.Unlock()
	cb(code)
}

type plat struct {
	mu  sync.Mutex
	log []string
}

func (p *plat) add(s string) { p.mu.Lock(); p.log = append(p.log, s); p.mu.Unlock() }
func (p *plat) logs() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.log)
}
func (p *plat) ClipboardRead() (string, error)     { p.add("clip.read"); return "CLIPBOARD", nil }
func (p *plat) ClipboardWrite(t string) error      { p.add("clip.write:" + t); return nil }
func (p *plat) Notify(_, t, _ string) error        { p.add("notify:" + t); return nil }
func (p *plat) FSRead(path string) (string, error) { p.add("fs.read:" + path); return "FILE", nil }
func (p *plat) FSWrite(string, string) error       { return nil }
func (p *plat) Exec(f string, a []string) (ExecResult, error) {
	p.add("exec:" + f + " " + strings.Join(a, " "))
	z := 0
	return ExecResult{Code: &z, Stdout: "ok"}, nil
}
func (p *plat) Fetch(u string, _ FetchOptions) (FetchResult, error) {
	p.add("fetch:" + u)
	return FetchResult{Status: 200, Body: "B"}, nil
}
func (p *plat) StorageGet(string, string) (any, error) { return nil, nil }
func (p *plat) StorageSet(string, string, any) error   { return nil }
func (p *plat) Realpath(s string) (string, error)      { return s, nil }

func ext(t *testing.T, code string, ps ...string) Loaded {
	if ps == nil {
		ps = []string{}
	}
	m, err := ParseManifest(manifest(map[string]any{"permissions": ps}))
	if err != nil {
		t.Fatal(err)
	}
	return Loaded{Manifest: m, Code: code}
}

func TestHost(t *testing.T) {
	p := &plat{}
	code := `module.exports = {
      query: async (q, ctx) => {
        let denied = 'none'
        try { await ctx.clipboard.write('x') } catch (e) { denied = e.message }
        const clip = await ctx.clipboard.read()
        return [
          { id: 'a', title: 'clip=' + clip, subtitle: denied, primary: { id: 'c', title: 'Copy', kind: 'copy', payload: { text: 'hello' } } },
          { id: 'b', title: 'bad url', primary: { id: 'u', title: 'Open', kind: 'url', payload: { url: 'javascript:alert(1)' } } },
          { id: 'c', title: 'runs', primary: { id: 'r', title: 'Run', kind: 'run', payload: { file: 'git', args: ['status'] } } },
          { id: 'd', title: 'x'.repeat(5000), primary: { id: 'c', title: 'Copy', kind: 'copy', payload: { text: 't' } } },
          { id: 'e', title: 'file', primary: { id: 'o', title: 'Open', kind: 'open', payload: { path: 'relative/evil' } } },
        ]
      }, activate: async (id, action, ctx) => { await ctx.notify('did ' + id + '/' + action) } }`
	h := NewHost(func(Loaded) Proc { return newMemProc() }, p, nil, nil)
	h.Load(ext(t, code, "clipboard.read", "notifications"))
	items, err := h.QueryExt("demo", Query{Text: "q", Terms: []string{"q"}}, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, i := range items {
		ids = append(ids, i.ID)
	}
	if !reflect.DeepEqual(ids, []string{"ext:demo:a", "ext:demo:c"}) || items[0].Title != "clip=CLIPBOARD" || items[0].ProviderID != "ext:demo" ||
		!regexp.MustCompile(`permission denied.*clipboard\.write`).MatchString(items[0].Subtitle) || items[1].Primary.Kind != "run" || !items[1].Primary.Confirm {
		t.Fatal(items)
	}
	if !slices.Contains(p.logs(), "clip.read") || slices.ContainsFunc(p.logs(), func(l string) bool { return strings.HasPrefix(l, "clip.write") }) {
		t.Fatal(p.logs())
	}
	if err := h.ActivateExt("demo", "x", "act", 0); err != nil || !slices.Contains(p.logs(), "notify:did x/act") {
		t.Fatal(err, p.logs())
	}

	p2 := &plat{}
	code2 := `module.exports = { query: async (q, ctx) => { const out = []; for (const f of [() => ctx.fetch('https://example.com'), () => ctx.exec('ls', []), () => ctx.fs.read('/etc/passwd')]) { try { await f(); out.push('ALLOWED') } catch (e) { out.push('denied') } } return [{ id: 'r', title: out.join(','), primary: { id: 'c', title: 'c', kind: 'copy', payload: { text: 'x' } } }] } }`
	h2 := NewHost(func(Loaded) Proc { return newMemProc() }, p2, nil, nil)
	h2.Load(ext(t, code2))
	if r, _ := h2.QueryExt("demo", Query{Terms: []string{}}, 2*time.Second); r[0].Title != "denied,denied,denied" || len(p2.logs()) != 0 {
		t.Fatal(r, p2.logs())
	}
	h2.Load(ext(t, code2, "network:example.com", "exec:ls"))
	if r, _ := h2.QueryExt("demo", Query{Terms: []string{}}, 2*time.Second); r[0].Title != "ALLOWED,ALLOWED,denied" || !reflect.DeepEqual(p2.logs(), []string{"fetch:https://example.com", "exec:ls "}) {
		t.Fatal(r, p2.logs())
	}
}

type fakeTimer struct {
	mu   sync.Mutex
	jobs []struct {
		fn func()
		d  time.Duration
	}
}

func (f *fakeTimer) Set(fn func(), d time.Duration) any {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.jobs = append(f.jobs, struct {
		fn func()
		d  time.Duration
	}{fn, d})
	return len(f.jobs)
}
func (f *fakeTimer) Clear(any) {}

func TestCrashRecovery(t *testing.T) {
	ft := &fakeTimer{}
	spawns := 0
	var cur *memProc
	var mu sync.Mutex
	current := func() *memProc { mu.Lock(); defer mu.Unlock(); return cur }
	h := NewHost(func(Loaded) Proc { mu.Lock(); defer mu.Unlock(); spawns++; cur = newMemProc(); return cur }, &plat{}, ft, nil)
	h.Load(ext(t, "module.exports = { query: () => new Promise(() => {}) }"))
	mu.Lock()
	n := spawns
	mu.Unlock()
	if n != 1 {
		t.Fatal(n)
	}
	errc := make(chan error, 1)
	go func() { _, err := h.QueryExt("demo", Query{}, time.Minute); errc <- err }()
	time.Sleep(50 * time.Millisecond)
	current().exit(139)
	if err := <-errc; err == nil || !strings.Contains(err.Error(), "crashed") || h.State("demo") != "restarting" {
		t.Fatal(err, h.State("demo"))
	}
	if _, err := h.QueryExt("demo", Query{}, time.Second); err == nil || !strings.Contains(err.Error(), "restarting") {
		t.Fatal(err)
	}
	var delays []time.Duration
	for i := 0; i < MaxCrashes+2 && h.State("demo") != "crashed"; i++ {
		ft.mu.Lock()
		j := ft.jobs[len(ft.jobs)-1]
		ft.mu.Unlock()
		delays = append(delays, j.d)
		j.fn()
		current().exit(1)
	}
	if !reflect.DeepEqual(delays[:4], Backoff[:4]) || h.State("demo") != "crashed" {
		t.Fatal(delays, h.State("demo"))
	}
	h.Unload("demo")
	if h.State("demo") != "" {
		t.Fatal("unload")
	}

	h3 := NewHost(func(Loaded) Proc { return newMemProc() }, &plat{}, nil, nil)
	h3.Load(ext(t, "module.exports = { query: () => new Promise(() => {}) }"))
	st := time.Now()
	if _, err := h3.QueryExt("demo", Query{}, 150*time.Millisecond); err == nil || !strings.Contains(err.Error(), "timed out") || time.Since(st) > 1500*time.Millisecond {
		t.Fatal(err)
	}
	if len(SanitizeItems("x", "nope")) != 0 || len(SanitizeItems("x", []any{map[string]any{"nonsense": true}})) != 0 || len(SanitizeItems("x", nil)) != 0 {
		t.Fatal("garbage")
	}
}

// TestChildProcess runs a real extension process (the test binary re-executed as the extension host).
func TestChildProcess(t *testing.T) {
	exe, _ := os.Executable()
	spawn := SpawnChild(exe, "-test.run=^$")
	wrapped := func(l Loaded) Proc {
		os.Setenv("BEACON_TEST_EXT_CHILD", "1")
		defer os.Unsetenv("BEACON_TEST_EXT_CHILD")
		return spawn(l)
	}
	p := &plat{}
	h := NewHost(wrapped, p, nil, nil)
	h.Load(ext(t, `module.exports = { query: async (q, ctx) => [{ id: 'a', title: 'hi ' + q.text + ' ' + (await ctx.clipboard.read()), primary: { id: 'c', title: 'Copy', kind: 'copy', payload: { text: 'x' } } }], spin: () => { for(;;){} } }`, "clipboard.read"))
	defer h.Unload("demo")
	items, err := h.QueryExt("demo", Query{Text: "there"}, 5*time.Second)
	if err != nil || len(items) != 1 || items[0].Title != "hi there CLIPBOARD" {
		t.Fatal(items, err)
	}
}
