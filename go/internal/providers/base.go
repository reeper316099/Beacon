// Package providers holds Beacon's built-in result providers.
package providers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"sync"

	"beacon/internal/core"
)

// Run is one argv to spawn. Never a shell string.
type Run struct {
	File string   `json:"file"`
	Args []string `json:"args"`
	Cwd  string   `json:"cwd,omitempty"`
}

// Steps runs several argvs in order, each waiting for the previous one.
type Steps struct {
	Steps []Run `json:"steps"`
}

type TextPayload struct {
	Text string `json:"text"`
}
type PathPayload struct {
	Path string `json:"path"`
}
type URLPayload struct {
	URL string `json:"url"`
}

func CopyAction(text, title string) core.Action {
	if title == "" {
		title = "Copy"
	}
	return core.Action{ID: "copy", Title: title, Kind: core.KindCopy, Payload: TextPayload{text}}
}

// Item builds a result with the defaults the TypeScript `item()` helper used (score 300).
func Item(providerID string, it core.ResultItem) core.ResultItem {
	it.ProviderID = providerID
	if it.Score == 0 {
		it.Score = 300
	}
	if len(it.Actions) == 0 {
		it.Actions = nil
	}
	return it
}

// SpawnArgv starts argv detached (wait=false) or runs it to completion (wait=true).
func SpawnArgv(r Run, wait bool) error {
	cmd := exec.Command(r.File, r.Args...)
	cmd.Dir = r.Cwd
	hideWindow(cmd)
	if wait {
		if err := cmd.Run(); err != nil {
			return err
		}
		return nil
	}
	detach(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait() // reap
	return nil
}

// Live is the base for providers whose results are computed on the fly: it remembers the last results
// so Activate(itemID, actionID) can find the action to run.
type Live struct {
	core.ProviderInfo
	Compute func(ctx context.Context, q core.ParsedQuery, pc *core.Context) ([]core.ResultItem, error)
	// Custom handles `custom` actions.
	Custom func(a core.Action, it core.ResultItem, pc *core.Context) error

	mu    sync.Mutex
	cache map[string]core.ResultItem
}

func (l *Live) Info() core.ProviderInfo { return l.ProviderInfo }

func (l *Live) Query(ctx context.Context, q core.ParsedQuery, pc *core.Context) ([]core.ResultItem, error) {
	items, err := l.Compute(ctx, q, pc)
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	l.cache = make(map[string]core.ResultItem, len(items))
	for _, it := range items {
		l.cache[it.ID] = it
	}
	l.mu.Unlock()
	return items, nil
}

func (l *Live) Activate(_ context.Context, itemID, actionID string, pc *core.Context) error {
	l.mu.Lock()
	it, ok := l.cache[itemID]
	l.mu.Unlock()
	if !ok {
		return errors.New("result expired")
	}
	a, ok := FindAction(it, actionID)
	if !ok {
		return errors.New("unknown action")
	}
	return RunAction(a, it, pc, func(a core.Action) error {
		if l.Custom == nil {
			return errors.New("unsupported action")
		}
		return l.Custom(a, it, pc)
	})
}

// FindAction returns the primary action (empty id) or the action with that id.
func FindAction(it core.ResultItem, actionID string) (core.Action, bool) {
	if actionID == "" {
		return it.Primary, true
	}
	for _, a := range append([]core.Action{it.Primary}, it.Actions...) {
		if a.ID == actionID {
			return a, true
		}
	}
	return core.Action{}, false
}

// Field reads a string field from a payload (struct or map).
func Field(payload any, key string) (string, bool) {
	switch p := payload.(type) {
	case TextPayload:
		return p.Text, key == "text"
	case PathPayload:
		return p.Path, key == "path"
	case URLPayload:
		return p.URL, key == "url"
	case map[string]any:
		s, ok := p[key].(string)
		return s, ok
	case map[string]string:
		s, ok := p[key]
		return s, ok
	}
	return "", false
}

// RunAction executes the built-in action kinds; anything else goes to custom.
func RunAction(a core.Action, _ core.ResultItem, pc *core.Context, custom func(core.Action) error) error {
	var fx core.Effects
	if pc != nil {
		fx = pc.Effects
	}
	need := func(key, what string) (string, error) {
		v, ok := Field(a.Payload, key)
		if fx == nil || !ok {
			return "", fmt.Errorf("%s unavailable", what)
		}
		return v, nil
	}
	switch a.Kind {
	case core.KindCopy:
		t, err := need("text", "copy")
		if err != nil {
			return err
		}
		return fx.Copy(t)
	case core.KindOpen, core.KindReveal:
		p, err := need("path", "open")
		if err != nil {
			return err
		}
		if a.Kind == core.KindOpen {
			return fx.OpenPath(p)
		}
		return fx.Reveal(p)
	case core.KindDeeplink:
		u, err := need("url", "deep link")
		if err != nil {
			return err
		}
		return fx.OpenDeepLink(u)
	case core.KindURL:
		u, err := need("url", "url")
		if err != nil {
			return err
		}
		return fx.OpenURL(u)
	case core.KindRun:
		var steps []Run
		switch p := a.Payload.(type) {
		case Run:
			steps = []Run{p}
		case Steps:
			steps = p.Steps
		default: // a payload read back from JSON (pins, aliases)
			var v struct {
				Run
				Steps []Run `json:"steps"`
			}
			b, _ := json.Marshal(a.Payload)
			if json.Unmarshal(b, &v) != nil {
				return errors.New("bad command")
			}
			if steps = v.Steps; steps == nil {
				steps = []Run{v.Run}
			}
		}
		for _, s := range steps {
			if s.File == "" {
				return errors.New("bad command")
			}
			if err := SpawnArgv(s, len(steps) > 1); err != nil {
				return err
			}
		}
		return nil
	}
	return custom(a)
}
