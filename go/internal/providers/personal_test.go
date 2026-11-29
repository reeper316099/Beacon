package providers

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"beacon/internal/core"
	"beacon/internal/jsonstore"
)

const day = 24 * time.Hour

func texts(es []ClipEntry) (out []string) {
	for _, e := range es {
		out = append(out, e.Text)
	}
	return
}

func TestClipboardStore(t *testing.T) {
	dir := t.TempDir()
	clock := time.UnixMilli(1_000_000)
	mk := func(o ClipboardOptions) *ClipboardStore {
		o.Path = filepath.Join(dir, strings.ReplaceAll(t.Name(), "/", "_")+time.Now().Format("150405.000000000")+".jsonl")
		o.Now = func() time.Time { return clock }
		return NewClipboardStore(o)
	}
	s := mk(ClipboardOptions{})
	s.AddText("a", false)
	s.AddText("b", false)
	s.AddText("a", false)
	if !reflect.DeepEqual(texts(s.List()), []string{"a", "b"}) {
		t.Fatal(texts(s.List()))
	}
	s = mk(ClipboardOptions{Ignore: []*regexp.Regexp{regexp.MustCompile(`^sk-[A-Za-z0-9]{10,}$`)}, MaxTextBytes: 10})
	if s.AddText("sk-abcdefghijkl", false) != nil || s.AddText("hunter2", true) != nil || s.AddText("   ", false) != nil || s.AddText(strings.Repeat("x", 11), false) != nil {
		t.Fatal("should ignore")
	}
	s.SetPaused(true)
	if s.AddText("ok", false) != nil {
		t.Fatal("paused")
	}
	s.SetPaused(false)
	if s.AddText("ok", false) == nil || len(s.List()) != 1 {
		t.Fatal("ok")
	}
	s = mk(ClipboardOptions{MaxItems: 3, Retention: 7 * day})
	s.AddText("keep", false)
	s.TogglePin(s.List()[0].ID)
	for _, x := range []string{"1", "2", "3", "4"} {
		clock = clock.Add(time.Second)
		s.AddText(x, false)
	}
	if !reflect.DeepEqual(texts(s.List()), []string{"keep", "4", "3", "2"}) {
		t.Fatal(texts(s.List()))
	}
	clock = clock.Add(8 * day)
	s.Prune()
	if !reflect.DeepEqual(texts(s.List()), []string{"keep"}) {
		t.Fatal(texts(s.List()))
	}
	s = mk(ClipboardOptions{})
	s.AddText("x", false)
	s.AddImage("abc", 100, false)
	s.Flush()
	s2 := NewClipboardStore(ClipboardOptions{Path: s.o.Path, Now: func() time.Time { return clock }})
	s2.Load()
	if len(s2.List()) != 2 {
		t.Fatal("reload", s2.List())
	}
	if !reflect.DeepEqual(s.Wipe(), []string{"abc"}) {
		t.Fatal("wipe")
	}
	s.Flush()
	if b, _ := os.ReadFile(s.o.Path); strings.TrimSpace(string(b)) != "" {
		t.Fatal("not wiped on disk")
	}
	s = mk(ClipboardOptions{})
	s.AddText("secret-ish note", false)
	e := core.NewEngine(core.EngineOptions{Ctx: &core.Context{Now: func() time.Time { return clock }}})
	e.Register(NewClipboard(s, nil))
	if r := search(e, "secret"); len(r) != 0 {
		t.Fatal("clipboard in global list")
	}
	r := search(e, "cb secret")
	if len(r) == 0 || !r[0].Sensitive || !strings.Contains(r[0].Title, "secret-ish") {
		t.Fatal(r)
	}
}

func TestSnippets(t *testing.T) {
	out := ExpandSnippet("Hi {prompt:name}, {date:YYYY-MM-DD HH:mm} — {clipboard}{cursor} {unknown}",
		time.Date(2026, 1, 5, 9, 7, 0, 0, time.Local), "CLIP", map[string]string{"name": "Ben"})
	if out != "Hi Ben, 2026-01-05 09:07 — CLIP {unknown}" {
		t.Fatal(out)
	}
	file := jsonstore.New(jsonstore.Options[[]Snippet]{Path: filepath.Join(t.TempDir(), "snip.json"), Defaults: func() []Snippet { return []Snippet{} }})
	fx := &fxClip{}
	pc := &core.Context{Now: func() time.Time { return time.Date(2026, 1, 5, 0, 0, 0, 0, time.Local) }, Effects: fx}
	e := core.NewEngine(core.EngineOptions{Ctx: pc})
	p := NewSnippets(file)
	e.Register(p)
	mkr := search(e, "snip new Greeting :: Hello {prompt:who} on {date:DD/MM}")[0]
	if err := p.Activate(context.Background(), mkr.ID, "", pc); err != nil || len(file.Data()) != 1 {
		t.Fatal(err, file.Data())
	}
	hit := search(e, "snip greet who=Ada")[0]
	if strings.Contains(hit.Subtitle, "needs") {
		t.Fatal(hit.Subtitle)
	}
	p.Activate(context.Background(), hit.ID, "", pc)
	if fx.last() != "Hello Ada on 05/01" {
		t.Fatal(fx.last())
	}
	needs := search(e, "snip greet")[0]
	if !strings.Contains(needs.Subtitle, "who=") {
		t.Fatal(needs.Subtitle)
	}
	p.Activate(context.Background(), needs.ID, "delete", pc)
	if len(file.Data()) != 0 {
		t.Fatal("not deleted")
	}
}

type fxClip struct{ fx }

func (f *fxClip) ReadClipboard() (string, error) { return "C", nil }

func TestNotesTodos(t *testing.T) {
	now := time.Date(2026, 6, 15, 0, 0, 0, 0, time.Local)
	for in, want := range map[string][2]string{"pay rent due:tomorrow": {"pay rent", "2026-06-16"}, "call mom !today": {"call mom", "2026-06-15"},
		"x !2026-07-01": {"x", "2026-07-01"}, "plain": {"plain", ""}} {
		if text, due := ParseTodo(in, now); text != want[0] || due != want[1] {
			t.Error(in, text, due)
		}
	}
	td := func(id, due string, done bool) Todo { return Todo{ID: id, Text: id, Done: done, Due: due} }
	var ids []string
	for _, x := range DueToday([]Todo{td("a", "2026-06-14", false), td("b", "2026-06-15", false), td("c", "2026-06-16", false), td("d", "2026-06-15", true), td("e", "", false)}, now) {
		ids = append(ids, x.ID)
	}
	if !reflect.DeepEqual(ids, []string{"a", "b"}) {
		t.Fatal(ids)
	}
	dir := t.TempDir()
	tf := jsonstore.New(jsonstore.Options[[]Todo]{Path: filepath.Join(dir, "todos.json"), Defaults: func() []Todo { return []Todo{} }})
	nf := jsonstore.New(jsonstore.Options[[]Note]{Path: filepath.Join(dir, "notes.json"), Defaults: func() []Note { return []Note{} }})
	pc := &core.Context{Now: func() time.Time { return now }}
	e := core.NewEngine(core.EngineOptions{Ctx: pc})
	todos, notes := NewTodos(tf), NewNotes(nf)
	e.Register(todos)
	e.Register(notes)
	todos.Activate(context.Background(), search(e, "todo buy milk due:today")[0].ID, "", pc)
	if d := tf.Data(); len(d) != 1 || d[0].Text != "buy milk" || d[0].Due != "2026-06-15" || d[0].Done {
		t.Fatal(d)
	}
	listed := search(e, "todo ")[0]
	if listed.Title != "○ buy milk" {
		t.Fatal(listed.Title)
	}
	todos.Activate(context.Background(), listed.ID, "", pc)
	if !tf.Data()[0].Done {
		t.Fatal("toggle")
	}
	notes.Activate(context.Background(), search(e, "note remember the milk")[0].ID, "", pc)
	if nf.Data()[0].Text != "remember the milk" {
		t.Fatal(nf.Data())
	}
}

func TestPinsAliases(t *testing.T) {
	dir := t.TempDir()
	it := func(id string) core.ResultItem {
		return core.ResultItem{ID: id, ProviderID: "apps", Title: id, Kind: "app", Score: 10, Primary: core.Action{ID: "launch", Title: "Open", Kind: core.KindOpen}}
	}
	pins := &PinStore{File: jsonstore.New(jsonstore.Options[PinList]{Path: filepath.Join(dir, "pins.json"), Defaults: func() PinList { return PinList{} }})}
	if on, _ := pins.Toggle(it("Firefox")); !on {
		t.Fatal("pin")
	}
	sec := it("secret")
	sec.Sensitive = true
	if on, _ := pins.Toggle(sec); on {
		t.Fatal("sensitive pinned")
	}
	e := core.NewEngine(core.EngineOptions{})
	e.Register(NewPins(pins))
	if r := search(e, ""); len(r) != 1 || r[0].ID != "Firefox" {
		t.Fatal(r)
	}
	if on, _ := pins.Toggle(it("Firefox")); on {
		t.Fatal("unpin")
	}
	af := jsonstore.New(jsonstore.Options[AliasMap]{Path: filepath.Join(dir, "aliases.json"), Defaults: func() AliasMap { return AliasMap{} }})
	pc := &core.Context{Now: time.Now}
	e = core.NewEngine(core.EngineOptions{Ctx: pc})
	bind := NewBind("alias", "Alias", af, func(t string) *core.ResultItem {
		if t == "firefox" {
			x := it("Firefox")
			return &x
		}
		return nil
	})
	e.Register(bind)
	e.Register(NewAliases(af))
	mk := search(e, "alias ff firefox")[0]
	if !strings.Contains(mk.Title, "Firefox") {
		t.Fatal(mk.Title)
	}
	if err := bind.Activate(context.Background(), mk.ID, "", pc); err != nil {
		t.Fatal(err)
	}
	hit := search(e, "ff")
	if len(hit) != 1 || hit[0].ProviderID != "apps" || hit[0].ID != "Firefox" || hit[0].Score < 5000 {
		t.Fatal(hit)
	}
	if r := search(e, "alias zz nothing"); !strings.Contains(r[0].Title, "No result") {
		t.Fatal(r)
	}
	// pins/aliases survive a reload: payloads come back as JSON maps and still run
	af2 := jsonstore.New(jsonstore.Options[AliasMap]{Path: filepath.Join(dir, "aliases.json"), Defaults: func() AliasMap { return AliasMap{} }})
	af2.Load()
	if af2.Data()["ff"].Title != "Firefox" {
		t.Fatal(af2.Data())
	}
}
