// Benchmark: query latency over 50k synthetic items (budget p95 < 16 ms), plus the lean matcher
// over 50k/300k plain strings. Mirrors the TypeScript benchmarks it replaced (see docs/go-port).
package main

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"beacon/internal/core"
	"beacon/internal/matcher"
)

var words = strings.Fields("alpha beta gamma delta report invoice photo backup notes project design budget travel video music chrome firefox terminal editor settings archive")

type lcg struct{ seed uint64 }

func (r *lcg) next() float64 {
	r.seed = (r.seed*1664525 + 1013904223) & 0xffffffff
	return float64(r.seed) / (1 << 32)
}
func (r *lcg) pick() string { return words[int(r.next()*float64(len(words)))] }

func ms(d time.Duration) string { return fmt.Sprintf("%.2fms", float64(d.Microseconds())/1000) }

func heap() uint64 {
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

func main() {
	r := &lcg{seed: 42}
	exts := []string{"pdf", "txt", "png", "md"}
	before := heap()
	entries := make([]core.NameEntry, 50_000)
	for i := range entries {
		title := fmt.Sprintf("%s-%s %s%d.%s", r.pick(), r.pick(), r.pick(), i%97, exts[i%4])
		entries[i] = core.NameEntry{ID: strconv.Itoa(i), Title: title, Kind: "file",
			Primary: core.Action{ID: "open", Title: "Open", Kind: core.KindOpen, Payload: strconv.Itoa(i)}}
	}
	p := core.NewNameIndexProvider("files", "Files", nil, 0)
	p.Set(entries)
	entries = nil
	indexBytes := heap() - before
	engine := core.NewEngine(core.EngineOptions{Timeout: time.Second})
	engine.Register(p)

	queries := []string{"r", "re", "rep", "repo", "inv", "chr", "bkp", "alpha beta", "ph pdf", "zzzz", "dsgn bdg", "term 12"}
	var times []time.Duration
	for round := 0; round < 6; round++ {
		for _, q := range queries {
			t := time.Now()
			engine.Search(context.Background(), q, func(core.Batch) {})
			if round > 0 { // round 0 = warm-up
				times = append(times, time.Since(t))
			}
		}
	}
	sort.Slice(times, func(a, b int) bool { return times[a] < times[b] })
	at := func(p float64) time.Duration { return times[min(len(times)-1, int(float64(len(times))*p))] }
	fmt.Printf("items=50000 samples=%d p50=%s p95=%s p99=%s max=%s index-heap=%.1fMB\n",
		len(times), ms(at(0.5)), ms(at(0.95)), ms(at(0.99)), ms(times[len(times)-1]), float64(indexBytes)/1e6)
	budget := 16.0
	if v, err := strconv.ParseFloat(os.Getenv("BEACON_QUERY_BUDGET_MS"), 64); err == nil {
		budget = v
	}
	if p95 := float64(at(0.95).Microseconds()) / 1000; p95 > budget {
		fmt.Printf("WARN: p95 %.2fms exceeds budget %.0fms\n", p95, budget)
		if os.Getenv("BEACON_ENFORCE_BUDGET") != "" {
			os.Exit(1)
		}
	}

	lr := &lcg{seed: 7}
	for _, n := range []int{50_000, 300_000} {
		names := make([]string, n)
		for i := range names {
			names[i] = fmt.Sprintf("%s-%s %s%d.pdf", lr.pick(), lr.pick(), lr.pick(), i%97)
		}
		var ts []time.Duration
		for _, q := range []string{"rep", "inv", "chr", "bkp", "alpha beta", "ph pdf", "zzzz", "dsgn bdg", "term 12", "repo"} {
			matcher.SearchLean(names, q, 40, 0)
			t := time.Now()
			matcher.SearchLean(names, q, 40, 0)
			ts = append(ts, time.Since(t))
		}
		sort.Slice(ts, func(a, b int) bool { return ts[a] < ts[b] })
		fmt.Printf("lean n=%d p50=%.1fms max=%.1fms\n", n, float64(ts[5].Microseconds())/1000, float64(ts[9].Microseconds())/1000)
	}
}
