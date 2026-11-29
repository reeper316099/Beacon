package core

import (
	"context"
	"strings"
	"sync"

	"beacon/internal/matcher"
)

type NameEntry struct {
	ID       string
	Title    string
	Subtitle string
	Kind     string
	Keywords []string
	Icon     string
	Actions  []Action
	Primary  Action
}

// NameIndexProvider is a generic fuzzy provider over a name index (apps, files, ...).
type NameIndexProvider struct {
	ProviderInfo
	Limit int

	mu    sync.RWMutex
	index matcher.Index[*NameEntry]
}

func NewNameIndexProvider(id, name string, triggers []string, limit int) *NameIndexProvider {
	if limit <= 0 {
		limit = 50
	}
	return &NameIndexProvider{ProviderInfo: ProviderInfo{ID: id, Name: name, Triggers: triggers, Mode: ModeGlobal, Weight: 1}, Limit: limit}
}

func (p *NameIndexProvider) Info() ProviderInfo { return p.ProviderInfo }

func (p *NameIndexProvider) Set(entries []NameEntry) {
	var x matcher.Index[*NameEntry]
	for i := range entries {
		e := &entries[i]
		x.Add(strings.Join(append([]string{e.Title}, e.Keywords...), " "), e)
	}
	p.mu.Lock()
	p.index = x
	p.mu.Unlock()
}

func (p *NameIndexProvider) Query(_ context.Context, q ParsedQuery, _ *Context) ([]ResultItem, error) {
	if q.Text == "" {
		return nil, nil
	}
	p.mu.RLock()
	hits := p.index.Search(q.Text, p.Limit)
	p.mu.RUnlock()
	out := make([]ResultItem, 0, len(hits))
	for _, h := range hits {
		e := h.Item
		out = append(out, ResultItem{ID: e.ID, ProviderID: p.ID, Title: e.Title, Subtitle: e.Subtitle, Icon: e.Icon,
			Kind: e.Kind, Score: float64(h.Score), Primary: e.Primary, Actions: e.Actions})
	}
	return out, nil
}
