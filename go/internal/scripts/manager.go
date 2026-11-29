package scripts

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"

	"beacon/internal/core"
	"beacon/internal/providers"
)

type Folder struct {
	Path         string            `json:"path"`
	Interpreters map[string]string `json:"interpreters,omitempty"`
	Cwd          string            `json:"cwd,omitempty"`
	Env          []string          `json:"env,omitempty"`
	ExtraPath    []string          `json:"extraPath,omitempty"`
}

type Config struct {
	Folders        []Folder `json:"folders"`
	EnvAllow       []string `json:"envAllow"`
	ExtraPath      []string `json:"extraPath"`
	TimeoutSec     float64  `json:"timeoutSec"`
	MaxOutputBytes int      `json:"maxOutputBytes"`
	Concurrency    int      `json:"concurrency"`
	// History records run metadata (time, script, exit code, duration). Output is never saved unless a
	// script opts in.
	History  bool                      `json:"history"`
	TSRunner []string                  `json:"tsRunner,omitempty"`
	Terminal *providers.TerminalConfig `json:"terminal,omitempty"`
}

func DefaultConfig() Config {
	return Config{Folders: []Folder{}, EnvAllow: []string{}, ExtraPath: []string{}, TimeoutSec: 30, MaxOutputBytes: 1_048_576, Concurrency: 4}
}

type Entry struct {
	ID         string
	Path       string
	Folder     Folder
	Group      string // subfolder path relative to the script folder: subfolders form groups
	Meta       Meta
	Title      string
	Executable bool
	Head       string
}

func ScriptID(path string) string {
	h := sha1.Sum([]byte(path))
	return "s" + hex.EncodeToString(h[:])[:10]
}

func osName(goos string) string {
	switch goos {
	case "darwin":
		return "macos"
	case "windows":
		return "windows"
	}
	return "linux"
}

// ---------- discovery ----------

func walk(dir string, depth int) []string {
	if depth > 6 {
		return nil
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		n := e.Name()
		if strings.HasPrefix(n, ".") || n == "node_modules" || n == "__pycache__" {
			continue
		}
		p := filepath.Join(dir, n)
		if e.IsDir() {
			out = append(out, walk(p, depth+1)...)
		} else if e.Type().IsRegular() {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}

func Scan(cfg Config, goos string) []Entry {
	var out []Entry
	seen := map[string]bool{}
	for _, f := range cfg.Folders {
		for _, p := range walk(f.Path, 0) {
			if seen[p] || strings.HasSuffix(p, ".beacon.json") {
				continue
			}
			ext := strings.ToLower(filepath.Ext(p))
			executable := false
			if !ScriptExts[ext] {
				// Any file with an executable bit and a shebang is a script too.
				if goos == "windows" {
					continue
				}
				st, err := os.Stat(p)
				if err != nil || st.Mode()&0o111 == 0 {
					continue
				}
				executable = true
			}
			meta, head := ReadMeta(p)
			if !ScriptExts[ext] && !strings.HasPrefix(head, "#!") {
				continue
			}
			if len(meta.OS) > 0 && !slices.Contains(meta.OS, osName(goos)) {
				continue
			}
			seen[p] = true
			rel, _ := filepath.Rel(f.Path, filepath.Dir(p))
			var parts []string
			for _, s := range strings.Split(filepath.ToSlash(rel), "/") {
				if s != "" && s != "." {
					parts = append(parts, s)
				}
			}
			title := meta.Title
			if title == "" {
				title = TitleFromFile(p)
			}
			out = append(out, Entry{ID: ScriptID(p), Path: p, Folder: f, Head: head, Executable: executable,
				Group: strings.Join(parts, " / "), Meta: meta, Title: title})
		}
	}
	return out
}

// Watch rescans when files in script folders are added, edited or removed (debounced).
func Watch(folders []string, onChange func(), debounce time.Duration) (func(), error) {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	var addTree func(string, int)
	addTree = func(dir string, depth int) {
		if depth > 6 || w.Add(dir) != nil {
			return
		}
		ents, _ := os.ReadDir(dir)
		for _, e := range ents {
			if e.IsDir() && !strings.HasPrefix(e.Name(), ".") && e.Name() != "node_modules" {
				addTree(filepath.Join(dir, e.Name()), depth+1)
			}
		}
	}
	for _, f := range folders {
		addTree(f, 0)
	}
	var mu sync.Mutex
	var t *time.Timer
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
				if ev.Has(fsnotify.Create) {
					if st, err := os.Stat(ev.Name); err == nil && st.IsDir() {
						addTree(ev.Name, 1)
					}
				}
				mu.Lock()
				if t != nil {
					t.Stop()
				}
				t = time.AfterFunc(debounce, onChange)
				mu.Unlock()
			case <-w.Errors:
			}
		}
	}()
	return func() {
		close(done)
		w.Close()
		mu.Lock()
		if t != nil {
			t.Stop()
		}
		mu.Unlock()
	}, nil
}

// ---------- arguments ----------

type ArgInput struct {
	Given     map[string]string
	Clipboard func() string
	Selection *string
}

type ArgResult struct {
	OK      bool
	Argv    []string
	Missing []ArgSpec
	Error   string
}

var absWinRe = regexp.MustCompile(`^[A-Za-z]:[\\/]`)

func isAbs(p string) bool {
	return filepath.IsAbs(p) || strings.HasPrefix(p, "/") || absWinRe.MatchString(p)
}

// ResolveArgs turns the spec + user input into argv. Secrets must be supplied on every run; nothing
// here stores them.
func ResolveArgs(specs []ArgSpec, in ArgInput) ArgResult {
	var values []string
	var missing []ArgSpec
	errMsg := ""
	for _, s := range specs {
		v, ok := in.Given[s.Name]
		if !ok || v == "" {
			switch s.Type {
			case "clipboard":
				if in.Clipboard != nil {
					v = in.Clipboard()
				}
			case "selection":
				if in.Selection != nil {
					v = *in.Selection
				}
			case "secret":
			default:
				if s.Default != nil {
					v = *s.Default
				}
			}
		}
		if v == "" {
			if !s.Optional {
				missing = append(missing, s)
			}
			values = append(values, "")
			continue
		}
		bad := ""
		switch {
		case s.Type == "number":
			if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err != nil || math.IsInf(f, 0) {
				bad = s.Name + " must be a number"
			}
		case s.Type == "choice" && !slices.Contains(s.Choices, v):
			bad = s.Name + " must be one of " + strings.Join(s.Choices, ", ")
		case (s.Type == "file" || s.Type == "folder") && !isAbs(v):
			bad = s.Name + " must be an absolute path"
		}
		if bad != "" {
			errMsg = bad
			missing = append(missing, s)
		}
		values = append(values, v)
	}
	if len(missing) > 0 {
		return ArgResult{Missing: missing, Error: errMsg}
	}
	for len(values) > 0 && values[len(values)-1] == "" {
		values = values[:len(values)-1]
	}
	if values == nil {
		values = []string{}
	}
	return ArgResult{OK: true, Argv: values}
}

func typeable(specs []ArgSpec) []ArgSpec {
	var out []ArgSpec
	for _, s := range specs {
		if s.Type != "clipboard" && s.Type != "selection" && s.Type != "secret" {
			out = append(out, s)
		}
	}
	return out
}

// AssignTyped assigns words typed after the keyword to the typeable args in order: `bk nas "weekly"`.
// The last arg takes the rest of the words.
func AssignTyped(specs []ArgSpec, words []string) map[string]string {
	t := typeable(specs)
	out := map[string]string{}
	for i, s := range t {
		if i < len(words) {
			if i == len(t)-1 {
				out[s.Name] = strings.Join(words[i:], " ")
			} else {
				out[s.Name] = words[i]
			}
		}
	}
	return out
}

// ---------- list mode ----------

type ListLine struct {
	Title    string  `json:"title"`
	Subtitle string  `json:"subtitle,omitempty"`
	Icon     string  `json:"icon,omitempty"`
	Value    *string `json:"value,omitempty"`
	Action   string  `json:"action,omitempty"`
}

func clip(s string, n int) string {
	r := []rune(s)
	return string(r[:min(n, len(r))])
}

// ParseJSONLines turns JSON Lines into items. Malformed lines and lines without a title are skipped.
func ParseJSONLines(text string, maxItems int) []ListLine {
	var out []ListLine
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "{") {
			continue
		}
		var o map[string]any
		if json.Unmarshal([]byte(line), &o) != nil {
			continue
		}
		t, _ := o["title"].(string)
		if t == "" {
			continue
		}
		s := func(k string) (string, bool) { v, ok := o[k].(string); return v, ok }
		l := ListLine{Title: clip(t, 300)}
		if v, _ := s("subtitle"); v != "" {
			l.Subtitle = clip(v, 300)
		}
		if v, _ := s("icon"); v != "" {
			l.Icon = clip(v, 8)
		}
		if v, ok := s("value"); ok {
			c := clip(v, 5000)
			l.Value = &c
		}
		if v, _ := s("action"); v != "" {
			l.Action = clip(v, 200)
		}
		out = append(out, l)
		if len(out) >= maxItems {
			break
		}
	}
	return out
}

// ---------- running ----------

// Event is what the launcher's output panel receives ("ev": confirm | need-args | start | out |
// progress | exit | toast | error).
type Event = map[string]any

type RunRequest struct {
	ScriptID  string
	Args      map[string]string
	TrustHash string // the content hash the user just approved in the confirm panel
	Confirmed bool
	Selection *string
}

type Deps struct {
	Config          func() Config
	Entries         func() []Entry
	Trust           *Trust
	Effects         func() core.Effects
	HistoryFile     string
	GOOS            string
	SSHHosts        func() []string
	OnRunningChange func(n int)
	Now             func() time.Time
	Getenv          func(string) (string, bool)
}

type Manager struct {
	d      Deps
	mu     sync.Mutex
	active map[string]*Process
}

func NewManager(d Deps) *Manager {
	if d.GOOS == "" {
		d.GOOS = runtime.GOOS
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	return &Manager{d: d, active: map[string]*Process{}}
}

func (m *Manager) Running() int { m.mu.Lock(); defer m.mu.Unlock(); return len(m.active) }

func (m *Manager) Cancel(runID string) {
	m.mu.Lock()
	p := m.active[runID]
	m.mu.Unlock()
	if p != nil {
		p.Cancel()
	}
}

type prepared struct {
	hash    string
	content string
	interp  Interpreter
	err     error
}

func (m *Manager) prepare(e Entry) (prepared, error) {
	b, err := os.ReadFile(e.Path)
	if err != nil {
		return prepared{}, err
	}
	in, ierr := ResolveInterpreter(e.Path, head(b), InterpreterConfig{ByExt: e.Folder.Interpreters, TSRunner: m.d.Config().TSRunner}, e.Executable, m.d.GOOS, nil)
	return prepared{hash: HashContent(b), content: string(b), interp: in, err: ierr}, nil
}

func (m *Manager) env(e Entry, extra map[string]string) []string {
	cfg := m.d.Config()
	return BuildEnv(append(slices.Clone(cfg.EnvAllow), e.Folder.Env...), append(slices.Clone(cfg.ExtraPath), e.Folder.ExtraPath...),
		m.d.Getenv, m.d.GOOS, extra)
}

func (m *Manager) timeout(e Entry, def float64) time.Duration {
	s := e.Meta.TimeoutSec
	if s == 0 {
		s = def
	}
	return time.Duration(s * float64(time.Second))
}

func (m *Manager) clipboard() string {
	if fx := m.d.Effects(); fx != nil {
		s, _ := fx.ReadClipboard()
		return s
	}
	return ""
}

func (m *Manager) find(id string) (Entry, bool) {
	for _, e := range m.d.Entries() {
		if e.ID == id {
			return e, true
		}
	}
	return Entry{}, false
}

func errEvent(msg string) Event { return Event{"ev": "error", "message": msg} }

// Run is the interactive path: events go to post (the launcher's output panel).
func (m *Manager) Run(runID string, req RunRequest, post func(Event)) {
	e, ok := m.find(req.ScriptID)
	if !ok {
		post(errEvent("script not found (was it moved or deleted?)"))
		return
	}
	cfg := m.d.Config()
	prep, err := m.prepare(e)
	if err != nil {
		post(errEvent("could not read the script"))
		return
	}
	if prep.err != nil {
		post(errEvent(prep.err.Error()))
		return
	}
	// Trust-on-first-use, per content hash.
	trusted := m.d.Trust.IsTrusted(e.Path, prep.hash)
	var reasons []string
	if !trusted {
		if m.d.Trust.HasHistory(e.Path) {
			reasons = append(reasons, "This script changed since you last trusted it.")
		} else {
			reasons = append(reasons, "First run of this script.")
		}
	}
	if e.Meta.Confirm {
		reasons = append(reasons, "This script asks for confirmation before every run.")
	}
	if e.Meta.SSH != "" {
		reasons = append(reasons, `This will run on the remote host "`+e.Meta.SSH+`" over ssh.`)
	}
	approved := req.Confirmed && req.TrustHash == prep.hash
	if len(reasons) > 0 && !approved {
		post(Event{"ev": "confirm", "title": e.Title, "path": e.Path, "interpreter": strings.Join(append([]string{prep.interp.File}, prep.interp.Args...), " "),
			"reasons": reasons, "review": m.d.Trust.Review(e.Path, prep.content), "hash": prep.hash, "needsTrust": !trusted})
		return
	}
	if !trusted {
		if err := m.d.Trust.Trust(e.Path, prep.hash, prep.content); err != nil {
			post(errEvent("could not record trust: " + err.Error()))
			return
		}
	}
	ra := ResolveArgs(e.Meta.Args, ArgInput{Given: req.Args, Clipboard: m.clipboard, Selection: req.Selection})
	if !ra.OK {
		vals := map[string]string{}
		for k, v := range req.Args {
			secret := slices.ContainsFunc(e.Meta.Args, func(s ArgSpec) bool { return s.Name == k && s.Type == "secret" })
			if !secret {
				vals[k] = v
			}
		}
		ev := Event{"ev": "need-args", "title": e.Title, "specs": e.Meta.Args, "values": vals}
		if ra.Error != "" {
			ev["error"] = ra.Error
		}
		post(ev)
		return
	}
	argv := ra.Argv
	if m.Running() >= cfg.Concurrency {
		post(errEvent(fmt.Sprintf("too many scripts running (limit %d)", cfg.Concurrency)))
		return
	}
	// Terminal mode: hand over to the configured terminal; no streaming.
	if e.Meta.Output == "terminal" {
		var tc providers.TerminalConfig
		if cfg.Terminal != nil {
			tc = *cfg.Terminal
		}
		var r providers.Run
		var err error
		if m.d.GOOS == "darwin" && len(tc.Command) == 0 {
			if len(argv) > 0 {
				post(errEvent("terminal mode on macOS cannot pass arguments (use the command-line option in config/terminal.json)"))
				return
			}
			r = providers.Run{File: "open", Args: []string{"-a", "Terminal", e.Path}}
		} else {
			r, err = providers.TerminalRun(m.d.GOOS, append(append(append([]string{prep.interp.File}, prep.interp.Args...), e.Path), argv...), tc)
		}
		if err == nil {
			err = providers.SpawnArgv(r, false)
		}
		if err != nil {
			post(errEvent(err.Error()))
			return
		}
		post(Event{"ev": "toast", "message": "Opened in terminal"})
		return
	}
	plan, err := m.plan(e, prep, argv)
	if err != nil {
		post(errEvent(err.Error()))
		return
	}
	post(Event{"ev": "start", "title": e.Title, "mode": e.Meta.Output})
	var stdout strings.Builder
	var outMu sync.Mutex
	proc := RunProcess(RunOptions{File: plan.file, Args: plan.args, Cwd: plan.cwd, Stdin: plan.stdin,
		Env: m.env(e, map[string]string{"BEACON_SDK": "1"}), Timeout: m.timeout(e, cfg.TimeoutSec), MaxOutput: cfg.MaxOutputBytes,
		OnOutput: func(stream, text string) {
			if stream == "stdout" {
				outMu.Lock()
				stdout.WriteString(text)
				outMu.Unlock()
			}
			if e.Meta.Output == "inline" {
				post(Event{"ev": "out", "stream": stream, "text": text})
			}
		},
		OnControl: func(c ControlMessage) { m.control(c, post) },
	})
	m.track(runID, proc)
	res := proc.Wait()
	m.untrack(runID)
	fx := m.d.Effects()
	exitedOK := res.ExitCode != nil && *res.ExitCode == 0
	outText := StripAnsi(stdout.String())
	switch {
	case e.Meta.Output == "copy" && exitedOK:
		if fx != nil {
			_ = fx.Copy(strings.TrimSuffix(outText, "\n"))
		}
		post(Event{"ev": "toast", "message": "Output copied"})
	case (e.Meta.Output == "silent" || e.Meta.Output == "copy") && !exitedOK:
		if fx != nil {
			_ = fx.Notify(e.Title, "Exited with code "+exitDesc(res))
		}
	}
	ev := Event{"ev": "exit", "mode": e.Meta.Output}
	b, _ := json.Marshal(res)
	json.Unmarshal(b, &ev)
	post(ev)
	var saved *string
	if e.Meta.SaveOutput {
		saved = &outText
	}
	m.history(e, res, saved)
}

func exitDesc(r RunResult) string {
	switch {
	case r.ExitCode != nil:
		return strconv.Itoa(*r.ExitCode)
	case r.Signal != "":
		return r.Signal
	}
	return "error"
}

func (m *Manager) track(id string, p *Process) {
	m.mu.Lock()
	m.active[id] = p
	n := len(m.active)
	m.mu.Unlock()
	if m.d.OnRunningChange != nil {
		m.d.OnRunningChange(n)
	}
}

func (m *Manager) untrack(id string) {
	m.mu.Lock()
	delete(m.active, id)
	n := len(m.active)
	m.mu.Unlock()
	if m.d.OnRunningChange != nil {
		m.d.OnRunningChange(n)
	}
}

func (m *Manager) control(c ControlMessage, post func(Event)) {
	fx := m.d.Effects()
	switch c["type"] {
	case "notify":
		if t, ok := c["title"].(string); ok && fx != nil {
			body, _ := c["body"].(string)
			_ = fx.Notify(clip(t, 120), clip(body, 300))
		}
	case "progress":
		ev := Event{"ev": "progress"}
		if v, ok := c["value"].(float64); ok {
			ev["value"] = math.Max(0, math.Min(1, v))
		}
		if l, ok := c["label"].(string); ok {
			ev["label"] = clip(l, 120)
		}
		post(ev)
	}
}

type plan struct {
	file  string
	args  []string
	cwd   string
	stdin *string
}

var batRe = regexp.MustCompile(`(?i)\.(bat|cmd)$`)
var shRe = regexp.MustCompile(`^(ba|z|da)?sh$`)
var pyRe = regexp.MustCompile(`^python3?$`)

// plan decides what to spawn: the local interpreter + script, or ssh with the script on stdin.
func (m *Manager) plan(e Entry, prep prepared, argv []string) (plan, error) {
	cwd := e.Folder.Cwd
	if cwd == "" {
		cwd = filepath.Dir(e.Path)
	}
	if m.d.GOOS == "windows" && batRe.MatchString(e.Path) && slices.ContainsFunc(argv, func(a string) bool { return !SafeCmdArg.MatchString(a) }) {
		return plan{}, errors.New(`arguments contain characters cmd.exe would interpret (& | < > ^ % " ! ( )); not run`)
	}
	if alias := e.Meta.SSH; alias != "" {
		var hosts []string
		if m.d.SSHHosts != nil {
			hosts = m.d.SSHHosts()
		}
		if !providers.SafeHost.MatchString(alias) || !slices.Contains(hosts, alias) {
			return plan{}, fmt.Errorf(`"%s" is not a host in your ssh config`, alias)
		}
		base := strings.TrimSuffix(strings.ToLower(filepath.Base(strings.ReplaceAll(prep.interp.File, `\`, "/"))), ".exe")
		var remote []string
		switch {
		case shRe.MatchString(base):
			remote = []string{base, "-s", "--"}
		case pyRe.MatchString(base), base == "node":
			remote = []string{base, "-", "--"}
		default:
			return plan{}, errors.New("remote execution supports sh/bash/zsh, python and node (got " + base + ")")
		}
		// ssh joins the remote command into one string for the remote shell, so quote every word.
		args := []string{alias}
		for _, w := range append(remote, argv...) {
			args = append(args, ShQuote(w))
		}
		content := prep.content
		return plan{file: "ssh", args: args, cwd: cwd, stdin: &content}, nil
	}
	return plan{file: prep.interp.File, args: append(append(slices.Clone(prep.interp.Args), e.Path), argv...), cwd: cwd}, nil
}

type HeadlessResult struct {
	OK        bool   `json:"ok"`
	ExitCode  *int   `json:"exitCode"`
	Output    string `json:"output"`
	Truncated bool   `json:"truncated"`
	Error     string `json:"error,omitempty"`
}

// RunHeadless is the non-interactive run (aliases, hotkeys, the CLI): the script must already be
// trusted and must not need confirmation.
func (m *Manager) RunHeadless(ref string, args []string) HeadlessResult {
	fail := func(msg string) HeadlessResult { return HeadlessResult{Error: msg} }
	var e Entry
	found := false
	for _, x := range m.d.Entries() {
		if x.ID == ref || x.Path == ref || x.Meta.Keyword == ref || strings.EqualFold(x.Title, ref) || filepath.Base(x.Path) == ref {
			e, found = x, true
			break
		}
	}
	if !found {
		return fail(`no script matches "` + ref + `"`)
	}
	prep, err := m.prepare(e)
	if err != nil {
		return fail("could not read the script")
	}
	if prep.err != nil {
		return fail(prep.err.Error())
	}
	if !m.d.Trust.IsTrusted(e.Path, prep.hash) {
		return fail("script is not trusted (or changed): run it once from the launcher to review and trust it")
	}
	if e.Meta.Confirm || e.Meta.SSH != "" {
		return fail("this script requires confirmation; run it from the launcher")
	}
	if slices.ContainsFunc(e.Meta.Args, func(a ArgSpec) bool { return a.Type == "secret" }) {
		return fail("this script needs a secret argument; run it from the launcher")
	}
	cfg := m.d.Config()
	// Positional args fill the declared args in order (defaults, choices and numbers are honoured);
	// anything beyond the declared args is passed through.
	t := typeable(e.Meta.Args)
	given := map[string]string{}
	for i, a := range t {
		if i < len(args) {
			given[a.Name] = args[i]
		}
	}
	ra := ResolveArgs(e.Meta.Args, ArgInput{Given: given, Clipboard: m.clipboard})
	if !ra.OK {
		if ra.Error != "" {
			return fail(ra.Error)
		}
		var names []string
		for _, s := range ra.Missing {
			names = append(names, s.Name)
		}
		return fail("missing argument: " + strings.Join(names, ", "))
	}
	argv := ra.Argv
	if len(args) > len(t) {
		argv = append(argv, args[len(t):]...)
	}
	p, err := m.plan(e, prep, argv)
	if err != nil {
		return fail(err.Error())
	}
	var out strings.Builder
	var mu sync.Mutex
	res := RunProcess(RunOptions{File: p.file, Args: p.args, Cwd: p.cwd, Env: m.env(e, map[string]string{"BEACON_SDK": "1"}),
		Timeout: m.timeout(e, cfg.TimeoutSec), MaxOutput: cfg.MaxOutputBytes,
		OnOutput: func(_, t string) { mu.Lock(); out.WriteString(t); mu.Unlock() }}).Wait()
	text := StripAnsi(out.String())
	var saved *string
	if e.Meta.SaveOutput {
		saved = &text
	}
	m.history(e, res, saved)
	return HeadlessResult{OK: res.ExitCode != nil && *res.ExitCode == 0, ExitCode: res.ExitCode, Output: text, Truncated: res.Truncated, Error: res.Error}
}

type ListResult struct {
	Items      []ListLine
	Error      string
	NeedsTrust bool
}

// RunList runs a trusted list-mode script with the query and turns its JSON Lines into items.
// Cancelled with ctx.
func (m *Manager) RunList(ctx context.Context, e Entry, text string) ListResult {
	prep, err := m.prepare(e)
	if err != nil {
		return ListResult{Error: "could not read the script"}
	}
	if prep.err != nil {
		return ListResult{Error: prep.err.Error()}
	}
	if !m.d.Trust.IsTrusted(e.Path, prep.hash) || e.Meta.SSH != "" || e.Meta.Confirm {
		return ListResult{NeedsTrust: true}
	}
	cfg := m.d.Config()
	p, err := m.plan(e, prep, []string{text})
	if err != nil {
		return ListResult{Error: err.Error()}
	}
	var out strings.Builder
	var mu sync.Mutex
	timeout := min(m.timeout(e, 5), 10*time.Second)
	proc := RunProcess(RunOptions{File: p.file, Args: p.args, Cwd: p.cwd, Stdin: &text,
		Env: m.env(e, map[string]string{"BEACON_SDK": "1", "BEACON_QUERY": text}), Timeout: timeout, MaxOutput: cfg.MaxOutputBytes,
		OnOutput: func(stream, t string) {
			if stream == "stdout" {
				mu.Lock()
				out.WriteString(t)
				mu.Unlock()
			}
		}})
	var res RunResult
	select {
	case res = <-proc.Done():
	case <-ctx.Done():
		proc.Cancel()
		res = proc.Wait()
	}
	mu.Lock()
	items := ParseJSONLines(StripAnsi(out.String()), 100)
	mu.Unlock()
	return ListResult{Items: items, Error: res.Error}
}

func (m *Manager) history(e Entry, res RunResult, output *string) {
	if !m.d.Config().History || m.d.HistoryFile == "" {
		return
	}
	// Metadata only. Arguments are never recorded; output only when the script opted in.
	rec := map[string]any{"ts": m.d.Now().UnixMilli(), "script": e.Path, "exit": res.ExitCode, "ms": res.DurationMs}
	if output != nil {
		rec["output"] = clip(*output, 20_000)
	}
	b, _ := json.Marshal(rec)
	if os.MkdirAll(filepath.Dir(m.d.HistoryFile), 0o755) != nil {
		return
	}
	f, err := os.OpenFile(m.d.HistoryFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	f.Write(append(b, '\n'))
}
