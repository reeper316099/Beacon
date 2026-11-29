package providers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"beacon/internal/core"
	"beacon/internal/jsonstore"
	"beacon/internal/matcher"
)

type ClipEntry struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"` // text | image
	Text      string `json:"text,omitempty"`
	ImageHash string `json:"imageHash,omitempty"` // file lives in clipboard/images/<hash>.png, written by the app
	Bytes     int    `json:"bytes"`
	TS        int64  `json:"ts"`
	Pinned    bool   `json:"pinned,omitempty"`
}

type ClipboardOptions struct {
	Path         string
	Now          func() time.Time
	Retention    time.Duration // 0 = 7 days
	MaxItems     int           // 0 = 500
	MaxTextBytes int           // 0 = 1,000,000
	Ignore       []*regexp.Regexp
}

func shortSha(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])[:16]
}

// ClipboardStore is the clipboard history: dedupe, retention, pinning, exclusion rules. Local only.
type ClipboardStore struct {
	mu      sync.Mutex
	o       ClipboardOptions
	entries []ClipEntry
	paused  bool
	timer   *time.Timer
}

func NewClipboardStore(o ClipboardOptions) *ClipboardStore {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Retention <= 0 {
		o.Retention = 7 * 24 * time.Hour
	}
	if o.MaxItems <= 0 {
		o.MaxItems = 500
	}
	if o.MaxTextBytes <= 0 {
		o.MaxTextBytes = 1_000_000
	}
	return &ClipboardStore{o: o}
}

func (s *ClipboardStore) SetPaused(p bool) { s.mu.Lock(); s.paused = p; s.mu.Unlock() }
func (s *ClipboardStore) Paused() bool     { s.mu.Lock(); defer s.mu.Unlock(); return s.paused }

// Configure changes retention, size and exclusion rules (zero values keep the current setting).
func (s *ClipboardStore) Configure(retention time.Duration, maxItems int, ignore []*regexp.Regexp) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if retention > 0 {
		s.o.Retention = retention
	}
	if maxItems > 0 {
		s.o.MaxItems = maxItems
	}
	if ignore != nil {
		s.o.Ignore = ignore
	}
	s.pruneLocked()
}

// Load reads the JSON-lines history file, skipping corrupt lines.
func (s *ClipboardStore) Load() {
	data, err := os.ReadFile(s.o.Path)
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries = nil
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var e ClipEntry
		if json.Unmarshal([]byte(line), &e) == nil && e.ID != "" && e.TS != 0 {
			s.entries = append(s.entries, e)
		}
	}
	s.pruneLocked()
}

// AddText stores text; nil when ignored (paused, concealed, empty, too large, excluded).
func (s *ClipboardStore) AddText(text string, concealed bool) *ClipEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.paused || concealed || strings.TrimSpace(text) == "" || len(text) > s.o.MaxTextBytes {
		return nil
	}
	for _, re := range s.o.Ignore {
		if re.MatchString(text) {
			return nil
		}
	}
	return s.upsertLocked(ClipEntry{ID: "t" + shortSha(text), Kind: "text", Text: text, Bytes: len(text)})
}

func (s *ClipboardStore) AddImage(hash string, bytes int, concealed bool) *ClipEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.paused || concealed {
		return nil
	}
	return s.upsertLocked(ClipEntry{ID: "i" + hash, Kind: "image", ImageHash: hash, Bytes: bytes})
}

func (s *ClipboardStore) upsertLocked(e ClipEntry) *ClipEntry {
	if i := slices.IndexFunc(s.entries, func(x ClipEntry) bool { return x.ID == e.ID }); i >= 0 {
		e.Pinned = s.entries[i].Pinned
		s.entries = slices.Delete(s.entries, i, i+1)
	}
	e.TS = s.o.Now().UnixMilli()
	s.entries = append([]ClipEntry{e}, s.entries...)
	s.pruneLocked()
	s.scheduleLocked()
	return &e
}

// Prune drops expired and excess items; pinned items are kept.
func (s *ClipboardStore) Prune() { s.mu.Lock(); s.pruneLocked(); s.mu.Unlock() }

func (s *ClipboardStore) pruneLocked() {
	cutoff := s.o.Now().Add(-s.o.Retention).UnixMilli()
	unpinned := 0
	s.entries = slices.DeleteFunc(s.entries, func(e ClipEntry) bool {
		if e.Pinned {
			return false
		}
		if e.TS < cutoff {
			return true
		}
		unpinned++
		return unpinned > s.o.MaxItems
	})
}

// List returns pinned entries first, then newest first.
func (s *ClipboardStore) List() []ClipEntry {
	s.mu.Lock()
	out := slices.Clone(s.entries)
	s.mu.Unlock()
	slices.SortStableFunc(out, func(a, b ClipEntry) int {
		if a.Pinned != b.Pinned {
			if a.Pinned {
				return -1
			}
			return 1
		}
		return int(b.TS - a.TS)
	})
	return out
}

func (s *ClipboardStore) Get(id string) (ClipEntry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.entries, func(e ClipEntry) bool { return e.ID == id })
	if i < 0 {
		return ClipEntry{}, false
	}
	return s.entries[i], true
}

func (s *ClipboardStore) TogglePin(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.entries, func(e ClipEntry) bool { return e.ID == id })
	if i < 0 {
		return false
	}
	s.entries[i].Pinned = !s.entries[i].Pinned
	s.scheduleLocked()
	return true
}

func (s *ClipboardStore) Remove(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries = slices.DeleteFunc(s.entries, func(e ClipEntry) bool { return e.ID == id })
	s.scheduleLocked()
}

// Wipe clears everything and returns the image hashes whose files the app should delete.
func (s *ClipboardStore) Wipe() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var imgs []string
	for _, e := range s.entries {
		if e.ImageHash != "" {
			imgs = append(imgs, e.ImageHash)
		}
	}
	s.entries = nil
	s.scheduleLocked()
	return imgs
}

func (s *ClipboardStore) scheduleLocked() {
	if s.timer == nil {
		s.timer = time.AfterFunc(time.Second, func() { s.Flush() })
	}
}

// Flush writes the history now.
func (s *ClipboardStore) Flush() error {
	s.mu.Lock()
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	var b strings.Builder
	for _, e := range s.entries {
		j, _ := json.Marshal(e)
		b.Write(j)
		b.WriteByte('\n')
	}
	s.mu.Unlock()
	return jsonstore.AtomicWrite(s.o.Path, []byte(b.String()))
}

var spaceRunRe = regexp.MustCompile(`\s+`)

func previewLine(s string, n int) string {
	return cut(strings.TrimSpace(spaceRunRe.ReplaceAllString(s, " ")), n)
}

type hashPayload struct {
	Hash string `json:"hash"`
}

type ClipboardProvider struct {
	*Live
	Store  *ClipboardStore
	onWipe func([]string)
}

func NewClipboard(store *ClipboardStore, onWipe func(imageHashes []string)) *ClipboardProvider {
	if onWipe == nil {
		onWipe = func([]string) {}
	}
	p := &ClipboardProvider{Store: store, onWipe: onWipe,
		Live: &Live{ProviderInfo: core.ProviderInfo{ID: "clipboard", Name: "Clipboard history", Mode: core.ModePrefixOnly, Weight: 1, Triggers: []string{"cb ", "cb"}}}}
	p.Compute = p.compute
	p.Custom = p.custom
	return p
}

func (p *ClipboardProvider) Forget(itemID string) error { p.Store.Remove(itemID); return nil }

func (p *ClipboardProvider) compute(_ context.Context, q core.ParsedQuery, pc *core.Context) ([]core.ResultItem, error) {
	// Clipboard results are sensitive: they only appear behind the explicit "cb" trigger.
	if q.Text == "wipe" {
		return []core.ResultItem{Item(p.ID, core.ResultItem{ID: "wipe", Title: "Wipe all clipboard history",
			Subtitle: "Pinned items too. Cannot be undone.", Kind: "clipboard", Score: 900, Sensitive: true,
			Primary: core.Action{ID: "wipe", Title: "Wipe history", Kind: core.KindCustom, Confirm: true}})}, nil
	}
	all := p.Store.List()
	var hits []ClipEntry
	if q.Text != "" {
		var idx matcher.Index[ClipEntry]
		for _, e := range all {
			if e.Kind == "text" {
				idx.Add(e.Text, e)
			}
		}
		for _, r := range idx.Search(q.Text, 40) {
			hits = append(hits, r.Item)
		}
	} else {
		hits = all[:min(40, len(all))]
	}
	out := make([]core.ResultItem, len(hits))
	for i, e := range hits {
		pinTitle := "Pin"
		if e.Pinned {
			pinTitle = "Unpin"
		}
		ago := int(math.Max(0, math.Round(float64(pc.Now().UnixMilli()-e.TS)/60000)))
		var when string
		switch {
		case ago < 1:
			when = "just now"
		case ago < 60:
			when = fmt.Sprintf("%dm ago", ago)
		case ago < 1440:
			when = fmt.Sprintf("%dh ago", int(math.Round(float64(ago)/60)))
		default:
			when = fmt.Sprintf("%dd ago", int(math.Round(float64(ago)/1440)))
		}
		if e.Pinned {
			when = "📌 " + when
		}
		title := previewLine(e.Text, 90)
		primary := CopyAction(e.Text, "")
		if e.Kind != "text" {
			title = fmt.Sprintf("Image (%d KB)", int(math.Round(float64(e.Bytes)/1024)))
			primary = core.Action{ID: "copy-image", Title: "Copy image", Kind: core.KindCustom, Payload: hashPayload{e.ImageHash}}
		}
		out[i] = Item(p.ID, core.ResultItem{ID: e.ID, Title: title, Subtitle: when, Kind: "clipboard", Score: float64(500 - i),
			Sensitive: true, Primary: primary, Actions: []core.Action{
				{ID: "pin", Title: pinTitle, Kind: core.KindCustom},
				{ID: "delete", Title: "Delete from history", Kind: core.KindCustom, Confirm: true},
			}})
	}
	return out, nil
}

func (p *ClipboardProvider) custom(a core.Action, it core.ResultItem, pc *core.Context) error {
	switch a.ID {
	case "wipe":
		p.onWipe(p.Store.Wipe())
	case "pin":
		p.Store.TogglePin(it.ID)
	case "delete":
		p.Store.Remove(it.ID)
	case "copy-image":
		if pc.Effects != nil {
			h, _ := a.Payload.(hashPayload)
			return pc.Effects.CopyImage(h.Hash)
		}
	}
	return nil
}
