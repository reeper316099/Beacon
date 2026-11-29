//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestOnboarding(t *testing.T) {
	visible(t)
	b := start(t, launchOpts{})
	poll(t, "the onboarding window", func() bool {
		out, err := b.api("e2e/eval", "POST", map[string]string{"window": "onboarding", "js": `return !!document.querySelector('h1')`})
		return err == nil && out["value"] == true
	})
	steps := []string{`/Pick your shortcut/`, `/Where should Beacon look/`, `/Choose what Beacon can do/`, `/Connect your apps/`, `/Try it/`}
	for i, h := range steps {
		js := fmt.Sprintf(`await until(() => heading(%s)); return heading(/Welcome to Beacon/) ? 'ok' : 'no title'`, h)
		if i == 2 {
			js = `await until(() => heading(/Choose what Beacon can do/) && document.body.innerText.includes('Calculator')); return 'ok'`
		}
		if v := b.eval("onboarding", js); v != "ok" {
			t.Fatalf("step %d: %v", i, v)
		}
		if i < len(steps)-1 {
			b.eval("onboarding", `button('Next').click(); return 1`)
		}
	}
	// the tour notices the launcher being summoned (via the CLI-equivalent API)
	b.api("show", "POST", nil)
	b.eval("onboarding", `await until(() => /✓ .*to open Beacon/.test(document.body.innerText)); return 1`)
	b.eval("onboarding", `button('Finish').click(); return 1`)
	poll(t, "onboarded in settings.json", func() bool {
		raw, _ := os.ReadFile(filepath.Join(b.dataDir, "config", "settings.json"))
		var s struct {
			Onboarded bool `json:"onboarded"`
		}
		return json.Unmarshal(raw, &s) == nil && s.Onboarded
	})
}

func TestLauncherFlows(t *testing.T) {
	b := start(t, launchOpts{seed: true})

	// find an app and launch it (launches are recorded, not performed)
	if o := b.search("fire", "Firefox"); !strings.Contains(o[0], "Firefox") {
		t.Fatal(o)
	}
	b.eval("launcher", `key('Enter'); return 1`)
	poll(t, "the Firefox launch", func() bool {
		for _, a := range b.actions() {
			if a["kind"] == "launch" && a["file"] == "/usr/bin/firefox-e2e" {
				return true
			}
		}
		return false
	})

	// the file index is crawled, then searchable
	b.search("e2e-needle", "e2e-needle-file.txt")

	// calculator
	if o := b.search("23*1.08", "24.84"); !strings.Contains(o[0], "24.84") {
		t.Fatal(o)
	}
	if useClipboard() {
		b.eval("launcher", `key('Enter'); return 1`)
		poll(t, "24.84 on the clipboard", func() bool { return clipboardRead() == "24.84" })
	}

	// snippets: create, then expand
	b.search("snip new Sig :: Hello {date:YYYY}", "Create snippet")
	b.eval("launcher", `key('Enter'); await sleep(300); return 1`)
	b.search("snip sig", "Sig")
	if useClipboard() {
		b.eval("launcher", `key('Enter'); return 1`)
		poll(t, "the expanded snippet", func() bool { return regexp.MustCompile(`^Hello 20\d\d$`).MatchString(clipboardRead()) })

		// clipboard history: copy something outside Beacon, then find it behind the `cb ` trigger...
		time.Sleep(1500 * time.Millisecond) // let the watcher take its baseline
		clipboardWrite(t, "e2e-clipboard-marker-123")
		t.Cleanup(func() {
			if t.Failed() {
				q, err := b.api("query", "POST", map[string]string{"text": "cb "})
				t.Logf("clipboard now %q; `cb ` via the API: %v %v", clipboardRead(), q, err)
			}
		})
		b.search("cb e2e-clipboard", "e2e-clipboard-marker-123")
		// ...and never in the default (no-trigger) list
		if v := b.eval("launcher", `await type('e2e-clipboard-marker'); await sleep(500); return document.body.innerText.includes('e2e-clipboard-marker-123')`); v != false {
			t.Fatal("clipboard history leaked into the default list")
		}
	}

	// alias + pin
	b.search("alias ff firefox", "Alias")
	b.eval("launcher", `key('Enter'); await sleep(300); return 1`)
	// The alias row may land below a faster provider's rows (StableList never reorders above the
	// selection), so look for it anywhere in the list.
	if o := b.search("ff", "Alias"); !strings.Contains(strings.Join(o, "\n"), "FirefoxAlias") {
		t.Fatal(o)
	}
	if o := b.search("safa", "Safari"); !strings.Contains(o[0], "Safari") {
		t.Fatal(o)
	}
	b.eval("launcher", `key('p', { ctrlKey: true }); await until(() => [...document.querySelectorAll('[role=status]')].some((s) => s.textContent.includes('Pinned'))); return 1`)
	b.eval("launcher", `await type(''); await until(() => options().some((o) => o.includes('Safari'))); return 1`)
}

func TestPersistence(t *testing.T) {
	first := start(t, launchOpts{seed: true})
	if o := first.search("terminal", "Terminal"); !strings.Contains(o[0], "Terminal") {
		t.Fatal(o)
	}
	first.eval("launcher", `key('Enter'); return 1`)
	// Settings, the same page and API the Settings window uses (loaded in the hidden launcher here).
	first.eval("launcher", `setTimeout(() => { location.hash = '#settings'; location.reload() }, 50); return 1`)
	time.Sleep(1500 * time.Millisecond)
	first.eval("launcher", `await until(() => heading(/Settings/));
		const theme = [...document.querySelectorAll('label')].find((l) => l.textContent.trim().startsWith('Theme')).querySelector('select');
		Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, 'value').set.call(theme, 'light');
		theme.dispatchEvent(new Event('change', { bubbles: true }));
		await sleep(300);
		const hc = [...document.querySelectorAll('label')].find((l) => l.textContent.includes('High contrast')).querySelector('input');
		hc.click();
		await until(() => hc.checked);
		return 1`)
	poll(t, "theme saved", func() bool {
		raw, _ := os.ReadFile(filepath.Join(first.dataDir, "config", "settings.json"))
		var s struct {
			Theme string `json:"theme"`
		}
		return json.Unmarshal(raw, &s) == nil && s.Theme == "light"
	})
	time.Sleep(3800 * time.Millisecond) // frecency is flushed every 3 s
	first.stop()

	second := start(t, launchOpts{dataDir: first.dataDir, cacheDir: first.cacheDir})
	if v := second.eval("launcher", `const s = await window.beacon.getSettings(); return [s.theme, s.highContrast]`); fmt.Sprint(v) != "[light true]" {
		t.Fatal(v)
	}
	// recents come from the persisted frecency
	second.eval("launcher", `await type(''); await until(() => options().some((o) => o.includes('Terminal'))); return 1`)
}

func TestAccessibility(t *testing.T) {
	axe, err := os.ReadFile(filepath.Join("..", "node_modules", "axe-core", "axe.min.js"))
	if err != nil {
		t.Skip("axe-core not installed (npm ci)")
	}
	b := start(t, launchOpts{seed: true})
	check := func(where string) {
		b.search("fire", "Firefox")
		v := b.eval("launcher", string(axe)+`
			const r = await axe.run(document, { resultTypes: ['violations'] });
			return r.violations.filter((v) => v.impact === 'serious' || v.impact === 'critical').map((v) => v.id + ': ' + (v.nodes[0]?.html ?? '').slice(0, 80))`)
		if l, _ := v.([]any); len(l) > 0 {
			t.Errorf("%s: serious accessibility violations: %v", where, l)
		}
	}
	check("launcher")
	b.eval("launcher", `setTimeout(() => { location.hash = '#settings'; location.reload() }, 50); return 1`)
	time.Sleep(1500 * time.Millisecond)
	v := b.eval("launcher", string(axe)+`
		await until(() => heading(/Settings/));
		const r = await axe.run(document, { resultTypes: ['violations'] });
		return r.violations.filter((v) => v.impact === 'serious' || v.impact === 'critical').map((v) => v.id)`)
	if l, _ := v.([]any); len(l) > 0 {
		t.Errorf("settings: serious accessibility violations: %v", l)
	}
}

func TestShowPerformance(t *testing.T) {
	visible(t)
	b := start(t, launchOpts{seed: true})
	for i := 0; i < 15; i++ {
		b.api("show", "POST", nil)
		time.Sleep(250 * time.Millisecond)
		b.api("hide", "POST", nil)
		time.Sleep(120 * time.Millisecond)
	}
	st, err := b.api("status", "GET", nil)
	must(t, err)
	perf := st["perf"].(map[string]any)
	shown := perf["hotkeyToVisibleMs"].(map[string]any)
	n, _ := shown["n"].(float64)
	p50, _ := shown["p50"].(float64)
	t.Logf("hotkey→visible p50=%.0fms (n=%.0f) coldStart=%vms rss≈%vMB", p50, n, perf["coldStartMs"], perf["rssMB"])
	if n <= 5 {
		t.Fatalf("only %v show samples", n)
	}
	budget := 400.0 // generous by default; set BEACON_BUDGET_SHOW_MS=60 to check the real budget
	if v, err := strconv.ParseFloat(os.Getenv("BEACON_BUDGET_SHOW_MS"), 64); err == nil {
		budget = v
	}
	if p50 >= budget {
		t.Fatalf("p50 %.0fms over the %.0fms budget", p50, budget)
	}
}

func TestAPI(t *testing.T) {
	b := start(t, launchOpts{seed: true})
	if os.Getenv("BEACON_E2E_VISIBLE") != "" {
		if out, _ := b.api("toggle", "POST", nil); out["ok"] != true {
			t.Fatal(out)
		}
	}
	q, err := b.api("query", "POST", map[string]string{"text": "term"})
	must(t, err)
	found := false
	for _, i := range q["items"].([]any) {
		found = found || i.(map[string]any)["title"] == "Terminal"
	}
	if !found {
		t.Fatal(q)
	}
	res, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/v1/status", b.port))
	must(t, err)
	res.Body.Close()
	if res.StatusCode != 401 {
		t.Fatal("no token:", res.StatusCode)
	}
	req, _ := http.NewRequest("GET", fmt.Sprintf("http://127.0.0.1:%d/v1/status", b.port), nil)
	req.Header.Set("Authorization", "Bearer "+b.token)
	req.Header.Set("Origin", "http://evil.example")
	res, err = http.DefaultClient.Do(req)
	must(t, err)
	res.Body.Close()
	if res.StatusCode != 403 {
		t.Fatal("origin:", res.StatusCode)
	}
}
