// Benchmark for the phase-2 code: app discovery, file crawl + index, calculator. Mirrors
// the TypeScript benchmark it replaced (see docs/go-port/phase-2.md). Usage: go run ./cmd/bench-providers <tree-dir>
package main

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"sort"
	"time"

	"beacon/internal/apps"
	"beacon/internal/providers"
)

func median(ds []time.Duration) time.Duration {
	sort.Slice(ds, func(a, b int) bool { return ds[a] < ds[b] })
	return ds[len(ds)/2]
}

func ms(d time.Duration) string { return fmt.Sprintf("%.1fms", float64(d.Microseconds())/1000) }

func heap() uint64 {
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

func main() {
	var ds []time.Duration
	n := 0
	for i := 0; i < 5; i++ {
		t := time.Now()
		n = len(apps.Discover(runtime.GOOS, apps.Options{}))
		ds = append(ds, time.Since(t))
	}
	fmt.Printf("apps: %d found, discovery median %s\n", n, ms(median(ds)))

	if len(os.Args) > 1 {
		root := os.Args[1]
		ds = nil
		var entries []providers.FileEntry
		before := heap()
		for i := 0; i < 5; i++ {
			entries = nil
			t := time.Now()
			entries = providers.Crawl(context.Background(), providers.CrawlOptions{Roots: []string{root}, Ignore: providers.MakeIgnore(nil, nil), MaxFiles: 1_000_000})
			ds = append(ds, time.Since(t))
		}
		fmt.Printf("crawl: %d entries, median %s\n", len(entries), ms(median(ds)))
		idx := &providers.FileIndex{}
		idx.Set(entries)
		entries = nil
		fmt.Printf("file index heap: %.1fMB\n", float64(heap()-before)/1e6)
		ds = nil
		for _, q := range []string{"rep", "inv", "chr", "alpha beta", "ph pdf", "zzzz", "dsgn bdg", "term 12", "notes md", "backup"} {
			idx.Search(q, 100, 0)
			t := time.Now()
			idx.Search(q, 100, 0)
			ds = append(ds, time.Since(t))
		}
		fmt.Printf("file search: median %s, max %s\n", ms(median(ds)), ms(ds[len(ds)-1]))
		runtime.KeepAlive(idx)
	}

	exprs := []string{"23*1.08", "sqrt(144)+2^10", "15% of 80", "5 km to mile", "100 fahrenheit to celsius", "(1+2)*3/7", "255 to hex", "chrome"}
	now := time.Now()
	for _, e := range exprs {
		providers.Calculate(e, now)
	}
	t := time.Now()
	const rounds = 2000
	for i := 0; i < rounds; i++ {
		for _, e := range exprs {
			providers.Calculate(e, now)
		}
	}
	fmt.Printf("calc: %.2fµs per expression\n", float64(time.Since(t).Nanoseconds())/1000/float64(rounds*len(exprs)))
}
