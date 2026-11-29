package providers

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"beacon/internal/core"
	"beacon/internal/jsonstore"
	"beacon/internal/matcher"
)

type Snippet struct {
	ID     string   `json:"id"`
	Title  string   `json:"title"`
	Body   string   `json:"body"`
	Tags   []string `json:"tags"`
	Folder string   `json:"folder"`
}

// FormatDate replaces YYYY MM DD HH mm ss.
func FormatDate(f string, d time.Time) string {
	return strings.NewReplacer("YYYY", strconv.Itoa(d.Year()), "MM", fmt.Sprintf("%02d", int(d.Month())),
		"DD", fmt.Sprintf("%02d", d.Day()), "HH", fmt.Sprintf("%02d", d.Hour()),
		"mm", fmt.Sprintf("%02d", d.Minute()), "ss", fmt.Sprintf("%02d", d.Second())).Replace(f)
}

var (
	promptRe = regexp.MustCompile(`\{prompt:([A-Za-z0-9_-]+)\}`)
	dateRe   = regexp.MustCompile(`\{date:([^}]+)\}`)
)

// Placeholders returns the distinct {prompt:name} names in body.
func Placeholders(body string) []string {
	var out []string
	for _, m := range promptRe.FindAllStringSubmatch(body, -1) {
		if !slices.Contains(out, m[1]) {
			out = append(out, m[1])
		}
	}
	return out
}

// ExpandSnippet expands {clipboard}, {date:FMT}, {prompt:name}, {cursor}. Unknown braces stay as-is.
func ExpandSnippet(body string, now time.Time, clipboard string, prompts map[string]string) string {
	body = strings.ReplaceAll(body, "{clipboard}", clipboard)
	body = dateRe.ReplaceAllStringFunc(body, func(m string) string { return FormatDate(dateRe.FindStringSubmatch(m)[1], now) })
	body = promptRe.ReplaceAllStringFunc(body, func(m string) string { return prompts[promptRe.FindStringSubmatch(m)[1]] })
	return strings.ReplaceAll(body, "{cursor}", "")
}

func newID(prefix string) string {
	b := make([]byte, 3)
	rand.Read(b)
	return fmt.Sprintf("%s%s%x", prefix, strconv.FormatInt(time.Now().UnixMilli(), 36), b)
}

type snippetPayload struct {
	ID      string            `json:"id,omitempty"`
	Title   string            `json:"title,omitempty"`
	Body    string            `json:"body,omitempty"`
	Prompts map[string]string `json:"prompts,omitempty"`
}

var (
	newSnippetRe = regexp.MustCompile(`(?s)^new\s+(.+?)\s*::\s*(.+)$`)
	kvRe         = regexp.MustCompile(`(?s)^([A-Za-z0-9_-]+)=(.*)$`)
)

// NewSnippets: `snip new Title :: body` creates; otherwise fuzzy search. `key=value` words fill {prompt:key}.
func NewSnippets(file *jsonstore.File[[]Snippet]) *Live {
	l := &Live{ProviderInfo: core.ProviderInfo{ID: "snippets", Name: "Snippets", Mode: core.ModePrefixOnly, Weight: 1, Triggers: []string{"snip ", "snip"}}}
	l.Compute = func(_ context.Context, q core.ParsedQuery, _ *core.Context) ([]core.ResultItem, error) {
		raw := strings.TrimSpace(q.Raw[len(q.Trigger):])
		if m := newSnippetRe.FindStringSubmatch(raw); m != nil {
			return []core.ResultItem{Item(l.ID, core.ResultItem{ID: "new:" + m[1], Title: "Create snippet “" + m[1] + "”",
				Subtitle: firstRunes(m[2], 80), Kind: "snippet", Score: 900,
				Primary: core.Action{ID: "create", Title: "Create snippet", Kind: core.KindCustom, Payload: snippetPayload{Title: m[1], Body: m[2]}}})}, nil
		}
		prompts := map[string]string{}
		var words []string
		for _, t := range q.Terms {
			if m := kvRe.FindStringSubmatch(t); m != nil {
				prompts[m[1]] = m[2]
			} else {
				words = append(words, t)
			}
		}
		all := file.Data()
		var hits []Snippet
		if text := strings.Join(words, " "); text != "" {
			var idx matcher.Index[Snippet]
			for _, s := range all {
				idx.Add(strings.Join(append(append([]string{s.Title}, s.Tags...), s.Folder), " "), s)
			}
			for _, r := range idx.Search(text, 30) {
				hits = append(hits, r.Item)
			}
		} else {
			hits = all[:min(30, len(all))]
		}
		out := make([]core.ResultItem, len(hits))
		for i, s := range hits {
			var missing []string
			for _, p := range Placeholders(s.Body) {
				if _, ok := prompts[p]; !ok {
					missing = append(missing, p+"=…")
				}
			}
			sub := strings.Join(missing, " ")
			if sub != "" {
				sub = "needs " + sub
			} else {
				sub = firstRunes(spaceRunRe.ReplaceAllString(s.Body, " "), 80)
			}
			out[i] = Item(l.ID, core.ResultItem{ID: s.ID, Title: s.Title, Subtitle: sub, Kind: "snippet", Score: float64(500 - i),
				Primary: core.Action{ID: "expand", Title: "Copy snippet", Kind: core.KindCustom, Payload: snippetPayload{ID: s.ID, Prompts: prompts}},
				Actions: []core.Action{{ID: "delete", Title: "Delete snippet", Kind: core.KindCustom, Confirm: true, Payload: snippetPayload{ID: s.ID}}}})
		}
		return out, nil
	}
	l.Custom = func(a core.Action, _ core.ResultItem, pc *core.Context) error {
		p, _ := a.Payload.(snippetPayload)
		switch a.ID {
		case "create":
			if p.Title == "" || p.Body == "" {
				return nil
			}
			return file.Update(func(d []Snippet) []Snippet {
				return append(d, Snippet{ID: newID("s"), Title: p.Title, Body: p.Body, Tags: []string{}, Folder: ""})
			})
		case "delete":
			return file.Update(func(d []Snippet) []Snippet {
				return slices.DeleteFunc(d, func(s Snippet) bool { return s.ID == p.ID })
			})
		case "expand":
			i := slices.IndexFunc(file.Data(), func(s Snippet) bool { return s.ID == p.ID })
			if i < 0 {
				return errors.New("snippet not found")
			}
			s := file.Data()[i]
			if pc.Effects == nil {
				return nil
			}
			clip := ""
			if strings.Contains(s.Body, "{clipboard}") {
				clip, _ = pc.Effects.ReadClipboard()
			}
			return pc.Effects.Copy(ExpandSnippet(s.Body, pc.Now(), clip, p.Prompts))
		}
		return nil
	}
	return l
}

func firstRunes(s string, n int) string {
	r := []rune(s)
	return string(r[:min(n, len(r))])
}
