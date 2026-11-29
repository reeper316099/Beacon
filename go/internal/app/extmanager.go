package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"

	"beacon/internal/core"
	"beacon/internal/extensions"
	"beacon/internal/jsonstore"
)

type extState struct {
	Enabled bool     `json:"enabled"`
	Granted []string `json:"granted"`
}

const maxExtCode = 1_000_000

type scannedExt struct {
	manifest *extensions.Manifest
	dir      string
	err      string
}

// ExtManager owns extension processes. Each extension runs in its own process and sandbox,
// default-deny: every capability it asks for is checked against the permissions the user approved.
type ExtManager struct {
	Dir     string
	Host    *extensions.Host
	dataDir string
	state   *jsonstore.File[map[string]extState]
	onList  func([]extensions.Info)
	// Confirm shows the native consent prompt; it returns true only when the user agrees.
	Confirm func(title, message, detail string) bool
	OpenDir func(path string) error

	mu         sync.Mutex
	scanned    map[string]scannedExt
	order      []string
	loadedHash map[string]string
	stopWatch  func()
}

func NewExtManager(dataDir string, spawn func(extensions.Loaded) extensions.Proc, fx core.Effects, onList func([]extensions.Info)) *ExtManager {
	m := &ExtManager{Dir: filepath.Join(dataDir, "extensions"), dataDir: dataDir, onList: onList,
		scanned: map[string]scannedExt{}, loadedHash: map[string]string{},
		state: jsonstore.New(jsonstore.Options[map[string]extState]{Path: filepath.Join(dataDir, "config", "extensions.json"),
			Defaults: func() map[string]extState { return map[string]extState{} }})}
	m.Host = extensions.NewHost(spawn, &extPlatform{dataDir: dataDir, fx: fx}, nil, nil)
	return m
}

func (m *ExtManager) Init() error {
	m.state.Load()
	if err := os.MkdirAll(m.Dir, 0o755); err != nil {
		return err
	}
	m.Rescan()
	// Hot reload: edit an extension's files and it restarts.
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil
	}
	var addTree func(string, int)
	addTree = func(d string, depth int) {
		if depth > 3 || w.Add(d) != nil {
			return
		}
		ents, _ := os.ReadDir(d)
		for _, e := range ents {
			if e.IsDir() {
				addTree(filepath.Join(d, e.Name()), depth+1)
			}
		}
	}
	addTree(m.Dir, 0)
	var t *time.Timer
	var tmu sync.Mutex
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
				tmu.Lock()
				if t != nil {
					t.Stop()
				}
				t = time.AfterFunc(300*time.Millisecond, m.Rescan)
				tmu.Unlock()
			case <-w.Errors:
			}
		}
	}()
	m.stopWatch = func() { close(done); w.Close() }
	return nil
}

func (m *ExtManager) Close() {
	if m.stopWatch != nil {
		m.stopWatch()
	}
	m.mu.Lock()
	ids := slices.Collect(func(yield func(string) bool) {
		for id := range m.loadedHash {
			if !yield(id) {
				return
			}
		}
	})
	m.mu.Unlock()
	for _, id := range ids {
		m.Host.Unload(id)
	}
}

func sameSet(a, b []string) bool {
	x, y := slices.Clone(a), slices.Clone(b)
	sort.Strings(x)
	sort.Strings(y)
	return slices.Equal(x, y)
}

// Rescan re-reads the extensions folder; enabled extensions whose granted permissions still match
// are (re)loaded, and changed code restarts.
func (m *ExtManager) Rescan() {
	scanned := map[string]scannedExt{}
	var order []string
	ents, _ := os.ReadDir(m.Dir)
	for _, e := range ents {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		dir := filepath.Join(m.Dir, e.Name())
		text, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
		if err != nil {
			continue
		}
		man, err := extensions.ParseManifest(text)
		switch {
		case err != nil:
			scanned[e.Name()] = scannedExt{dir: dir, err: err.Error()}
		case man.ID != e.Name():
			scanned[e.Name()] = scannedExt{dir: dir, err: fmt.Sprintf(`folder name must match the id "%s"`, man.ID)}
		default:
			scanned[man.ID] = scannedExt{dir: dir, manifest: &man}
		}
		order = append(order, e.Name())
	}
	m.mu.Lock()
	m.scanned, m.order = scanned, order
	m.mu.Unlock()
	st := m.state.Data()
	for id, s := range scanned {
		if s.manifest == nil {
			continue
		}
		rec := st[id]
		if !rec.Enabled || !sameSet(rec.Granted, s.manifest.PermissionStrings) {
			m.unload(id)
			continue
		}
		code, err := readExtCode(s.dir, *s.manifest)
		if err != nil {
			continue
		}
		mj, _ := json.Marshal(s.manifest)
		h := sha256.Sum256(append([]byte(code), mj...))
		hash := hex.EncodeToString(h[:])
		m.mu.Lock()
		changed := m.loadedHash[id] != hash
		if changed {
			m.loadedHash[id] = hash
		}
		m.mu.Unlock()
		if changed {
			m.Host.Load(extensions.Loaded{Manifest: *s.manifest, Code: code})
		}
	}
	m.mu.Lock()
	var gone []string
	for id := range m.loadedHash {
		if s, ok := m.scanned[id]; !ok || s.manifest == nil {
			gone = append(gone, id)
		}
	}
	m.mu.Unlock()
	for _, id := range gone {
		m.unload(id)
	}
	m.Publish()
}

func (m *ExtManager) unload(id string) {
	m.Host.Unload(id)
	m.mu.Lock()
	delete(m.loadedHash, id)
	m.mu.Unlock()
}

func readExtCode(dir string, man extensions.Manifest) (string, error) {
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	file, err := filepath.EvalSymlinks(filepath.Join(dir, filepath.FromSlash(man.Main)))
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(file, root+string(filepath.Separator)) {
		return "", errors.New("main points outside the extension folder")
	}
	st, err := os.Stat(file)
	if err != nil {
		return "", err
	}
	if st.Size() > maxExtCode {
		return "", errors.New("extension code too large")
	}
	b, err := os.ReadFile(file)
	return string(b), err
}

func (m *ExtManager) List() []extensions.Info {
	m.mu.Lock()
	order := slices.Clone(m.order)
	scanned := m.scanned
	m.mu.Unlock()
	st := m.state.Data()
	out := []extensions.Info{}
	for _, name := range order {
		var s scannedExt
		id := name
		if x, ok := scanned[name]; ok {
			s = x
		} else {
			for k, v := range scanned {
				if filepath.Base(v.dir) == name {
					id, s = k, v
				}
			}
		}
		if s.manifest == nil {
			out = append(out, extensions.Info{ID: id, Name: id, Version: "?", Keywords: []string{}, Permissions: []string{}, State: "invalid", Error: s.err})
			continue
		}
		man := s.manifest
		rec := st[id]
		consented := rec.Enabled && sameSet(rec.Granted, man.PermissionStrings)
		state := "disabled"
		switch {
		case consented:
			state = "enabled"
			switch m.Host.State(id) {
			case "crashed":
				state = "crashed"
			case "restarting":
				state = "restarting"
			}
		case rec.Enabled:
			state = "needs-consent"
		}
		kws := []string{}
		for _, c := range man.Commands {
			kws = append(kws, c.Keyword)
		}
		perms := []string{}
		for _, p := range man.Permissions {
			perms = append(perms, extensions.DescribePermission(p))
		}
		out = append(out, extensions.Info{ID: id, Name: man.Name, Version: man.Version, Description: man.Description, Keywords: kws, Permissions: perms, State: state})
	}
	return out
}

func (m *ExtManager) Publish() {
	if m.onList != nil {
		m.onList(m.List())
	}
}

func (m *ExtManager) find(id string) (scannedExt, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.scanned[id]
	return s, ok
}

// Enable shows the consent prompt listing every permission; the extension stays off unless the
// user agrees.
func (m *ExtManager) Enable(id string) error {
	s, ok := m.find(id)
	if !ok || s.manifest == nil {
		return errors.New("extension not found or invalid")
	}
	man := s.manifest
	var lines []string
	for _, p := range man.Permissions {
		lines = append(lines, "• "+extensions.DescribePermission(p))
	}
	if len(lines) == 0 {
		lines = []string{"• (no special permissions)"}
	}
	detail := "This extension will be able to:\n\n" + strings.Join(lines, "\n") +
		"\n\nExtensions are not signed or reviewed. Only enable extensions you trust. It runs in an isolated sandbox and cannot do anything not listed above."
	if m.Confirm == nil || !m.Confirm("Enable extension", fmt.Sprintf("Enable “%s” %s?", man.Name, man.Version), detail) {
		return nil
	}
	if err := m.state.Update(func(d map[string]extState) map[string]extState {
		if d == nil {
			d = map[string]extState{}
		}
		d[id] = extState{Enabled: true, Granted: slices.Clone(man.PermissionStrings)}
		return d
	}); err != nil {
		return err
	}
	m.Rescan()
	return nil
}

func (m *ExtManager) Disable(id string) error {
	if err := m.state.Update(func(d map[string]extState) map[string]extState {
		if d == nil {
			d = map[string]extState{}
		}
		d[id] = extState{Enabled: false, Granted: d[id].Granted}
		return d
	}); err != nil {
		return err
	}
	m.Rescan()
	return nil
}

func (m *ExtManager) Remove(id string) error {
	s, ok := m.find(id)
	if !ok {
		return nil
	}
	m.unload(id)
	if err := MoveToTrash(s.dir); err != nil {
		return err
	}
	if err := m.state.Update(func(d map[string]extState) map[string]extState { delete(d, id); return d }); err != nil {
		return err
	}
	m.Rescan()
	return nil
}

func (m *ExtManager) Reload(id string) {
	m.mu.Lock()
	delete(m.loadedHash, id)
	m.mu.Unlock()
	m.Rescan()
}

// Admin implements the extension admin operations.
func (m *ExtManager) Admin(op, id string) error {
	switch op {
	case "enable":
		return m.Enable(id)
	case "disable":
		return m.Disable(id)
	case "remove":
		return m.Remove(id)
	case "reload":
		m.Reload(id)
		return nil
	case "open-folder":
		if m.OpenDir != nil {
			return m.OpenDir(m.Dir)
		}
		return nil
	}
	return errors.New("unknown extension operation")
}

// Bridge adapts the manager for the extension providers.
func (m *ExtManager) Bridge() extensions.Bridge { return extBridge{m} }

type extBridge struct{ m *ExtManager }

func (b extBridge) Query(id string, q extensions.Query) ([]core.ResultItem, error) {
	return b.m.Host.QueryExt(id, q, 0)
}
func (b extBridge) Activate(id, itemID, actionID string) error {
	return b.m.Host.ActivateExt(id, itemID, actionID, 0)
}
func (b extBridge) Admin(op, id string) error { return b.m.Admin(op, id) }

// ---------- the platform side of ctx.* ----------

type extPlatform struct {
	dataDir string
	fx      core.Effects
	mu      sync.Mutex
}

func (p *extPlatform) ClipboardRead() (string, error) {
	if p.fx == nil {
		return "", nil
	}
	return p.fx.ReadClipboard()
}

func (p *extPlatform) ClipboardWrite(t string) error {
	if p.fx == nil {
		return nil
	}
	return p.fx.Copy(t)
}

func (p *extPlatform) Notify(name, title, body string) error {
	if p.fx == nil {
		return nil
	}
	return p.fx.Notify(name+": "+title, body)
}

func (p *extPlatform) FSRead(path string) (string, error) {
	st, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() || st.Size() > 2_000_000 {
		return "", errors.New("not a regular file or too large (2 MB limit)")
	}
	b, err := os.ReadFile(path)
	return string(b), err
}

func (p *extPlatform) FSWrite(path, data string) error {
	if len(data) > 1_000_000 {
		return errors.New("too large (1 MB limit)")
	}
	return os.WriteFile(path, []byte(data), 0o644)
}

func (p *extPlatform) Exec(file string, args []string) (extensions.ExecResult, error) {
	// argv only; file has already been matched against the exec allow-list.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, file, args...)
	hideWindow(cmd)
	var out, errb limitedBuffer
	out.max, errb.max = 1_000_000, 1_000_000
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	code := 0
	if err != nil {
		code = 1
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		}
	}
	return extensions.ExecResult{Code: &code, Stdout: out.String(), Stderr: errb.String()}, nil
}

type limitedBuffer struct {
	b   []byte
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if room := l.max - len(l.b); room > 0 {
		l.b = append(l.b, p[:min(room, len(p))]...)
	}
	return len(p), nil
}
func (l *limitedBuffer) String() string { return string(l.b) }

var extHTTP = &http.Client{
	Timeout: 8 * time.Second,
	// Redirects are not followed: a redirect could leave the host allow-list.
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func (p *extPlatform) Fetch(url string, o extensions.FetchOptions) (extensions.FetchResult, error) {
	method := o.Method
	if method == "" {
		method = "GET"
	}
	var body io.Reader
	if o.Body != "" {
		body = strings.NewReader(o.Body)
	}
	req, err := http.NewRequest(method, url, body)
	if err != nil {
		return extensions.FetchResult{}, err
	}
	for k, v := range o.Headers {
		req.Header.Set(k, v)
	}
	res, err := extHTTP.Do(req)
	if err != nil {
		return extensions.FetchResult{}, err
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 1_000_000))
	return extensions.FetchResult{Status: res.StatusCode, Body: string(b)}, nil
}

func (p *extPlatform) storeFile(id string) string {
	return filepath.Join(p.dataDir, "data", "extensions-data", id+".json")
}

func (p *extPlatform) readStore(id string) map[string]any {
	d := map[string]any{}
	if b, err := os.ReadFile(p.storeFile(id)); err == nil {
		json.Unmarshal(b, &d)
	}
	return d
}

func (p *extPlatform) StorageGet(id, key string) (any, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.readStore(id)[key], nil
}

func (p *extPlatform) StorageSet(id, key string, v any) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	d := p.readStore(id)
	d[key] = v
	b, _ := json.Marshal(d)
	return jsonstore.AtomicWrite(p.storeFile(id), b)
}

func (p *extPlatform) Realpath(path string) (string, error) { return filepath.EvalSymlinks(path) }
