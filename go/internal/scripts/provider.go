package scripts

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"beacon/internal/core"
	"beacon/internal/jsonstore"
	"beacon/internal/matcher"
	"beacon/internal/providers"
)

type template struct {
	ext  string
	body func(name, keyword string) string
}

var templates = map[string]template{
	"python": {".py", func(n, k string) string {
		return "#!/usr/bin/env python3\n# @beacon.title    " + n + "\n# @beacon.desc     Describe what this does\n# @beacon.keyword  " + k +
			"\n# @beacon.output   inline\n# @beacon.timeout  30\n\nimport sys\n\nprint(\"Hello from " + n + "\", sys.argv[1:])\n"
	}},
	"node": {".js", func(n, k string) string {
		return "#!/usr/bin/env node\n// @beacon.title    " + n + "\n// @beacon.desc     Describe what this does\n// @beacon.keyword  " + k +
			"\n// @beacon.output   inline\n// @beacon.timeout  30\n\nconsole.log('Hello from " + n + "', process.argv.slice(2))\n"
	}},
	"bash": {".sh", func(n, k string) string {
		return "#!/usr/bin/env bash\n# @beacon.title    " + n + "\n# @beacon.desc     Describe what this does\n# @beacon.keyword  " + k +
			"\n# @beacon.output   inline\n# @beacon.timeout  30\nset -euo pipefail\n\necho \"Hello from " + n + ": $*\"\n"
	}},
	"powershell": {".ps1", func(n, k string) string {
		return "# @beacon.title    " + n + "\n# @beacon.desc     Describe what this does\n# @beacon.keyword  " + k +
			"\n# @beacon.output   inline\n# @beacon.timeout  30\n\nWrite-Output \"Hello from " + n + ": $args\"\n"
	}},
}

var templateOrder = []string{"python", "node", "bash", "powershell"}

var langAliases = map[string]string{"py": "python", "python": "python", "js": "node", "node": "node", "sh": "bash", "bash": "bash",
	"ps1": "powershell", "powershell": "powershell", "pwsh": "powershell"}

// RunPayload is intercepted by the launcher (script: true) and becomes a script-run message.
type RunPayload struct {
	Script   bool              `json:"script"`
	ScriptID string            `json:"scriptId"`
	Args     map[string]string `json:"args"`
	Specs    []ArgSpec         `json:"specs"`
	Mode     string            `json:"mode"`
}

// SetQueryPayload is intercepted by the launcher: it replaces the query text.
type SetQueryPayload struct {
	SetQuery string `json:"setQuery"`
}

type createPayload struct {
	Lang string `json:"lang"`
	Name string `json:"name"`
}

type Provider struct {
	*providers.Live
	manager    *Manager
	entries    func() []Entry
	cfg        *jsonstore.File[Config]
	defaultDir string
	reload     func()
}

func NewProvider(m *Manager, entries func() []Entry, cfg *jsonstore.File[Config], defaultDir string, reload func()) *Provider {
	p := &Provider{manager: m, entries: entries, cfg: cfg, defaultDir: defaultDir, reload: reload,
		// List-mode scripts can take a moment; they never delay other providers.
		Live: &providers.Live{ProviderInfo: core.ProviderInfo{ID: "scripts", Name: "Scripts", Mode: core.ModeGlobal, Weight: 0.9,
			Triggers: []string{"script ", "scripts "}, Timeout: 5 * time.Second}}}
	p.Compute = p.compute
	p.Custom = p.custom
	return p
}

func joinNonEmpty(sep string, parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), sep)
}

func (p *Provider) runItem(e Entry, args map[string]string, score float64) core.ResultItem {
	if args == nil {
		args = map[string]string{}
	}
	mode := e.Meta.Output
	if mode == "list" {
		desc := e.Meta.Desc
		if desc == "" {
			desc = "Type here to filter"
		}
		kw := ""
		if e.Meta.Keyword != "" {
			kw = "keyword: " + e.Meta.Keyword
		}
		q := e.Meta.Keyword
		if q == "" {
			q = e.Title
		}
		return providers.Item(p.ID, core.ResultItem{ID: e.ID, Title: e.Title, Kind: "script", Score: score, Icon: e.Meta.Icon,
			Subtitle: joinNonEmpty(" · ", e.Group, desc, kw),
			Primary:  core.Action{ID: "set-query", Title: "Filter with this script", Kind: core.KindCustom, Payload: SetQueryPayload{q + " "}}})
	}
	var needs []string
	for _, a := range e.Meta.Args {
		if _, given := args[a.Name]; !a.Optional && !given && a.Type != "clipboard" && a.Type != "selection" {
			needs = append(needs, a.Name)
		}
	}
	need, kw, m := "", "", ""
	if len(needs) > 0 {
		need = "needs " + strings.Join(needs, ", ")
	}
	if e.Meta.Keyword != "" {
		kw = "keyword: " + e.Meta.Keyword
	}
	if mode != "inline" {
		m = mode
	}
	return providers.Item(p.ID, core.ResultItem{ID: e.ID, Title: e.Title, Kind: "script", Score: score, Icon: e.Meta.Icon,
		Subtitle: joinNonEmpty(" · ", e.Group, e.Meta.Desc, need, kw, m),
		Primary:  core.Action{ID: "run-script", Title: "Run", Kind: core.KindCustom, Payload: RunPayload{true, e.ID, args, e.Meta.Args, mode}},
		Actions: []core.Action{
			{ID: "reveal", Title: "Reveal script file", Kind: core.KindReveal, Payload: providers.PathPayload{Path: e.Path}},
			{ID: "open", Title: "Open script in editor", Kind: core.KindOpen, Payload: providers.PathPayload{Path: e.Path}},
			providers.CopyAction(e.Path, "Copy path"),
		}})
}

func (p *Provider) firstFolder() string {
	if f := p.cfg.Data().Folders; len(f) > 0 {
		return f[0].Path
	}
	return p.defaultDir
}

func (p *Provider) search(entries []Entry, text string, limit int, withGroup bool) []matcher.Ranked[Entry] {
	var idx matcher.Index[Entry]
	for _, e := range entries {
		parts := []string{e.Title, e.Meta.Keyword, e.Meta.Desc}
		if withGroup {
			parts = append(parts, e.Group)
		}
		idx.Add(strings.Join(parts, " "), e)
	}
	return idx.Search(text, limit)
}

func (p *Provider) compute(ctx context.Context, q core.ParsedQuery, _ *core.Context) ([]core.ResultItem, error) {
	entries := p.entries()
	var out []core.ResultItem
	if q.Trigger != "" {
		cmd := ""
		var rest []string
		if len(q.Terms) > 0 {
			cmd, rest = q.Terms[0], q.Terms[1:]
		}
		switch {
		case cmd == "new":
			lang := ""
			if len(rest) > 0 {
				lang = langAliases[strings.ToLower(rest[0])]
			}
			name := ""
			if len(rest) > 1 {
				name = strings.TrimSpace(strings.Join(rest[1:], " "))
			}
			langs := templateOrder
			if lang != "" {
				langs = []string{lang}
			}
			for i, l := range langs {
				title, sub := "New "+l+" script…", "type: script new "+l+" <name>"
				if l == "python" {
					sub = "type: script new py <name>"
				}
				if name != "" {
					title, sub = "Create "+l+" script “"+name+"”", "in "+p.firstFolder()
				}
				out = append(out, providers.Item(p.ID, core.ResultItem{ID: "new:" + l + ":" + name, Kind: "script", Score: float64(900 - i), Title: title, Subtitle: sub,
					Primary: core.Action{ID: "create", Title: "Create script", Kind: core.KindCustom, Payload: createPayload{l, name}}}))
			}
			return out, nil
		case cmd == "add" && len(rest) > 0:
			i := strings.Index(strings.ToLower(q.Raw), "add")
			path := strings.TrimSpace(q.Raw[i+3:])
			return []core.ResultItem{providers.Item(p.ID, core.ResultItem{ID: "add:" + path, Title: "Add script folder", Subtitle: path, Kind: "script", Score: 900,
				Primary: core.Action{ID: "add-folder", Title: "Add folder", Kind: core.KindCustom, Payload: providers.PathPayload{Path: path}}})}, nil
		case cmd == "reload":
			return []core.ResultItem{providers.Item(p.ID, core.ResultItem{ID: "reload", Title: "Reload scripts", Kind: "script", Score: 900,
				Primary: core.Action{ID: "reload", Title: "Reload", Kind: core.KindCustom}})}, nil
		}
		var hits []Entry
		if q.Text != "" {
			for _, r := range p.search(entries, q.Text, 40, true) {
				hits = append(hits, r.Item)
			}
		} else {
			hits = entries[:min(40, len(entries))]
		}
		for i, e := range hits {
			out = append(out, p.runItem(e, nil, float64(600-i)))
		}
		out = append(out, providers.Item(p.ID, core.ResultItem{ID: "new", Title: "New script…", Subtitle: "script new py|js|sh|ps1 <name>", Kind: "script", Score: 10,
			Primary: core.Action{ID: "set-query", Title: "Start", Kind: core.KindCustom, Payload: SetQueryPayload{"script new "}}}))
		return out, nil
	}
	first := ""
	var rest []string
	if len(q.Terms) > 0 {
		first, rest = q.Terms[0], q.Terms[1:]
	}
	var byKw *Entry
	for i := range entries {
		if entries[i].Meta.Keyword != "" && strings.EqualFold(entries[i].Meta.Keyword, first) {
			byKw = &entries[i]
			break
		}
	}
	if byKw != nil {
		if byKw.Meta.Output == "list" {
			// debounce: a newer keystroke cancels before we spawn
			select {
			case <-time.After(150 * time.Millisecond):
			case <-ctx.Done():
				return nil, nil
			}
			res := p.manager.RunList(ctx, *byKw, strings.Join(rest, " "))
			switch {
			case res.NeedsTrust:
				return []core.ResultItem{providers.Item(p.ID, core.ResultItem{ID: byKw.ID, Title: "Review & trust “" + byKw.Title + "”",
					Subtitle: "List-mode scripts run only after you trust them", Kind: "script", Score: 900,
					Primary: core.Action{ID: "run-script", Title: "Review", Kind: core.KindCustom, Payload: RunPayload{true, byKw.ID, map[string]string{}, []ArgSpec{}, "list-trust"}}})}, nil
			case res.Error != "":
				return []core.ResultItem{providers.Item(p.ID, core.ResultItem{ID: "err", Title: res.Error, Kind: "script", Score: 50,
					Primary: providers.CopyAction(res.Error, "Copy error")})}, nil
			}
			for i, l := range res.Items {
				out = append(out, p.listItem(*byKw, l, i))
			}
			return out, nil
		}
		out = append(out, p.runItem(*byKw, AssignTyped(byKw.Meta.Args, rest), 950))
	}
	if len([]rune(q.Text)) >= 2 {
		for _, h := range p.search(entries, q.Text, 8, false) {
			if byKw == nil || h.Item.ID != byKw.ID {
				out = append(out, p.runItem(h.Item, nil, float64(h.Score)))
			}
		}
	}
	return out, nil
}

func (p *Provider) listItem(e Entry, l ListLine, i int) core.ResultItem {
	v := l.Title
	if l.Value != nil {
		v = *l.Value
	}
	a := l.Action
	if a == "" {
		a = "copy"
	}
	var primary core.Action
	switch {
	case a == "open":
		primary = core.Action{ID: "open", Title: "Open", Kind: core.KindOpen, Payload: providers.PathPayload{Path: v}}
	case a == "url":
		primary = core.Action{ID: "url", Title: "Open URL", Kind: core.KindURL, Payload: providers.URLPayload{URL: v}}
	case strings.HasPrefix(a, "run:"):
		name := a[4:]
		primary = providers.CopyAction(v, "")
		for _, t := range p.entries() {
			if t.Meta.Keyword == name || strings.EqualFold(t.Title, name) {
				primary = core.Action{ID: "run-script", Title: "Run " + t.Title, Kind: core.KindCustom,
					Payload: RunPayload{true, t.ID, AssignTyped(t.Meta.Args, []string{v}), t.Meta.Args, t.Meta.Output}}
				break
			}
		}
	default:
		primary = providers.CopyAction(v, "")
	}
	icon := l.Icon
	if icon == "" {
		icon = e.Meta.Icon
	}
	return providers.Item(p.ID, core.ResultItem{ID: fmt.Sprintf("%s:%d:%s", e.ID, i, l.Title), Title: l.Title, Kind: "script", Score: float64(800 - i),
		Icon: icon, Subtitle: l.Subtitle, Primary: primary, Actions: []core.Action{providers.CopyAction(v, "Copy value")}})
}

var scriptNameRe = regexp.MustCompile(`^[\w .-]{1,60}$`)

func (p *Provider) custom(a core.Action, _ core.ResultItem, pc *core.Context) error {
	switch a.ID {
	case "run-script":
		// Headless path (aliases, hotkeys): trusted scripts only; the result is reported as a notification.
		pl, _ := a.Payload.(RunPayload)
		e, ok := p.manager.find(pl.ScriptID)
		if !ok {
			return errors.New("script not found")
		}
		argv := make([]string, len(e.Meta.Args))
		for i, s := range e.Meta.Args {
			argv[i] = pl.Args[s.Name]
			if argv[i] == "" && s.Default != nil {
				argv[i] = *s.Default
			}
		}
		for len(argv) > 0 && argv[len(argv)-1] == "" {
			argv = argv[:len(argv)-1]
		}
		r := p.manager.RunHeadless(e.Path, argv)
		msg := r.Error
		if msg == "" {
			lines := strings.Split(strings.TrimSpace(r.Output), "\n")
			msg = lines[len(lines)-1]
			if msg == "" {
				msg = "exit " + exitDesc(RunResult{ExitCode: r.ExitCode})
			}
		}
		if pc.Effects != nil {
			return pc.Effects.Notify(e.Title, clip(msg, 200))
		}
	case "create":
		pl, _ := a.Payload.(createPayload)
		t, ok := templates[pl.Lang]
		name := strings.TrimSpace(pl.Name)
		if !ok || !scriptNameRe.MatchString(name) {
			return errors.New("give the script a simple name (letters, numbers, spaces, - _ .)")
		}
		dir := p.firstFolder()
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		file := filepath.Join(dir, strings.Join(strings.Fields(name), "-")+t.ext)
		f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o755)
		if err != nil {
			if errors.Is(err, os.ErrExist) {
				return errors.New("a script with that name already exists")
			}
			return errors.New("could not create the script")
		}
		_, err = f.WriteString(t.body(name, strings.ToLower(strings.Fields(name)[0])))
		f.Close()
		if err != nil {
			return errors.New("could not create the script")
		}
		if len(p.cfg.Data().Folders) == 0 {
			if err := p.cfg.Update(func(d Config) Config { d.Folders = []Folder{{Path: dir}}; return d }); err != nil {
				return err
			}
		}
		p.reload()
		if pc.Effects != nil {
			return pc.Effects.OpenPath(file)
		}
	case "add-folder":
		pl, _ := a.Payload.(providers.PathPayload)
		if !isAbs(pl.Path) {
			return errors.New("use an absolute folder path")
		}
		st, err := os.Stat(pl.Path)
		if err != nil {
			return err
		}
		if !st.IsDir() {
			return errors.New("not a folder")
		}
		if err := p.cfg.Update(func(d Config) Config {
			if !slices.ContainsFunc(d.Folders, func(f Folder) bool { return f.Path == pl.Path }) {
				d.Folders = append(d.Folders, Folder{Path: pl.Path})
			}
			return d
		}); err != nil {
			return err
		}
		p.reload()
	case "reload":
		p.reload()
	default:
		return errors.New("unsupported action")
	}
	return nil
}
