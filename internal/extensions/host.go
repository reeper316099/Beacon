package extensions

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"beacon/internal/core"
)

// Platform is the few things an extension may ask the host to do. Each is checked against granted
// permissions first.
type Platform interface {
	ClipboardRead() (string, error)
	ClipboardWrite(text string) error
	Notify(extName, title, body string) error
	FSRead(path string) (string, error)
	FSWrite(path, data string) error
	Exec(file string, args []string) (ExecResult, error) // argv only, never a shell
	Fetch(url string, opts FetchOptions) (FetchResult, error)
	StorageGet(extID, key string) (any, error)
	StorageSet(extID, key string, value any) error
	Realpath(path string) (string, error)
}

type ExecResult struct {
	Code   *int   `json:"code"`
	Stdout string `json:"stdout"`
	Stderr string `json:"stderr"`
}

type FetchOptions struct {
	Method  string            `json:"method,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    string            `json:"body,omitempty"`
}

type FetchResult struct {
	Status int    `json:"status"`
	Body   string `json:"body"`
}

// Proc is the transport to one extension process.
type Proc interface {
	Send(msg map[string]any)
	OnMessage(func(map[string]any))
	OnExit(func(code int))
	Kill()
}

type Loaded struct {
	Manifest Manifest
	Code     string
}

// Timer is injectable for tests.
type Timer interface {
	Set(fn func(), d time.Duration) any
	Clear(h any)
}

type realTimer struct{}

func (realTimer) Set(fn func(), d time.Duration) any { return time.AfterFunc(d, fn) }
func (realTimer) Clear(h any) {
	if t, ok := h.(*time.Timer); ok {
		t.Stop()
	}
}

var Backoff = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second}

const (
	MaxCrashes  = 5
	CrashWindow = 10 * time.Minute
)

type pendingCall struct {
	resolve func(any)
	reject  func(error)
	timer   any
}

type running struct {
	ext          Loaded
	grants       *Grants
	proc         Proc
	state        string // running | restarting | crashed | stopped
	crashes      []time.Time
	pending      map[int]*pendingCall
	restartTimer any
}

// ---- validation of what an extension returns ----

func str(m map[string]any, k string) (string, bool) { s, ok := m[k].(string); return s, ok }

var absPathRe = regexp.MustCompile(`^(/|[A-Za-z]:[\\/])`)
var iconBadRe = regexp.MustCompile(`[\\/.]`)

func fixAction(raw any) *core.Action {
	a, _ := raw.(map[string]any)
	id, _ := str(a, "id")
	title, _ := str(a, "title")
	kind, _ := str(a, "kind")
	if id == "" || runeLen(id) > 60 || title == "" || runeLen(title) > 120 {
		return nil
	}
	p, _ := a["payload"].(map[string]any)
	switch kind {
	case "copy":
		if t, ok := str(p, "text"); ok && len(t) < 100_000 {
			return &core.Action{ID: id, Title: title, Kind: core.KindCopy, Payload: map[string]any{"text": t}}
		}
	case "url":
		u, err := url.Parse(fmt.Sprint(p["url"]))
		if err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" {
			return &core.Action{ID: id, Title: title, Kind: core.KindURL, Payload: map[string]any{"url": u.String()}}
		}
	case "open", "reveal":
		if path, ok := str(p, "path"); ok && absPathRe.MatchString(path) {
			return &core.Action{ID: id, Title: title, Kind: kind, Payload: map[string]any{"path": path}}
		}
	case "run":
		// Programs started from extension-supplied text always ask first.
		file, ok := str(p, "file")
		argsRaw, isArr := p["args"].([]any)
		if !ok || !isArr {
			return nil
		}
		args := make([]string, len(argsRaw))
		for i, x := range argsRaw {
			s, ok := x.(string)
			if !ok {
				return nil
			}
			args[i] = s
		}
		return &core.Action{ID: id, Title: title, Kind: core.KindRun, Confirm: true, Payload: map[string]any{"file": file, "args": args}}
	case "custom":
		return &core.Action{ID: id, Title: title, Kind: core.KindCustom}
	}
	return nil
}

// SanitizeItems turns untrusted extension output into safe ResultItems: scheme checks, forced
// confirms, capped sizes. One bad item never hides the good ones.
func SanitizeItems(extID string, raw any) []core.ResultItem {
	arr, ok := raw.([]any)
	if !ok {
		return []core.ResultItem{}
	}
	out := []core.ResultItem{}
	for _, x := range arr[:min(50, len(arr))] {
		m, _ := x.(map[string]any)
		id, _ := str(m, "id")
		title, _ := str(m, "title")
		if id == "" || runeLen(id) > 120 || title == "" || runeLen(title) > 300 {
			continue
		}
		sub, hasSub := str(m, "subtitle")
		icon, hasIcon := str(m, "icon")
		if (hasSub && runeLen(sub) > 300) || (hasIcon && runeLen(icon) > 8) || (m["subtitle"] != nil && !hasSub) || (m["icon"] != nil && !hasIcon) {
			continue
		}
		score := 300.0
		if v, present := m["score"]; present {
			f, ok := v.(float64)
			if !ok || f < 0 || f > 1000 {
				continue
			}
			score = f
		}
		actsRaw, _ := m["actions"].([]any)
		if len(actsRaw) > 8 || (m["actions"] != nil && actsRaw == nil) {
			continue
		}
		primary := fixAction(m["primary"])
		if primary == nil {
			continue
		}
		var acts []core.Action
		for _, a := range actsRaw {
			if fa := fixAction(a); fa != nil {
				acts = append(acts, *fa)
			}
		}
		it := core.ResultItem{ID: "ext:" + extID + ":" + id, ProviderID: "ext:" + extID, Title: title, Kind: "extension", Score: score,
			Primary: *primary, Subtitle: sub, Actions: acts}
		if icon != "" && !iconBadRe.MatchString(icon) {
			it.Icon = icon
		}
		out = append(out, it)
	}
	return out
}

// CommandKey is the stable hash input for "always allow this command".
func CommandKey(file string, args []string) string {
	b, _ := json.Marshal([]any{file, args})
	return string(b)
}

type Host struct {
	spawn    func(Loaded) Proc
	platform Platform
	t        Timer
	now      func() time.Time

	mu   sync.Mutex
	exts map[string]*running
	seq  int
}

func NewHost(spawn func(Loaded) Proc, platform Platform, timer Timer, now func() time.Time) *Host {
	if timer == nil {
		timer = realTimer{}
	}
	if now == nil {
		now = time.Now
	}
	return &Host{spawn: spawn, platform: platform, t: timer, now: now, exts: map[string]*running{}}
}

func (h *Host) State(id string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if r := h.exts[id]; r != nil {
		return r.state
	}
	return ""
}

func (h *Host) Load(ext Loaded) {
	h.Unload(ext.Manifest.ID)
	r := &running{ext: ext, grants: NewGrants(ext.Manifest.Permissions, h.platform.Realpath), state: "running", pending: map[int]*pendingCall{}}
	h.mu.Lock()
	h.exts[ext.Manifest.ID] = r
	h.mu.Unlock()
	h.start(r)
}

func (h *Host) Unload(id string) {
	h.mu.Lock()
	r := h.exts[id]
	if r == nil {
		h.mu.Unlock()
		return
	}
	r.state = "stopped"
	h.t.Clear(r.restartTimer)
	pend := h.takePending(r)
	proc := r.proc
	delete(h.exts, id)
	h.mu.Unlock()
	failAll(pend, errors.New("extension stopped"))
	if proc != nil {
		proc.Kill()
	}
}

func (h *Host) start(r *running) {
	proc := h.spawn(r.ext)
	h.mu.Lock()
	r.proc = proc
	h.mu.Unlock()
	proc.OnMessage(func(m map[string]any) { h.onMessage(r, proc, m) })
	proc.OnExit(func(int) { h.onExit(r, proc) })
	proc.Send(map[string]any{"type": "init", "code": r.ext.Code})
}

func (h *Host) takePending(r *running) []*pendingCall {
	var out []*pendingCall
	for _, p := range r.pending {
		h.t.Clear(p.timer)
		out = append(out, p)
	}
	r.pending = map[int]*pendingCall{}
	return out
}

func failAll(ps []*pendingCall, err error) {
	for _, p := range ps {
		p.reject(err)
	}
}

// onExit is the watchdog: restart with growing backoff; stop after repeated crashes. A crash never
// affects Beacon.
func (h *Host) onExit(r *running, proc Proc) {
	h.mu.Lock()
	if r.proc != proc || r.state == "stopped" {
		h.mu.Unlock()
		return
	}
	pend := h.takePending(r)
	now := h.now()
	var recent []time.Time
	for _, t := range r.crashes {
		if now.Sub(t) < CrashWindow {
			recent = append(recent, t)
		}
	}
	r.crashes = append(recent, now)
	if len(r.crashes) > MaxCrashes {
		r.state = "crashed"
		h.mu.Unlock()
		failAll(pend, errors.New("extension process crashed"))
		return
	}
	r.state = "restarting"
	delay := Backoff[min(len(r.crashes)-1, len(Backoff)-1)]
	r.restartTimer = h.t.Set(func() {
		h.mu.Lock()
		if r.state != "restarting" {
			h.mu.Unlock()
			return
		}
		r.state = "running"
		h.mu.Unlock()
		h.start(r)
	}, delay)
	h.mu.Unlock()
	failAll(pend, errors.New("extension process crashed"))
}

func toInt(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	}
	return -1
}

func (h *Host) onMessage(r *running, proc Proc, m map[string]any) {
	h.mu.Lock()
	if r.proc != proc {
		h.mu.Unlock()
		return
	}
	h.mu.Unlock()
	switch m["type"] {
	case "invoke-result":
		id := toInt(m["id"])
		h.mu.Lock()
		p := r.pending[id]
		delete(r.pending, id)
		h.mu.Unlock()
		if p == nil {
			return
		}
		h.t.Clear(p.timer)
		if ok, _ := m["ok"].(bool); ok {
			p.resolve(m["value"])
		} else {
			msg, _ := m["error"].(string)
			if msg == "" {
				msg = "extension error"
			}
			p.reject(errors.New(msg))
		}
	case "call":
		go func() {
			op, _ := m["op"].(string)
			args, _ := m["args"].(string)
			if args == "" {
				args = "[]"
			}
			reply := map[string]any{"ok": true}
			if v, err := h.handleCall(r, op, args); err != nil {
				reply = map[string]any{"ok": false, "error": err.Error()}
			} else {
				reply["value"] = v
			}
			b, _ := json.Marshal(reply)
			proc.Send(map[string]any{"type": "result", "id": m["id"], "json": string(b)})
		}()
	}
}

func cut(s string, n int) string {
	r := []rune(s)
	return string(r[:min(n, len(r))])
}

// handleCall is the capability gate. Every call is checked; denied calls throw inside the extension.
func (h *Host) handleCall(r *running, op, argsJSON string) (any, error) {
	var args []any
	if json.Unmarshal([]byte(argsJSON), &args) != nil {
		return nil, errors.New("bad arguments")
	}
	s := func(i int) string {
		if i < len(args) && args[i] != nil {
			if str, ok := args[i].(string); ok {
				return str
			}
			b, _ := json.Marshal(args[i])
			return string(b)
		}
		return ""
	}
	check := func(o Op) error {
		if reason := r.grants.Check(o); reason != "" {
			return errors.New("permission denied: " + reason)
		}
		return nil
	}
	id := r.ext.Manifest.ID
	p := h.platform
	switch op {
	case "clipboard.read":
		if err := check(Op{Op: op}); err != nil {
			return nil, err
		}
		return p.ClipboardRead()
	case "clipboard.write":
		if err := check(Op{Op: op}); err != nil {
			return nil, err
		}
		return nil, p.ClipboardWrite(cut(s(0), 1_000_000))
	case "notify":
		if err := check(Op{Op: op}); err != nil {
			return nil, err
		}
		body := ""
		if len(args) > 1 && args[1] != nil {
			body = cut(s(1), 300)
		}
		return nil, p.Notify(r.ext.Manifest.Name, cut(s(0), 120), body)
	case "storage.get":
		if err := check(Op{Op: "storage"}); err != nil {
			return nil, err
		}
		return p.StorageGet(id, s(0))
	case "storage.set":
		if err := check(Op{Op: "storage"}); err != nil {
			return nil, err
		}
		var v any
		if len(args) > 1 {
			v = args[1]
		}
		if b, _ := json.Marshal(v); len(b) > 100_000 {
			return nil, errors.New("value too large")
		}
		return nil, p.StorageSet(id, s(0), v)
	case "fs.read":
		if err := check(Op{Op: op, Path: s(0)}); err != nil {
			return nil, err
		}
		return p.FSRead(s(0))
	case "fs.write":
		if err := check(Op{Op: op, Path: s(0)}); err != nil {
			return nil, err
		}
		return nil, p.FSWrite(s(0), s(1))
	case "exec":
		if err := check(Op{Op: op, File: s(0)}); err != nil {
			return nil, err
		}
		var a []string
		if len(args) > 1 {
			if arr, ok := args[1].([]any); ok {
				for _, x := range arr {
					a = append(a, fmt.Sprint(x))
				}
			}
		}
		if a == nil {
			a = []string{}
		}
		return p.Exec(s(0), a) // argv only; the platform never uses a shell
	case "fetch":
		if err := check(Op{Op: op, URL: s(0)}); err != nil {
			return nil, err
		}
		var o FetchOptions
		if len(args) > 1 {
			b, _ := json.Marshal(args[1])
			json.Unmarshal(b, &o)
		}
		return p.Fetch(s(0), o)
	}
	return nil, errors.New("unknown capability: " + cut(op, 40))
}

func (h *Host) invoke(id, method string, args []any, timeout time.Duration) (any, error) {
	h.mu.Lock()
	r := h.exts[id]
	if r == nil || r.state != "running" || r.proc == nil {
		state := "not loaded"
		if r != nil {
			state = r.state
		}
		h.mu.Unlock()
		return nil, errors.New("extension is " + state)
	}
	h.seq++
	callID := h.seq
	ch := make(chan invokeRes, 1)
	pc := &pendingCall{resolve: func(v any) { ch <- invokeRes{value: v} }, reject: func(e error) { ch <- invokeRes{err: e} }}
	pc.timer = h.t.Set(func() {
		h.mu.Lock()
		_, live := r.pending[callID]
		delete(r.pending, callID)
		h.mu.Unlock()
		if live {
			ch <- invokeRes{err: errors.New("extension timed out")}
		}
	}, timeout)
	r.pending[callID] = pc
	proc := r.proc
	h.mu.Unlock()
	proc.Send(map[string]any{"type": "invoke", "id": callID, "method": method, "args": args})
	res := <-ch
	return res.value, res.err
}

type Query struct {
	Text    string   `json:"text"`
	Terms   []string `json:"terms"`
	Trigger string   `json:"trigger,omitempty"`
	Command string   `json:"command,omitempty"`
}

// QueryExt asks an extension for results (timeout 0 = 400 ms) and sanitizes them.
func (h *Host) QueryExt(id string, q Query, timeout time.Duration) ([]core.ResultItem, error) {
	if timeout == 0 {
		timeout = 400 * time.Millisecond
	}
	b, _ := json.Marshal(q)
	var qa any
	json.Unmarshal(b, &qa)
	v, err := h.invoke(id, "query", []any{qa}, timeout)
	if err != nil {
		return nil, err
	}
	return SanitizeItems(id, v), nil
}

// ActivateExt runs an extension-defined action (timeout 0 = 5 s).
func (h *Host) ActivateExt(id, itemID, actionID string, timeout time.Duration) error {
	if timeout == 0 {
		timeout = 5 * time.Second
	}
	var a any
	if actionID != "" {
		a = actionID
	}
	_, err := h.invoke(id, "activate", []any{itemID, a}, timeout)
	return err
}

// LoadError is reported by a process whose code fails to load.
func IsLoadError(m map[string]any) (string, bool) {
	if m["type"] == "load-error" {
		e, _ := m["error"].(string)
		return strings.TrimSpace(e), true
	}
	return "", false
}
