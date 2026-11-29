package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"

	"beacon/internal/apps"
	"beacon/internal/core"
	"beacon/internal/extensions"
	"beacon/internal/jsonstore"
	"beacon/internal/providers"
	"beacon/internal/scripts"
	"beacon/internal/workflows"
)

type Options struct {
	DataDir  string
	CacheDir string
	Effects  core.Effects
	// SpawnExtension starts one extension process (the binary's extension-host mode).
	SpawnExtension func(extensions.Loaded) extensions.Proc
	// AppsFixture replaces app discovery with a JSON file (end-to-end tests).
	AppsFixture string
	ClipPaused  bool

	OnIndexed        func(apps int, ms int64)
	OnFiles          func(size int, scanning bool, scanned int)
	OnScriptsRunning func(n int)
	// OnDeleteImages removes stored clipboard images after a wipe.
	OnDeleteImages func(hashes []string)
}

type FilesStatus struct {
	Size     int  `json:"size"`
	Scanning bool `json:"scanning"`
	Scanned  int  `json:"scanned"`
}

// Backend owns indexes, frecency and every provider.
type Backend struct {
	o        Options
	Engine   *core.SearchEngine
	Frecency *core.Frecency
	Clip     *providers.ClipboardStore
	Apps     *apps.Provider
	Pins     *providers.PinStore
	Scripts  *scripts.Manager
	Ext      *ExtManager

	frecencyFile *jsonstore.File[core.FrecencyData]
	providersCfg *jsonstore.File[providersConfig]
	intFile      *jsonstore.File[providers.IntegrationsFile]
	hub          map[string]*providers.HubSourceProvider
	filesFile    *jsonstore.File[providers.FilesConfig]
	fileIndex    *providers.FileIndex
	scriptsCfg   *jsonstore.File[scripts.Config]
	trustFile    *jsonstore.File[scripts.TrustFile]
	wfStore      *workflows.Store
	wfProvider   *workflows.Provider
	extTrust     *jsonstore.File[[]string]

	mu            sync.Mutex
	filesCfg      providers.FilesConfig
	scriptEntries []scripts.Entry
	proxies       []string
	extList       []extensions.Info
	stops         []func()
	stopScripts   func()
	rebuilding    bool
	closed        chan struct{}
}

type providersConfig struct {
	Disabled []string `json:"disabled"`
}

type clipConfig struct {
	RetentionDays float64  `json:"retentionDays"`
	MaxItems      int      `json:"maxItems"`
	Ignore        []string `json:"ignore"` // regexes; copies matching any are never stored
}

func jfile[T any](dataDir, rel string, defaults func() T, validate func(*T) error) *jsonstore.File[T] {
	f := jsonstore.New(jsonstore.Options[T]{Path: filepath.Join(dataDir, filepath.FromSlash(rel)), Defaults: defaults, Validate: validate})
	f.Load()
	return f
}

// RecentsProvider shows the most frecent apps in the empty-query state.
type recentsProvider struct {
	apps *apps.Provider
	f    *core.Frecency
}

func (r recentsProvider) Info() core.ProviderInfo {
	return core.ProviderInfo{ID: "recents", Name: "Recent", Mode: core.ModeGlobal, Weight: 1}
}

func appItem(a apps.AppEntry, score float64, subtitle string) core.ResultItem {
	acts := make([]core.Action, len(a.Actions))
	for i, x := range a.Actions {
		acts[i] = core.Action{ID: x.ID, Title: x.Title, Kind: core.KindCustom}
	}
	return core.ResultItem{ID: a.ID, ProviderID: "apps", Title: a.Name, Subtitle: subtitle, Kind: "app", Score: score, Icon: a.IconPath,
		Primary: core.Action{ID: "launch", Title: "Open", Kind: core.KindOpen}, Actions: acts}
}

func (r recentsProvider) Query(_ context.Context, q core.ParsedQuery, _ *core.Context) ([]core.ResultItem, error) {
	if q.Text != "" {
		return nil, nil
	}
	var out []core.ResultItem
	for _, t := range r.f.Top(8) {
		if a, ok := r.apps.Get(t.Key); ok {
			out = append(out, appItem(a, 100+t.Score, ""))
		}
	}
	return out, nil
}

// myAppsProvider is the empty-state "Launch my apps": whichever of the user's four apps are installed.
type myAppsProvider struct {
	apps  *apps.Provider
	names map[string]bool
}

func (m myAppsProvider) Info() core.ProviderInfo {
	return core.ProviderInfo{ID: "myapps", Name: "My apps", Mode: core.ModeGlobal, Weight: 1}
}

func (m myAppsProvider) Query(_ context.Context, q core.ParsedQuery, _ *core.Context) ([]core.ResultItem, error) {
	if q.Text != "" {
		return nil, nil
	}
	var out []core.ResultItem
	for _, a := range m.apps.All() {
		if m.names[strings.ToLower(a.Name)] {
			out = append(out, appItem(a, 50, "My apps"))
		}
	}
	return out, nil
}

// New loads every config and data file and registers all providers. App discovery and the file index
// build in the background.
func New(o Options) (*Backend, error) {
	b := &Backend{o: o, closed: make(chan struct{})}
	dd := o.DataDir
	b.frecencyFile = jsonstore.New(jsonstore.Options[core.FrecencyData]{Path: filepath.Join(dd, "data", "frecency", "frecency.json"),
		Defaults: func() core.FrecencyData { return core.FrecencyData{} }, Version: 1})
	fd, _ := b.frecencyFile.Load()
	b.Frecency = core.NewFrecency(0, nil, 0, fd)
	pc := &core.Context{Now: time.Now, Effects: o.Effects}
	b.Engine = core.NewEngine(core.EngineOptions{Frecency: b.Frecency, Timeout: 250 * time.Millisecond, Ctx: pc})

	// User config: hand-editable JSON; invalid edits are quarantined and defaults used.
	links := jfile(dd, "config/quicklinks.json", func() []providers.Quicklink { return providers.DefaultQuicklinks }, func(l *[]providers.Quicklink) error {
		for _, q := range *l {
			if q.Keyword == "" {
				return errBadConfig
			}
		}
		return nil
	})
	rates := jfile(dd, "config/rates.json", func() map[string]float64 { return map[string]float64{} }, nil)
	timersFile := jfile(dd, "data/timers.json", func() []providers.TimerRec { return []providers.TimerRec{} }, nil)
	timers := providers.NewTimerStore(providers.TimerHooks{
		OnFire:   func(t providers.TimerRec) { notify(o.Effects, t.Label, "Timer finished") },
		OnChange: func(all []providers.TimerRec) { timersFile.Set(all) },
	})
	timers.Restore(timersFile.Data())

	b.Apps = apps.NewProvider()
	b.Engine.Register(b.Apps)

	snippets := jfile(dd, "data/snippets/snippets.json", func() []providers.Snippet { return []providers.Snippet{} }, nil)
	notes := jfile(dd, "data/notes/notes.json", func() []providers.Note { return []providers.Note{} }, nil)
	todos := jfile(dd, "data/todos/todos.json", func() []providers.Todo { return []providers.Todo{} }, nil)
	pinFile := jfile(dd, "data/pins.json", func() providers.PinList { return providers.PinList{} }, nil)
	aliasFile := jfile(dd, "config/aliases.json", func() providers.AliasMap { return providers.AliasMap{} }, nil)
	clipCfg := jfile(dd, "config/clipboard.json", func() clipConfig { return clipConfig{RetentionDays: 7, MaxItems: 500, Ignore: []string{}} }, func(c *clipConfig) error {
		if c.RetentionDays <= 0 || c.MaxItems <= 0 {
			return errBadConfig
		}
		return nil
	}).Data()
	var ignore []*regexp.Regexp
	for _, p := range clipCfg.Ignore {
		if re, err := regexp.Compile(p); err == nil {
			ignore = append(ignore, re)
		}
	}
	b.Clip = providers.NewClipboardStore(providers.ClipboardOptions{Path: filepath.Join(dd, "data", "clipboard", "history.jsonl"),
		Retention: time.Duration(clipCfg.RetentionDays * float64(24*time.Hour)), MaxItems: clipCfg.MaxItems, Ignore: ignore})
	b.Clip.SetPaused(o.ClipPaused)
	b.Clip.Load()
	b.every(time.Hour, b.Clip.Prune)
	b.Pins = &providers.PinStore{File: pinFile}

	// My apps hub: every adapter is off until enabled (via `hub `), read-only, re-read lazily.
	b.intFile = jfile(dd, "config/integrations.json", func() providers.IntegrationsFile { return providers.IntegrationsFile{} }, nil)
	b.hub = map[string]*providers.HubSourceProvider{}
	myApps := map[string]bool{}
	for _, a := range providers.HubAdapters {
		b.hub[a.ID] = providers.NewHubSource(a, b.intFile)
		myApps[strings.ToLower(a.Name)] = true
	}

	// Files: configurable source; the built-in index builds in the background.
	b.filesFile = jfile(dd, "config/files.json", defaultFilesConfig, validateFilesConfig)
	b.filesCfg = b.filesFile.Data()
	termCfg := jfile(dd, "config/terminal.json", func() providers.TerminalConfig { return providers.TerminalConfig{} }, nil).Data()
	bmFile := jfile(dd, "config/bookmarks.json", func() providers.BookmarkConfig { return providers.BookmarkConfig{Enabled: []string{}} }, nil)
	b.fileIndex = &providers.FileIndex{}
	if b.filesCfg.Source == "builtin" {
		b.fileIndex.Load(b.snapshotPath()) // instant results from the last session
		go func() {
			b.RebuildFiles()
			b.mu.Lock()
			roots, ign := b.filesCfg.Roots, b.ignoreRules()
			b.mu.Unlock()
			if stop, err := providers.WatchFiles(b.fileIndex, roots, ign); err == nil {
				b.addStop(stop)
			}
			// Periodic low-priority rebuild catches changes the shallow watcher can't see.
			b.every(30*time.Minute, b.RebuildFiles)
		}()
	}
	b.Engine.Register(recentsProvider{b.Apps, b.Frecency})

	// Per-provider switches (config/providers.json).
	b.providersCfg = jfile(dd, "config/providers.json", func() providersConfig { return providersConfig{Disabled: []string{}} }, nil)
	b.ReloadProviderConfig()

	// Scripts, workflows, extensions.
	b.scriptsCfg = jfile(dd, "config/scripts.json", scripts.DefaultConfig, func(c *scripts.Config) error {
		if c.TimeoutSec <= 0 || c.MaxOutputBytes <= 0 || c.Concurrency <= 0 {
			return errBadConfig
		}
		return nil
	})
	b.trustFile = jfile(dd, "config/script-trust.json", func() scripts.TrustFile { return scripts.TrustFile{} }, nil)
	os.MkdirAll(b.scriptsDir(), 0o755)
	sshCfg := filepath.Join(home(), ".ssh", "config")
	b.Scripts = scripts.NewManager(scripts.Deps{
		Config:  b.effectiveScriptsConfig,
		Entries: b.ScriptEntries,
		Trust:   &scripts.Trust{File: b.trustFile, SnapshotDir: filepath.Join(dd, "data", "script-runs", "trusted")},
		Effects: func() core.Effects { return o.Effects }, HistoryFile: filepath.Join(dd, "data", "script-runs", "history.jsonl"),
		SSHHosts: func() []string {
			var out []string
			for _, h := range providers.ParseSshConfig(sshCfg) {
				out = append(out, h.Alias)
			}
			return out
		},
		OnRunningChange: o.OnScriptsRunning,
	})
	b.ReloadScripts()
	b.watchFile(b.scriptsCfg.Path(), func() { b.scriptsCfg.Load(); b.ReloadScripts() })

	b.wfStore = &workflows.Store{Dir: filepath.Join(dd, "workflows")}
	os.MkdirAll(b.wfStore.Dir, 0o755)
	b.wfProvider = workflows.NewProvider(b.wfStore, func(ref string, args []string) (bool, string) {
		r := b.Scripts.RunHeadless(ref, args)
		return r.OK, r.Error
	})
	b.reloadWorkflows()
	b.watchDir(b.wfStore.Dir, 250*time.Millisecond, b.reloadWorkflows)

	b.extTrust = jfile(dd, "config/extension-trust.json", func() []string { return []string{} }, nil)
	if o.SpawnExtension != nil {
		b.Ext = NewExtManager(dd, o.SpawnExtension, o.Effects, b.syncExtensions)
	}

	// Resolve free text to its best result (used by the alias / hotkey commands).
	resolve := func(text string) *core.ResultItem {
		skip := map[string]bool{"recents": true, "pins": true, "aliases": true, "alias": true, "hotkey": true, "todos": true}
		var best *core.ResultItem
		var mu sync.Mutex
		b.Engine.Search(context.Background(), text, func(batch core.Batch) {
			mu.Lock()
			defer mu.Unlock()
			for _, i := range batch.Items {
				if !skip[i.ProviderID] && (best == nil || i.Score > best.Score) {
					x := i
					best = &x
				}
			}
		})
		return best
	}
	sources := map[string]providers.FileSource{"spotlight": providers.MdfindSource(providers.RealExec),
		"everything": providers.EverythingSource(providers.RealExec), "locate": providers.LocateSource(providers.RealExec)}
	terminal := func() providers.TerminalConfig { return termCfg }
	list := []core.Provider{
		providers.NewPins(b.Pins),
		scripts.NewProvider(b.Scripts, b.ScriptEntries, b.scriptsCfg, b.scriptsDir(), b.ReloadScripts),
		b.wfProvider,
	}
	if b.Ext != nil {
		list = append(list, extensions.NewAdmin(b.ExtList, b.Ext.Bridge()))
	}
	adapters := providers.HubAdapters
	list = append(list, providers.NewHubSetup(adapters, b.intFile, b.hub))
	for _, a := range adapters {
		list = append(list, b.hub[a.ID])
	}
	list = append(list,
		myAppsProvider{b.Apps, myApps},
		providers.NewFiles(b.fileIndex, b.FilesConfig, sources, terminal),
		providers.NewSsh("", terminal, false),
		providers.NewBookmarks(bmFile, nil, nil),
		providers.NewAliases(aliasFile),
		providers.NewBind("alias", "Aliases", aliasFile, resolve),
		providers.NewBind("hotkey", "Hotkeys", aliasFile, resolve),
		providers.NewClipboard(b.Clip, o.OnDeleteImages),
		providers.NewSnippets(snippets),
		providers.NewNotes(notes),
		providers.NewTodos(todos),
		providers.NewCalculator(func() map[string]float64 { return rates.Data() }),
		providers.NewColors(),
		providers.NewDev(),
		providers.NewSystem(),
		providers.NewQuicklinks(links.Data()),
		providers.NewEmoji(),
		providers.NewTimers(timers),
		providers.NewProcesses(),
	)
	for _, p := range list {
		b.Engine.Register(p)
	}
	if b.Ext != nil {
		b.Ext.Init()
	}

	// Index apps in the background; search is usable (empty) immediately.
	go b.indexApps()
	// Frecency is saved when it changes.
	last := ""
	b.every(3*time.Second, func() {
		d := b.Frecency.Serialize()
		j, _ := json.Marshal(d)
		if string(j) != last {
			last = string(j)
			b.frecencyFile.Set(d)
		}
	})
	return b, nil
}

var errBadConfig = jsonErr("invalid configuration")

type jsonErr string

func (e jsonErr) Error() string { return string(e) }

func home() string { h, _ := os.UserHomeDir(); return h }

func notify(fx core.Effects, title, body string) {
	if fx != nil {
		fx.Notify(title, body)
	}
}

func defaultFilesConfig() providers.FilesConfig {
	return providers.FilesConfig{Source: "builtin", Roots: []string{home()}, MaxFiles: 100_000, IgnoreNames: []string{}, IgnoreGlobs: []string{}}
}

func validateFilesConfig(c *providers.FilesConfig) error {
	if !slices.Contains([]string{"builtin", "spotlight", "everything", "locate"}, c.Source) || c.MaxFiles <= 0 {
		return errBadConfig
	}
	if c.Roots == nil {
		c.Roots = []string{home()}
	}
	return nil
}

func (b *Backend) every(d time.Duration, f func()) {
	t := time.NewTicker(d)
	go func() {
		for {
			select {
			case <-t.C:
				f()
			case <-b.closed:
				t.Stop()
				return
			}
		}
	}()
}

func (b *Backend) addStop(f func()) { b.mu.Lock(); b.stops = append(b.stops, f); b.mu.Unlock() }

// watchFile calls f when the file changes (hand edits take effect live).
func (b *Backend) watchFile(path string, f func()) {
	b.watchDir(filepath.Dir(path), 200*time.Millisecond, f, filepath.Base(path))
}

func (b *Backend) watchDir(dir string, debounce time.Duration, f func(), only ...string) {
	os.MkdirAll(dir, 0o755)
	w, err := fsnotify.NewWatcher()
	if err != nil || w.Add(dir) != nil {
		return
	}
	var t *time.Timer
	var mu sync.Mutex
	go func() {
		for {
			select {
			case <-b.closed:
				w.Close()
				return
			case ev, ok := <-w.Events:
				if !ok {
					return
				}
				if len(only) > 0 && !slices.Contains(only, filepath.Base(ev.Name)) {
					continue
				}
				mu.Lock()
				if t != nil {
					t.Stop()
				}
				t = time.AfterFunc(debounce, f)
				mu.Unlock()
			case <-w.Errors:
			}
		}
	}()
}

func (b *Backend) indexApps() {
	t0 := time.Now()
	var list []apps.AppEntry
	if b.o.AppsFixture != "" {
		list, _ = apps.LoadFixture(b.o.AppsFixture)
	} else {
		list = apps.Discover(runtime.GOOS, apps.Options{})
	}
	b.Apps.SetAll(list)
	b.Engine.Invalidate() // a query typed before the index was ready shows its results now
	if b.o.OnIndexed != nil {
		b.o.OnIndexed(len(list), time.Since(t0).Milliseconds())
	}
	if b.o.AppsFixture == "" {
		roots := apps.Roots(runtime.GOOS)
		if stop, err := apps.WatchRoots(roots, func(root string) { b.Apps.ReplaceSource(root, apps.DiscoverRoot(runtime.GOOS, root)) }, 400*time.Millisecond); err == nil {
			b.addStop(stop)
		}
	}
}

// ---------- files ----------

func (b *Backend) snapshotPath() string {
	return filepath.Join(b.o.CacheDir, "file-index", "index.txt")
}

func (b *Backend) FilesConfig() providers.FilesConfig {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.filesCfg
}

func (b *Backend) ignoreRules() providers.IgnoreRules {
	return providers.MakeIgnore(append(slices.Clone(providers.DefaultIgnoreNames), b.filesCfg.IgnoreNames...), b.filesCfg.IgnoreGlobs)
}

func (b *Backend) reportFiles() {
	if b.o.OnFiles != nil {
		scanning, scanned, size := b.fileIndex.Status()
		b.o.OnFiles(size, scanning, scanned)
	}
}

func (b *Backend) FilesStatus() FilesStatus {
	scanning, scanned, size := b.fileIndex.Status()
	return FilesStatus{size, scanning, scanned}
}

// RebuildFiles re-reads config/files.json and crawls again (a newer rebuild supersedes a running one).
func (b *Backend) RebuildFiles() {
	b.filesFile.Load()
	b.mu.Lock()
	b.filesCfg = b.filesFile.Data()
	cfg, ign := b.filesCfg, b.ignoreRules()
	b.mu.Unlock()
	if cfg.Source != "builtin" {
		return
	}
	stop := make(chan struct{})
	go func() {
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				b.reportFiles()
			case <-stop:
				return
			}
		}
	}()
	b.fileIndex.Rebuild(providers.CrawlOptions{Roots: cfg.Roots, Ignore: ign, MaxFiles: cfg.MaxFiles, Gitignore: cfg.Gitignore})
	close(stop)
	b.fileIndex.Save(b.snapshotPath())
	debug.FreeOSMemory() // hand the crawl's garbage back right away (idle memory matters)
	b.reportFiles()
}

// ---------- providers / integrations ----------

func (b *Backend) ReloadProviderConfig() {
	b.providersCfg.Load()
	off := map[string]bool{}
	for _, id := range b.providersCfg.Data().Disabled {
		off[id] = true
	}
	b.Engine.Opts.Disabled = off
}

func (b *Backend) ReloadIntegrations() {
	b.intFile.Load()
	for _, p := range b.hub {
		p.Reload()
	}
}

func (b *Backend) Providers() []core.ProviderSummary { return b.Engine.List() }

// ---------- scripts / workflows ----------

func (b *Backend) scriptsDir() string { return filepath.Join(b.o.DataDir, "scripts") }

// effectiveScriptsConfig always includes the default scripts folder so "New script" has a home.
func (b *Backend) effectiveScriptsConfig() scripts.Config {
	c := b.scriptsCfg.Data()
	if !slices.ContainsFunc(c.Folders, func(f scripts.Folder) bool { return f.Path == b.scriptsDir() }) {
		c.Folders = append(slices.Clone(c.Folders), scripts.Folder{Path: b.scriptsDir()})
	}
	return c
}

func (b *Backend) ScriptEntries() []scripts.Entry {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.scriptEntries
}

func (b *Backend) ReloadScripts() {
	c := b.effectiveScriptsConfig()
	entries := scripts.Scan(c, runtime.GOOS)
	var folders []string
	for _, f := range c.Folders {
		folders = append(folders, f.Path)
	}
	stop, _ := scripts.Watch(folders, b.ReloadScripts, 300*time.Millisecond)
	b.mu.Lock()
	old := b.stopScripts
	b.scriptEntries, b.stopScripts = entries, stop
	b.mu.Unlock()
	if old != nil {
		old()
	}
}

func (b *Backend) reloadWorkflows() {
	b.wfStore.Load()
	b.wfProvider.RefreshTriggers()
}

func (b *Backend) ReloadAll() {
	b.scriptsCfg.Load()
	b.trustFile.Load()
	b.ReloadScripts()
	b.reloadWorkflows()
}

func (b *Backend) HeadlessRun(script string, args []string) scripts.HeadlessResult {
	return b.Scripts.RunHeadless(script, args)
}

// ---------- extensions ----------

func (b *Backend) ExtList() []extensions.Info {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.extList
}

// syncExtensions registers one provider per enabled extension.
func (b *Backend) syncExtensions(list []extensions.Info) {
	b.mu.Lock()
	old := b.proxies
	b.extList, b.proxies = list, nil
	b.mu.Unlock()
	for _, id := range old {
		b.Engine.Unregister("ext:" + id)
	}
	var ids []string
	for _, info := range list {
		if info.State != "enabled" && info.State != "restarting" {
			continue
		}
		b.Engine.Register(extensions.NewProxy(info, b.Ext.Bridge(), b.extTrust))
		ids = append(ids, info.ID)
	}
	b.mu.Lock()
	b.proxies = ids
	b.mu.Unlock()
}

// ---------- the UI protocol ----------

// Attach serves one UI client (the launcher's port).
func (b *Backend) Attach(post func(core.ServerMessage)) *core.Service {
	return core.Attach(b.Engine, post, core.ServiceHooks{
		Pin: func(i core.ResultItem) bool { on, _ := b.Pins.Toggle(i); return on },
		ScriptRun: func(m core.ClientMessage, post func(map[string]any)) {
			go b.Scripts.Run(m.RunID, scripts.RunRequest{ScriptID: m.ScriptID, Args: m.Args, TrustHash: m.TrustHash, Confirmed: m.Confirmed,
				Selection: selection(m)}, func(e scripts.Event) { post(e) })
		},
		ScriptCancel: b.Scripts.Cancel,
	})
}

func selection(m core.ClientMessage) *string {
	if m.Selection == "" {
		return nil
	}
	s := m.Selection
	return &s
}

// HeadlessQuery runs one query to completion (the CLI): the top 30 results, provider errors first.
func (b *Backend) HeadlessQuery(text string) []any {
	ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
	defer cancel()
	type row struct {
		Title    string  `json:"title"`
		Subtitle *string `json:"subtitle"`
		Kind     string  `json:"kind"`
		Provider string  `json:"provider"`
		Score    float64 `json:"score"`
	}
	var mu sync.Mutex
	var out []row
	b.Engine.Search(ctx, text, func(batch core.Batch) {
		mu.Lock()
		defer mu.Unlock()
		if batch.Error != "" {
			out = append(out, row{Title: "provider error: " + batch.Error, Kind: "error", Provider: batch.ProviderID, Score: 9999})
		}
		for _, i := range batch.Items {
			var sub *string
			if i.Subtitle != "" {
				s := i.Subtitle
				sub = &s
			}
			out = append(out, row{i.Title, sub, i.Kind, i.ProviderID, i.Score})
		}
	})
	sort.SliceStable(out, func(a, c int) bool { return out[a].Score > out[c].Score })
	res := make([]any, 0, min(30, len(out)))
	for _, r := range out[:min(30, len(out))] {
		res = append(res, r)
	}
	return res
}

// ActivateDirect runs an item's primary action (per-item global hotkeys).
func (b *Backend) ActivateDirect(providerID, itemID string) {
	if a, ok := b.Engine.Get(providerID).(core.Activator); ok {
		a.Activate(context.Background(), itemID, "", b.Engine.Ctx())
	}
}

// Close stops watchers, extension processes and timers and flushes pending writes.
func (b *Backend) Close() {
	select {
	case <-b.closed:
		return
	default:
	}
	close(b.closed)
	b.mu.Lock()
	stops := append(b.stops, b.stopScripts)
	b.mu.Unlock()
	for _, s := range stops {
		if s != nil {
			s()
		}
	}
	if b.Ext != nil {
		b.Ext.Close()
	}
	b.fileIndex.Cancel()
	b.frecencyFile.Set(b.Frecency.Serialize())
	b.Clip.Flush()
}
