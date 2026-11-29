package extensions

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"beacon/internal/core"
	"beacon/internal/jsonstore"
	"beacon/internal/providers"
)

// Info is what the search side knows about an extension.
type Info struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Version     string   `json:"version"`
	Description string   `json:"description,omitempty"`
	Keywords    []string `json:"keywords"`
	Permissions []string `json:"permissions"` // human-readable, shown before enabling
	State       string   `json:"state"`       // enabled | disabled | needs-consent | restarting | crashed | invalid
	Error       string   `json:"error,omitempty"`
}

// Bridge connects the providers to the host (and to whatever shows the permission prompt).
type Bridge interface {
	Query(id string, q Query) ([]core.ResultItem, error)
	Activate(id, itemID, actionID string) error
	Admin(op, id string) error // enable | disable | remove | reload | open-folder
}

type keyPayload struct {
	Key string `json:"key"`
}

// ProxyProvider is one provider per enabled extension; the code itself runs in an isolated process.
type ProxyProvider struct {
	*providers.Live
	info    Info
	bridge  Bridge
	trusted *jsonstore.File[[]string]
}

func NewProxy(info Info, bridge Bridge, trusted *jsonstore.File[[]string]) *ProxyProvider {
	t := make([]string, len(info.Keywords))
	for i, k := range info.Keywords {
		t[i] = k + " "
	}
	p := &ProxyProvider{info: info, bridge: bridge, trusted: trusted,
		Live: &providers.Live{ProviderInfo: core.ProviderInfo{ID: "ext:" + info.ID, Name: info.Name, Mode: core.ModePrefixOnly, Weight: 1,
			Triggers: t, Timeout: 600 * time.Millisecond}}}
	p.Compute = p.compute
	p.Custom = p.custom
	return p
}

func (p *ProxyProvider) compute(_ context.Context, q core.ParsedQuery, _ *core.Context) ([]core.ResultItem, error) {
	items, err := p.bridge.Query(p.info.ID, Query{Text: q.Text, Terms: q.Terms, Trigger: q.Trigger, Command: q.Command})
	if err != nil {
		return nil, err
	}
	allowed := p.trusted.Data()
	for i, it := range items {
		all := append([]core.Action{it.Primary}, it.Actions...)
		j := slices.IndexFunc(all, func(a core.Action) bool { return a.Kind == core.KindRun })
		if j < 0 {
			continue
		}
		pl, _ := all[j].Payload.(map[string]any)
		file, _ := pl["file"].(string)
		args, _ := pl["args"].([]string)
		key := CommandKey(file, args)
		trusted := slices.Contains(allowed, key)
		patch := func(a core.Action) core.Action {
			if a.Kind == core.KindRun && trusted {
				a.Confirm = false
			}
			return a
		}
		it.Primary = patch(it.Primary)
		acts := make([]core.Action, 0, len(it.Actions)+1)
		for _, a := range it.Actions {
			acts = append(acts, patch(a))
		}
		if !trusted {
			acts = append(acts, core.Action{ID: "trust-command", Title: "Always allow this exact command", Kind: core.KindCustom, Confirm: true, Payload: keyPayload{key}})
		}
		it.Actions = acts
		items[i] = it
	}
	return items, nil
}

func (p *ProxyProvider) custom(a core.Action, it core.ResultItem, _ *core.Context) error {
	if a.ID == "trust-command" {
		k, _ := a.Payload.(keyPayload)
		return p.trusted.Update(func(d []string) []string {
			if !slices.Contains(d, k.Key) {
				d = append(d, k.Key)
			}
			return d
		})
	}
	// Extension-defined actions run inside the extension (item ids are namespaced; strip the prefix).
	return p.bridge.Activate(p.info.ID, strings.TrimPrefix(it.ID, "ext:"+p.info.ID+":"), a.ID)
}

// NewAdmin is the `ext` command: list, enable (the host shows the permission prompt), disable,
// remove, reload.
func NewAdmin(list func() []Info, bridge Bridge) *providers.Live {
	l := &providers.Live{ProviderInfo: core.ProviderInfo{ID: "extensions", Name: "Extensions", Mode: core.ModePrefixOnly, Weight: 1,
		Triggers: []string{"ext ", "ext", "extensions "}}}
	type idP struct {
		ID string `json:"id"`
	}
	l.Compute = func(context.Context, core.ParsedQuery, *core.Context) ([]core.ResultItem, error) {
		infos := list()
		if len(infos) == 0 {
			return []core.ResultItem{providers.Item(l.ID, core.ResultItem{ID: "none", Title: "No extensions installed",
				Subtitle: "Put an extension folder (manifest.json + code) in the extensions folder. Only install extensions you trust.",
				Kind:     "extension", Score: 100, Primary: core.Action{ID: "open-folder", Title: "Open extensions folder", Kind: core.KindCustom, Payload: idP{}}})}, nil
		}
		out := make([]core.ResultItem, len(infos))
		for i, e := range infos {
			on := e.State == "enabled" || e.State == "restarting"
			perms := "no permissions"
			if len(e.Permissions) > 0 {
				perms = strings.Join(e.Permissions, " · ")
			}
			verb := "Enable"
			switch {
			case on:
				verb = "Disable"
			case e.State == "invalid":
				verb = "Invalid:"
			}
			var sub string
			switch {
			case e.State == "invalid":
				sub = e.Error
				if sub == "" {
					sub = "invalid manifest"
				}
			case on:
				r := ""
				if e.State == "restarting" {
					r = " (restarting)"
				}
				sub = "Running" + r + " · " + perms
			default:
				pre := ""
				switch e.State {
				case "crashed":
					pre = "Stopped after repeated crashes · "
				case "needs-consent":
					pre = "Permissions changed · "
				}
				sub = pre + "Wants: " + perms
			}
			primary := core.Action{ID: "enable", Title: "Review permissions & enable", Kind: core.KindCustom, Payload: idP{e.ID}}
			switch {
			case e.State == "invalid":
				primary = core.Action{ID: "open-folder", Title: "Open extensions folder", Kind: core.KindCustom, Payload: idP{}}
			case on:
				primary = core.Action{ID: "disable", Title: "Disable", Kind: core.KindCustom, Payload: idP{e.ID}}
			}
			out[i] = providers.Item(l.ID, core.ResultItem{ID: "x:" + e.ID, Title: fmt.Sprintf("%s %s %s", verb, e.Name, e.Version), Subtitle: sub,
				Kind: "extension", Score: float64(500 - i), Primary: primary, Actions: []core.Action{
					{ID: "reload", Title: "Reload", Kind: core.KindCustom, Payload: idP{e.ID}},
					{ID: "remove", Title: "Remove (moves the folder to the trash)", Kind: core.KindCustom, Confirm: true, Payload: idP{e.ID}},
				}})
		}
		return out, nil
	}
	l.Custom = func(a core.Action, _ core.ResultItem, _ *core.Context) error {
		p, _ := a.Payload.(idP)
		if !slices.Contains([]string{"enable", "disable", "remove", "reload", "open-folder"}, a.ID) {
			return errors.New("unsupported action")
		}
		return bridge.Admin(a.ID, p.ID)
	}
	return l
}
