// Benchmark for the phase-3 code: script runner, ANSI sanitizer, extension sandbox. Mirrors
// the TypeScript benchmark it replaced (see docs/go-port/phase-3.md). Run: go run ./cmd/bench-runtime
package main

import (
	"fmt"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"time"

	"beacon/internal/extensions"
	"beacon/internal/scripts"
)

func median(ds []time.Duration) time.Duration {
	sort.Slice(ds, func(a, b int) bool { return ds[a] < ds[b] })
	return ds[len(ds)/2]
}

func ms(d time.Duration) string { return fmt.Sprintf("%.2fms", float64(d.Microseconds())/1000) }

func heap() uint64 {
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

func main() {
	echo, _ := exec.LookPath("echo")
	env := scripts.BuildEnv(nil, nil, nil, runtime.GOOS, nil)
	var ds []time.Duration
	for i := 0; i < 40; i++ {
		t := time.Now()
		scripts.RunProcess(scripts.RunOptions{File: echo, Args: []string{"hello"}, Env: env, Timeout: 5 * time.Second, MaxOutput: 1 << 20, OnOutput: func(string, string) {}}).Wait()
		if i >= 5 {
			ds = append(ds, time.Since(t))
		}
	}
	fmt.Printf("script run (echo): median %s\n", ms(median(ds)))

	line := "\x1b[32mok\x1b[0m line with \x1b]0;title\x07 some text and \x1b[2K cursor codes\n"
	big := strings.Repeat(line, 1<<20/len(line))
	t := time.Now()
	for i := 0; i < 10; i++ {
		var s scripts.AnsiSanitizer
		for j := 0; j < len(big); j += 4096 {
			s.Push(big[j:min(j+4096, len(big))])
		}
		s.Flush()
	}
	fmt.Printf("ansi sanitize: %.1f MB/s\n", 10*float64(len(big))/1e6/time.Since(t).Seconds())

	code := `module.exports = { query: async (q, ctx) => { const out = []; for (let i = 0; i < 20; i++) out.push({ id: String(i), title: q.text + ' ' + i, primary: { id: 'c', title: 'Copy', kind: 'copy', payload: { text: 'x' } } }); return out } }`
	onCall := func(string, string) string { return `{"ok":true,"value":null}` }
	ds = nil
	before := heap()
	var keep []*extensions.Sandbox
	for i := 0; i < 10; i++ {
		t := time.Now()
		s, err := extensions.NewSandbox(extensions.SandboxOptions{Code: code, OnCall: onCall})
		if err != nil {
			panic(err)
		}
		s.Invoke("query", []any{map[string]any{"text": "warm"}})
		ds = append(ds, time.Since(t))
		keep = append(keep, s)
	}
	fmt.Printf("extension cold start (load + first query): median %s\n", ms(median(ds)))
	fmt.Printf("extension sandbox memory: %.2fMB each\n", float64(heap()-before)/1e6/10)
	s := keep[0]
	ds = nil
	for i := 0; i < 300; i++ {
		t := time.Now()
		s.Invoke("query", []any{map[string]any{"text": "q"}})
		ds = append(ds, time.Since(t))
	}
	fmt.Printf("extension query (20 items): median %s\n", ms(median(ds)))
	for _, k := range keep {
		k.Close()
	}
}
