package providers

import (
	"context"
	"errors"
	"slices"
	"strings"

	"beacon/internal/core"
	"beacon/internal/jsonstore"
)

// PinList holds full snapshots so pins can be shown without re-querying their provider.
type PinList = []core.ResultItem

type AliasRec struct {
	ProviderID string        `json:"providerId"`
	ItemID     string        `json:"itemId"`
	Title      string        `json:"title"`
	Icon       string        `json:"icon,omitempty"`
	Primary    core.Action   `json:"primary"`
	Actions    []core.Action `json:"actions,omitempty"`
}

type AliasMap = map[string]AliasRec

func pinKey(providerID, id string) string { return providerID + "\x00" + id }

type PinStore struct{ File *jsonstore.File[PinList] }

func (s *PinStore) List() PinList { return s.File.Data() }

func (s *PinStore) Has(providerID, id string) bool {
	return slices.ContainsFunc(s.File.Data(), func(p core.ResultItem) bool { return pinKey(p.ProviderID, p.ID) == pinKey(providerID, id) })
}

// Toggle pins or unpins; sensitive items (clipboard) can't be pinned. Returns the new state.
func (s *PinStore) Toggle(i core.ResultItem) (bool, error) {
	if i.Sensitive {
		return false, nil
	}
	was := s.Has(i.ProviderID, i.ID)
	err := s.File.Update(func(d PinList) PinList {
		if was {
			return slices.DeleteFunc(d, func(p core.ResultItem) bool { return pinKey(p.ProviderID, p.ID) == pinKey(i.ProviderID, i.ID) })
		}
		i.Score = 1000
		return append(d, i)
	})
	return !was, err
}

// PinsProvider shows pins in the empty-query state. Pinned items execute on their original provider.
type PinsProvider struct{ pins *PinStore }

func NewPins(pins *PinStore) *PinsProvider { return &PinsProvider{pins} }

func (p *PinsProvider) Info() core.ProviderInfo {
	return core.ProviderInfo{ID: "pins", Name: "Pinned", Mode: core.ModeGlobal, Weight: 1}
}

func (p *PinsProvider) Query(_ context.Context, q core.ParsedQuery, _ *core.Context) ([]core.ResultItem, error) {
	if q.Text != "" {
		return nil, nil
	}
	list := p.pins.List()
	out := make([]core.ResultItem, len(list))
	for i, it := range list {
		if it.Subtitle == "" {
			it.Subtitle = "Pinned"
		}
		it.Score = float64(1000 - i)
		out[i] = it
	}
	return out, nil
}

// AliasProvider is an exact-alias lookup: typing "ff" surfaces the item bound to it.
type AliasProvider struct{ File *jsonstore.File[AliasMap] }

func NewAliases(file *jsonstore.File[AliasMap]) *AliasProvider { return &AliasProvider{file} }

func (p *AliasProvider) Info() core.ProviderInfo {
	return core.ProviderInfo{ID: "aliases", Name: "Aliases", Mode: core.ModeGlobal, Weight: 1}
}

func (p *AliasProvider) Query(_ context.Context, q core.ParsedQuery, _ *core.Context) ([]core.ResultItem, error) {
	if q.Trigger != "" {
		return nil, nil
	}
	a, ok := p.File.Data()[strings.ToLower(strings.TrimSpace(q.Raw))]
	if !ok {
		return nil, nil
	}
	return []core.ResultItem{{ID: a.ItemID, ProviderID: a.ProviderID, Title: a.Title, Icon: a.Icon,
		Subtitle: "Alias “" + strings.TrimSpace(q.Raw) + "”", Kind: "alias", Score: 5000, Primary: a.Primary, Actions: a.Actions}}, nil
}

// Resolver returns the top result for a query, or nil.
type Resolver func(text string) *core.ResultItem

type bindPayload struct {
	Name  string    `json:"name,omitempty"`
	Rec   *AliasRec `json:"rec,omitempty"`
	Alias string    `json:"alias,omitempty"`
}

// NewBind: `alias ff firefox` binds "ff" to the top result for "firefox"; `hotkey Ctrl+Alt+F firefox`
// binds a global hotkey to it. id is "alias" or "hotkey".
func NewBind(id, name string, aliases *jsonstore.File[AliasMap], resolve Resolver) *Live {
	l := &Live{ProviderInfo: core.ProviderInfo{ID: id, Name: name, Mode: core.ModePrefixOnly, Weight: 1, Triggers: []string{id + " "}}}
	l.Compute = func(_ context.Context, q core.ParsedQuery, _ *core.Context) ([]core.ResultItem, error) {
		var bname, target string
		if len(q.Terms) > 0 {
			bname, target = q.Terms[0], strings.Join(q.Terms[1:], " ")
		}
		if bname == "" || target == "" {
			if id != "alias" {
				return nil, nil
			}
			m := aliases.Data()
			keys := make([]string, 0, len(m))
			for k := range m {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			var out []core.ResultItem
			for _, k := range keys {
				out = append(out, Item(l.ID, core.ResultItem{ID: "rm:" + k, Title: k + " → " + m[k].Title, Kind: "alias", Score: 300,
					Primary: core.Action{ID: "remove", Title: "Remove alias", Kind: core.KindCustom, Confirm: true, Payload: bindPayload{Alias: k}}}))
			}
			return out, nil
		}
		found := resolve(target)
		if found == nil {
			return []core.ResultItem{Item(l.ID, core.ResultItem{ID: "none", Title: "No result for “" + target + "”", Kind: "alias", Score: 1,
				Primary: core.Action{ID: "noop", Title: "OK", Kind: core.KindCustom}})}, nil
		}
		rec := &AliasRec{ProviderID: found.ProviderID, ItemID: found.ID, Title: found.Title, Icon: found.Icon, Primary: found.Primary, Actions: found.Actions}
		title, verb := "Alias “"+bname+"” → "+found.Title, "Create alias"
		if id != "alias" {
			title, verb = "Hotkey "+bname+" → "+found.Title, "Bind hotkey"
		}
		return []core.ResultItem{Item(l.ID, core.ResultItem{ID: id + ":" + bname + ":" + found.ID, Title: title, Kind: id, Score: 900,
			Primary: core.Action{ID: "bind", Title: verb, Kind: core.KindCustom, Payload: bindPayload{Name: bname, Rec: rec}}})}, nil
	}
	l.Custom = func(a core.Action, _ core.ResultItem, pc *core.Context) error {
		p, _ := a.Payload.(bindPayload)
		switch {
		case a.ID == "bind" && p.Name != "" && p.Rec != nil:
			if id == "alias" {
				k := strings.ToLower(p.Name)
				return aliases.Update(func(d AliasMap) AliasMap {
					if d == nil {
						d = AliasMap{}
					}
					d[k] = *p.Rec
					return d
				})
			}
			if pc.Effects == nil {
				return errors.New("hotkeys unavailable")
			}
			return pc.Effects.BindHotkey(p.Name, p.Rec.ProviderID, p.Rec.ItemID, p.Rec.Title)
		case a.ID == "remove" && p.Alias != "":
			return aliases.Update(func(d AliasMap) AliasMap { delete(d, p.Alias); return d })
		case a.ID == "noop":
			return nil
		}
		return nil
	}
	return l
}
