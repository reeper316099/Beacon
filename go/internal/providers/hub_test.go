package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"beacon/internal/core"
	"beacon/internal/jsonstore"
)

func j(v any) string { b, _ := json.Marshal(v); return string(b) }

type M = map[string]any
type A = []any

func page(fm [][2]any, body string) string {
	var b strings.Builder
	b.WriteString("---\n")
	for _, kv := range fm {
		fmt.Fprintf(&b, "%s: %s\n", kv[0], j(kv[1]))
	}
	return b.String() + "---\n" + body + "\n"
}

func hubFixture(t *testing.T) string {
	root := t.TempDir()
	body := "BODY_SECRET text"
	writeTree(t, root, map[string]string{
		"lk/meta.json":            j(M{"schemaVersion": 1}),
		"lk/config/settings.json": j(M{"labelOverrides": M{"extra1": "Left off"}}),
		"lk/data/reading/romance.json": j(A{
			M{"id": "e1", "library": "reading", "title": "Moonlit Garden", "altTitles": A{"Garden of the Moon"}, "status": "in_progress",
				"current": M{"raw": "Ch 120"}, "consumedUpTo": M{"raw": "Ch 118"}, "notes": M{"extra1": "ch 118 page 4"}},
			M{"id": "e2", "library": "reading", "title": "Broken", "status": "planned"}, M{"nope": true}, "junk"}),
		"lk/data/watching/bad.json":    "{ not json",
		"lk/data/watching/future.json": j(M{"schemaVersion": 99, "items": A{M{"id": "z", "title": "FUTURE_TITLE"}}}),
		"ck/data/commands/files.json": j(M{"schemaVersion": 1, "data": M{"items": A{
			M{"id": "c1", "name": "tar", "title": "tar", "syntax": "tar -czvf archive.tar.gz <dir>", "whatItDoes": "Archive files", "risk": "safe",
				"examples": A{M{"command": "tar -xzf a.tar.gz", "description": "extract"}}, "options": A{M{"flag": "-z", "meaning": "gzip"}}},
			M{"id": "c2", "name": "dd", "syntax": "dd if=<in> of=<out>", "risk": "destructive"},
			M{"id": "c3", "name": "old", "syntax": "old", "archived": true}}}}),
		"ck/data/labs/htb.json": j(M{"schemaVersion": 1, "data": M{"items": A{M{"id": "l1", "title": "Lame", "platform": "HTB", "status": "Completed",
			"writeup": "LAB_WRITEUP_SECRET flag{abc}", "writeupPrivate": true}}}}),
		"ck/data/concepts/net.json":       j(M{"schemaVersion": 1, "data": M{"items": A{M{"id": "k1", "title": "Subnetting", "difficulty": "Medium"}}}}),
		"ck-enc/vault.json":               j(M{"salt": "x"}),
		"ck-enc/data/commands/files.json": "CKENC1B\x00garbage",
		"wl/worlds/demo/world.json": j(M{"name": "Demo World", "slug": "demo", "continuities": A{M{"id": "main", "isPrimary": true}},
			"sources":  A{M{"id": "wn", "continuityId": "main"}},
			"arcs":     A{M{"id": "a1", "order": 1, "ranges": M{"wn": M{"from": 0, "to": 10}}}, M{"id": "a2", "order": 2, "ranges": M{"wn": M{"from": 11, "to": 50}}}},
			"progress": M{"sources": M{"wn": 10}, "showAll": true, "revealed": A{"p-gated"}}}),
		"wl/worlds/demo/pages/character/hero.md":      page([][2]any{{"id", "p-hero"}, {"type", "character"}, {"title", "Public Hero"}, {"slug", "hero"}, {"aliases", A{"The Chosen"}}}, body),
		"wl/worlds/demo/pages/character/open-gate.md": page([][2]any{{"id", "p-open"}, {"type", "character"}, {"title", "Early Reveal"}, {"slug", "open-gate"}, {"reveal", M{"sourceId": "wn", "at": 5}}}, body),
		"wl/worlds/demo/pages/character/gated.md":     page([][2]any{{"id", "p-gated"}, {"type", "character"}, {"title", "SECRET_TITLE_GATED"}, {"slug", "gated"}, {"aliases", A{"SECRET_ALIAS"}}, {"reveal", M{"sourceId": "wn", "at": 50}}}, body),
		"wl/worlds/demo/pages/character/arc-gated.md": page([][2]any{{"id", "p-arc"}, {"type", "character"}, {"title", "SECRET_ARC_TITLE"}, {"slug", "arc-gated"}, {"reveal", M{"arcId": "a2"}}}, body),
		"wl/worlds/demo/pages/character/weird.md":     page([][2]any{{"id", "p-weird"}, {"type", "character"}, {"title", "SECRET_WEIRD_GATE"}, {"slug", "weird"}, {"reveal", "someday"}}, body),
		"wl/worlds/demo/pages/character/dm.md":        page([][2]any{{"id", "p-dm"}, {"type", "character"}, {"title", "SECRET_DM_PAGE"}, {"slug", "dm"}, {"dmOnly", true}}, body),
		"wl/worlds/demo/pages/character/redir.md":     page([][2]any{{"id", "p-redir"}, {"type", "character"}, {"title", "SECRET_REDIRECT"}, {"slug", "redir"}, {"redirectsTo", "p-gated"}}, body),
		"wl/worlds/demo/pages/character/broken.md":    "no frontmatter SECRET_BROKEN",
		"wl/worlds/noprogress/world.json":             "{ broken",
		"wl/worlds/noprogress/pages/x/p.md":           page([][2]any{{"id", "q"}, {"type", "x"}, {"title", "SECRET_UNKNOWN_WORLD"}, {"slug", "p"}}, body),
		"cp/data/classes/fall.json":                   j(M{"schemaVersion": 1, "items": A{M{"id": "cl1", "name": "Biology", "code": "BIOL 1610", "gradingSchemeId": "g"}}}),
		"cp/data/assignments/fall/biol.json": j(M{"schemaVersion": 1, "items": A{
			M{"id": "a1", "classId": "cl1", "title": "Lab report 3", "status": "in_progress", "due": "2026-10-27", "score": M{"earned": 87.3123}, "weight": 17.77, "pointsPossible": 313, "quickNotes": "GRADE_NOTE_SECRET"},
			M{"id": "a2", "classId": "cl1", "title": "Overdue essay", "status": "not_started", "due": "2026-10-20", "score": 91.4567},
			M{"id": "a3", "classId": "cl1", "title": "Finished quiz", "status": "complete", "due": "2026-10-25", "score": 99.9999},
			M{"id": "a4", "classId": "cl1", "title": "Far future project", "status": "not_started", "due": "2027-03-01"},
			M{"id": "a5", "classId": "cl1", "title": "Next week reading response", "status": "not_started", "due": "2026-11-02"}}}),
		"cp/data/assignments/fall/enc.json": `{"classpad":"enc1","iv":"x","tag":"y","data":"z"}`,
		"cp/data/tasks/tasks.json":          j(M{"schemaVersion": 1, "items": A{M{"id": "t1", "title": "Study for midterm", "date": "2026-10-27", "done": false}, M{"id": "t2", "title": "Done task", "done": true}}}),
		"cp/data/notes/biol/entropy.md":     "---\nid: n1\ntitle: Entropy basics\nclassId: cl1\n---\nNOTE_BODY_SECRET 99.5%\n",
	})
	return root
}

var hubNow = time.Date(2026, 10, 27, 12, 0, 0, 0, time.Local)

func titlesOf(items []HubItem) (out []string) {
	for _, i := range items {
		out = append(out, i.Title)
	}
	return
}

func findItem(items []HubItem, title string) *HubItem {
	for i := range items {
		if items[i].Title == title {
			return &items[i]
		}
	}
	return nil
}

func TestHubAdapters(t *testing.T) {
	root := hubFixture(t)
	load := func(a SourceAdapter, dir string, spoilers bool) LoadResult {
		return a.Load(filepath.Join(root, dir), LoadOptions{Now: hubNow, ShowSpoilers: spoilers})
	}
	r := load(Lorekeeper, "lk", false)
	e := findItem(r.Items, "Moonlit Garden")
	if e.Subtitle != "Reading · in progress · at Ch 120" || !reflect.DeepEqual(e.Keywords, []string{"Garden of the Moon"}) ||
		!strings.Contains(e.Preview.Value, "Left off: ch 118 page 4") || !strings.Contains(j(e.Actions), "Left off") {
		t.Fatal(e)
	}
	if !reflect.DeepEqual(titlesOf(r.Items), []string{"Moonlit Garden", "Broken"}) || !strings.Contains(j(r.Warnings), "bad.json") ||
		!strings.Contains(j(r.Warnings), "newer schema") || strings.Contains(j(r), "FUTURE_TITLE") {
		t.Fatal(titlesOf(r.Items), r.Warnings)
	}

	r = load(Cipherkeep, "ck", false)
	tar := findItem(r.Items, "tar")
	if tar.Primary.Kind != core.KindCopy || tar.Primary.Payload != (TextPayload{"tar -czvf archive.tar.gz <dir>"}) ||
		!strings.Contains(j(tar.Actions), "tar -xzf a.tar.gz") || !strings.Contains(tar.Preview.Value, "Archive files") {
		t.Fatal(tar)
	}
	if !strings.Contains(findItem(r.Items, "dd").Subtitle, "destructive") || findItem(r.Items, "old") != nil ||
		findItem(r.Items, "Lame").Subtitle != "Lab · HTB · Completed" || strings.Contains(j(r), "LAB_WRITEUP_SECRET") || strings.Contains(j(r), "flag{") {
		t.Fatal(titlesOf(r.Items))
	}
	r = load(Cipherkeep, "ck-enc", false)
	if len(r.Items) != 0 || !strings.Contains(r.Warnings[0], "encryption is on") {
		t.Fatal(r)
	}

	secrets := []string{"SECRET_TITLE_GATED", "SECRET_ALIAS", "SECRET_ARC_TITLE", "SECRET_WEIRD_GATE", "SECRET_DM_PAGE", "SECRET_REDIRECT", "SECRET_BROKEN", "SECRET_UNKNOWN_WORLD", "BODY_SECRET"}
	r = load(Worldloom, "wl", false)
	ts := titlesOf(r.Items)
	sort.Strings(ts)
	if !reflect.DeepEqual(ts, []string{"Early Reveal", "Public Hero"}) || !reflect.DeepEqual(findItem(r.Items, "Public Hero").Keywords, []string{"The Chosen"}) {
		t.Fatal(ts)
	}
	for _, s := range secrets {
		if strings.Contains(j(r.Items), s) || strings.Contains(j(r.Warnings), s) {
			t.Fatal("leak", s)
		}
	}
	r = load(Worldloom, "wl", true)
	ts = titlesOf(r.Items)
	if !slices.Contains(ts, "SECRET_TITLE_GATED") || !slices.Contains(ts, "SECRET_ARC_TITLE") || slices.Contains(ts, "SECRET_DM_PAGE") || strings.Contains(j(r.Items), "BODY_SECRET") {
		t.Fatal("control", ts)
	}

	grades := []string{"87.3123", "91.4567", "99.9999", "17.77", "313", "GRADE_NOTE_SECRET", "NOTE_BODY_SECRET", "99.5"}
	r = load(Classpad, "cp", false)
	ts = titlesOf(r.Items)
	sort.Strings(ts)
	if !reflect.DeepEqual(ts, []string{"Entropy basics", "Lab report 3", "Next week reading response", "Overdue essay", "Study for midterm"}) {
		t.Fatal(ts)
	}
	if findItem(r.Items, "Lab report 3").Subtitle != "BIOL 1610 · due today" || !findItem(r.Items, "Overdue essay").Today {
		t.Fatal(r.Items)
	}
	for _, s := range grades {
		if strings.Contains(j(r), s) {
			t.Fatal("grade leak", s)
		}
	}
	if !strings.Contains(j(r.Warnings), "encrypted") && !strings.Contains(j(r.Warnings), "skipped") {
		t.Fatal(r.Warnings)
	}
}

func integrations(t *testing.T, root, name string, v IntegrationsFile) *jsonstore.File[IntegrationsFile] {
	f := jsonstore.New(jsonstore.Options[IntegrationsFile]{Path: filepath.Join(root, name), Defaults: func() IntegrationsFile { return IntegrationsFile{} }})
	if err := f.Set(v); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestHubEndToEnd(t *testing.T) {
	root := hubFixture(t)
	secrets := []string{"SECRET_TITLE_GATED", "SECRET_ALIAS", "SECRET_ARC_TITLE", "SECRET_WEIRD_GATE", "SECRET_DM_PAGE", "SECRET_REDIRECT", "SECRET_BROKEN", "SECRET_UNKNOWN_WORLD", "BODY_SECRET"}
	cfg := integrations(t, root, "int-wl.json", IntegrationsFile{"worldloom": {Enabled: true, DeepLinks: true, Dir: filepath.Join(root, "wl")}})
	e := core.NewEngine(core.EngineOptions{})
	e.Register(NewHubSource(Worldloom, cfg))
	var seen []core.ResultItem
	for _, q := range []string{"", "secret", "SECRET_TITLE", "secret_alias", "gated", "hero", "wl secret", "wl ", "chosen", "body", "dm", "redirect", "arc", "weird", "unknown", "hero"} {
		seen = append(seen, search(e, q)...)
	}
	if len(seen) == 0 {
		t.Fatal("nothing found")
	}
	for _, s := range secrets {
		if strings.Contains(j(seen), s) {
			t.Fatal("leak", s)
		}
	}

	grades := []string{"87.3123", "91.4567", "99.9999", "17.77", "313", "GRADE_NOTE_SECRET", "NOTE_BODY_SECRET", "99.5"}
	cfg = integrations(t, root, "int-cp.json", IntegrationsFile{"classpad": {Enabled: true, DeepLinks: true, Dir: filepath.Join(root, "cp")}})
	e = core.NewEngine(core.EngineOptions{})
	cp := NewHubSource(Classpad, cfg)
	cp.Now = func() time.Time { return hubNow }
	e.Register(cp)
	var empty []string
	for _, i := range search(e, "") {
		empty = append(empty, i.Title)
	}
	sort.Strings(empty)
	if !reflect.DeepEqual(empty, []string{"Lab report 3", "Overdue essay", "Study for midterm"}) {
		t.Fatal(empty)
	}
	var all []core.ResultItem
	for _, q := range []string{"lab", "essay", "cp ", "cp biol", "entropy", "grade", "score"} {
		all = append(all, search(e, q)...)
	}
	for _, s := range grades {
		if strings.Contains(j(all), s) {
			t.Fatal("grade leak", s)
		}
	}
	for _, i := range all {
		if i.Title == "Lab report 3" && (i.Primary.Kind != core.KindDeeplink || i.Primary.Payload != (URLPayload{"classpad://open?type=assignment&id=a1"})) {
			t.Fatal(i.Primary)
		}
	}
}

func TestHubSetup(t *testing.T) {
	root := hubFixture(t)
	cfg := integrations(t, root, "int-all.json", IntegrationsFile{
		"lorekeeper": {Dir: filepath.Join(root, "lk")},
		"cipherkeep": {Dir: filepath.Join(root, "ck")},
	})
	providers := map[string]*HubSourceProvider{"lorekeeper": NewHubSource(Lorekeeper, cfg), "cipherkeep": NewHubSource(Cipherkeep, cfg)}
	setup := NewHubSetup([]SourceAdapter{Lorekeeper, Cipherkeep}, cfg, providers)
	fx := &fx{}
	pc := &core.Context{Now: time.Now, Effects: fx}
	e := core.NewEngine(core.EngineOptions{Ctx: pc})
	e.Register(setup)
	e.Register(providers["lorekeeper"])
	e.Register(providers["cipherkeep"])
	if r := search(e, "moonlit"); len(r) != 0 {
		t.Fatal("read while disabled", r)
	}
	var enable core.ResultItem
	for _, i := range search(e, "hub ") {
		if i.ID == "hub:lorekeeper" {
			enable = i
		}
	}
	if enable.Primary.ID != "enable" || !enable.Primary.Confirm {
		t.Fatal(enable.Primary)
	}
	ctx := context.Background()
	setup.Activate(ctx, enable.ID, "", pc)
	hits := search(e, "moonlit")
	if len(hits) == 0 || hits[0].Title != "Moonlit Garden" || (hits[0].Primary.Kind != core.KindRun && hits[0].Primary.Kind != core.KindDeeplink) ||
		!slices.ContainsFunc(hits[0].Actions, func(a core.Action) bool { return a.ID == "copy-link" }) {
		t.Fatal(hits)
	}
	setup.Activate(ctx, "hub:cipherkeep", "", pc)
	tar := search(e, "cmd tar")[0]
	if tar.Title != "tar" {
		t.Fatal(tar)
	}
	providers["cipherkeep"].Activate(ctx, tar.ID, "", pc)
	if fx.last() != "tar -czvf archive.tar.gz <dir>" {
		t.Fatal(fx.last())
	}
	search(e, "hub ")
	setup.Activate(ctx, "hub:lorekeeper", "", pc)
	if r := search(e, "moonlit"); len(r) != 0 {
		t.Fatal("disable did not clear", r)
	}
}
