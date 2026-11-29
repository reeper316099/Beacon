package jsonstore

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type doc struct {
	N int    `json:"n"`
	S string `json:"s"`
}

func mk(dir, name string, mod func(*Options[doc])) *File[doc] {
	o := Options[doc]{
		Path:     filepath.Join(dir, name),
		Defaults: func() doc { return doc{N: 0, S: "x"} },
		Validate: func(d *doc) error {
			if d.N < 0 {
				return errors.New("n must be >= 0")
			}
			return nil
		},
		Version: 2,
		OnError: func(error) {},
	}
	if mod != nil {
		mod(&o)
	}
	return New(o)
}

func readDisk(t *testing.T, p string) map[string]any {
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestJsonFile(t *testing.T) {
	dir := t.TempDir()
	f := mk(dir, "a.json", nil)
	if v, _ := f.Load(); v != (doc{0, "x"}) {
		t.Fatal("defaults", v)
	}
	if err := f.Set(doc{1, "y"}); err != nil {
		t.Fatal(err)
	}
	if m := readDisk(t, f.Path()); m["n"] != 1.0 || m["s"] != "y" || m["schemaVersion"] != 2.0 {
		t.Fatal(m)
	}
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatal("tmp left behind")
		}
	}

	b := mk(dir, "b.json", nil)
	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func(i int) { defer wg.Done(); b.Set(doc{i, strings.Repeat("z", i*100)}) }(i)
	}
	wg.Wait()
	if m := readDisk(t, b.Path()); m["n"] != float64(b.Data().N) {
		t.Fatal("torn or mismatched write")
	}

	c := mk(dir, "c.json", nil)
	c.Set(doc{5, "k"})
	if err := c.Set(doc{-1, "bad"}); err == nil || c.Data().N != 5 {
		t.Fatal("invalid value accepted")
	}

	d := mk(dir, "d.json", nil)
	d.Set(doc{1, "a"})
	d.Set(doc{2, "b"}) // backup now holds n:1
	os.WriteFile(d.Path(), []byte("{ not json"), 0o644)
	g := mk(dir, "d.json", nil)
	if v, _ := g.Load(); v != (doc{1, "a"}) {
		t.Fatal("restore", v)
	}
	ents, _ = os.ReadDir(dir)
	found := false
	for _, e := range ents {
		found = found || strings.HasPrefix(e.Name(), "d.json.corrupt-")
	}
	if !found {
		t.Fatal("not quarantined")
	}

	os.WriteFile(filepath.Join(dir, "e.json"), []byte(`{"count":7}`), 0o644)
	e := mk(dir, "e.json", func(o *Options[doc]) {
		o.Migrate = func(raw map[string]any, v int) map[string]any {
			if v < 2 {
				return map[string]any{"n": raw["count"]}
			}
			return raw
		}
	})
	if v, _ := e.Load(); v != (doc{7, "x"}) {
		t.Fatal("migrate", v)
	}

	h := mk(dir, "f.json", func(o *Options[doc]) { o.Backups = 2 })
	for i := 0; i < 6; i++ {
		h.Set(doc{i, "s"})
	}
	bs, _ := os.ReadDir(filepath.Join(dir, ".backups"))
	n := 0
	for _, x := range bs {
		if strings.HasPrefix(x.Name(), "f.json.") {
			n++
		}
	}
	if n != 2 {
		t.Fatal("backups", n)
	}
}
