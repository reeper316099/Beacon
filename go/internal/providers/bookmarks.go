package providers

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ncruces/go-sqlite3"

	"beacon/internal/core"
	"beacon/internal/jsonstore"
	"beacon/internal/matcher"
)

type Bookmark struct {
	Title  string
	URL    string
	Folder string
}

type BookmarkProfile struct {
	ID    string `json:"id"` // e.g. "chrome:Default"
	Label string `json:"label"`
	Kind  string `json:"kind"` // chromium | firefox
	File  string `json:"file"` // the Bookmarks JSON or places.sqlite
}

// ---------- Chromium family ----------

type cNode struct {
	Type     string  `json:"type"`
	Name     *string `json:"name"`
	URL      string  `json:"url"`
	Children []cNode `json:"children"`
}

func ParseChromiumBookmarks(data []byte) []Bookmark {
	var root struct {
		Roots map[string]json.RawMessage `json:"roots"`
	}
	if json.Unmarshal(data, &root) != nil {
		return nil
	}
	var out []Bookmark
	var walk func(n cNode, folder string)
	walk = func(n cNode, folder string) {
		if n.Type == "url" && n.URL != "" && n.Name != nil {
			out = append(out, Bookmark{Title: *n.Name, URL: n.URL, Folder: folder})
		}
		sub := folder
		if n.Type == "folder" && n.Name != nil && *n.Name != "" {
			if folder != "" {
				sub = folder + "/" + *n.Name
			} else {
				sub = *n.Name
			}
		}
		for _, c := range n.Children {
			walk(c, sub)
		}
	}
	keys := make([]string, 0, len(root.Roots))
	for k := range root.Roots {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		var n cNode
		if json.Unmarshal(root.Roots[k], &n) == nil {
			walk(n, "")
		}
	}
	return out
}

// ---------- Firefox ----------

// ReadFirefoxBookmarks reads a places.sqlite. The live database is locked, so a copy is read.
func ReadFirefoxBookmarks(placesFile string) ([]Bookmark, error) {
	tmp, err := os.MkdirTemp("", "beacon-ff-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	cp := filepath.Join(tmp, "places.sqlite")
	if err := copyFile(placesFile, cp); err != nil {
		return nil, err
	}
	db, err := sqlite3.OpenFlags(cp, sqlite3.OPEN_READONLY)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	st, _, err := db.Prepare(`SELECT b.title, p.url FROM moz_bookmarks b JOIN moz_places p ON b.fk = p.id
		WHERE b.type = 1 AND p.url LIKE 'http%' AND b.title IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer st.Close()
	var out []Bookmark
	for st.Step() {
		out = append(out, Bookmark{Title: st.ColumnText(0), URL: st.ColumnText(1)})
	}
	return out, st.Err()
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// ---------- discovery ----------

var chromiumDirs = map[string][][2]string{
	"darwin": {{"chrome", "Library/Application Support/Google/Chrome"}, {"edge", "Library/Application Support/Microsoft Edge"},
		{"brave", "Library/Application Support/BraveSoftware/Brave-Browser"}, {"vivaldi", "Library/Application Support/Vivaldi"}},
	"windows": {{"chrome", "AppData/Local/Google/Chrome/User Data"}, {"edge", "AppData/Local/Microsoft/Edge/User Data"},
		{"brave", "AppData/Local/BraveSoftware/Brave-Browser/User Data"}, {"vivaldi", "AppData/Local/Vivaldi/User Data"}},
	"linux": {{"chrome", ".config/google-chrome"}, {"chromium", ".config/chromium"}, {"edge", ".config/microsoft-edge"},
		{"brave", ".config/BraveSoftware/Brave-Browser"}, {"vivaldi", ".config/vivaldi"}},
}

var firefoxDirs = map[string][]string{
	"darwin":  {"Library/Application Support/Firefox/Profiles"},
	"windows": {"AppData/Roaming/Mozilla/Firefox/Profiles"},
	"linux":   {".mozilla/firefox", "snap/firefox/common/.mozilla/firefox", ".var/app/org.mozilla.firefox/.mozilla/firefox"},
}

var profileDirRe = regexp.MustCompile(`^Profile \d+$`)

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func readDirNames(dir string) []string {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	out := make([]string, len(ents))
	for i, e := range ents {
		out[i] = e.Name()
	}
	sort.Strings(out)
	return out
}

func DiscoverBookmarkProfiles(goos, home string) []BookmarkProfile {
	var out []BookmarkProfile
	for _, b := range chromiumDirs[goos] {
		base := filepath.Join(home, filepath.FromSlash(b[1]))
		for _, n := range readDirNames(base) {
			if n != "Default" && !profileDirRe.MatchString(n) {
				continue
			}
			if f := filepath.Join(base, n, "Bookmarks"); exists(f) {
				out = append(out, BookmarkProfile{ID: b[0] + ":" + n, Label: strings.ToUpper(b[0][:1]) + b[0][1:] + " — " + n, Kind: "chromium", File: f})
			}
		}
	}
	for _, rel := range firefoxDirs[goos] {
		base := filepath.Join(home, filepath.FromSlash(rel))
		for _, n := range readDirNames(base) {
			if f := filepath.Join(base, n, "places.sqlite"); exists(f) {
				out = append(out, BookmarkProfile{ID: "firefox:" + n, Label: "Firefox — " + n, Kind: "firefox", File: f})
			}
		}
	}
	return out
}

func LoadProfile(p BookmarkProfile) ([]Bookmark, error) {
	if p.Kind == "chromium" {
		data, err := os.ReadFile(p.File)
		if err != nil {
			return nil, err
		}
		return ParseChromiumBookmarks(data), nil
	}
	return ReadFirefoxBookmarks(p.File)
}

// ---------- provider ----------

type BookmarkConfig struct {
	// Enabled are the profile ids the user opted into. Nothing is read until a profile is enabled.
	Enabled []string `json:"enabled"`
}

var httpRe = regexp.MustCompile(`(?i)^https?://`)

type idPayload struct {
	ID string `json:"id"`
}

type BookmarksProvider struct {
	*Live
	cfg      *jsonstore.File[BookmarkConfig]
	discover func() []BookmarkProfile
	load     func(BookmarkProfile) ([]Bookmark, error)
	ttl      time.Duration

	mu    sync.Mutex
	cache map[string]bmCache
}

type bmCache struct {
	at   time.Time
	list []Bookmark
}

func NewBookmarks(cfg *jsonstore.File[BookmarkConfig], discover func() []BookmarkProfile, load func(BookmarkProfile) ([]Bookmark, error)) *BookmarksProvider {
	if discover == nil {
		discover = func() []BookmarkProfile { return DiscoverBookmarkProfiles(runtime.GOOS, home()) }
	}
	if load == nil {
		load = LoadProfile
	}
	p := &BookmarksProvider{cfg: cfg, discover: discover, load: load, ttl: time.Minute, cache: map[string]bmCache{},
		Live: &Live{ProviderInfo: core.ProviderInfo{ID: "bookmarks", Name: "Bookmarks", Mode: core.ModePrefixOnly, Weight: 1, Triggers: []string{"bm ", "bm"}}}}
	p.Compute = p.compute
	p.Custom = func(a core.Action, _ core.ResultItem, _ *core.Context) error {
		pl, _ := a.Payload.(idPayload)
		if a.ID != "enable" || pl.ID == "" {
			return errors.New("unsupported action")
		}
		return p.cfg.Update(func(d BookmarkConfig) BookmarkConfig {
			if !slices.Contains(d.Enabled, pl.ID) {
				d.Enabled = append(d.Enabled, pl.ID)
			}
			return d
		})
	}
	return p
}

func (p *BookmarksProvider) bookmarks(pr BookmarkProfile) []Bookmark {
	p.mu.Lock()
	hit, ok := p.cache[pr.ID]
	p.mu.Unlock()
	if ok && time.Since(hit.at) < p.ttl {
		return hit.list
	}
	list, _ := p.load(pr)
	list = slices.DeleteFunc(list, func(b Bookmark) bool { return !httpRe.MatchString(b.URL) })
	p.mu.Lock()
	p.cache[pr.ID] = bmCache{time.Now(), list}
	p.mu.Unlock()
	return list
}

func (p *BookmarksProvider) compute(_ context.Context, q core.ParsedQuery, _ *core.Context) ([]core.ResultItem, error) {
	profiles := p.discover()
	enabled := p.cfg.Data().Enabled
	var on []BookmarkProfile
	var setup []core.ResultItem
	for _, pr := range profiles {
		if slices.Contains(enabled, pr.ID) {
			on = append(on, pr)
		}
	}
	for _, pr := range profiles {
		if slices.Contains(enabled, pr.ID) {
			continue
		}
		score := 800.0
		if len(on) > 0 {
			score = 50
		}
		setup = append(setup, Item(p.ID, core.ResultItem{ID: "enable:" + pr.ID, Title: "Enable bookmarks from " + pr.Label,
			Subtitle: "Reads this browser profile’s bookmarks locally. No history.", Kind: "bookmarks", Score: score,
			Primary: core.Action{ID: "enable", Title: "Enable", Kind: core.KindCustom, Payload: idPayload{pr.ID}}}))
	}
	if len(on) == 0 {
		return setup, nil
	}
	var all []Bookmark
	for _, pr := range on {
		all = append(all, p.bookmarks(pr)...)
	}
	var hits []Bookmark
	if q.Text != "" {
		var idx matcher.Index[Bookmark]
		for _, b := range all {
			idx.Add(b.Title+" "+b.URL, b)
		}
		for _, r := range idx.Search(q.Text, 30) {
			hits = append(hits, r.Item)
		}
	} else {
		hits = all[:min(30, len(all))]
	}
	out := make([]core.ResultItem, 0, len(hits)+len(setup))
	for i, b := range hits {
		t := b.Title
		if t == "" {
			t = b.URL
		}
		out = append(out, Item(p.ID, core.ResultItem{ID: b.URL, Title: t, Subtitle: b.URL, Kind: "bookmark", Score: float64(500 - i),
			Primary: core.Action{ID: "open", Title: "Open in browser", Kind: core.KindURL, Payload: URLPayload{b.URL}},
			Actions: []core.Action{CopyAction(b.URL, "Copy URL")}}))
	}
	return append(out, setup...), nil
}
