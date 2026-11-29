package providers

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
	"strings"
	"sync"
	"time"

	"go.yaml.in/yaml/v3"

	"beacon/internal/core"
	"beacon/internal/jsonstore"
	"beacon/internal/matcher"
)

// AdapterContractVersion is the Source Adapter contract. An adapter reads another app's data folder,
// read-only, and returns plain items. It must never write, never fail on odd data (skip + warn), and
// must tolerate schema-version changes. Anything an adapter hides (spoilers, grades, private text)
// must never be present in the returned items at all: Beacon does no further filtering.
const AdapterContractVersion = 1

type HubItem struct {
	ID       string
	Title    string
	Subtitle string
	Kind     string
	Keywords []string
	Primary  core.Action
	Actions  []core.Action
	Preview  *core.Preview
	Boost    float64 // higher sorts first among equally good matches
	Today    bool    // shown in the empty state (e.g. a deadline due today)
}

type LoadOptions struct {
	Now          time.Time
	ShowSpoilers bool // Worldloom only
}

type LoadResult struct {
	Items []HubItem
	// Warnings are human-readable problems (skipped files, newer schema versions). Never item content.
	Warnings []string
}

type SourceAdapter struct {
	ID         string // lorekeeper | cipherkeep | worldloom | classpad
	Name       string
	Scheme     string // custom URL scheme the app is expected to handle (docs/INTEGRATIONS.md)
	Triggers   []string
	DataDirEnv string // env var that overrides the data dir
	FolderName string // folder name under the OS app-data dir
	Load       func(dir string, o LoadOptions) LoadResult
}

type IntegrationConfig struct {
	Enabled      bool   `json:"enabled"`
	Dir          string `json:"dir,omitempty"` // override of the auto-detected folder
	DeepLinks    bool   `json:"deepLinks"`     // true once the app handles scheme:// links
	ShowSpoilers bool   `json:"showSpoilers"`  // Worldloom only
}

type IntegrationsFile = map[string]IntegrationConfig

// DeepLink builds scheme://path?k=v with params in the given order (like URLSearchParams).
func DeepLink(scheme, path string, params ...[2]string) string {
	var q []string
	for _, p := range params {
		q = append(q, url.QueryEscape(p[0])+"="+url.QueryEscape(p[1]))
	}
	return scheme + "://" + path + "?" + strings.Join(q, "&")
}

// ---------- helpers ----------

// DefaultDataDir is an app's data folder, honouring its env override.
func DefaultDataDir(env, folder, goos string) string {
	if o := os.Getenv(env); o != "" {
		return o
	}
	switch goos {
	case "darwin":
		return filepath.Join(home(), "Library", "Application Support", folder)
	case "windows":
		if a := os.Getenv("APPDATA"); a != "" {
			return filepath.Join(a, folder)
		}
		return filepath.Join(home(), "AppData", "Roaming", folder)
	}
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, folder)
	}
	return filepath.Join(home(), ".config", folder)
}

var encHeadRe = regexp.MustCompile(`"(classpad|cipherkeep)"\s*:\s*"enc`)

// readJSON returns the parsed value or a reason: missing | invalid | encrypted.
func readJSON(file string) (any, string) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, "missing"
	}
	head := data[:min(200, len(data))]
	if encHeadRe.Match(head) || strings.HasPrefix(string(data), "CKENC") {
		return nil, "encrypted"
	}
	var v any
	if json.Unmarshal(data, &v) != nil {
		return nil, "invalid"
	}
	return v, ""
}

// unwrapItems accepts a bare array or the {schemaVersion, items | data.items} wrapper.
func unwrapItems(v any) (items []any, schemaVersion float64, hasVersion bool) {
	if a, ok := v.([]any); ok {
		return a, 0, false
	}
	o, ok := v.(map[string]any)
	if !ok {
		return nil, 0, false
	}
	sv, hasVersion := o["schemaVersion"].(float64)
	inner := o["items"]
	if inner == nil {
		if d, ok := o["data"].(map[string]any); ok {
			inner = d["items"]
		}
	}
	if a, ok := inner.([]any); ok {
		return a, sv, hasVersion
	}
	return nil, 0, false
}

func listFiles(dir, ext string) []string {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		p := filepath.Join(dir, e.Name())
		if e.IsDir() {
			out = append(out, listFiles(p, ext)...)
		} else if strings.HasSuffix(e.Name(), ext) && !strings.HasPrefix(e.Name(), ".") {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}

func listDirs(dir string) []string {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			out = append(out, e.Name())
		}
	}
	slices.Sort(out)
	return out
}

var frontmatterRe = regexp.MustCompile(`(?s)^---\r?\n(.*?)\r?\n---\r?\n?(.*)$`)

// frontmatter splits `---` YAML frontmatter from a Markdown file; nil when absent or unparsable.
func frontmatter(text string) map[string]any {
	m := frontmatterRe.FindStringSubmatch(text)
	if m == nil {
		return nil
	}
	var data map[string]any
	if yaml.Unmarshal([]byte(m[1]), &data) != nil || data == nil {
		return nil
	}
	return data
}

// str returns v when it is a non-blank string.
func str(v any) string {
	if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
		return s
	}
	return ""
}

func strs(v any) []string {
	a, _ := v.([]any)
	var out []string
	for _, x := range a {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func num(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	}
	return 0, false
}

func relTo(dir, file string) string {
	r, err := filepath.Rel(dir, file)
	if err != nil {
		return file
	}
	return filepath.ToSlash(r)
}

func joinNonEmpty(sep string, parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), sep)
}

// ---------- providers ----------

func detectDir(a SourceAdapter, c IntegrationConfig) string {
	dir := c.Dir
	if dir == "" {
		dir = DefaultDataDir(a.DataDirEnv, a.FolderName, runtime.GOOS)
	}
	if st, err := os.Stat(dir); err == nil && st.IsDir() {
		return dir
	}
	return ""
}

// HubSourceProvider is one provider per adapter. Off until the user enables it; read-only; cached and
// refreshed in the background.
type HubSourceProvider struct {
	*Live
	adapter SourceAdapter
	cfg     *jsonstore.File[IntegrationsFile]
	ttl     time.Duration
	Now     func() time.Time // the date adapters see (deadlines "today"); default time.Now

	mu       sync.Mutex
	items    []HubItem
	warnings []string
	loadedAt time.Time
	loading  bool
}

func NewHubSource(a SourceAdapter, cfg *jsonstore.File[IntegrationsFile]) *HubSourceProvider {
	p := &HubSourceProvider{adapter: a, cfg: cfg, ttl: time.Minute, Now: time.Now,
		Live: &Live{ProviderInfo: core.ProviderInfo{ID: a.ID, Name: a.Name, Mode: core.ModeGlobal, Weight: 0.9, Triggers: a.Triggers}}}
	p.Compute = p.compute
	return p
}

func (p *HubSourceProvider) conf() IntegrationConfig { return p.cfg.Data()[p.adapter.ID] }

func (p *HubSourceProvider) Warnings() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.warnings)
}

// Reload reads the data folder now (used after enabling).
func (p *HubSourceProvider) Reload() {
	c := p.conf()
	dir := ""
	if c.Enabled {
		dir = detectDir(p.adapter, c)
	}
	var r LoadResult
	if dir != "" {
		func() {
			defer func() {
				if recover() != nil {
					r = LoadResult{Warnings: []string{"could not read data"}}
				}
			}()
			r = p.adapter.Load(dir, LoadOptions{Now: p.Now(), ShowSpoilers: c.ShowSpoilers})
		}()
	}
	p.mu.Lock()
	p.items, p.warnings = r.Items, r.Warnings
	if dir != "" {
		p.loadedAt = time.Now()
	}
	p.mu.Unlock()
}

func (p *HubSourceProvider) Refresh(context.Context) error { p.Reload(); return nil }

// ensure loads on first use and revalidates stale data in the background, so a keystroke never
// waits on disk after the first load.
func (p *HubSourceProvider) ensure() {
	if !p.conf().Enabled {
		return
	}
	p.mu.Lock()
	first := p.loadedAt.IsZero()
	stale := !first && time.Since(p.loadedAt) > p.ttl && !p.loading
	if stale {
		p.loading = true
	}
	p.mu.Unlock()
	if first {
		p.Reload()
	} else if stale {
		go func() {
			p.Reload()
			p.mu.Lock()
			p.loading = false
			p.mu.Unlock()
		}()
	}
}

// route rewrites a deeplink primary into "launch the app" until the app is known to handle its scheme.
func (p *HubSourceProvider) route(a core.Action) core.Action {
	if a.Kind != core.KindDeeplink || p.conf().DeepLinks || runtime.GOOS != "darwin" {
		return a
	}
	return core.Action{ID: "launch", Title: "Open " + p.adapter.Name, Kind: core.KindRun, Payload: Run{File: "open", Args: []string{"-a", p.adapter.Name}}}
}

func (p *HubSourceProvider) compute(_ context.Context, q core.ParsedQuery, _ *core.Context) ([]core.ResultItem, error) {
	if !p.conf().Enabled {
		return nil, nil
	}
	p.ensure()
	p.mu.Lock()
	items := p.items
	p.mu.Unlock()
	// Without text the default list only gets "today" items.
	if q.Text == "" {
		var out []core.ResultItem
		for _, i := range items {
			if i.Today && len(out) < 8 {
				out = append(out, p.toResult(i, float64(700-len(out))))
			}
		}
		return out, nil
	}
	var idx matcher.Index[HubItem]
	for _, i := range items {
		idx.Add(strings.Join(append([]string{i.Title}, i.Keywords...), " "), i)
	}
	var out []core.ResultItem
	for _, h := range idx.Search(q.Text, 30) {
		out = append(out, p.toResult(h.Item, float64(h.Score)+h.Item.Boost*5))
	}
	return out, nil
}

func (p *HubSourceProvider) toResult(i HubItem, score float64) core.ResultItem {
	acts := slices.Clone(i.Actions)
	if i.Primary.Kind == core.KindDeeplink {
		u, _ := Field(i.Primary.Payload, "url")
		dl := i.Primary
		dl.ID, dl.Title = "deeplink", "Try "+p.adapter.Scheme+":// link"
		acts = append(acts, dl, core.Action{ID: "copy-link", Title: "Copy deep link", Kind: core.KindCopy, Payload: TextPayload{u}})
	}
	return Item(p.ID, core.ResultItem{ID: i.ID, Title: i.Title, Kind: i.Kind, Score: score, Subtitle: i.Subtitle,
		Primary: p.route(i.Primary), Actions: acts, Preview: i.Preview})
}

// NewHubSetup is the `hub` command: enable/disable integrations (asks first), shows detected folders
// and warnings.
func NewHubSetup(adapters []SourceAdapter, cfg *jsonstore.File[IntegrationsFile], providers map[string]*HubSourceProvider) *Live {
	l := &Live{ProviderInfo: core.ProviderInfo{ID: "hub", Name: "My apps", Mode: core.ModePrefixOnly, Weight: 1, Triggers: []string{"hub ", "hub", "integrations "}}}
	l.Compute = func(context.Context, core.ParsedQuery, *core.Context) ([]core.ResultItem, error) {
		var out []core.ResultItem
		for _, a := range adapters {
			c := cfg.Data()[a.ID]
			dir := detectDir(a, c)
			var warns []string
			if p := providers[a.ID]; p != nil {
				warns = p.Warnings()
			}
			verb, sub := "Enable", "Data folder not found"
			if c.Enabled {
				verb = "Disable"
				d := dir
				if d == "" {
					d = "folder missing"
				}
				sub = "Reading " + d
				if len(warns) > 0 {
					sub += fmt.Sprintf(" · %d warning(s)", len(warns))
				}
			} else if dir != "" {
				sub = "Found " + dir + " · read-only"
			}
			score := 100.0
			if dir != "" || c.Enabled {
				score = 500
			}
			pid := idPayload{a.ID}
			primary := core.Action{ID: "enable", Title: "Enable (read-only)", Kind: core.KindCustom, Confirm: true, Payload: pid}
			if c.Enabled {
				primary = core.Action{ID: "disable", Title: "Disable", Kind: core.KindCustom, Payload: pid}
			}
			dlTitle := "My " + a.Name + " handles " + a.Scheme + ":// links (turn deep links on)"
			if c.DeepLinks {
				dlTitle = "Open launches the app (turn deep links off)"
			}
			acts := []core.Action{
				{ID: "refresh", Title: "Reload now", Kind: core.KindCustom, Payload: pid},
				{ID: "deeplinks", Title: dlTitle, Kind: core.KindCustom, Payload: pid},
			}
			if a.ID == "worldloom" {
				t := "Show spoilers (off by default)"
				if c.ShowSpoilers {
					t = "Hide spoilers again"
				}
				acts = append(acts, core.Action{ID: "spoilers", Title: t, Kind: core.KindCustom, Confirm: !c.ShowSpoilers, Payload: pid})
			}
			for i, w := range warns[:min(5, len(warns))] {
				acts = append(acts, core.Action{ID: fmt.Sprintf("w%d", i), Title: "⚠ " + w, Kind: core.KindCustom, Payload: pid})
			}
			out = append(out, Item(l.ID, core.ResultItem{ID: "hub:" + a.ID, Title: verb + " " + a.Name, Subtitle: sub,
				Kind: "integration", Score: score, Primary: primary, Actions: acts}))
		}
		return out, nil
	}
	l.Custom = func(a core.Action, _ core.ResultItem, _ *core.Context) error {
		pl, _ := a.Payload.(idPayload)
		if !slices.ContainsFunc(adapters, func(x SourceAdapter) bool { return x.ID == pl.ID }) {
			return errors.New("unknown integration")
		}
		patch := func(fn func(*IntegrationConfig)) error {
			return cfg.Update(func(d IntegrationsFile) IntegrationsFile {
				if d == nil {
					d = IntegrationsFile{}
				}
				c := d[pl.ID]
				fn(&c)
				d[pl.ID] = c
				return d
			})
		}
		var err error
		switch a.ID {
		case "enable":
			err = patch(func(c *IntegrationConfig) { c.Enabled = true })
		case "disable":
			err = patch(func(c *IntegrationConfig) { c.Enabled = false })
		case "deeplinks":
			err = patch(func(c *IntegrationConfig) { c.DeepLinks = !c.DeepLinks })
		case "spoilers":
			err = patch(func(c *IntegrationConfig) { c.ShowSpoilers = !c.ShowSpoilers })
		}
		if p := providers[pl.ID]; p != nil {
			p.Reload()
		}
		return err
	}
	return l
}
