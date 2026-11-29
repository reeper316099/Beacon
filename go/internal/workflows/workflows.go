// Package workflows runs user-defined multi-step workflows (JSON or YAML files).
package workflows

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"go.yaml.in/yaml/v3"

	"beacon/internal/core"
	"beacon/internal/providers"
)

type Arg struct {
	Name    string `json:"name"`
	Prompt  string `json:"prompt,omitempty"`
	Default string `json:"default,omitempty"`
}

type Step struct {
	Kind   string   `json:"kind"` // url | open | app | copy | run | wait | script
	URL    string   `json:"url,omitempty"`
	Path   string   `json:"path,omitempty"`
	Name   string   `json:"name,omitempty"`
	Text   string   `json:"text,omitempty"`
	File   string   `json:"file,omitempty"`
	Args   []string `json:"args,omitempty"`
	Ms     *float64 `json:"ms,omitempty"`
	Script string   `json:"script,omitempty"`
	OS     []string `json:"os,omitempty"`
}

type Workflow struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Keyword     string `json:"keyword"`
	Description string `json:"description,omitempty"`
	Args        []Arg  `json:"args"`
	Steps       []Step `json:"steps"`
	File        string `json:"-"`
}

var (
	idRe      = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)
	keywordRe = regexp.MustCompile(`(?i)^[a-z0-9][a-z0-9_-]{0,19}$`)
	argNameRe = regexp.MustCompile(`^[A-Za-z_]\w{0,30}$`)
	stepKeys  = map[string][]string{
		"url": {"url"}, "open": {"path"}, "app": {"name"}, "copy": {"text"}, "run": {"file", "args"},
		"wait": {"ms"}, "script": {"script", "args"},
	}
)

func runes(s string) int { return len([]rune(s)) }

// validate checks the same rules as the TypeScript zod schema and reports the first problem.
func validate(raw map[string]any, w *Workflow) error {
	switch {
	case !idRe.MatchString(w.ID):
		return errors.New("id: invalid")
	case w.Name == "" || runes(w.Name) > 80:
		return errors.New("name: must be 1-80 characters")
	case !keywordRe.MatchString(w.Keyword):
		return errors.New("keyword: invalid")
	case runes(w.Description) > 200:
		return errors.New("description: too long")
	case len(w.Args) > 8:
		return errors.New("args: at most 8")
	case len(w.Steps) < 1 || len(w.Steps) > 30:
		return errors.New("steps: 1-30 steps")
	}
	for i, a := range w.Args {
		if !argNameRe.MatchString(a.Name) || runes(a.Prompt) > 100 || runes(a.Default) > 500 {
			return fmt.Errorf("args.%d: invalid", i)
		}
	}
	rawSteps, _ := raw["steps"].([]any)
	for i, s := range w.Steps {
		keys, ok := stepKeys[s.Kind]
		if !ok {
			return fmt.Errorf("steps.%d.kind: unknown step kind", i)
		}
		rs, _ := rawSteps[i].(map[string]any)
		for _, k := range keys {
			if _, present := rs[k]; !present && k != "args" {
				return fmt.Errorf("steps.%d.%s: required", i, k)
			}
		}
		for _, o := range s.OS {
			if o != "macos" && o != "windows" && o != "linux" {
				return fmt.Errorf("steps.%d.os: invalid", i)
			}
		}
		bad := false
		switch s.Kind {
		case "url":
			bad = runes(s.URL) > 2000
		case "open":
			bad = runes(s.Path) > 1000
		case "app":
			bad = runes(s.Name) > 200
		case "copy":
			bad = runes(s.Text) > 20_000
		case "run":
			bad = runes(s.File) > 500 || len(s.Args) > 50 || slices.ContainsFunc(s.Args, func(a string) bool { return runes(a) > 2000 })
		case "wait":
			bad = s.Ms == nil || *s.Ms < 0 || *s.Ms > 60_000 || *s.Ms != float64(int(*s.Ms))
		case "script":
			bad = runes(s.Script) > 300 || len(s.Args) > 20 || slices.ContainsFunc(s.Args, func(a string) bool { return runes(a) > 2000 })
		}
		if bad {
			return fmt.Errorf("steps.%d: invalid %s step", i, s.Kind)
		}
	}
	return nil
}

// Parse reads a workflow file (ext ".json" or ".yaml").
func Parse(text []byte, ext string) (Workflow, error) {
	var raw any
	var err error
	if ext == ".json" {
		err = json.Unmarshal(text, &raw)
	} else {
		err = yaml.Unmarshal(text, &raw)
	}
	if err != nil {
		kind := "YAML"
		if ext == ".json" {
			kind = "JSON"
		}
		return Workflow{}, fmt.Errorf("not valid %s: %s", kind, strings.SplitN(err.Error(), "\n", 2)[0])
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return Workflow{}, errors.New("workflow: expected an object")
	}
	b, _ := json.Marshal(m)
	var w Workflow
	if err := json.Unmarshal(b, &w); err != nil {
		return Workflow{}, fmt.Errorf("workflow: %v", err)
	}
	if w.Args == nil {
		w.Args = []Arg{}
	}
	if err := validate(m, &w); err != nil {
		return Workflow{}, err
	}
	return w, nil
}

var varRe = regexp.MustCompile(`\{([A-Za-z_]\w*)\}`)

// Fill substitutes {name}, {query} (all words) and {clipboard}. Values are data, never code.
func Fill(tpl string, vars map[string]string) string {
	return varRe.ReplaceAllStringFunc(tpl, func(m string) string {
		if v, ok := vars[m[1:len(m)-1]]; ok {
			return v
		}
		return m
	})
}

func NeedsConfirm(w Workflow) bool {
	return slices.ContainsFunc(w.Steps, func(s Step) bool { return s.Kind == "run" || s.Kind == "script" })
}

type Deps struct {
	Ctx       *core.Context
	GOOS      string
	RunScript func(ref string, args []string) (bool, string) // trusted scripts only (the script manager)
	Sleep     func(time.Duration)
}

func osName(goos string) string {
	switch goos {
	case "darwin":
		return "macos"
	case "windows":
		return "windows"
	}
	return "linux"
}

// Run executes steps in order. A failing step stops the workflow and is reported; nothing is run
// through a shell.
func Run(w Workflow, args map[string]string, d Deps) error {
	if d.GOOS == "" {
		d.GOOS = runtime.GOOS
	}
	if d.Sleep == nil {
		d.Sleep = time.Sleep
	}
	var fx core.Effects
	if d.Ctx != nil {
		fx = d.Ctx.Effects
	}
	vars := map[string]string{}
	for k, v := range args {
		vars[k] = v
	}
	if b, _ := json.Marshal(w.Steps); strings.Contains(string(b), "{clipboard}") && fx != nil {
		vars["clipboard"], _ = fx.ReadClipboard()
	}
	for i, s := range w.Steps {
		if len(s.OS) > 0 && !slices.Contains(s.OS, osName(d.GOOS)) {
			continue
		}
		if err := runStep(s, vars, d, fx); err != nil {
			return fmt.Errorf("step %d (%s) failed: %v", i+1, s.Kind, err)
		}
	}
	return nil
}

func fillAll(a []string, vars map[string]string) []string {
	out := make([]string, len(a))
	for i, x := range a {
		out[i] = Fill(x, vars)
	}
	return out
}

func runStep(s Step, vars map[string]string, d Deps, fx core.Effects) error {
	switch s.Kind {
	case "url":
		enc := map[string]string{}
		for k, v := range vars {
			enc[k] = providers.EncodeURIComponent(v)
		}
		u, err := url.Parse(Fill(s.URL, enc))
		if err != nil {
			return errors.New("invalid URL")
		}
		if u.Scheme != "https" && u.Scheme != "http" {
			return errors.New("only http(s) URLs")
		}
		if fx != nil {
			return fx.OpenURL(u.String())
		}
	case "open":
		if fx != nil {
			return fx.OpenPath(Fill(s.Path, vars))
		}
	case "app":
		name := Fill(s.Name, vars)
		r := providers.Run{File: name, Args: []string{}}
		switch d.GOOS {
		case "darwin":
			r = providers.Run{File: "open", Args: []string{"-a", name}}
		case "windows":
			r = providers.Run{File: "explorer.exe", Args: []string{name}}
		}
		return providers.SpawnArgv(r, false)
	case "copy":
		if fx != nil {
			return fx.Copy(Fill(s.Text, vars))
		}
	case "run":
		return providers.SpawnArgv(providers.Run{File: Fill(s.File, vars), Args: fillAll(s.Args, vars)}, true)
	case "wait":
		d.Sleep(time.Duration(*s.Ms) * time.Millisecond)
	case "script":
		if d.RunScript == nil {
			return errors.New("scripts unavailable")
		}
		if ok, msg := d.RunScript(Fill(s.Script, vars), fillAll(s.Args, vars)); !ok {
			if msg == "" {
				msg = "script failed"
			}
			return errors.New(msg)
		}
	}
	return nil
}

// ---------- store + provider ----------

var fileRe = regexp.MustCompile(`(?i)\.(json|ya?ml)$`)

type Store struct {
	Dir      string
	mu       sync.RWMutex
	flows    []Workflow
	problems []string
}

func (s *Store) Load() {
	var flows []Workflow
	var problems []string
	ents, _ := os.ReadDir(s.Dir)
	var names []string
	for _, e := range ents {
		if fileRe.MatchString(e.Name()) {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	for _, n := range names {
		f := filepath.Join(s.Dir, n)
		text, _ := os.ReadFile(f)
		ext := strings.ToLower(filepath.Ext(n))
		if ext == ".yml" {
			ext = ".yaml"
		}
		w, err := Parse(text, ext)
		if err != nil {
			problems = append(problems, n+": "+err.Error())
			continue
		}
		w.File = f
		flows = append(flows, w)
	}
	s.mu.Lock()
	s.flows, s.problems = flows, problems
	s.mu.Unlock()
}

func (s *Store) Workflows() []Workflow { s.mu.RLock(); defer s.mu.RUnlock(); return s.flows }
func (s *Store) Problems() []string    { s.mu.RLock(); defer s.mu.RUnlock(); return s.problems }

type runPayload struct {
	ID   string            `json:"id"`
	Args map[string]string `json:"args"`
}

type setQueryPayload struct {
	SetQuery string `json:"setQuery"`
}

type Provider struct {
	*providers.Live
	store     *Store
	runScript func(string, []string) (bool, string)
	mu        sync.RWMutex
}

func NewProvider(store *Store, runScript func(string, []string) (bool, string)) *Provider {
	p := &Provider{store: store, runScript: runScript,
		Live: &providers.Live{ProviderInfo: core.ProviderInfo{ID: "workflows", Name: "Workflows", Mode: core.ModePrefixOnly, Weight: 1}}}
	p.RefreshTriggers()
	p.Compute = p.compute
	p.Custom = func(a core.Action, _ core.ResultItem, pc *core.Context) error {
		pl, _ := a.Payload.(runPayload)
		i := slices.IndexFunc(store.Workflows(), func(w Workflow) bool { return w.ID == pl.ID })
		if i < 0 {
			return errors.New("workflow not found")
		}
		return Run(store.Workflows()[i], pl.Args, Deps{Ctx: pc, RunScript: p.runScript})
	}
	return p
}

func (p *Provider) Info() core.ProviderInfo {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.ProviderInfo
}

// RefreshTriggers re-reads keywords after the store reloads.
func (p *Provider) RefreshTriggers() {
	var t []string
	for _, w := range p.store.Workflows() {
		t = append(t, w.Keyword+" ")
	}
	p.mu.Lock()
	p.Triggers = append(t, "workflow ", "workflows ")
	p.mu.Unlock()
}

func (p *Provider) compute(_ context.Context, q core.ParsedQuery, _ *core.Context) ([]core.ResultItem, error) {
	kw := strings.ToLower(strings.TrimSpace(q.Trigger))
	flows := p.store.Workflows()
	if kw == "workflow" || kw == "workflows" {
		var out []core.ResultItem
		for i, w := range flows {
			sub := fmt.Sprintf("%s · %d step(s)", w.Keyword, len(w.Steps))
			if w.Description != "" {
				sub += " · " + w.Description
			}
			out = append(out, providers.Item(p.ID, core.ResultItem{ID: "wf:" + w.ID, Title: w.Name, Subtitle: sub, Kind: "workflow", Score: float64(500 - i),
				Primary: core.Action{ID: "set-query", Title: "Use", Kind: core.KindCustom, Payload: setQueryPayload{w.Keyword + " "}},
				Actions: []core.Action{{ID: "reveal", Title: "Reveal workflow file", Kind: core.KindReveal, Payload: providers.PathPayload{Path: w.File}}}}))
		}
		for i, pr := range p.store.Problems() {
			out = append(out, providers.Item(p.ID, core.ResultItem{ID: fmt.Sprintf("prob%d", i), Title: "⚠ " + pr, Kind: "workflow", Score: 10,
				Primary: core.Action{ID: "noop", Title: "OK", Kind: core.KindCustom}}))
		}
		return out, nil
	}
	i := slices.IndexFunc(flows, func(w Workflow) bool { return strings.ToLower(w.Keyword) == kw })
	if i < 0 {
		return nil, nil
	}
	w := flows[i]
	words := q.Terms
	args := map[string]string{"query": strings.Join(words, " ")}
	for j, a := range w.Args {
		v := ""
		if j == len(w.Args)-1 {
			if j < len(words) {
				v = strings.Join(words[j:], " ")
			}
		} else if j < len(words) {
			v = words[j]
		}
		if v == "" {
			v = a.Default
		}
		args[a.Name] = v
	}
	var missing []string
	for _, a := range w.Args {
		if args[a.Name] == "" {
			if a.Prompt != "" {
				missing = append(missing, a.Prompt)
			} else {
				missing = append(missing, a.Name)
			}
		}
	}
	sub := w.Description
	if sub == "" {
		sub = fmt.Sprintf("%d step(s)", len(w.Steps))
	}
	if len(missing) > 0 {
		sub = "needs " + strings.Join(missing, ", ")
	}
	return []core.ResultItem{providers.Item(p.ID, core.ResultItem{ID: "run:" + w.ID + ":" + strings.Join(words, " "), Title: "Run “" + w.Name + "”",
		Kind: "workflow", Score: 900, Subtitle: sub,
		Primary: core.Action{ID: "run", Title: "Run workflow", Kind: core.KindCustom, Confirm: NeedsConfirm(w), Payload: runPayload{w.ID, args}},
		Actions: []core.Action{{ID: "reveal", Title: "Reveal workflow file", Kind: core.KindReveal, Payload: providers.PathPayload{Path: w.File}}}})}, nil
}
