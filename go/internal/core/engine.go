package core

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

type EngineOptions struct {
	Timeout               time.Duration // per provider; 0 = 250 ms
	Frecency              *Frecency
	Weights               map[string]float64
	Ctx                   *Context
	Disabled              map[string]bool // provider ids the user has disabled
	ShowSensitiveGlobally bool            // include sensitive results in the default (non-trigger) list
}

// Batch is one provider's ranked results.
type Batch struct {
	ProviderID string
	Items      []ResultItem
	Error      string
}

type SearchEngine struct {
	mu          sync.RWMutex
	providers   []Provider // registration order
	invalidated map[int]func()
	nextInv     int
	Opts        EngineOptions
}

func NewEngine(opts EngineOptions) *SearchEngine {
	if opts.Timeout <= 0 {
		opts.Timeout = 250 * time.Millisecond
	}
	return &SearchEngine{Opts: opts, invalidated: map[int]func(){}}
}

// Register adds or replaces a provider.
func (e *SearchEngine) Register(p Provider) {
	e.mu.Lock()
	defer e.mu.Unlock()
	id := p.Info().ID
	for i, x := range e.providers {
		if x.Info().ID == id {
			e.providers[i] = p
			return
		}
	}
	e.providers = append(e.providers, p)
}

func (e *SearchEngine) Unregister(id string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.providers = slices.DeleteFunc(e.providers, func(p Provider) bool { return p.Info().ID == id })
}

func (e *SearchEngine) Get(id string) Provider {
	e.mu.RLock()
	defer e.mu.RUnlock()
	for _, p := range e.providers {
		if p.Info().ID == id {
			return p
		}
	}
	return nil
}

type ProviderSummary struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Mode     string   `json:"mode"`
	Triggers []string `json:"triggers"`
}

// List returns registered providers (for settings/onboarding toggles).
func (e *SearchEngine) List() []ProviderSummary {
	e.mu.RLock()
	defer e.mu.RUnlock()
	out := []ProviderSummary{}
	for _, p := range e.providers {
		i := p.Info()
		t := i.Triggers
		if t == nil {
			t = []string{}
		}
		out = append(out, ProviderSummary{i.ID, i.Name, i.Mode, t})
	}
	return out
}

// Invalidate tells attached clients that provider data changed after a query may already have run
// (e.g. the app index finished building); they re-run their latest query.
func (e *SearchEngine) Invalidate() {
	e.mu.RLock()
	fs := make([]func(), 0, len(e.invalidated))
	for _, f := range e.invalidated {
		fs = append(fs, f)
	}
	e.mu.RUnlock()
	for _, f := range fs {
		f()
	}
}

// OnInvalidate registers fn and returns an unsubscribe function.
func (e *SearchEngine) OnInvalidate(fn func()) func() {
	e.mu.Lock()
	defer e.mu.Unlock()
	id := e.nextInv
	e.nextInv++
	e.invalidated[id] = fn
	return func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		delete(e.invalidated, id)
	}
}

func (e *SearchEngine) Triggers() []string {
	e.mu.RLock()
	defer e.mu.RUnlock()
	var out []string
	for _, p := range e.providers {
		out = append(out, p.Info().Triggers...)
	}
	return out
}

func (e *SearchEngine) Ctx() *Context {
	if e.Opts.Ctx != nil {
		return e.Opts.Ctx
	}
	return &Context{Now: time.Now}
}

// Select returns the providers that answer a parsed query.
func (e *SearchEngine) Select(q ParsedQuery) []Provider {
	e.mu.RLock()
	defer e.mu.RUnlock()
	var out []Provider
	t := strings.ToLower(q.Trigger)
	for _, p := range e.providers {
		i := p.Info()
		if e.Opts.Disabled[i.ID] {
			continue
		}
		if q.Trigger != "" {
			if slices.ContainsFunc(i.Triggers, func(x string) bool { return strings.ToLower(x) == t }) {
				out = append(out, p)
			}
		} else if i.Mode == ModeGlobal {
			out = append(out, p)
		}
	}
	return out
}

// Search runs a query. Providers run concurrently; each provider's batch is emitted as soon as it
// finishes, so fast providers never wait for slow ones. onBatch is called from one goroutine at a
// time and never after ctx is cancelled. Search returns when every provider finished or timed out.
func (e *SearchEngine) Search(ctx context.Context, raw string, onBatch func(Batch)) {
	q := ParseQuery(raw, e.Triggers(), nil)
	chosen := e.Select(q)
	pc := e.Ctx()
	var emit sync.Mutex
	var wg sync.WaitGroup
	for _, p := range chosen {
		wg.Add(1)
		go func(p Provider) {
			defer wg.Done()
			info := p.Info()
			timeout := info.Timeout
			if timeout <= 0 {
				timeout = e.Opts.Timeout
			}
			local, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			type res struct {
				items []ResultItem
				err   error
			}
			ch := make(chan res, 1)
			go func() {
				defer func() {
					if r := recover(); r != nil {
						ch <- res{nil, fmt.Errorf("%v", r)}
					}
				}()
				items, err := p.Query(local, q, pc)
				ch <- res{items, err}
			}()
			var items []ResultItem
			errMsg := ""
			select {
			case r := <-ch:
				items = r.items
				if r.err != nil && local.Err() == nil {
					errMsg = r.err.Error()
				}
			case <-local.Done(): // timed out or aborted: keep nothing, never block on the provider
			}
			if ctx.Err() != nil {
				return
			}
			if q.Trigger == "" && !e.Opts.ShowSensitiveGlobally {
				items = slices.DeleteFunc(slices.Clone(items), func(i ResultItem) bool { return i.Sensitive })
			}
			w := info.Weight
			if w == 0 {
				w = 1
			}
			weights := map[string]float64{info.ID: w}
			for k, v := range e.Opts.Weights {
				weights[k] = v
			}
			ranked := Rank(items, RankContext{Query: q.Text, Weights: weights, Frecency: e.Opts.Frecency})
			emit.Lock()
			defer emit.Unlock()
			if ctx.Err() == nil {
				onBatch(Batch{ProviderID: info.ID, Items: ranked, Error: errMsg})
			}
		}(p)
	}
	wg.Wait()
}
