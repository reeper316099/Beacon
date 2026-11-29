package providers

import (
	"context"
	"encoding/base64"
	"math/rand"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"beacon/internal/core"
)

var now = time.Date(2026, 6, 15, 12, 0, 0, 0, time.Local) // local noon, Monday

func raw(s string) string {
	if r := Calculate(s, now); r != nil {
		return r.Raw
	}
	return "<nil>"
}

func TestCalculator(t *testing.T) {
	for in, want := range map[string]string{"23*1.08": "24.84", "2^10": "1024", "sqrt(144)": "12", "(1+2)*3": "9",
		"15% of 80": "12", "20% off 50": "40", "255 to hex": "0xff", "0xff to dec": "255", "10 to bin": "0b1010",
		"-2^2": "-4", "2pi": "6.28318530718", "7 mod 3": "1", "1/3": "0.333333333333"} {
		if got := raw(in); got != want {
			t.Errorf("%q = %q, want %q", in, got, want)
		}
	}
	for in, re := range map[string]string{"5 km to mile": `^3\.1\d* mile`, "100 fahrenheit to celsius": `37\.7`,
		"1 GB to MB": `1000 MB|1024 MB`, "60 mph to kph": `96\.56\d* km/hour`} {
		if !regexp.MustCompile(re).MatchString(raw(in)) {
			t.Errorf("%q = %q, want /%s/", in, raw(in), re)
		}
	}
	if r := EvalDate("today + 45 days", now); r == nil || r.Raw != "Thursday, 2026-07-30" {
		t.Error("date +45", r)
	}
	if r := EvalDate("3 days ago", now); r == nil || !strings.Contains(r.Raw, "2026-06-12") {
		t.Error("ago", r)
	}
	if r := EvalDate("today - 2 months", now); r == nil || !strings.Contains(r.Raw, "2026-04-15") {
		t.Error("months", r)
	}
	if r := EvalTimezone("3pm PST in Tokyo", now); r == nil || !strings.Contains(r.Raw, "7:00 AM") {
		t.Error("tz", r) // 3pm LA (PDT, UTC-7) = 22:00 UTC = 7am JST next day
	}
	for _, s := range []string{"chrome", "42", "hello world"} {
		if raw(s) != "<nil>" {
			t.Errorf("%q should not compute", s)
		}
	}
	evil := []string{"constructor", `this.constructor.constructor("return process")()`, "process.exit()", "__proto__",
		`import("fs")`, `evaluate("1+1")`, `parse("1")`, `createUnit("x")`, "factorial(1e9)", "zeros(1e9)", "range(1,1e9)",
		"sum(range(1,1e9))", "[1,2,3]", "a=1", `eval("1")`, `Function("return 1")()`, strings.Repeat("x", 500),
		strings.Repeat("2", 300) + "^2", "1e999999^1e999999", strings.Repeat("(", 150) + "1" + strings.Repeat(")", 150)}
	for _, e := range evil {
		st := time.Now()
		if raw(e) != "<nil>" || time.Since(st) > 500*time.Millisecond {
			t.Errorf("evil %q: %q", e, raw(e))
		}
	}
	r := rand.New(rand.NewSource(3))
	chars := []rune("0123456789+-*/^%().e pi sqrt to km hex of ofday ago()")
	for i := 0; i < 3000; i++ {
		b := make([]rune, r.Intn(80))
		for j := range b {
			b[j] = chars[r.Intn(len(chars))]
		}
		Calculate(string(b), now) // must not panic
	}
	if c := ConvertCurrency("100 usd to eur", map[string]float64{"USD": 1, "EUR": 0.5}); c == nil || c.Raw != "50" || c.Formatted != "50 EUR" {
		t.Error("currency", c)
	}
}

func TestDevUtils(t *testing.T) {
	if Hash("sha256", "abc") != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Error("sha256")
	}
	if s, _ := B64Dec(B64Enc("héllo ✓")); s != "héllo ✓" {
		t.Error("b64", s)
	}
	if _, err := B64Dec("***"); err == nil {
		t.Error("b64 must reject")
	}
	enc := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	if _, p, err := JWTDecode(enc(`{"alg":"HS256"}`) + "." + enc(`{"sub":"1"}`) + ".sig"); err != nil || !reflect.DeepEqual(p, map[string]any{"sub": "1"}) {
		t.Error("jwt", p, err)
	}
	if ts, _ := ParseTimestamp("1700000000", now); ts.ISO != "2023-11-14T22:13:20.000Z" {
		t.Error(ts)
	}
	if ts, _ := ParseTimestamp("2023-11-14T22:13:20Z", now); ts.Epoch != 1700000000 {
		t.Error(ts)
	}
	if !regexp.MustCompile(`^[0-9A-HJKMNP-TV-Z]{26}$`).MatchString(ULID(time.Now(), nil)) {
		t.Error("ulid")
	}
	if ULID(time.UnixMilli(1), make([]byte, 10)) != "0000000001"+strings.Repeat("0", 16) {
		t.Error("ulid fixed")
	}
	if len(strings.Fields(Lorem(5))) != 5 || len(Password(24)) != 24 || len(Password(2)) != 8 {
		t.Error("lorem/pw")
	}
	if m, _ := RegexTest(`\d+`, "g", "a1 b22"); !reflect.DeepEqual(m, []string{"1", "22"}) {
		t.Error("regex", m)
	}
	st := time.Now() // RE2: no catastrophic backtracking, so this is fast instead of timing out
	if _, err := RegexTest(`(a+)+$`, "", strings.Repeat("a", 40)+"!"); err != nil || time.Since(st) > 100*time.Millisecond {
		t.Error("regex backtracking", err)
	}
	if _, err := RegexTest("x", "zz", "x"); err == nil {
		t.Error("bad flags")
	}
}

func TestColor(t *testing.T) {
	want := RGB{255, 136, 0}
	for _, s := range []string{"#ff8800", "#f80", "rgb(255, 136, 0)", "hsl(32, 100%, 50%)"} {
		if c, ok := ParseColor(s); !ok || c != want {
			t.Error(s, c)
		}
	}
	for _, s := range []string{"banana", "123"} {
		if _, ok := ParseColor(s); ok {
			t.Error(s)
		}
	}
	var vals []string
	for _, c := range Conversions(want) {
		vals = append(vals, c.Value)
	}
	if !reflect.DeepEqual(vals, []string{"#ff8800", "rgb(255, 136, 0)", "hsl(32, 100%, 50%)"}) {
		t.Error(vals)
	}
}

func TestMisc(t *testing.T) {
	if u, _ := BuildURL("https://x.test/?q={query}", "a b&c=d"); u != "https://x.test/?q=a%20b%26c%3Dd" {
		t.Error(u)
	}
	for _, tpl := range []string{"javascript:alert({query})", "file:///etc/{query}"} {
		if _, ok := BuildURL(tpl, "x"); ok {
			t.Error(tpl)
		}
	}
	for _, goos := range []string{"darwin", "windows", "linux"} {
		cmds := SystemCommands(goos, "me")
		if len(cmds) <= 3 {
			t.Error(goos)
		}
		for _, id := range []string{"restart", "shutdown"} {
			found := false
			for _, c := range cmds {
				found = found || (c.ID == id && c.Confirm)
			}
			if !found {
				t.Error(goos, id)
			}
		}
	}
	procs := ParsePs(" 1 /sbin/launchd\n 501 /Applications/Google Chrome.app/Contents/MacOS/Google Chrome\n 77 /usr/sbin/WindowServer")
	if len(procs) != 3 || procs[1].PID != 501 {
		t.Error(procs)
	}
	if f := FilterProcs(procs, "chrome", nil); len(f) != 1 || f[0].PID != 501 {
		t.Error(f)
	}
	if len(FilterProcs(procs, "launchd", nil)) != 0 || len(FilterProcs(procs, "window", nil)) != 0 {
		t.Error("critical")
	}
	if !IsCritical(Proc{501, "x"}, []int{501}) {
		t.Error("self")
	}
	if p := ParseTasklist("\"chrome.exe\",\"1234\",\"Console\",\"1\",\"50,000 K\"\r\n"); !reflect.DeepEqual(p, []Proc{{1234, "chrome.exe"}}) {
		t.Error(p)
	}
	for in, want := range map[string]int64{"25m": 1_500_000, "1h30m": 5_400_000, "90s": 90_000, "10": 600_000} {
		if got, ok := ParseDuration(in); !ok || got != want {
			t.Error(in, got)
		}
	}
	for _, in := range []string{"abc", "0m"} {
		if _, ok := ParseDuration(in); ok {
			t.Error(in)
		}
	}
	if FormatRemaining(61_000) != "1m 01s" {
		t.Error(FormatRemaining(61_000))
	}
	// timer store with a fake clock
	var clock int64
	type job struct {
		at   int64
		fn   func()
		dead bool
	}
	var jobs []*job
	var fired []string
	store := NewTimerStore(TimerHooks{
		Now: func() time.Time { return time.UnixMilli(clock) },
		AfterFunc: func(d time.Duration, fn func()) func() {
			j := &job{at: clock + d.Milliseconds(), fn: fn}
			jobs = append(jobs, j)
			return func() { j.dead = true }
		},
		OnFire: func(r TimerRec) { fired = append(fired, r.Label) },
	})
	a := store.Start(1000, "tea")
	store.Start(5000, "pasta")
	store.Cancel(a.ID)
	clock = 6000
	for _, j := range jobs {
		if !j.dead && j.at <= clock {
			j.fn()
		}
	}
	if !reflect.DeepEqual(fired, []string{"pasta"}) || len(store.List()) != 0 {
		t.Error(fired, store.List())
	}
	if WithTone("👍", 1) != "👍🏼" {
		t.Error("tone")
	}
}

type fx struct {
	mu     sync.Mutex
	copied []string
}

func (f *fx) Copy(s string) error {
	f.mu.Lock()
	f.copied = append(f.copied, s)
	f.mu.Unlock()
	return nil
}
func (f *fx) OpenURL(u string) error             { return f.Copy("open:" + u) }
func (f *fx) Notify(string, string) error        { return nil }
func (f *fx) ReadClipboard() (string, error)     { return `{"a":1}`, nil }
func (f *fx) OpenPath(string) error              { return nil }
func (f *fx) OpenDeepLink(string) error          { return nil }
func (f *fx) Reveal(string) error                { return nil }
func (f *fx) CopyImage(string) error             { return nil }
func (f *fx) BindHotkey(_, _, _, _ string) error { return nil }
func (f *fx) last() string                       { f.mu.Lock(); defer f.mu.Unlock(); return f.copied[len(f.copied)-1] }

func TestProviderIntegration(t *testing.T) {
	effects := &fx{}
	pc := &core.Context{Now: func() time.Time { return now }, Effects: effects}
	e := core.NewEngine(core.EngineOptions{Ctx: pc})
	timers := NewTimerStore(TimerHooks{})
	for _, p := range []core.Provider{NewCalculator(nil), NewColors(), NewDev(), NewSystem(), NewQuicklinks(nil), NewEmoji(), NewTimers(timers)} {
		e.Register(p)
	}
	run := func(q string) (out []core.ResultItem) {
		var mu sync.Mutex
		e.Search(context.Background(), q, func(b core.Batch) { mu.Lock(); out = append(out, b.Items...); mu.Unlock() })
		return
	}
	act := func(pid, id, action string) {
		if err := e.Get(pid).(core.Activator).Activate(context.Background(), id, action, pc); err != nil {
			t.Fatal(err)
		}
	}
	top := run("23*1.08")[0]
	if top.Title != "24.84" {
		t.Fatal(top.Title)
	}
	act("calc", top.ID, "")
	if effects.last() != "24.84" {
		t.Error("copy")
	}
	g := run("g hello world")[0]
	if g.Primary.Payload != (URLPayload{"https://www.google.com/search?q=hello%20world"}) {
		t.Error(g.Primary.Payload)
	}
	act("quicklinks", g.ID, "")
	if effects.last() != "open:https://www.google.com/search?q=hello%20world" {
		t.Error(effects.last())
	}
	found := false
	for _, i := range run("emoji fire") {
		found = found || strings.Contains(i.Title, "🔥")
	}
	if !found {
		t.Error("emoji")
	}
	tm := run("timer 25m focus")[0]
	if !strings.Contains(tm.Title, "25m") {
		t.Error(tm.Title)
	}
	act("timer", tm.ID, "start")
	if len(timers.List()) != 1 {
		t.Error("timer not started")
	}
	timers.Cancel(timers.List()[0].ID)
	if !regexp.MustCompile(`^[0-9a-f-]{36}$`).MatchString(run("uuid")[0].Title) {
		t.Error("uuid")
	}
	if run("hash hello")[0].Title != Hash("sha256", "hello") {
		t.Error("hash")
	}
	if !strings.Contains(run("json")[0].Subtitle, "clipboard") {
		t.Error("json")
	}
	if run("#ff8800")[0].Title != "#ff8800" {
		t.Error("color")
	}
	lock := false
	for _, i := range run("lock") {
		lock = lock || i.ProviderID == "system"
	}
	if !lock {
		t.Error("lock")
	}
	evil := run("g a; rm -rf / && echo $(whoami)")[0]
	if regexp.MustCompile(`[;&$ ]`).MatchString(evil.Primary.Payload.(URLPayload).URL) {
		t.Error("metacharacters leaked")
	}
	if core.ParseQuery("timer 5m", e.Triggers(), nil).Trigger != "timer " {
		t.Error("trigger")
	}
}
