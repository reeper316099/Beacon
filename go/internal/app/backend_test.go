package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"beacon/internal/apps"
	"beacon/internal/core"
)

type fx struct {
	mu     sync.Mutex
	copied []string
}

func (f *fx) Copy(s string) error {
	f.mu.Lock()
	f.copied = append(f.copied, s)
	f.mu.Unlock()
	return nil
}
func (f *fx) OpenURL(string) error               { return nil }
func (f *fx) Notify(string, string) error        { return nil }
func (f *fx) ReadClipboard() (string, error)     { return "", nil }
func (f *fx) OpenPath(string) error              { return nil }
func (f *fx) OpenDeepLink(string) error          { return nil }
func (f *fx) Reveal(string) error                { return nil }
func (f *fx) CopyImage(string) error             { return nil }
func (f *fx) BindHotkey(_, _, _, _ string) error { return nil }

func TestBackend(t *testing.T) {
	dir := t.TempDir()
	fixture := filepath.Join(dir, "apps.json")
	b, _ := json.Marshal([]apps.AppEntry{{ID: "/Applications/Firefox.app", Name: "Firefox", Keywords: []string{}, Launch: apps.LaunchSpec{File: "open", Args: []string{"x"}}, Source: "/Applications", Actions: []apps.AppAction{}}})
	os.WriteFile(fixture, b, 0o644)
	os.MkdirAll(filepath.Join(dir, "home"), 0o755)
	os.WriteFile(filepath.Join(dir, "home", "report.txt"), []byte("x"), 0o644)
	os.MkdirAll(filepath.Join(dir, "data", "config"), 0o755)
	os.WriteFile(filepath.Join(dir, "data", "config", "files.json"), []byte(`{"source":"builtin","roots":["`+filepath.ToSlash(filepath.Join(dir, "home"))+`"],"maxFiles":1000}`), 0o644)
	indexed := make(chan int, 1)
	be, err := New(Options{DataDir: filepath.Join(dir, "data"), CacheDir: filepath.Join(dir, "cache"), Effects: &fx{}, AppsFixture: fixture,
		OnIndexed: func(n int, _ int64) { indexed <- n }})
	if err != nil {
		t.Fatal(err)
	}
	defer be.Close()
	var mu sync.Mutex
	var msgs []core.ServerMessage
	done := make(chan int, 10)
	svc := be.Attach(func(m core.ServerMessage) {
		mu.Lock()
		msgs = append(msgs, m)
		mu.Unlock()
		if m.Type == "done" {
			done <- m.ID
		}
	})
	defer svc.Close()
	svc.Handle(core.ClientMessage{Type: "query", ID: 1, Text: "fire"}) // may run before the index is ready
	select {
	case n := <-indexed:
		if n != 1 {
			t.Fatal(n)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("not indexed")
	}
	found := false
	for deadline := time.Now().Add(5 * time.Second); !found && time.Now().Before(deadline); {
		select {
		case <-done:
		case <-time.After(100 * time.Millisecond):
		}
		mu.Lock()
		for _, m := range msgs {
			for _, i := range m.Items {
				found = found || (m.ID == 1 && i.Title == "Firefox")
			}
		}
		mu.Unlock()
	}
	if !found {
		t.Fatal("Firefox never arrived for the query typed before indexing")
	}
	var calc []any
	for _, r := range be.HeadlessQuery("23*1.08") {
		calc = append(calc, r)
	}
	if j, _ := json.Marshal(calc); !strings.Contains(string(j), `"title":"24.84"`) {
		t.Fatal(string(j))
	}
	time.Sleep(300 * time.Millisecond) // let the background file index finish
	for deadline := time.Now().Add(5 * time.Second); be.FilesStatus().Size == 0 && time.Now().Before(deadline); {
		time.Sleep(50 * time.Millisecond)
	}
	if j, _ := json.Marshal(be.HeadlessQuery("report")); !strings.Contains(string(j), "report.txt") {
		t.Fatal(string(j), be.FilesStatus())
	}
	if r := be.HeadlessRun("nope", nil); r.OK || !strings.Contains(r.Error, "no script") {
		t.Fatal(r)
	}
	if s, _ := SettingsFile(filepath.Join(dir, "data")).Load(); s.Hotkey != "Alt+Space" || s.Display != "cursor" {
		t.Fatal(s)
	}
}
