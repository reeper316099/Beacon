package providers

import (
	"context"
	"errors"
	"os"
	"os/exec"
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
	"beacon/internal/matcher"
)

// ---------- ignore rules ----------

var DefaultIgnoreNames = []string{"node_modules", ".git", ".hg", ".svn", ".cache", ".npm", ".cargo", ".rustup",
	".gradle", ".m2", ".venv", "__pycache__", ".Trash", ".DS_Store", "Library", "AppData", "$RECYCLE.BIN",
	"System Volume Information", ".Spotlight-V100", ".fseventsd", "proc", "sys", "dev", "snap", ".local",
	".vscode-server", "Caches", "Cache"}

type IgnoreRules struct {
	Names map[string]bool
	Globs []*regexp.Regexp // matched against the entry name (`*.tmp`), case-sensitive
}

func MakeIgnore(names, globs []string) IgnoreRules {
	if names == nil {
		names = DefaultIgnoreNames
	}
	r := IgnoreRules{Names: map[string]bool{}}
	for _, n := range names {
		r.Names[n] = true
	}
	for _, g := range globs {
		r.Globs = append(r.Globs, globToRegexp(g))
	}
	return r
}

func (r IgnoreRules) Ignored(name string) bool {
	if r.Names[name] {
		return true
	}
	for _, g := range r.Globs {
		if g.MatchString(name) {
			return true
		}
	}
	return false
}

func (r IgnoreRules) merge(o IgnoreRules) IgnoreRules {
	out := IgnoreRules{Names: map[string]bool{}, Globs: append(slices.Clone(r.Globs), o.Globs...)}
	for k := range r.Names {
		out.Names[k] = true
	}
	for k := range o.Names {
		out.Names[k] = true
	}
	return out
}

// ParseGitignore is a very small .gitignore reader: name, dir/, *.ext and /anchored lines.
// Negations and nested paths are not supported.
func ParseGitignore(text string) IgnoreRules {
	var names, globs []string
	for _, raw := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		l := strings.TrimSpace(raw)
		if l == "" || strings.HasPrefix(l, "#") || strings.HasPrefix(l, "!") {
			continue
		}
		p := strings.TrimSuffix(strings.TrimPrefix(l, "/"), "/")
		if strings.Contains(p, "/") {
			continue
		}
		if strings.ContainsAny(p, "*?") {
			globs = append(globs, p)
		} else {
			names = append(names, p)
		}
	}
	if names == nil {
		names = []string{}
	}
	return MakeIgnore(names, globs)
}

// ---------- crawl ----------

type CrawlOptions struct {
	Roots       []string
	Ignore      IgnoreRules
	MaxFiles    int
	Gitignore   bool
	Concurrency int // directories read at once; 0 = 4
	OnProgress  func(scanned int)
}

type FileEntry struct {
	Path  string
	IsDir bool
}

func hiddenNoise(name string) bool { return strings.HasPrefix(name, ".") && name != ".config" }

// Crawl is a breadth-first, cancellable crawl. Symlinks are not followed. A few directories are read
// concurrently so one slow directory (a permission prompt, a network mount) cannot stall the rest.
func Crawl(ctx context.Context, o CrawlOptions) []FileEntry {
	workers := o.Concurrency
	if workers <= 0 {
		workers = 4
	}
	type job struct {
		dir   string
		extra *IgnoreRules
	}
	var (
		mu      sync.Mutex
		out     []FileEntry
		queue   []job
		active  int
		scanned int
		cond    = sync.NewCond(&mu)
	)
	for _, r := range o.Roots {
		queue = append(queue, job{dir: r})
	}
	full := func() bool { return ctx.Err() != nil || len(out) >= o.MaxFiles }
	read := func(j job) {
		ents, err := os.ReadDir(j.dir)
		if err != nil {
			return
		}
		local := j.extra
		if o.Gitignore {
			if b, err := os.ReadFile(filepath.Join(j.dir, ".gitignore")); err == nil {
				g := ParseGitignore(string(b))
				if local != nil {
					g = local.merge(g)
				}
				local = &g
			}
		}
		mu.Lock()
		defer mu.Unlock()
		for _, e := range ents {
			if full() {
				return
			}
			name := e.Name()
			if o.Ignore.Ignored(name) || (local != nil && local.Ignored(name)) || hiddenNoise(name) {
				continue
			}
			p := filepath.Join(j.dir, name)
			t := e.Type()
			switch {
			case t.IsDir():
				out = append(out, FileEntry{p, true})
				queue = append(queue, job{p, local})
			case t.IsRegular():
				out = append(out, FileEntry{p, false})
			}
			if scanned++; scanned%500 == 0 && o.OnProgress != nil {
				o.OnProgress(scanned)
			}
		}
	}
	mu.Lock()
	for {
		if full() {
			queue = nil
		}
		for active < workers && len(queue) > 0 {
			j := queue[0]
			queue = queue[1:]
			active++
			go func() {
				read(j)
				mu.Lock()
				active--
				cond.Broadcast()
				mu.Unlock()
			}()
		}
		if active == 0 && len(queue) == 0 {
			break
		}
		cond.Wait()
	}
	n := scanned
	res := out
	mu.Unlock()
	if o.OnProgress != nil {
		o.OnProgress(n)
	}
	if len(res) > o.MaxFiles {
		res = res[:o.MaxFiles]
	}
	return res
}

// ---------- built-in index ----------

// FileIndex holds parallel arrays: full path, base name (what we match against), directory flag.
type FileIndex struct {
	mu       sync.RWMutex
	paths    []string
	names    []string
	dirs     []bool
	scanning bool
	scanned  int
	cancel   context.CancelFunc
	gen      int
}

func (x *FileIndex) Len() int {
	x.mu.RLock()
	defer x.mu.RUnlock()
	return len(x.paths)
}

func (x *FileIndex) Status() (scanning bool, scanned, size int) {
	x.mu.RLock()
	defer x.mu.RUnlock()
	return x.scanning, x.scanned, len(x.paths)
}

func (x *FileIndex) Set(entries []FileEntry) {
	paths := make([]string, len(entries))
	names := make([]string, len(entries))
	dirs := make([]bool, len(entries))
	for i, e := range entries {
		paths[i], names[i], dirs[i] = e.Path, filepath.Base(e.Path), e.IsDir
	}
	x.mu.Lock()
	x.paths, x.names, x.dirs = paths, names, dirs
	x.mu.Unlock()
}

func (x *FileIndex) Add(path string, isDir bool) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if slices.Contains(x.paths, path) {
		return
	}
	x.paths = append(x.paths, path)
	x.names = append(x.names, filepath.Base(path))
	x.dirs = append(x.dirs, isDir)
}

func (x *FileIndex) Remove(path string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	i := slices.Index(x.paths, path)
	if i < 0 {
		return
	}
	x.paths = slices.Delete(x.paths, i, i+1)
	x.names = slices.Delete(x.names, i, i+1)
	x.dirs = slices.Delete(x.dirs, i, i+1)
}

// Rebuild crawls from disk, replacing the index when it finishes (unless a newer rebuild started).
func (x *FileIndex) Rebuild(o CrawlOptions) {
	ctx, cancel := context.WithCancel(context.Background())
	x.mu.Lock()
	if x.cancel != nil {
		x.cancel()
	}
	x.cancel = cancel
	x.gen++
	gen := x.gen
	x.scanning, x.scanned = true, 0
	x.mu.Unlock()
	o.OnProgress = func(n int) { x.mu.Lock(); x.scanned = n; x.mu.Unlock() }
	entries := Crawl(ctx, o)
	if ctx.Err() == nil {
		x.Set(entries)
	}
	x.mu.Lock()
	if x.gen == gen {
		x.scanning = false
	}
	x.mu.Unlock()
}

func (x *FileIndex) Cancel() {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.cancel != nil {
		x.cancel()
	}
}

type FileHit struct {
	Path  string
	IsDir bool
	Score float64
}

// Search is time-boxed so a very large index cannot hold a query.
func (x *FileIndex) Search(text string, limit int, budget time.Duration) []FileHit {
	x.mu.RLock()
	defer x.mu.RUnlock()
	hits := matcher.SearchLean(x.names, text, limit, budget)
	out := make([]FileHit, len(hits))
	for i, h := range hits {
		out[i] = FileHit{x.paths[h.Index], x.dirs[h.Index], float64(h.Score)}
	}
	return out
}

// Save writes one line per entry, "d" or "f" followed by the path (same format as the TypeScript app).
func (x *FileIndex) Save(file string) error {
	x.mu.RLock()
	var b strings.Builder
	for i, p := range x.paths {
		if i > 0 {
			b.WriteByte('\n')
		}
		if x.dirs[i] {
			b.WriteByte('d')
		} else {
			b.WriteByte('f')
		}
		b.WriteString(p)
	}
	x.mu.RUnlock()
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	return os.WriteFile(file, []byte(b.String()), 0o644)
}

func (x *FileIndex) Load(file string) bool {
	data, err := os.ReadFile(file)
	if err != nil {
		return false
	}
	var es []FileEntry
	for _, l := range strings.Split(string(data), "\n") {
		if l != "" {
			es = append(es, FileEntry{Path: l[1:], IsDir: l[0] == 'd'})
		}
	}
	x.Set(es)
	return true
}

// WatchFiles applies add/remove events for the roots and the usual Desktop/Documents/Downloads folders
// under them, one level deep. Deliberately shallow: recursive watches over a home folder are
// expensive; deeper changes are picked up by the periodic rebuild. Returns a stop function.
func WatchFiles(idx *FileIndex, roots []string, ignore IgnoreRules) (func(), error) {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	skip := func(name string) bool { return ignore.Ignored(name) || (len(name) > 1 && hiddenNoise(name)) }
	add := func(dir string) {
		if w.Add(dir) != nil {
			return
		}
		ents, _ := os.ReadDir(dir)
		for _, e := range ents {
			if e.IsDir() && !skip(e.Name()) {
				_ = w.Add(filepath.Join(dir, e.Name()))
			}
		}
	}
	for _, r := range roots {
		add(r)
		for _, d := range []string{"Desktop", "Documents", "Downloads"} {
			add(filepath.Join(r, d))
		}
	}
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
				if slices.ContainsFunc(strings.Split(ev.Name, string(filepath.Separator)), skip) {
					continue
				}
				switch {
				case ev.Has(fsnotify.Create):
					if st, err := os.Lstat(ev.Name); err == nil {
						idx.Add(ev.Name, st.IsDir())
					}
				case ev.Has(fsnotify.Remove), ev.Has(fsnotify.Rename):
					idx.Remove(ev.Name)
				}
			case <-w.Errors:
			}
		}
	}()
	return func() { close(done); w.Close() }, nil
}

// ---------- external sources ----------

type FileSource interface {
	ID() string
	Available() bool
	Search(ctx context.Context, text string, limit int) ([]string, error)
}

// Exec runs argv and returns stdout.
type Exec func(ctx context.Context, file string, args ...string) (string, error)

func RealExec(ctx context.Context, file string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, file, args...)
	hideWindow(cmd)
	out, err := cmd.Output()
	return string(out), err
}

func nonEmptyLines(s string) []string {
	var out []string
	for _, l := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		if strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}
	return out
}

type cmdSource struct {
	id    string
	avail func() bool
	argv  func(text string, limit int) (string, []string)
	exec  Exec
}

func (s cmdSource) ID() string      { return s.id }
func (s cmdSource) Available() bool { return s.avail() }
func (s cmdSource) Search(ctx context.Context, text string, limit int) ([]string, error) {
	f, a := s.argv(text, limit)
	out, err := s.exec(ctx, f, a...)
	if err != nil {
		return nil, err
	}
	l := nonEmptyLines(out)
	return l[:min(limit, len(l))], nil
}

func which(bin string) bool { _, err := exec.LookPath(bin); return err == nil }

// MdfindSource is macOS Spotlight. The text is one argv element to -name, never parsed as a query.
func MdfindSource(e Exec) FileSource {
	return cmdSource{"spotlight", func() bool { return runtime.GOOS == "darwin" },
		func(t string, _ int) (string, []string) { return "mdfind", []string{"-name", t} }, e}
}

// EverythingSource is Windows' Everything (es.exe).
func EverythingSource(e Exec) FileSource {
	return cmdSource{"everything", func() bool { return which("es") },
		func(t string, n int) (string, []string) { return "es.exe", []string{"-n", strconv.Itoa(n), t} }, e}
}

// LocateSource is plocate (preferred) or locate, basename match.
func LocateSource(e Exec) FileSource {
	bin := "plocate"
	if !which(bin) {
		bin = "locate"
	}
	return cmdSource{"locate", func() bool { return which("plocate") || which("locate") },
		func(t string, n int) (string, []string) {
			return bin, []string{"-i", "-b", "-l", strconv.Itoa(n), "--", t}
		}, e}
}

// ---------- provider ----------

type FilesConfig struct {
	Source      string   `json:"source"` // builtin | spotlight | everything | locate
	Roots       []string `json:"roots"`
	MaxFiles    int      `json:"maxFiles"`
	Gitignore   bool     `json:"gitignore"`
	IgnoreNames []string `json:"ignoreNames"`
	IgnoreGlobs []string `json:"ignoreGlobs"`
}

// ApplyFilters applies ext:, in: and type: filters.
func ApplyFilters(hits []FileHit, f map[string]string) []FileHit {
	return slices.DeleteFunc(slices.Clone(hits), func(h FileHit) bool {
		if e := f["ext"]; e != "" && !strings.EqualFold(strings.TrimPrefix(filepath.Ext(h.Path), "."), strings.TrimPrefix(e, ".")) {
			return true
		}
		if in := f["in"]; in != "" && !strings.Contains(strings.ToLower(h.Path), strings.ToLower(in)) {
			return true
		}
		switch strings.ToLower(f["type"]) {
		case "folder", "dir":
			return !h.IsDir
		case "file":
			return h.IsDir
		}
		return false
	})
}

var textExt = map[string]bool{}

func init() {
	for _, e := range strings.Fields(".txt .md .json .js .ts .tsx .py .sh .yml .yaml .toml .csv .log .html .css .rs .go .c .h .cpp .java .rb .conf .ini .xml") {
		textExt[e] = true
	}
}

// TextPreview returns a short preview of a small text file, or "".
func TextPreview(path string, maxBytes int) string {
	if !textExt[strings.ToLower(filepath.Ext(path))] {
		return ""
	}
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() > 512*1024 {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	buf := make([]byte, min(int64(maxBytes), st.Size()))
	n, _ := f.Read(buf)
	s := string(buf[:n])
	if strings.ContainsRune(s, 0) {
		return ""
	}
	return strings.ToValidUTF8(s, "�")
}

type dirPayload struct {
	Dir string `json:"dir"`
}

type FilesProvider struct {
	*Live
	Index    *FileIndex
	Config   func() FilesConfig
	Sources  map[string]FileSource
	Terminal func() TerminalConfig
}

func NewFiles(idx *FileIndex, cfg func() FilesConfig, sources map[string]FileSource, terminal func() TerminalConfig) *FilesProvider {
	if terminal == nil {
		terminal = func() TerminalConfig { return TerminalConfig{} }
	}
	p := &FilesProvider{Index: idx, Config: cfg, Sources: sources, Terminal: terminal,
		Live: &Live{ProviderInfo: core.ProviderInfo{ID: "files", Name: "Files & folders", Mode: core.ModeGlobal, Weight: 0.8, Triggers: []string{"f ", "file "}}}}
	p.Compute = p.compute
	p.Custom = func(a core.Action, _ core.ResultItem, _ *core.Context) error {
		d, _ := a.Payload.(dirPayload)
		if a.ID != "terminal" || d.Dir == "" {
			return errors.New("unsupported action")
		}
		return SpawnArgv(TerminalHere(runtime.GOOS, d.Dir, p.Terminal()), false)
	}
	return p
}

func (p *FilesProvider) compute(ctx context.Context, q core.ParsedQuery, _ *core.Context) ([]core.ResultItem, error) {
	text := q.Text
	if text == "" || (q.Trigger == "" && len([]rune(text)) < 3) {
		return nil, nil
	}
	cfg := p.Config()
	var hits []FileHit
	if src := p.Sources[cfg.Source]; cfg.Source != "builtin" && src != nil && src.Available() {
		paths, _ := src.Search(ctx, text, 100)
		for i, path := range paths {
			st, err := os.Stat(path)
			hits = append(hits, FileHit{path, err == nil && st.IsDir(), float64(200 - i)})
		}
	} else {
		hits = p.Index.Search(text, 100, 60*time.Millisecond)
	}
	hits = ApplyFilters(hits, q.Filters)
	hits = hits[:min(40, len(hits))]
	out := make([]core.ResultItem, len(hits))
	for i, h := range hits {
		dir := filepath.Dir(h.Path)
		if h.IsDir {
			dir = h.Path
		}
		kind := "file"
		if h.IsDir {
			kind = "folder"
		}
		var prev *core.Preview
		if i < 5 && !h.IsDir {
			if t := TextPreview(h.Path, 2048); t != "" {
				prev = &core.Preview{Type: "text", Value: t}
			}
		}
		out[i] = Item(p.ID, core.ResultItem{ID: h.Path, Title: filepath.Base(h.Path), Subtitle: filepath.Dir(h.Path), Kind: kind,
			Score: h.Score, Preview: prev,
			Primary: core.Action{ID: "open", Title: "Open", Kind: core.KindOpen, Payload: PathPayload{h.Path}},
			Actions: []core.Action{
				{ID: "reveal", Title: "Reveal in file manager", Kind: core.KindReveal, Payload: PathPayload{h.Path}},
				CopyAction(h.Path, "Copy path"),
				{ID: "terminal", Title: "Open terminal here", Kind: core.KindCustom, Payload: dirPayload{dir}},
			}})
	}
	return out, nil
}
