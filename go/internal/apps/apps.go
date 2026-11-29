// Package apps discovers installed applications on Windows, macOS and Linux and serves them as a
// fuzzy-searchable provider.
package apps

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"

	"beacon/internal/core"
)

// LaunchSpec is a program to run: always exec(file, args), never a shell string.
type LaunchSpec struct {
	File string   `json:"file"`
	Args []string `json:"args"`
}

type AppAction struct {
	ID     string     `json:"id"`
	Title  string     `json:"title"`
	Launch LaunchSpec `json:"launch"`
}

type AppEntry struct {
	// ID is stable and unique per platform (desktop-file id, bundle path, lnk path, AppID).
	ID       string      `json:"id"`
	Name     string      `json:"name"`
	Keywords []string    `json:"keywords"`
	Launch   LaunchSpec  `json:"launch"`
	IconPath string      `json:"iconPath,omitempty"` // an icon file, or a path the shell can get an icon for
	Source   string      `json:"source"`             // where the entry came from (for incremental refresh)
	Actions  []AppAction `json:"actions"`
}

// Options are the injectable parts of discovery.
type Options struct {
	// StartApps returns `Get-StartApps | ConvertTo-Json` output (Windows); nil runs PowerShell.
	StartApps func() (string, error)
}

// Discover lists the apps for a platform (runtime.GOOS values).
func Discover(goos string, o Options) []AppEntry {
	switch goos {
	case "linux":
		return DiscoverLinux(LinuxOptions{})
	case "darwin":
		return DiscoverMac(nil)
	}
	sa := o.StartApps
	if sa == nil {
		sa = realStartApps
	}
	return DiscoverWindows(nil, sa)
}

// Roots are the directories Discover scans, for watching.
func Roots(goos string) []string {
	switch goos {
	case "linux":
		return LinuxAppDirs(LinuxEnvFromOS())
	case "darwin":
		return MacAppDirs()
	}
	return WinStartMenuDirs(os.Getenv)
}

// DiscoverRoot rescans one root.
func DiscoverRoot(goos, root string) []AppEntry {
	switch goos {
	case "linux":
		return DiscoverLinux(LinuxOptions{Dirs: []string{root}})
	case "darwin":
		return DiscoverMac([]string{root})
	}
	return DiscoverWindows([]string{root}, nil)
}

// LoadFixture reads a JSON list of entries (end-to-end tests: BEACON_APPS_FIXTURE).
func LoadFixture(file string) ([]AppEntry, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var es []AppEntry
	return es, json.Unmarshal(b, &es)
}

var e2eLogMu sync.Mutex

// Launch starts spec detached. End-to-end tests (BEACON_E2E_LOG) record launches instead.
func Launch(spec LaunchSpec) error {
	if log := os.Getenv("BEACON_E2E_LOG"); log != "" {
		e2eLogMu.Lock()
		defer e2eLogMu.Unlock()
		f, err := os.OpenFile(log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		defer f.Close()
		b, _ := json.Marshal(map[string]any{"kind": "launch", "file": spec.File, "args": spec.Args})
		_, err = f.Write(append(b, '\n'))
		return err
	}
	cmd := exec.Command(spec.File, spec.Args...)
	detach(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	return nil
}

// Provider is the apps provider with incremental refresh: ReplaceSource swaps only the entries from
// one root, so a watcher event never forces a full rescan.
type Provider struct {
	*core.NameIndexProvider
	mu       sync.RWMutex
	bySource map[string][]AppEntry
	order    []string
	byID     map[string]AppEntry
}

func NewProvider() *Provider {
	return &Provider{NameIndexProvider: core.NewNameIndexProvider("apps", "Applications", nil, 0),
		bySource: map[string][]AppEntry{}, byID: map[string]AppEntry{}}
}

func (p *Provider) Get(id string) (AppEntry, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	e, ok := p.byID[id]
	return e, ok
}

// All returns every app, in discovery order.
func (p *Provider) All() []AppEntry {
	p.mu.RLock()
	defer p.mu.RUnlock()
	var out []AppEntry
	for _, src := range p.order {
		for _, e := range p.bySource[src] {
			if x, ok := p.byID[e.ID]; ok && x.Source == e.Source {
				out = append(out, e)
			}
		}
	}
	return out
}

func (p *Provider) Count() int {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return len(p.byID)
}

func (p *Provider) Activate(_ context.Context, itemID, actionID string, _ *core.Context) error {
	e, ok := p.Get(itemID)
	if !ok {
		return errors.New("unknown app")
	}
	spec := e.Launch
	if actionID != "" && actionID != "launch" {
		found := false
		for _, a := range e.Actions {
			if a.ID == actionID {
				spec, found = a.Launch, true
			}
		}
		if !found {
			return errors.New("unknown action")
		}
	}
	return Launch(spec)
}

func (p *Provider) SetAll(entries []AppEntry) {
	p.mu.Lock()
	p.bySource = map[string][]AppEntry{}
	p.order = nil
	for _, e := range entries {
		if _, ok := p.bySource[e.Source]; !ok {
			p.order = append(p.order, e.Source)
		}
		p.bySource[e.Source] = append(p.bySource[e.Source], e)
	}
	p.mu.Unlock()
	p.rebuild()
}

func (p *Provider) ReplaceSource(source string, entries []AppEntry) {
	p.mu.Lock()
	if _, ok := p.bySource[source]; !ok {
		p.order = append(p.order, source)
	}
	p.bySource[source] = entries
	p.mu.Unlock()
	p.rebuild()
}

func (p *Provider) rebuild() {
	p.mu.Lock()
	p.byID = map[string]AppEntry{}
	var list []core.NameEntry
	for _, src := range p.order {
		for _, e := range p.bySource[src] {
			if _, dup := p.byID[e.ID]; dup {
				continue
			}
			p.byID[e.ID] = e
			acts := make([]core.Action, len(e.Actions))
			for i, a := range e.Actions {
				acts[i] = core.Action{ID: a.ID, Title: a.Title, Kind: core.KindCustom}
			}
			list = append(list, core.NameEntry{ID: e.ID, Title: e.Name, Kind: "app", Keywords: e.Keywords, Icon: e.IconPath,
				Actions: acts, Primary: core.Action{ID: "launch", Title: "Open", Kind: core.KindOpen, Payload: e.Launch}})
		}
	}
	p.mu.Unlock()
	p.Set(list)
}

// WatchRoots calls onChange(root), debounced per root, so the caller rescans just that root.
// Missing roots are tolerated. Returns a stop function.
func WatchRoots(roots []string, onChange func(root string), debounce time.Duration) (func(), error) {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	for _, r := range roots {
		if w.Add(r) != nil {
			continue
		}
		// two levels, like the TypeScript watcher (Linux keeps .desktop files in subfolders)
		ents, _ := os.ReadDir(r)
		for _, e := range ents {
			if e.IsDir() && !strings.HasSuffix(e.Name(), ".app") {
				_ = w.Add(filepath.Join(r, e.Name()))
			}
		}
	}
	var mu sync.Mutex
	timers := map[string]*time.Timer{}
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-done:
				return
			case ev, ok := <-w.Events:
				if !ok {
					return
				}
				root := ev.Name
				for _, r := range roots {
					if strings.HasPrefix(ev.Name, r) {
						root = r
						break
					}
				}
				mu.Lock()
				if t := timers[root]; t != nil {
					t.Stop()
				}
				timers[root] = time.AfterFunc(debounce, func() { onChange(root) })
				mu.Unlock()
			case <-w.Errors:
			}
		}
	}()
	return func() {
		close(done)
		w.Close()
		mu.Lock()
		for _, t := range timers {
			t.Stop()
		}
		mu.Unlock()
	}, nil
}
