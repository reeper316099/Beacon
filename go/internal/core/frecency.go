package core

import (
	"maps"
	"math"
	"sort"
	"strings"
	"sync"
	"time"
)

// FrecencyEntry is a decayed selection count as of TS (unix ms).
type FrecencyEntry struct {
	V  float64 `json:"v"`
	TS int64   `json:"ts"`
}

// FrecencyData maps item key -> query -> entry. Same JSON shape as the TypeScript version.
type FrecencyData map[string]map[string]FrecencyEntry

const day = 24 * time.Hour

// Frecency is per-(query, item) selection history with exponential decay. Each selection adds 1; the
// value halves every half-life. A lookup sums entries recorded under any query that starts with the
// typed query, so selecting "Firefox" after typing "fire" also helps when you've only typed "fi".
type Frecency struct {
	mu       sync.Mutex
	data     FrecencyData
	halfLife time.Duration
	now      func() time.Time
	maxQ     int
}

// NewFrecency: halfLife 0 = 7 days, now nil = time.Now, maxQ 0 = 16.
func NewFrecency(halfLife time.Duration, now func() time.Time, maxQ int, data FrecencyData) *Frecency {
	if halfLife <= 0 {
		halfLife = 7 * day
	}
	if now == nil {
		now = time.Now
	}
	if maxQ <= 0 {
		maxQ = 16
	}
	if data == nil {
		data = FrecencyData{}
	}
	return &Frecency{data: data, halfLife: halfLife, now: now, maxQ: maxQ}
}

func (f *Frecency) SetHalfLife(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if d > 0 {
		f.halfLife = d
	}
}

func (f *Frecency) decay(e FrecencyEntry, at int64) float64 {
	dt := math.Max(0, float64(at-e.TS))
	return e.V * math.Pow(2, -dt/float64(f.halfLife.Milliseconds()))
}

func (f *Frecency) Record(query, key string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	q := strings.ToLower(strings.TrimSpace(query))
	at := f.now().UnixMilli()
	item := f.data[key]
	if item == nil {
		item = map[string]FrecencyEntry{}
		f.data[key] = item
	}
	v := 1.0
	if e, ok := item[q]; ok {
		v += f.decay(e, at)
	}
	item[q] = FrecencyEntry{V: v, TS: at}
	if len(item) > f.maxQ {
		worst, worstV := "", math.Inf(1)
		for k, e := range item {
			if d := f.decay(e, at); d < worstV || (d == worstV && k < worst) {
				worst, worstV = k, d
			}
		}
		delete(item, worst)
	}
}

func (f *Frecency) scoreLocked(query, key string) float64 {
	item := f.data[key]
	if item == nil {
		return 0
	}
	q := strings.ToLower(strings.TrimSpace(query))
	at := f.now().UnixMilli()
	sum := 0.0
	for rq, e := range item {
		if strings.HasPrefix(rq, q) {
			sum += f.decay(e, at)
		}
	}
	return sum
}

// Score is the decayed score; 0 when never selected.
func (f *Frecency) Score(query, key string) float64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.scoreLocked(query, key)
}

// Boost is a multiplicative ranking boost, >= 1.
func (f *Frecency) Boost(query, key string) float64 { return 1 + math.Log1p(f.Score(query, key)) }

func (f *Frecency) Forget(key string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.data, key)
}

func (f *Frecency) Reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.data = FrecencyData{}
}

type KeyScore struct {
	Key   string  `json:"key"`
	Score float64 `json:"score"`
}

// Top returns the items with the highest frecency, for the empty-query state.
func (f *Frecency) Top(limit int) []KeyScore {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []KeyScore{}
	for k := range f.data {
		out = append(out, KeyScore{k, f.scoreLocked("", k)})
	}
	sort.Slice(out, func(a, b int) bool {
		if out[a].Score != out[b].Score {
			return out[a].Score > out[b].Score
		}
		return out[a].Key < out[b].Key
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// Serialize returns a deep copy of the data.
func (f *Frecency) Serialize() FrecencyData {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := FrecencyData{}
	for k, v := range f.data {
		out[k] = maps.Clone(v)
	}
	return out
}
