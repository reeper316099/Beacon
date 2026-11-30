//go:build e2e

// Package e2e drives a built beacon binary end to end: real windows, the real UI and the real
// engine. Run: BEACON_E2E_BIN=/path/to/beacon go test -tags e2e ./e2e
//
// Scenarios that must show a window (onboarding tour, hotkey → visible) or use the system clipboard
// run only with BEACON_E2E_VISIBLE=1 / BEACON_E2E_CLIPBOARD=1 (CI sets both), so a local run never
// pops windows over your work or overwrites your clipboard.
package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

type appEntry struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Keywords []string `json:"keywords"`
	Launch   launch   `json:"launch"`
	Source   string   `json:"source"`
	Actions  []action `json:"actions"`
}
type launch struct {
	File string   `json:"file"`
	Args []string `json:"args"`
}
type action struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Launch launch `json:"launch"`
}

var fixtureApps = []appEntry{
	{ID: "fx-firefox", Name: "Firefox", Keywords: []string{}, Launch: launch{"/usr/bin/firefox-e2e", []string{"--e2e"}}, Source: "fixture",
		Actions: []action{{"private", "New Private Window", launch{"/usr/bin/firefox-e2e", []string{"--private"}}}}},
	{ID: "fx-safari", Name: "Safari", Keywords: []string{}, Launch: launch{"/usr/bin/safari-e2e", []string{}}, Source: "fixture", Actions: []action{}},
	{ID: "fx-terminal", Name: "Terminal", Keywords: []string{"shell", "console"}, Launch: launch{"/usr/bin/terminal-e2e", []string{}}, Source: "fixture", Actions: []action{}},
}

type beacon struct {
	t        *testing.T
	cmd      *exec.Cmd
	dataDir  string
	cacheDir string
	port     int
	token    string
}

type launchOpts struct {
	dataDir, cacheDir string
	seed              bool // skip onboarding and keep the launcher open when it loses focus
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func bin(t *testing.T) string {
	b := os.Getenv("BEACON_E2E_BIN")
	if b == "" {
		t.Skip("set BEACON_E2E_BIN to a built beacon binary")
	}
	return b
}

func visible(t *testing.T) {
	if os.Getenv("BEACON_E2E_VISIBLE") == "" {
		t.Skip("shows windows: set BEACON_E2E_VISIBLE=1 (CI does)")
	}
}

func useClipboard() bool { return os.Getenv("BEACON_E2E_CLIPBOARD") != "" }

// start launches Beacon against fresh (or supplied) data/cache folders and waits until the app index
// is built, so a platform where it never completes fails here with the status payload.
func start(t *testing.T, o launchOpts) *beacon {
	t.Helper()
	exe := bin(t)
	if o.dataDir == "" {
		base := t.TempDir()
		o.dataDir, o.cacheDir = filepath.Join(base, "data"), filepath.Join(base, "cache")
	}
	cfg := filepath.Join(o.dataDir, "config")
	must(t, os.MkdirAll(cfg, 0o755))
	fixture := filepath.Join(o.dataDir, "apps-fixture.json")
	b, _ := json.Marshal(fixtureApps)
	must(t, os.WriteFile(fixture, b, 0o644))
	if o.seed {
		must(t, os.WriteFile(filepath.Join(cfg, "settings.json"),
			[]byte(`{"onboarded":true,"hideOnBlur":false,"hotkey":"Ctrl+Alt+Shift+F12","theme":"dark","accent":"#7c8cff","display":"primary"}`), 0o644))
	}
	// Keep the file index out of the way: a tiny folder instead of the home directory.
	roots := filepath.Join(o.dataDir, "roots")
	must(t, os.MkdirAll(roots, 0o755))
	must(t, os.WriteFile(filepath.Join(roots, "e2e-needle-file.txt"), []byte("hello"), 0o644))
	rj, _ := json.Marshal(map[string]any{"roots": []string{roots}})
	must(t, os.WriteFile(filepath.Join(cfg, "files.json"), rj, 0o644))
	os.Remove(filepath.Join(o.dataDir, "runtime", "api.json"))

	cmd := exec.Command(exe)
	cmd.Env = append(os.Environ(), "BEACON_DATA_DIR="+o.dataDir, "BEACON_CACHE_DIR="+o.cacheDir, "BEACON_E2E=1",
		"BEACON_E2E_LOG="+filepath.Join(o.dataDir, "runtime", "e2e-actions.jsonl"), "BEACON_APPS_FIXTURE="+fixture)
	var logs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &logs, &logs
	must(t, cmd.Start())
	bc := &beacon{t: t, cmd: cmd, dataDir: o.dataDir, cacheDir: o.cacheDir}
	t.Cleanup(func() {
		bc.stop()
		if t.Failed() {
			t.Logf("app output:\n%s", logs.String())
		}
	})
	for i := 0; i < 300; i++ {
		if raw, err := os.ReadFile(filepath.Join(o.dataDir, "runtime", "api.json")); err == nil {
			var info struct {
				Port  int    `json:"port"`
				Token string `json:"token"`
			}
			if json.Unmarshal(raw, &info) == nil && info.Port != 0 {
				bc.port, bc.token = info.Port, info.Token
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if bc.port == 0 {
		t.Fatalf("api.json never appeared\n%s", logs.String())
	}
	var st map[string]any
	for i := 0; i < 300; i++ {
		st, _ = bc.api("status", "GET", nil)
		if perf, _ := st["perf"].(map[string]any); perf != nil && perf["worker"] != nil {
			bc.waitUI()
			return bc
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("apps index did not complete within 30 s; status: %v", st)
	return nil
}

func (b *beacon) stop() {
	if b.cmd.ProcessState != nil {
		return
	}
	b.cmd.Process.Kill()
	b.cmd.Wait()
}

func (b *beacon) api(path, method string, body any) (map[string]any, error) {
	var rd io.Reader
	if body != nil {
		j, _ := json.Marshal(body)
		rd = bytes.NewReader(j)
	}
	req, _ := http.NewRequest(method, fmt.Sprintf("http://127.0.0.1:%d/v1/%s", b.port, path), rd)
	req.Header.Set("Authorization", "Bearer "+b.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var out map[string]any
	return out, json.NewDecoder(res.Body).Decode(&out)
}

// helpers available to every snippet run in a window.
const prelude = `
const $ = (s) => document.querySelector(s);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const input = () => $('[role=combobox]');
const type = async (q) => {
  const i = input();
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(i, q);
  i.dispatchEvent(new Event('input', { bubbles: true }));
  await sleep(50);
};
const key = (k, o = {}) => input().dispatchEvent(new KeyboardEvent('keydown', { key: k, bubbles: true, ...o }));
const options = () => [...document.querySelectorAll('[role=option]')].map((e) => e.textContent);
const until = async (f, ms = 8000) => {
  const t = Date.now();
  for (;;) {
    const v = await f();
    if (v) return v;
    if (Date.now() - t > ms) throw new Error('timed out waiting: ' + String(f).slice(0, 120));
    await sleep(100);
  }
};
const button = (text) => [...document.querySelectorAll('button')].find((b) => b.textContent.trim() === text);
const heading = (re) => [...document.querySelectorAll('h1, h2')].find((h) => re.test(h.textContent));
`

// eval runs an async function body in a window (launcher | settings | onboarding) and returns its value.
func (b *beacon) eval(window, js string) any {
	b.t.Helper()
	out, err := b.api("e2e/eval", "POST", map[string]string{"window": window, "js": prelude + js})
	if err != nil {
		b.t.Fatal(err)
	}
	if e, ok := out["error"].(string); ok && e != "" {
		b.t.Fatalf("%s: %s\nin: %s", window, e, js)
	}
	return out["value"]
}

// waitUI waits until the launcher's UI is up and connected to the engine.
func (b *beacon) waitUI() {
	for i := 0; i < 100; i++ {
		out, err := b.api("e2e/eval", "POST", map[string]string{"window": "launcher", "js": `return !!document.querySelector('[role=combobox]')`})
		if err == nil && out["value"] == true {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	b.t.Fatal("the launcher UI never loaded")
}

// openSettingsInLauncher reloads the launcher window as the Settings page (the same page and API the
// Settings window uses) and waits until it is up; a slow machine can take seconds to reload.
func (b *beacon) openSettingsInLauncher() {
	b.t.Helper()
	b.eval("launcher", `setTimeout(() => { location.hash = '#settings'; location.reload() }, 50); return 1`)
	time.Sleep(300 * time.Millisecond)
	// A call sent while the page is reloading is lost and times out after 10 s, so allow a few.
	for deadline := time.Now().Add(40 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		out, err := b.api("e2e/eval", "POST", map[string]string{"window": "launcher",
			"js": `return [...document.querySelectorAll('h1,h2')].some((h) => /Settings/.test(h.textContent))`})
		if err == nil && out["value"] == true {
			return
		}
	}
	b.t.Fatal("the Settings page never loaded")
}

// search types q in the launcher and waits until an option contains want; it returns the options.
func (b *beacon) search(q, want string) []string {
	b.t.Helper()
	v := b.eval("launcher", fmt.Sprintf(`await type(''); await type(%q); await until(() => options().some((o) => o.includes(%q))); return options()`, q, want))
	var out []string
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

func (b *beacon) actions() []map[string]any {
	raw, _ := os.ReadFile(filepath.Join(b.dataDir, "runtime", "e2e-actions.jsonl"))
	var out []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(l), &m) == nil {
			out = append(out, m)
		}
	}
	return out
}

func poll(t *testing.T, what string, f func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if f() {
			return
		}
	}
	t.Fatal("timed out waiting for " + what)
}

// ---- the system clipboard (CI only; see the package comment) ----

func clipboardRead() string {
	var out []byte
	switch runtime.GOOS {
	case "darwin":
		out, _ = exec.Command("pbpaste").Output()
	case "windows":
		out, _ = exec.Command("powershell", "-NoProfile", "-Command", "Get-Clipboard -Raw").Output()
	default:
		out, _ = exec.Command("xclip", "-selection", "clipboard", "-o").Output()
	}
	return strings.TrimRight(string(out), "\r\n")
}

func clipboardWrite(t *testing.T, s string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("pbcopy")
	case "windows":
		cmd = exec.Command("powershell", "-NoProfile", "-Command", "$input | Set-Clipboard")
	default:
		cmd = exec.Command("xclip", "-selection", "clipboard")
	}
	cmd.Stdin = strings.NewReader(s)
	must(t, cmd.Run())
}
