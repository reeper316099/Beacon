package providers

import (
	"cmp"
	"context"
	"regexp"
	"slices"
	"strings"
	"time"

	"beacon/internal/core"
	"beacon/internal/jsonstore"
)

type Note struct {
	ID   string `json:"id"`
	Text string `json:"text"`
	TS   int64  `json:"ts"`
}

type Todo struct {
	ID   string `json:"id"`
	Text string `json:"text"`
	Done bool   `json:"done"`
	Due  string `json:"due,omitempty"` // local date YYYY-MM-DD
	TS   int64  `json:"ts"`
}

func ymd(d time.Time) string { return d.Format("2006-01-02") }

var dueRe = regexp.MustCompile(`(?i)(^|\s)(?:due:|!)(today|tomorrow|\d{4}-\d{2}-\d{2})(\s|$)`)

// ParseTodo pulls `due:today|tomorrow|YYYY-MM-DD` (or `!date`) out of a todo line.
func ParseTodo(line string, now time.Time) (text, due string) {
	loc := dueRe.FindStringSubmatchIndex(line)
	if loc == nil {
		return strings.TrimSpace(line), ""
	}
	v := strings.ToLower(line[loc[4]:loc[5]])
	switch v {
	case "today":
		due = ymd(now)
	case "tomorrow":
		due = ymd(time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, now.Location()))
	default:
		due = v
	}
	// Keep the whitespace after the match (the TypeScript lookahead didn't consume it).
	return strings.TrimSpace(line[:loc[0]] + line[loc[6]:]), due
}

func DueToday(todos []Todo, now time.Time) []Todo {
	t := ymd(now)
	var out []Todo
	for _, x := range todos {
		if !x.Done && x.Due != "" && x.Due <= t {
			out = append(out, x)
		}
	}
	return out
}

type textIDPayload struct {
	Text string `json:"text,omitempty"`
	ID   string `json:"id,omitempty"`
	Due  string `json:"due,omitempty"`
}

func localeString(ms int64) string { return time.UnixMilli(ms).Format("1/2/2006, 3:04:05 PM") }

func NewNotes(file *jsonstore.File[[]Note]) *Live {
	l := &Live{ProviderInfo: core.ProviderInfo{ID: "notes", Name: "Quick notes", Mode: core.ModePrefixOnly, Weight: 1, Triggers: []string{"note ", "note"}}}
	l.Compute = func(_ context.Context, q core.ParsedQuery, _ *core.Context) ([]core.ResultItem, error) {
		text := strings.TrimSpace(q.Raw[len(q.Trigger):])
		var out []core.ResultItem
		if text != "" {
			out = append(out, Item(l.ID, core.ResultItem{ID: "add:" + text, Title: "Save note: " + text, Kind: "note", Score: 900,
				Primary: core.Action{ID: "add", Title: "Save note", Kind: core.KindCustom, Payload: textIDPayload{Text: text}}}))
		}
		needle := strings.ToLower(text)
		notes := slices.Clone(file.Data())
		slices.Reverse(notes)
		n := 0
		for _, x := range notes {
			if n >= 25 {
				break
			}
			if needle != "" && !strings.Contains(strings.ToLower(x.Text), needle) {
				continue
			}
			n++
			out = append(out, Item(l.ID, core.ResultItem{ID: x.ID, Title: strings.SplitN(x.Text, "\n", 2)[0], Kind: "note", Score: 400,
				Subtitle: localeString(x.TS),
				Primary:  core.Action{ID: "copy", Title: "Copy note", Kind: core.KindCopy, Payload: TextPayload{x.Text}},
				Actions:  []core.Action{{ID: "delete", Title: "Delete note", Kind: core.KindCustom, Confirm: true, Payload: textIDPayload{ID: x.ID}}}}))
		}
		return out, nil
	}
	l.Custom = func(a core.Action, _ core.ResultItem, pc *core.Context) error {
		p, _ := a.Payload.(textIDPayload)
		switch {
		case a.ID == "add" && p.Text != "":
			return file.Update(func(d []Note) []Note {
				return append(d, Note{ID: newID(""), Text: p.Text, TS: pc.Now().UnixMilli()})
			})
		case a.ID == "delete":
			return file.Update(func(d []Note) []Note { return slices.DeleteFunc(d, func(n Note) bool { return n.ID == p.ID }) })
		}
		return nil
	}
	return l
}

// NewTodos is global so that today's due todos can surface in the empty state; text queries need the trigger.
func NewTodos(file *jsonstore.File[[]Todo]) *Live {
	l := &Live{ProviderInfo: core.ProviderInfo{ID: "todos", Name: "Todos", Mode: core.ModeGlobal, Weight: 1, Triggers: []string{"todo ", "todo"}}}
	l.Compute = func(_ context.Context, q core.ParsedQuery, pc *core.Context) ([]core.ResultItem, error) {
		if q.Trigger == "" && q.Text != "" {
			return nil, nil
		}
		now := pc.Now()
		if q.Trigger == "" {
			var out []core.ResultItem
			for _, t := range DueToday(file.Data(), now) {
				out = append(out, Item(l.ID, core.ResultItem{ID: t.ID, Title: "○ " + t.Text, Subtitle: "Due " + t.Due, Kind: "todo", Score: 900,
					Primary: core.Action{ID: "toggle", Title: "Mark done", Kind: core.KindCustom, Payload: textIDPayload{ID: t.ID}}}))
			}
			return out, nil
		}
		line := strings.TrimSpace(q.Raw[len(q.Trigger):])
		var out []core.ResultItem
		if line != "" {
			text, due := ParseTodo(line, now)
			sub := ""
			if due != "" {
				sub = "due " + due
			}
			out = append(out, Item(l.ID, core.ResultItem{ID: "add:" + line, Title: "Add todo: " + text, Subtitle: sub, Kind: "todo", Score: 900,
				Primary: core.Action{ID: "add", Title: "Add todo", Kind: core.KindCustom, Payload: textIDPayload{Text: text, Due: due}}}))
		}
		needle := strings.ToLower(line)
		var list []Todo
		for _, t := range file.Data() {
			if needle == "" || strings.Contains(strings.ToLower(t.Text), needle) {
				list = append(list, t)
			}
		}
		dueKey := func(t Todo) string {
			if t.Due == "" {
				return "9"
			}
			return t.Due
		}
		slices.SortStableFunc(list, func(a, b Todo) int {
			if a.Done != b.Done {
				if a.Done {
					return 1
				}
				return -1
			}
			if c := cmp.Compare(dueKey(a), dueKey(b)); c != 0 {
				return c
			}
			return cmp.Compare(a.TS, b.TS)
		})
		for _, t := range list[:min(30, len(list))] {
			title, score, toggle := "○ "+t.Text, 400.0, "Mark done"
			if t.Done {
				title, score, toggle = "✓ "+t.Text, 200, "Mark not done"
			}
			sub := ""
			if t.Due != "" {
				sub = "due " + t.Due
			}
			out = append(out, Item(l.ID, core.ResultItem{ID: t.ID, Title: title, Kind: "todo", Score: score, Subtitle: sub,
				Primary: core.Action{ID: "toggle", Title: toggle, Kind: core.KindCustom, Payload: textIDPayload{ID: t.ID}},
				Actions: []core.Action{{ID: "delete", Title: "Delete todo", Kind: core.KindCustom, Confirm: true, Payload: textIDPayload{ID: t.ID}}}}))
		}
		return out, nil
	}
	l.Custom = func(a core.Action, _ core.ResultItem, pc *core.Context) error {
		p, _ := a.Payload.(textIDPayload)
		switch {
		case a.ID == "add" && p.Text != "":
			return file.Update(func(d []Todo) []Todo {
				return append(d, Todo{ID: newID(""), Text: p.Text, TS: pc.Now().UnixMilli(), Due: p.Due})
			})
		case a.ID == "toggle":
			return file.Update(func(d []Todo) []Todo {
				for i := range d {
					if d[i].ID == p.ID {
						d[i].Done = !d[i].Done
					}
				}
				return d
			})
		case a.ID == "delete":
			return file.Update(func(d []Todo) []Todo { return slices.DeleteFunc(d, func(t Todo) bool { return t.ID == p.ID }) })
		}
		return nil
	}
	return l
}
