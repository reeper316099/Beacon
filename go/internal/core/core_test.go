package core

import (
	"context"
	"errors"
	"math/rand"
	"reflect"
	"sync"
	"testing"
	"time"
)

var act = Action{ID: "open", Title: "Open", Kind: KindOpen}

func item(id string, score float64, pid string) ResultItem {
	return ResultItem{ID: id, ProviderID: pid, Title: id, Kind: "x", Score: score, Primary: act}
}

func TestParseQuery(t *testing.T) {
	q := ParseQuery("hello world", nil, nil)
	if q.Text != "hello world" || !reflect.DeepEqual(q.Terms, []string{"hello", "world"}) || q.Trigger != "" {
		t.Fatal(q)
	}
	if ParseQuery("cb", []string{"cb "}, nil).Trigger != "" || ParseQuery("cb foo", []string{"cb "}, nil).Trigger != "cb " {
		t.Fatal("trigger needs its trailing space")
	}
	if ParseQuery("CB foo", []string{"cb "}, nil).Text != "foo" {
		t.Fatal("case-insensitive trigger")
	}
	if ParseQuery("> x", []string{">", "> "}, nil).Trigger != "> " {
		t.Fatal("longest trigger wins")
	}
	q = ParseQuery(`ssh prod "weekly run" ext:pdf in:Documents`, []string{"ssh "}, nil)
	if !reflect.DeepEqual(q.Filters, map[string]string{"ext": "pdf", "in": "Documents"}) || q.Command != "prod" ||
		!reflect.DeepEqual(q.Args, []string{"weekly run"}) {
		t.Fatal(q)
	}
	if !reflect.DeepEqual(ParseQuery("foo:bar", nil, nil).Terms, []string{"foo:bar"}) ||
		!reflect.DeepEqual(ParseQuery("ext:", nil, nil).Terms, []string{"ext:"}) {
		t.Fatal("unknown key:value stays text")
	}
	if !reflect.DeepEqual(Tokenize(`a "b c" 'd e' ""`), []string{"a", "b c", "d e", ""}) {
		t.Fatal("tokenize quotes")
	}
	r := rand.New(rand.NewSource(1))
	for i := 0; i < 2000; i++ {
		b := make([]byte, r.Intn(40))
		r.Read(b)
		if q := ParseQuery(string(b), []string{"cb ", "> "}, nil); q.Raw != string(b) {
			t.Fatal("raw round-trip")
		}
	}
}

func TestFrecency(t *testing.T) {
	var now time.Time
	clock := func() time.Time { return now }
	near := func(a, b float64) bool { return a-b < 1e-6 && b-a < 1e-6 }
	f := NewFrecency(day, clock, 0, nil)
	f.Record("fi", "ff")
	if !near(f.Score("fi", "ff"), 1) {
		t.Fatal("initial")
	}
	now = now.Add(day)
	if !near(f.Score("fi", "ff"), 0.5) {
		t.Fatal("half")
	}
	now = now.Add(2 * day)
	if !near(f.Score("fi", "ff"), 0.125) {
		t.Fatal("eighth")
	}
	g := NewFrecency(0, clock, 0, nil)
	g.Record("fire", "ff")
	if g.Score("fi", "ff") <= 0 || g.Score("", "ff") <= 0 || g.Score("fz", "ff") != 0 {
		t.Fatal("prefix matching")
	}
	h := NewFrecency(0, clock, 0, nil)
	h.Record("a", "x")
	b1 := h.Boost("a", "x")
	h.Record("a", "x")
	if h.Boost("a", "x") <= b1 {
		t.Fatal("monotonic")
	}
	h.Forget("x")
	if h.Boost("a", "x") != 1 {
		t.Fatal("forget")
	}
	h.Record("a", "y")
	h.Reset()
	if len(h.Top(5)) != 0 {
		t.Fatal("reset")
	}
	c := NewFrecency(0, clock, 3, nil)
	for _, q := range []string{"a", "b", "c", "d", "e"} {
		c.Record(q, "k")
	}
	if len(c.Serialize()["k"]) != 3 {
		t.Fatal("cap")
	}
}

func TestStableList(t *testing.T) {
	ids := func(l *StableList) (out []string) {
		for _, i := range l.Items {
			out = append(out, i.ID)
		}
		return
	}
	var l StableList
	l.Merge([]ResultItem{item("a", 10, "p"), item("b", 5, "p")}, -1)
	l.Merge([]ResultItem{item("late", 100, "p")}, 0)
	if !reflect.DeepEqual(ids(&l), []string{"a", "late", "b"}) {
		t.Fatal(ids(&l))
	}
	var m StableList
	m.Merge([]ResultItem{item("a", 10, "p"), item("b", 5, "p")}, -1)
	better := item("a", 50, "p")
	better.Subtitle = "alias"
	m.Merge([]ResultItem{better}, 0)
	if !reflect.DeepEqual(ids(&m), []string{"a", "b"}) || m.Items[0].Subtitle != "alias" {
		t.Fatal("in-place upgrade")
	}
	m.Merge([]ResultItem{item("b", 1, "p")}, 0)
	if m.Items[1].Score != 5 {
		t.Fatal("lower duplicate ignored")
	}
	var d StableList
	d.Merge([]ResultItem{item("a", 1, "p")}, -1)
	d.Merge([]ResultItem{item("a", 9, "p")}, -1)
	if len(d.Items) != 1 {
		t.Fatal("dedupe")
	}
}

type fake struct {
	info  ProviderInfo
	delay time.Duration
	items []ResultItem
	err   error
}

func (f *fake) Info() ProviderInfo { return f.info }
func (f *fake) Query(ctx context.Context, _ ParsedQuery, _ *Context) ([]ResultItem, error) {
	select {
	case <-time.After(f.delay):
		return f.items, f.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func mk(id string, delay time.Duration, items []ResultItem) *fake {
	return &fake{info: ProviderInfo{ID: id, Name: id, Mode: ModeGlobal}, delay: delay, items: items}
}

func TestEngine(t *testing.T) {
	e := NewEngine(EngineOptions{Timeout: 500 * time.Millisecond})
	e.Register(mk("slow", 60*time.Millisecond, []ResultItem{item("s", 1, "slow")}))
	e.Register(mk("fast", 0, []ResultItem{item("f", 1, "fast")}))
	var order []string
	e.Search(context.Background(), "x", func(b Batch) { order = append(order, b.ProviderID) })
	if !reflect.DeepEqual(order, []string{"fast", "slow"}) {
		t.Fatal(order)
	}

	e = NewEngine(EngineOptions{Timeout: 20 * time.Millisecond})
	e.Register(mk("hang", 10*time.Second, []ResultItem{item("h", 1, "hang")}))
	st := time.Now()
	n := 0
	e.Search(context.Background(), "x", func(b Batch) { n += len(b.Items) })
	if time.Since(st) > 500*time.Millisecond || n != 0 {
		t.Fatal("timeout")
	}

	e = NewEngine(EngineOptions{Timeout: 500 * time.Millisecond})
	e.Register(mk("a", 30*time.Millisecond, []ResultItem{item("a", 1, "a")}))
	ctx, cancel := context.WithCancel(context.Background())
	got := 0
	go cancel()
	e.Search(ctx, "x", func(Batch) { got++ })
	if got != 0 {
		t.Fatal("abort must suppress batches")
	}

	e = NewEngine(EngineOptions{})
	secret := item("secret", 1, "clip")
	secret.Sensitive = true
	clip := mk("clip", 0, []ResultItem{secret})
	clip.info.Mode, clip.info.Triggers = ModePrefixOnly, []string{"cb "}
	s2 := item("s2", 1, "other")
	s2.Sensitive = true
	e.Register(clip)
	e.Register(mk("other", 0, []ResultItem{s2, item("ok", 1, "other")}))
	collect := func(q string) (ids []string) {
		e.Search(context.Background(), q, func(b Batch) {
			for _, i := range b.Items {
				ids = append(ids, i.ID)
			}
		})
		return
	}
	if !reflect.DeepEqual(collect("hi"), []string{"ok"}) || !reflect.DeepEqual(collect("cb hi"), []string{"secret"}) {
		t.Fatal("trigger / sensitive")
	}

	e = NewEngine(EngineOptions{})
	bad := mk("bad", 0, nil)
	bad.err = errors.New("boom")
	e.Register(bad)
	e.Register(mk("good", 0, []ResultItem{item("g", 1, "good")}))
	seen := map[string]string{}
	e.Search(context.Background(), "x", func(b Batch) { seen[b.ProviderID] = b.Error })
	if seen["bad"] != "boom" {
		t.Fatal("error")
	}
	if _, ok := seen["good"]; !ok {
		t.Fatal("good missing")
	}

	f := NewFrecency(0, func() time.Time { return time.Time{} }, 0, nil)
	f.Record("a", "b")
	e = NewEngine(EngineOptions{Frecency: f})
	e.Register(mk("p", 0, []ResultItem{item("a", 10, "p"), item("b", 10, "p")}))
	var ids []string
	e.Search(context.Background(), "a", func(b Batch) {
		for _, i := range b.Items {
			ids = append(ids, i.ID)
		}
	})
	if ids[0] != "b" {
		t.Fatal("frecency boost")
	}
}

type sink struct {
	mu   sync.Mutex
	msgs []ServerMessage
	ch   chan ServerMessage
}

func newSink() *sink { return &sink{ch: make(chan ServerMessage, 100)} }
func (s *sink) post(m ServerMessage) {
	s.mu.Lock()
	s.msgs = append(s.msgs, m)
	s.mu.Unlock()
	s.ch <- m
}
func (s *sink) waitDone(t *testing.T, id int) {
	for {
		select {
		case m := <-s.ch:
			if m.Type == "done" && m.ID == id {
				return
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timeout waiting for done")
		}
	}
}

func TestServiceProtocol(t *testing.T) {
	p := NewNameIndexProvider("apps", "Apps", nil, 0)
	var es []NameEntry
	for _, n := range []string{"Firefox", "Safari", "Terminal"} {
		es = append(es, NameEntry{ID: n, Title: n, Kind: "app", Primary: act})
	}
	p.Set(es)
	e := NewEngine(EngineOptions{})
	e.Register(p)
	s := newSink()
	svc := Attach(e, s.post, ServiceHooks{})
	svc.Handle(ClientMessage{Type: "query", ID: 1, Text: "fir"})
	svc.Handle(ClientMessage{Type: "query", ID: 2, Text: "fire"})
	s.waitDone(t, 2)
	svc.Close()
	found := false
	s.mu.Lock()
	for _, m := range s.msgs {
		if m.Type == "batch" && m.ID == 2 && len(m.Items) > 0 && m.Items[0].Title == "Firefox" {
			found = true
		}
	}
	s.mu.Unlock()
	if !found {
		t.Fatal("no Firefox batch for id 2")
	}
}

func TestServiceInvalidateReruns(t *testing.T) {
	p := NewNameIndexProvider("apps", "Apps", nil, 0)
	e := NewEngine(EngineOptions{})
	e.Register(p)
	s := newSink()
	svc := Attach(e, s.post, ServiceHooks{})
	svc.Handle(ClientMessage{Type: "query", ID: 7, Text: "fire"})
	s.waitDone(t, 7)
	p.Set([]NameEntry{{ID: "ff", Title: "Firefox", Kind: "app", Primary: act}})
	e.Invalidate()
	s.waitDone(t, 7)
	var ids []int
	s.mu.Lock()
	for _, m := range s.msgs {
		if m.Type == "batch" && len(m.Items) > 0 && m.Items[0].Title == "Firefox" {
			ids = append(ids, m.ID)
		}
	}
	s.mu.Unlock()
	if !reflect.DeepEqual(ids, []int{7}) {
		t.Fatal(ids)
	}
	svc.Close()
	e.Invalidate() // detached: no further work, no panic
}
