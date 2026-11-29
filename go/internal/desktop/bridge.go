package desktop

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/wailsapp/wails/v3/pkg/application"

	"beacon/internal/app"
	"beacon/internal/core"
	"beacon/internal/providers"
	"beacon/internal/workflows"
)

// Bridge is the one service the UI calls (see go/frontend/src/bridge.ts). Invoke implements the
// window.beacon API; Send carries the launcher's engine messages.
type Bridge struct{ s *shell }

// Send forwards one launcher message to the engine.
func (b *Bridge) Send(msg core.ClientMessage) { b.s.svc.Handle(msg) }

var hiddenProviders = map[string]bool{"recents": true, "pins": true, "aliases": true, "myapps": true, "alias": true, "hotkey": true, "hub": true, "extensions": true}

var wfFileRe = regexp.MustCompile(`^[A-Za-z0-9][\w.-]{0,60}\.(json|ya?ml)$`)

func arg[T any](args []json.RawMessage, i int) (T, error) {
	var v T
	if i >= len(args) {
		return v, errors.New("missing argument")
	}
	return v, json.Unmarshal(args[i], &v)
}

// patchJSON merges a change into a hand-editable config file (other keys are preserved).
func patchJSON(file string, patch func(cur map[string]any)) error {
	cur := map[string]any{}
	if b, err := os.ReadFile(file); err == nil {
		json.Unmarshal(b, &cur)
	}
	patch(cur)
	b, _ := json.MarshalIndent(cur, "", "  ")
	os.MkdirAll(filepath.Dir(file), 0o755)
	return os.WriteFile(file, b, 0o644)
}

func (b *Bridge) cfg(rel string) string { return filepath.Join(b.s.o.DataDir, "config", rel) }

// Invoke runs one window.beacon call. Arguments are validated here: the UI is not trusted more than
// it has to be.
func (b *Bridge) Invoke(name string, args []json.RawMessage) (any, error) {
	s := b.s
	switch name {
	case "hide":
		s.hideLauncher()
	case "rebuildFiles":
		go s.be.RebuildFiles()
	case "openSettings":
		s.hideLauncher()
		application.InvokeAsync(s.openSettings)
	case "openOnboarding":
		application.InvokeAsync(s.openOnboarding)
	case "getSettings":
		return s.settingsData(), nil
	case "setSettings":
		patch, err := arg[map[string]any](args, 0)
		if err != nil {
			return nil, err
		}
		cur, _ := json.Marshal(s.settingsData())
		merged := map[string]any{}
		json.Unmarshal(cur, &merged)
		for k, v := range patch {
			merged[k] = v
		}
		mb, _ := json.Marshal(merged)
		next := app.DefaultSettings()
		if err := json.Unmarshal(mb, &next); err != nil {
			return nil, err
		}
		hotkeyChanged := next.Hotkey != s.settingsData().Hotkey
		if err := s.settings.Set(next); err != nil {
			return nil, err
		}
		if hotkeyChanged {
			s.registerHotkey()
		}
		s.applyLaunchAtLogin()
		s.broadcastSettings()
		s.mu.Lock()
		hk := s.hotkey
		s.mu.Unlock()
		return map[string]any{"settings": s.settingsData(), "hotkey": hk}, nil
	case "getStatus":
		return s.status(), nil
	case "getIcon":
		p, err := arg[string](args, 0)
		if err != nil {
			return nil, err
		}
		if u := AppIcon(p); u != "" {
			return u, nil
		}
		return nil, nil
	case "reportShown":
		t, _ := arg[float64](args, 0)
		s.perf.mu.Lock()
		if last := float64(s.perf.lastHotkeyAt.UnixMilli()); last > 0 && t >= last {
			s.perf.shown = append(s.perf.shown, t-last)
			if len(s.perf.shown) > 200 {
				s.perf.shown = s.perf.shown[1:]
			}
		}
		s.perf.mu.Unlock()
	case "reportKeystroke":
		commit, _ := arg[float64](args, 0)
		paint, _ := arg[float64](args, 1)
		if s.onboardingWin != nil {
			s.onboardingWin.EmitEvent("beacon:launcher-typed")
		}
		s.perf.mu.Lock()
		s.perf.keystroke = append(s.perf.keystroke, commit)
		s.perf.paint = append(s.perf.paint, paint)
		if len(s.perf.keystroke) > 500 {
			s.perf.keystroke, s.perf.paint = s.perf.keystroke[1:], s.perf.paint[1:]
		}
		s.perf.mu.Unlock()

	case "listProviders":
		off := map[string]bool{}
		var pc struct {
			Disabled []string `json:"disabled"`
		}
		if raw, err := os.ReadFile(b.cfg("providers.json")); err == nil {
			json.Unmarshal(raw, &pc)
		}
		for _, id := range pc.Disabled {
			off[id] = true
		}
		out := []map[string]any{}
		for _, p := range s.be.Providers() {
			if hiddenProviders[p.ID] || strings.HasPrefix(p.ID, "ext:") {
				continue
			}
			out = append(out, map[string]any{"id": p.ID, "name": p.Name, "mode": p.Mode, "triggers": p.Triggers, "enabled": !off[p.ID]})
		}
		return out, nil
	case "setProvider":
		id, err1 := arg[string](args, 0)
		enabled, err2 := arg[bool](args, 1)
		if err1 != nil || err2 != nil {
			return false, nil
		}
		err := patchJSON(b.cfg("providers.json"), func(cur map[string]any) {
			var off []string
			if a, ok := cur["disabled"].([]any); ok {
				for _, x := range a {
					if s, ok := x.(string); ok && s != id {
						off = append(off, s)
					}
				}
			}
			if !enabled {
				off = append(off, id)
			}
			if off == nil {
				off = []string{}
			}
			cur["disabled"] = off
		})
		s.be.ReloadProviderConfig()
		return err == nil, nil
	case "getFileRoots":
		return s.be.FilesConfig().Roots, nil
	case "setFileRoots":
		roots, err := arg[[]string](args, 0)
		if err != nil || len(roots) > 20 || slices.ContainsFunc(roots, func(r string) bool { return !filepath.IsAbs(r) }) {
			return false, nil
		}
		err = patchJSON(b.cfg("files.json"), func(cur map[string]any) { cur["roots"] = roots })
		go s.be.RebuildFiles()
		return err == nil, nil
	case "pickFolder":
		p, err := application.InvokeSyncWithResultAndError(func() (string, error) {
			return s.app.Dialog.OpenFile().CanChooseDirectories(true).CanChooseFiles(false).PromptForSingleSelection()
		})
		if err != nil || p == "" {
			return nil, nil
		}
		return p, nil
	case "detectIntegrations":
		var cfg map[string]struct {
			Enabled bool `json:"enabled"`
		}
		if raw, err := os.ReadFile(b.cfg("integrations.json")); err == nil {
			json.Unmarshal(raw, &cfg)
		}
		out := []map[string]any{}
		for _, a := range providers.HubAdapters {
			dir := providers.DefaultDataDir(a.DataDirEnv, a.FolderName, goos())
			_, err := os.ReadDir(dir)
			out = append(out, map[string]any{"id": a.ID, "name": a.Name, "found": err == nil, "enabled": cfg[a.ID].Enabled})
		}
		return out, nil
	case "setIntegration":
		id, err1 := arg[string](args, 0)
		enabled, err2 := arg[bool](args, 1)
		if err1 != nil || err2 != nil || !slices.ContainsFunc(providers.HubAdapters, func(a providers.SourceAdapter) bool { return a.ID == id }) {
			return false, nil
		}
		err := patchJSON(b.cfg("integrations.json"), func(cur map[string]any) {
			c, _ := cur[id].(map[string]any)
			if c == nil {
				c = map[string]any{"deepLinks": false, "showSpoilers": false}
			}
			c["enabled"] = enabled
			cur[id] = c
		})
		s.be.ReloadIntegrations()
		return err == nil, nil
	case "finishOnboarding":
		err := s.settings.Update(func(d app.Settings) app.Settings { d.Onboarded = true; return d })
		s.broadcastSettings()
		if s.onboardingWin != nil {
			w := s.onboardingWin
			application.InvokeAsync(w.Close)
		}
		return err == nil, nil

	case "listWorkflows":
		dir := filepath.Join(s.o.DataDir, "workflows")
		os.MkdirAll(dir, 0o755)
		ents, _ := os.ReadDir(dir)
		var names []string
		for _, e := range ents {
			if wfFileRe.MatchString(e.Name()) {
				names = append(names, e.Name())
			}
		}
		sort.Strings(names)
		out := []map[string]any{}
		for _, f := range names {
			raw, _ := os.ReadFile(filepath.Join(dir, f))
			w, err := workflows.Parse(raw, wfExt(f))
			if err != nil {
				out = append(out, map[string]any{"file": f, "raw": string(raw), "ok": false, "error": err.Error()})
			} else {
				out = append(out, map[string]any{"file": f, "raw": string(raw), "ok": true, "name": w.Name, "keyword": w.Keyword})
			}
		}
		return out, nil
	case "saveWorkflow":
		file, err1 := arg[string](args, 0)
		raw, err2 := arg[string](args, 1)
		if err1 != nil || err2 != nil || !wfFileRe.MatchString(file) || len(raw) > 100_000 {
			return map[string]any{"ok": false, "error": "invalid file name or content"}, nil
		}
		if _, err := workflows.Parse([]byte(raw), wfExt(file)); err != nil {
			return map[string]any{"ok": false, "error": err.Error()}, nil
		}
		dir := filepath.Join(s.o.DataDir, "workflows")
		os.MkdirAll(dir, 0o755)
		if err := os.WriteFile(filepath.Join(dir, file), []byte(raw), 0o644); err != nil {
			return map[string]any{"ok": false, "error": err.Error()}, nil
		}
		s.be.ReloadAll()
		return map[string]any{"ok": true}, nil
	case "deleteWorkflow":
		file, err := arg[string](args, 0)
		if err != nil || !wfFileRe.MatchString(file) {
			return false, nil
		}
		p := filepath.Join(s.o.DataDir, "workflows", file)
		if app.MoveToTrash(p) != nil {
			os.Remove(p)
		}
		s.be.ReloadAll()
		return true, nil
	case "listExtensions":
		if s.be.Ext == nil {
			return []any{}, nil
		}
		return s.be.Ext.List(), nil
	case "extensionAction":
		op, err1 := arg[string](args, 0)
		id, err2 := arg[string](args, 1)
		if err1 != nil || err2 != nil || s.be.Ext == nil || !slices.Contains([]string{"enable", "disable", "remove", "reload", "open-folder"}, op) {
			return false, nil
		}
		return s.be.Ext.Admin(op, id) == nil, nil
	case "openScriptsFolder":
		dir := filepath.Join(s.o.DataDir, "scripts")
		os.MkdirAll(dir, 0o755)
		if err := osOpen(dir); err != nil {
			return err.Error(), nil
		}
		return "", nil
	case "e2eResult":
		if !s.e2e {
			return nil, errors.New("unknown call: " + name)
		}
		id, _ := arg[int](args, 0)
		var v any
		if len(args) > 1 {
			json.Unmarshal(args[1], &v)
		}
		msg, _ := arg[string](args, 2)
		s.e2eDone(id, v, msg)
	default:
		return nil, errors.New("unknown call: " + name)
	}
	return nil, nil
}

func wfExt(file string) string {
	if strings.HasSuffix(strings.ToLower(file), ".json") {
		return ".json"
	}
	return ".yaml"
}
