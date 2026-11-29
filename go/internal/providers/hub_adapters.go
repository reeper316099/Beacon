package providers

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"beacon/internal/core"
)

func deeplinkOpen(app, scheme string, params ...[2]string) core.Action {
	return core.Action{ID: "open", Title: "Open in " + app, Kind: core.KindDeeplink, Payload: URLPayload{DeepLink(scheme, "open", params...)}}
}

func obj(v any) map[string]any { m, _ := v.(map[string]any); return m }

// ---------- Lorekeeper ----------

const lorekeeperSchema = 1

// Lorekeeper (read-only): titles, status, progress and the "left off" bookmark.
var Lorekeeper = SourceAdapter{
	ID: "lorekeeper", Name: "Lorekeeper", Scheme: "lorekeeper", Triggers: []string{"lk ", "lore "},
	DataDirEnv: "LOREKEEPER_DATA_DIR", FolderName: "Lorekeeper",
	Load: func(dir string, _ LoadOptions) LoadResult {
		var r LoadResult
		if meta, why := readJSON(filepath.Join(dir, "meta.json")); why == "" {
			if sv, ok := obj(meta)["schemaVersion"].(float64); ok && sv > lorekeeperSchema+3 {
				r.Warnings = append(r.Warnings, "Lorekeeper data is from a much newer version; some entries may be skipped")
			}
		}
		// Entry labels: the app can rename "extra1" (default: "Left off").
		leftOffLabel := "Left off"
		if s, why := readJSON(filepath.Join(dir, "config", "settings.json")); why == "" {
			if l := str(obj(obj(s)["labelOverrides"])["extra1"]); l != "" {
				leftOffLabel = l
			}
		}
		for _, file := range listFiles(filepath.Join(dir, "data"), ".json") {
			v, why := readJSON(file)
			if why != "" {
				r.Warnings = append(r.Warnings, fmt.Sprintf("skipped %s (%s)", relTo(dir, file), why))
				continue
			}
			entries, sv, hasV := unwrapItems(v)
			if hasV && sv > lorekeeperSchema+3 {
				r.Warnings = append(r.Warnings, fmt.Sprintf("skipped %s (newer schema)", relTo(dir, file)))
				continue
			}
			for _, e := range entries {
				o := obj(e)
				id, title := str(o["id"]), str(o["title"])
				if o == nil || id == "" || title == "" {
					continue
				}
				status := strings.ReplaceAll(str(o["status"]), "_", " ")
				leftOff := str(obj(o["notes"])["extra1"])
				progress := str(obj(o["current"])["raw"])
				upTo := str(obj(o["consumedUpTo"])["raw"])
				lib := ""
				switch o["library"] {
				case "watching":
					lib = "Watching"
				case "reading":
					lib = "Reading"
				}
				at := ""
				if progress != "" {
					at = "at " + progress
				}
				pv := []string{"# " + title}
				if status != "" {
					pv = append(pv, "Status: "+status)
				}
				if progress != "" {
					pv = append(pv, "Current: "+progress)
				}
				if upTo != "" {
					pv = append(pv, "Consumed up to: "+upTo)
				}
				var acts []core.Action
				if leftOff != "" {
					pv = append(pv, leftOffLabel+": "+leftOff)
					acts = append(acts, CopyAction(leftOff, "Copy “"+leftOffLabel+"”"))
				}
				acts = append(acts, CopyAction(title, "Copy title"))
				r.Items = append(r.Items, HubItem{ID: "lk:" + id, Title: title, Subtitle: joinNonEmpty(" · ", lib, status, at),
					Kind: "lorekeeper", Keywords: strs(o["altTitles"]), Primary: deeplinkOpen("Lorekeeper", "lorekeeper", [2]string{"id", id}),
					Actions: acts, Preview: &core.Preview{Type: "markdown", Value: strings.Join(pv, "\n\n")}})
			}
		}
		return r
	},
}

// ---------- Cipherkeep ----------

const cipherkeepSchema = 1

func ckOpen(typ, id string) core.Action {
	return deeplinkOpen("Cipherkeep", "cipherkeep", [2]string{"type", typ}, [2]string{"id", id})
}

// Cipherkeep (read-only): commands (copy syntax), concepts and lab titles/status. Lab write-ups, flags
// and notes are never read. An encrypted vault is skipped.
var Cipherkeep = SourceAdapter{
	ID: "cipherkeep", Name: "Cipherkeep", Scheme: "cipherkeep", Triggers: []string{"cmd ", "ck "},
	DataDirEnv: "CIPHERKEEP_DATA_DIR", FolderName: "Cipherkeep",
	Load: func(dir string, _ LoadOptions) LoadResult {
		var r LoadResult
		if _, why := readJSON(filepath.Join(dir, "vault.json")); why == "" {
			return LoadResult{Warnings: []string{"Cipherkeep encryption is on; Beacon never asks for your passphrase, so it was skipped"}}
		}
		for _, kind := range []string{"commands", "concepts", "labs"} {
			for _, file := range listFiles(filepath.Join(dir, "data", kind), ".json") {
				v, why := readJSON(file)
				if why != "" {
					r.Warnings = append(r.Warnings, fmt.Sprintf("skipped %s (%s)", relTo(dir, file), why))
					continue
				}
				rows, sv, hasV := unwrapItems(v)
				if hasV && sv > cipherkeepSchema+1 {
					r.Warnings = append(r.Warnings, fmt.Sprintf("skipped %s (newer schema)", relTo(dir, file)))
					continue
				}
				for _, row := range rows {
					o := obj(row)
					id := str(o["id"])
					if o == nil || id == "" || o["archived"] == true {
						continue
					}
					switch kind {
					case "commands":
						name := str(o["name"])
						if name == "" {
							name = str(o["title"])
						}
						if name == "" {
							continue
						}
						syntax, risk, what := str(o["syntax"]), str(o["risk"]), str(o["whatItDoes"])
						lines := []string{"# " + name, what}
						if syntax != "" {
							lines = append(lines, "```\n"+syntax+"\n```")
						}
						lines = append(lines, str(o["explanation"]))
						var opts, exs []string
						for _, x := range anySlice(o["options"]) {
							xo := obj(x)
							opts = append(opts, fmt.Sprintf("- `%s` %s", strOr(xo["flag"]), strOr(xo["meaning"])))
						}
						if len(opts) > 0 {
							lines = append(lines, "**Options**\n"+strings.Join(opts, "\n"))
						}
						var acts []core.Action
						for _, x := range anySlice(o["examples"]) {
							xo := obj(x)
							exs = append(exs, fmt.Sprintf("- `%s` %s", strOr(xo["command"]), strOr(xo["description"])))
							if c := strOr(xo["command"]); c != "" && len(acts) < 5 {
								n := ""
								if len(acts) > 0 {
									n = fmt.Sprintf(" %d", len(acts)+1)
								}
								a := CopyAction(c, "Copy example"+n+": "+c)
								a.ID = fmt.Sprintf("ex%d", len(acts))
								acts = append(acts, a)
							}
						}
						if len(exs) > 0 {
							lines = append(lines, "**Examples**\n"+strings.Join(exs, "\n"))
						}
						copyable, copyTitle := name, "Copy name"
						if syntax != "" {
							copyable, copyTitle = syntax, "Copy syntax"
						}
						first := syntax
						if first == "" {
							first = what
						}
						warn := ""
						if risk != "" && risk != "safe" {
							warn = "⚠ " + risk
						}
						kw := strs(o["tags"])
						if what != "" {
							kw = append(kw, what)
						}
						r.Items = append(r.Items, HubItem{ID: "ck:cmd:" + id, Title: name, Subtitle: joinNonEmpty("  ·  ", first, warn), Kind: "command",
							Keywords: kw, Primary: CopyAction(copyable, copyTitle), Actions: append(acts, CopyAction(name, "Copy name"), ckOpen("command", id)),
							Preview: &core.Preview{Type: "markdown", Value: joinNonEmpty("\n\n", lines...)}, Boost: 1})
					case "concepts":
						title := str(o["title"])
						if title == "" {
							continue
						}
						r.Items = append(r.Items, HubItem{ID: "ck:concept:" + id, Title: title, Subtitle: joinNonEmpty(" · ", "Concept", str(o["difficulty"])),
							Kind: "concept", Keywords: strs(o["tags"]), Primary: ckOpen("concept", id), Actions: []core.Action{CopyAction(title, "Copy title")}})
					default:
						title := str(o["title"])
						if title == "" {
							continue
						}
						// Title + status only. Write-ups and flags are deliberately not read.
						r.Items = append(r.Items, HubItem{ID: "ck:lab:" + id, Title: title, Subtitle: joinNonEmpty(" · ", "Lab", str(o["platform"]), str(o["status"])),
							Kind: "lab", Keywords: strs(o["tags"]), Primary: ckOpen("lab", id), Actions: []core.Action{CopyAction(title, "Copy title")}})
					}
				}
			}
		}
		return r
	},
}

func anySlice(v any) []any { a, _ := v.([]any); return a }

func strOr(v any) string { s, _ := v.(string); return s }

// ---------- Worldloom ----------

// The reveal logic is a faithful port of Worldloom's gate rules (conservative: unknown = hidden).

type reveal struct {
	invalid  bool
	sourceID string
	at       float64
	arcID    string
}

type arc struct {
	id     string
	order  float64
	ranges map[string][2]float64 // from, to
}

type wlProgress struct {
	sources       map[string]float64
	arcCheckpoint string
	impliedFull   bool
}

type wlCtx struct {
	progress   wlProgress
	arcs       []arc
	primarySrc map[string]bool
}

func parseReveal(v any) *reveal {
	if v == nil {
		return nil
	}
	if o, ok := v.(map[string]any); ok {
		if s, ok := o["sourceId"].(string); ok {
			if at, ok := num(o["at"]); ok && !math.IsInf(at, 0) && !math.IsNaN(at) {
				return &reveal{sourceID: s, at: at}
			}
		}
		if a, ok := o["arcId"].(string); ok {
			return &reveal{arcID: a}
		}
	}
	return &reveal{invalid: true} // a gate we can't understand is treated as closed
}

func (c *wlCtx) arc(id string) *arc {
	for i := range c.arcs {
		if c.arcs[i].id == id {
			return &c.arcs[i]
		}
	}
	return nil
}

func (c *wlCtx) effective() map[string]float64 {
	out := map[string]float64{}
	for k, v := range c.progress.sources {
		out[k] = v
	}
	cp := c.arc(c.progress.arcCheckpoint)
	if c.progress.arcCheckpoint == "" || cp == nil {
		return out
	}
	for sid, rg := range cp.ranges {
		floor := rg[0]
		if c.progress.impliedFull || c.primarySrc[sid] {
			floor = rg[1]
		}
		if cur, ok := out[sid]; !ok || floor > cur {
			out[sid] = floor
		}
	}
	return out
}

func revealSatisfied(r *reveal, c *wlCtx) bool {
	if r.invalid {
		return false
	}
	eff := c.effective()
	if r.arcID == "" {
		v, ok := eff[r.sourceID]
		return ok && v >= r.at
	}
	a := c.arc(r.arcID)
	if a == nil {
		return false
	}
	if c.progress.arcCheckpoint != "" {
		if cp := c.arc(c.progress.arcCheckpoint); cp != nil && cp.order >= a.order {
			return true
		}
	}
	for sid, rg := range a.ranges {
		if v, ok := eff[sid]; ok && v >= rg[0] {
			return true
		}
	}
	return false
}

// Worldloom (read-only, spoiler-safe by default). A page is included only if it has no gate, or its
// gate is satisfied by the world's saved progress. Gated pages are never read into the result: their
// titles, aliases and bodies cannot leak. Page bodies are never included at all. Not honoured on
// purpose: the app's own showAll and per-item revealed lists (Beacon has its own explicit switch),
// DM-only pages, redirect pages.
var Worldloom = SourceAdapter{
	ID: "worldloom", Name: "Worldloom", Scheme: "worldloom", Triggers: []string{"wl ", "wiki "},
	DataDirEnv: "WORLDLOOM_DATA_DIR", FolderName: "Worldloom",
	Load: func(dir string, opts LoadOptions) LoadResult {
		var r LoadResult
		for _, slug := range listDirs(filepath.Join(dir, "worlds")) {
			wdir := filepath.Join(dir, "worlds", slug)
			v, why := readJSON(filepath.Join(wdir, "world.json"))
			world := obj(v)
			if why != "" || world == nil {
				reason := why
				if reason == "" {
					reason = "invalid"
				}
				r.Warnings = append(r.Warnings, fmt.Sprintf(`skipped world "%s" (world.json %s); progress unknown so nothing is shown`, slug, reason))
				continue
			}
			primaryConts := map[string]bool{}
			for _, c := range anySlice(world["continuities"]) {
				if co := obj(c); co["isPrimary"] == true && str(co["id"]) != "" {
					primaryConts[str(co["id"])] = true
				}
			}
			ctx := &wlCtx{progress: wlProgress{sources: map[string]float64{}}, primarySrc: map[string]bool{}}
			for _, s := range anySlice(world["sources"]) {
				so := obj(s)
				if id, cid := str(so["id"]), str(so["continuityId"]); id != "" && cid != "" && primaryConts[cid] {
					ctx.primarySrc[id] = true
				}
			}
			prog := obj(world["progress"])
			for k, val := range obj(prog["sources"]) {
				if n, ok := num(val); ok {
					ctx.progress.sources[k] = n
				}
			}
			ctx.progress.arcCheckpoint, _ = prog["arcCheckpoint"].(string)
			ctx.progress.impliedFull = prog["impliedFloor"] == "full"
			for _, a := range anySlice(world["arcs"]) {
				ao := obj(a)
				id, ok1 := ao["id"].(string)
				order, ok2 := num(ao["order"])
				if !ok1 || !ok2 {
					continue
				}
				rg := map[string][2]float64{}
				for sid, x := range obj(ao["ranges"]) {
					xo := obj(x)
					from, _ := num(xo["from"])
					to, _ := num(xo["to"])
					rg[sid] = [2]float64{from, to}
				}
				ctx.arcs = append(ctx.arcs, arc{id, order, rg})
			}
			worldName := str(world["name"])
			if worldName == "" {
				worldName = slug
			}
			for _, file := range listFiles(filepath.Join(wdir, "pages"), ".md") {
				text, err := os.ReadFile(file)
				if err != nil {
					continue
				}
				d := frontmatter(string(text))
				if d == nil {
					r.Warnings = append(r.Warnings, fmt.Sprintf(`skipped a page in "%s" (unreadable frontmatter)`, slug))
					continue
				}
				id, title := str(d["id"]), str(d["title"])
				pageSlug := str(d["slug"])
				if pageSlug == "" {
					pageSlug = strings.TrimSuffix(filepath.Base(file), ".md")
				}
				if id == "" || title == "" || pageSlug == "" || d["dmOnly"] == true || (d["redirectsTo"] != nil && d["redirectsTo"] != false && d["redirectsTo"] != "") {
					continue
				}
				if !opts.ShowSpoilers {
					if g := parseReveal(d["reveal"]); g != nil && !revealSatisfied(g, ctx) {
						continue
					}
				}
				typ := str(d["type"])
				if typ == "" {
					typ = "page"
				}
				r.Items = append(r.Items, HubItem{ID: "wl:" + slug + ":" + id, Title: title, Subtitle: worldName + " · " + typ, Kind: "worldloom",
					Keywords: strs(d["aliases"]),
					Primary:  core.Action{ID: "open", Title: "Open in Worldloom", Kind: core.KindDeeplink, Payload: URLPayload{DeepLink("worldloom", "open", [2]string{"world", slug}, [2]string{"page", pageSlug})}}})
			}
		}
		return r
	},
}

// ---------- Classpad ----------

func cpOpen(typ, id string) core.Action {
	return deeplinkOpen("Classpad", "classpad", [2]string{"type", typ}, [2]string{"id", id})
}

func first10(s string) string { return s[:min(10, len(s))] }

// Classpad (read-only): today's deadlines, upcoming assignments, tasks, note titles. Grades are never
// read: only id/title/classId/status/due are copied out of each assignment, so scores, weights, points
// and grading schemes cannot appear in results, previews or logs. Encrypted collections are skipped.
var Classpad = SourceAdapter{
	ID: "classpad", Name: "Classpad", Scheme: "classpad", Triggers: []string{"cp ", "class "},
	DataDirEnv: "CLASSPAD_DATA_DIR", FolderName: "Classpad",
	Load: func(dir string, opts LoadOptions) LoadResult {
		var r LoadResult
		today := ymd(opts.Now)
		horizon := ymd(time.Date(opts.Now.Year(), opts.Now.Month(), opts.Now.Day()+21, 0, 0, 0, 0, opts.Now.Location()))
		classNames := map[string]string{}
		for _, file := range listFiles(filepath.Join(dir, "data", "classes"), ".json") {
			v, why := readJSON(file)
			if why != "" {
				if why == "encrypted" {
					r.Warnings = append(r.Warnings, "classes are encrypted; skipped")
				}
				continue
			}
			items, _, _ := unwrapItems(v)
			for _, c := range items {
				co := obj(c)
				name := str(co["code"])
				if name == "" {
					name = str(co["name"])
				}
				if id := str(co["id"]); id != "" && name != "" {
					classNames[id] = name
				}
			}
		}
		for _, file := range listFiles(filepath.Join(dir, "data", "assignments"), ".json") {
			v, why := readJSON(file)
			if why != "" {
				r.Warnings = append(r.Warnings, "skipped an assignments file ("+why+")")
				continue
			}
			items, _, _ := unwrapItems(v)
			for _, a := range items {
				ao := obj(a)
				id, title := str(ao["id"]), str(ao["title"])
				if id == "" || title == "" || str(ao["status"]) == "complete" {
					continue
				}
				// Pull out ONLY these fields; everything else (score, weight, points...) is dropped here.
				due := first10(str(ao["due"]))
				cls := classNames[str(ao["classId"])]
				overdue, isToday := due != "" && due < today, due == today
				if due != "" && due > horizon {
					continue
				}
				when := "no due date"
				switch {
				case overdue:
					when = "overdue · " + due
				case isToday:
					when = "due today"
				case due != "":
					when = "due " + due
				}
				var kw []string
				if cls != "" {
					kw = []string{cls}
				}
				boost := 0.0
				if overdue || isToday {
					boost = 2
				}
				r.Items = append(r.Items, HubItem{ID: "cp:a:" + id, Title: title, Subtitle: joinNonEmpty(" · ", cls, when), Kind: "assignment",
					Keywords: kw, Primary: cpOpen("assignment", id), Actions: []core.Action{CopyAction(title, "Copy title")},
					Today: overdue || isToday, Boost: boost})
			}
		}
		tasks, why := readJSON(filepath.Join(dir, "data", "tasks", "tasks.json"))
		if why == "" {
			items, _, _ := unwrapItems(tasks)
			for _, t := range items {
				to := obj(t)
				id, title := str(to["id"]), str(to["title"])
				if id == "" || title == "" || to["done"] == true {
					continue
				}
				date := first10(str(to["date"]))
				if date != "" && date > horizon {
					continue
				}
				isToday := date != "" && date <= today
				when := date
				if isToday {
					when = "today"
					if date != today {
						when = "overdue · " + date
					}
				}
				r.Items = append(r.Items, HubItem{ID: "cp:t:" + id, Title: title, Subtitle: joinNonEmpty(" · ", "Task", when), Kind: "task",
					Primary: cpOpen("task", id), Actions: []core.Action{CopyAction(title, "Copy title")}, Today: isToday})
			}
		} else if why == "encrypted" {
			r.Warnings = append(r.Warnings, "tasks are encrypted; skipped")
		}
		// Notes: title only (never the body).
		for _, file := range listFiles(filepath.Join(dir, "data", "notes"), ".md") {
			text, err := os.ReadFile(file)
			if err != nil {
				continue
			}
			d := frontmatter(string(text))
			id, title := str(d["id"]), str(d["title"])
			if id == "" || title == "" {
				continue
			}
			r.Items = append(r.Items, HubItem{ID: "cp:n:" + id, Title: title, Subtitle: joinNonEmpty(" · ", "Note", classNames[str(d["classId"])]),
				Kind: "note", Primary: cpOpen("note", id)})
		}
		return r
	},
}

// HubAdapters are the built-in adapters, in display order.
var HubAdapters = []SourceAdapter{Lorekeeper, Cipherkeep, Worldloom, Classpad}
