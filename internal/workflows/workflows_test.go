package workflows

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"beacon/internal/core"
)

type fx struct {
	mu  sync.Mutex
	log []string
}

func (f *fx) add(s string) error                 { f.mu.Lock(); f.log = append(f.log, s); f.mu.Unlock(); return nil }
func (f *fx) Copy(t string) error                { return f.add("copy:" + t) }
func (f *fx) OpenURL(u string) error             { return f.add("url:" + u) }
func (f *fx) Notify(string, string) error        { return nil }
func (f *fx) ReadClipboard() (string, error)     { return "CLIP", nil }
func (f *fx) OpenPath(p string) error            { return f.add("open:" + p) }
func (f *fx) OpenDeepLink(string) error          { return nil }
func (f *fx) Reveal(string) error                { return nil }
func (f *fx) CopyImage(string) error             { return nil }
func (f *fx) BindHotkey(_, _, _, _ string) error { return nil }

func mk(t *testing.T, steps any) Workflow {
	b, _ := json.Marshal(map[string]any{"id": "a", "name": "A", "keyword": "a", "steps": steps})
	w, err := Parse(b, ".json")
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func TestParse(t *testing.T) {
	if _, err := Parse([]byte(`{"id":"a","name":"A","keyword":"a","steps":[{"kind":"wait","ms":5}]}`), ".json"); err != nil {
		t.Fatal(err)
	}
	if _, err := Parse([]byte("id: a\nname: A\nkeyword: a\nsteps:\n  - kind: copy\n    text: hi"), ".yaml"); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		`{"id":"A B","name":"x","keyword":"k","steps":[{"kind":"wait","ms":1}]}`,
		`{"id":"a","name":"x","keyword":"k","steps":[]}`,
		`{"id":"a","name":"x","keyword":"k","steps":[{"kind":"shell","cmd":"rm -rf /"}]}`,
		`{"id":"a","name":"x","keyword":"k","steps":[{"kind":"wait","ms":999999}]}`,
		`nope{`,
	} {
		if _, err := Parse([]byte(bad), ".json"); err == nil {
			t.Error("accepted", bad)
		}
	}
}

func TestRun(t *testing.T) {
	if Fill("a {x} b {y} {none}", map[string]string{"x": "1", "y": "2"}) != "a 1 b 2 {none}" {
		t.Fatal("fill")
	}
	f := &fx{}
	ctx := &core.Context{Now: time.Now, Effects: f}
	w := mk(t, []any{map[string]any{"kind": "url", "url": "https://e.com/?q={query}"}, map[string]any{"kind": "copy", "text": "{clipboard}|{query}"}})
	if err := Run(w, map[string]string{"query": "a b&c=d; rm -rf /"}, Deps{Ctx: ctx}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.log, []string{"url:https://e.com/?q=a%20b%26c%3Dd%3B%20rm%20-rf%20%2F", "copy:CLIP|a b&c=d; rm -rf /"}) {
		t.Fatal(f.log)
	}
	f.log = nil
	err := Run(mk(t, []any{map[string]any{"kind": "copy", "text": "ok"}, map[string]any{"kind": "url", "url": "javascript:alert(1)"}}), nil, Deps{Ctx: ctx})
	if err == nil || !strings.Contains(err.Error(), "step 2 (url)") || !reflect.DeepEqual(f.log, []string{"copy:ok"}) {
		t.Fatal(err, f.log)
	}
	f.log = nil
	Run(mk(t, []any{map[string]any{"kind": "copy", "text": "mac", "os": []string{"macos"}}, map[string]any{"kind": "copy", "text": "win", "os": []string{"windows"}}}), nil, Deps{Ctx: ctx, GOOS: "darwin"})
	if !reflect.DeepEqual(f.log, []string{"copy:mac"}) {
		t.Fatal(f.log)
	}
	var steps []any
	if n, err := exec.LookPath("node"); err == nil {
		steps = append(steps, map[string]any{"kind": "run", "file": n, "args": []string{"-e", `process.exit(process.argv[1] === "a; b && c" ? 0 : 9)`, "{query}"}})
	}
	steps = append(steps, map[string]any{"kind": "script", "script": "backup", "args": []string{"{query}"}})
	w = mk(t, steps)
	var ran [][]string
	if err := Run(w, map[string]string{"query": "a; b && c"}, Deps{Ctx: &core.Context{Now: time.Now},
		RunScript: func(ref string, args []string) (bool, string) {
			ran = append(ran, append([]string{ref}, args...))
			return true, ""
		}}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(ran, [][]string{{"backup", "a; b && c"}}) || !NeedsConfirm(w) {
		t.Fatal(ran)
	}
}

func TestStoreProvider(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "search.json"), []byte(`{"id":"search","name":"Search both","keyword":"sb","args":[{"name":"term","prompt":"What?"}],"steps":[{"kind":"url","url":"https://example.com/?q={term}"},{"kind":"copy","text":"searched {term}"}]}`), 0o644)
	os.WriteFile(filepath.Join(dir, "dev.yaml"), []byte("id: dev\nname: Dev setup\nkeyword: dev\nsteps:\n  - kind: run\n    file: git\n    args: [status]\n  - kind: wait\n    ms: 1\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "broken.json"), []byte(`{ "id": "x" }`), 0o644)
	s := &Store{Dir: dir}
	s.Load()
	var ids []string
	for _, w := range s.Workflows() {
		ids = append(ids, w.ID)
	}
	sort.Strings(ids)
	if !reflect.DeepEqual(ids, []string{"dev", "search"}) || !strings.Contains(s.Problems()[0], "broken.json") {
		t.Fatal(ids, s.Problems())
	}
	f := &fx{}
	ctx := &core.Context{Now: time.Now, Effects: f}
	p := NewProvider(s, nil)
	e := core.NewEngine(core.EngineOptions{Ctx: ctx})
	e.Register(p)
	run := func(q string) (out []core.ResultItem) {
		e.Search(context.Background(), q, func(b core.Batch) { out = append(out, b.Items...) })
		return
	}
	sb := run("sb cats and dogs")[0]
	if sb.Title != "Run “Search both”" || sb.Primary.Confirm {
		t.Fatal(sb)
	}
	if err := p.Activate(context.Background(), sb.ID, "", ctx); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.log, []string{"url:https://example.com/?q=cats%20and%20dogs", "copy:searched cats and dogs"}) {
		t.Fatal(f.log)
	}
	if !run("dev ")[0].Primary.Confirm || len(run("workflows ")) < 3 {
		t.Fatal("confirm / list")
	}
}
