package providers

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"beacon/internal/core"
	"beacon/internal/matcher"
)

// ---------- calculator ----------

func NewCalculator(rates func() map[string]float64) *Live {
	if rates == nil {
		rates = func() map[string]float64 { return nil }
	}
	l := &Live{ProviderInfo: core.ProviderInfo{ID: "calc", Name: "Calculator", Mode: core.ModeGlobal, Weight: 1}}
	l.Compute = func(_ context.Context, q core.ParsedQuery, pc *core.Context) ([]core.ResultItem, error) {
		if q.Trigger != "" || len(q.Raw) < 2 {
			return nil, nil
		}
		r := ConvertCurrency(q.Raw, rates())
		if r == nil {
			r = Calculate(q.Raw, pc.Now())
		}
		if r == nil {
			return nil, nil
		}
		var acts []core.Action
		if r.Formatted != r.Raw {
			acts = []core.Action{CopyAction(r.Formatted, "Copy formatted")}
		}
		return []core.ResultItem{Item(l.ID, core.ResultItem{ID: "calc:" + q.Raw, Title: r.Formatted,
			Subtitle: strings.TrimSpace(q.Raw) + " · " + r.Kind, Kind: "calc", Score: 800,
			Primary: CopyAction(r.Raw, "Copy result"), Actions: acts})}, nil
	}
	return l
}

// ---------- colors ----------

func NewColors() *Live {
	l := &Live{ProviderInfo: core.ProviderInfo{ID: "color", Name: "Colors", Mode: core.ModeGlobal, Weight: 1}}
	l.Compute = func(_ context.Context, q core.ParsedQuery, _ *core.Context) ([]core.ResultItem, error) {
		if q.Trigger != "" {
			return nil, nil
		}
		c, ok := ParseColor(q.Raw)
		if !ok {
			return nil, nil
		}
		conv := Conversions(c)
		vals := make([]string, len(conv))
		var acts []core.Action
		for i, x := range conv {
			vals[i] = x.Value
			if i > 0 {
				a := CopyAction(x.Value, "Copy "+x.Label)
				a.ID = "copy-" + x.Label
				acts = append(acts, a)
			}
		}
		return []core.ResultItem{Item(l.ID, core.ResultItem{ID: "color:" + ToHex(c), Title: conv[0].Value,
			Subtitle: strings.Join(vals, "  ·  "), Kind: "color", Score: 700, Icon: "color:" + ToHex(c),
			Primary: CopyAction(conv[0].Value, "Copy "+conv[0].Label), Actions: acts})}, nil
	}
	return l
}

// ---------- developer utilities ----------

var wsRe = regexp.MustCompile(`\s`)

func NewDev() *Live {
	l := &Live{ProviderInfo: core.ProviderInfo{ID: "dev", Name: "Developer utilities", Mode: core.ModeGlobal, Weight: 1}}
	l.Compute = func(_ context.Context, q core.ParsedQuery, pc *core.Context) ([]core.ResultItem, error) {
		if q.Trigger != "" || len(q.Terms) == 0 {
			return nil, nil
		}
		name := strings.ToLower(q.Terms[0])
		cmd, ok := DevCommands[name]
		if !ok {
			return nil, nil
		}
		// Argument-taking commands only fire once there's a space after the name.
		if !wsRe.MatchString(strings.TrimSpace(q.Raw)) && !isNoArgDev(name) {
			return nil, nil
		}
		clip := func() (string, error) {
			if pc.Effects == nil {
				return "", nil
			}
			return pc.Effects.ReadClipboard()
		}
		outs, err := cmd.run(slices.Clone(q.Terms[1:]), q.Raw, clip)
		if err != nil {
			return []core.ResultItem{Item(l.ID, core.ResultItem{ID: "dev:err", Title: err.Error(), Subtitle: cmd.usage,
				Kind: "dev", Score: 100, Primary: CopyAction(cmd.usage, "Copy usage")})}, nil
		}
		items := make([]core.ResultItem, len(outs))
		for i, o := range outs {
			items[i] = Item(l.ID, core.ResultItem{ID: fmt.Sprintf("dev:%s:%d:%s", q.Terms[0], i, o.Title), Title: o.Title,
				Subtitle: o.Subtitle, Kind: "dev", Score: float64(600 - i), Primary: CopyAction(o.Copy, "")})
		}
		return items, nil
	}
	return l
}

// ---------- system commands ----------

type SysCommand struct {
	ID       string
	Title    string
	Keywords []string
	Confirm  bool
	Steps    []Run
}

func osa(script string) Run { return Run{File: "osascript", Args: []string{"-e", script}} }

// SystemCommands returns the commands for a platform (runtime.GOOS values).
func SystemCommands(goos, user string) []SysCommand {
	c := func(id, title string, kw []string, confirm bool, steps ...Run) SysCommand {
		return SysCommand{id, title, kw, confirm, steps}
	}
	switch goos {
	case "darwin":
		return []SysCommand{
			c("lock", "Lock Screen", []string{"lock"}, false, Run{File: "pmset", Args: []string{"displaysleepnow"}}),
			c("sleep", "Sleep", []string{"suspend"}, false, Run{File: "pmset", Args: []string{"sleepnow"}}),
			c("logout", "Sign Out", []string{"log out", "logout"}, true, osa(`tell application "System Events" to log out`)),
			c("restart", "Restart", []string{"reboot"}, true, osa(`tell application "System Events" to restart`)),
			c("shutdown", "Shut Down", []string{"power off"}, true, osa(`tell application "System Events" to shut down`)),
			c("trash", "Empty Trash", []string{"bin"}, true, osa(`tell application "Finder" to empty trash`)),
			c("dark", "Toggle Dark Mode", []string{"appearance", "theme"}, false,
				osa(`tell application "System Events" to tell appearance preferences to set dark mode to not dark mode`)),
			c("hidden-show", "Show Hidden Files", []string{"finder"}, false,
				Run{File: "defaults", Args: []string{"write", "com.apple.finder", "AppleShowAllFiles", "-bool", "true"}},
				Run{File: "killall", Args: []string{"Finder"}}),
			c("hidden-hide", "Hide Hidden Files", []string{"finder"}, false,
				Run{File: "defaults", Args: []string{"write", "com.apple.finder", "AppleShowAllFiles", "-bool", "false"}},
				Run{File: "killall", Args: []string{"Finder"}}),
			c("mute", "Mute Volume", []string{"sound"}, false, osa("set volume output muted true")),
			c("unmute", "Unmute Volume", []string{"sound"}, false, osa("set volume output muted false")),
			c("settings", "Open System Settings", []string{"preferences"}, false, Run{File: "open", Args: []string{"x-apple.systempreferences:"}}),
		}
	case "windows":
		return []SysCommand{
			c("lock", "Lock Screen", []string{"lock"}, false, Run{File: "rundll32.exe", Args: []string{"user32.dll,LockWorkStation"}}),
			c("sleep", "Sleep", []string{"suspend"}, false, Run{File: "rundll32.exe", Args: []string{"powrprof.dll,SetSuspendState", "0,1,0"}}),
			c("logout", "Sign Out", []string{"log out", "logout"}, true, Run{File: "shutdown", Args: []string{"/l"}}),
			c("restart", "Restart", []string{"reboot"}, true, Run{File: "shutdown", Args: []string{"/r", "/t", "0"}}),
			c("shutdown", "Shut Down", []string{"power off"}, true, Run{File: "shutdown", Args: []string{"/s", "/t", "0"}}),
			c("trash", "Empty Recycle Bin", []string{"trash", "bin"}, true,
				Run{File: "powershell.exe", Args: []string{"-NoProfile", "-Command", "Clear-RecycleBin -Force"}}),
			c("settings", "Open Settings", []string{"preferences"}, false, Run{File: "explorer.exe", Args: []string{"ms-settings:"}}),
		}
	}
	out := []SysCommand{
		c("lock", "Lock Screen", []string{"lock"}, false, Run{File: "loginctl", Args: []string{"lock-session"}}),
		c("sleep", "Sleep", []string{"suspend"}, false, Run{File: "systemctl", Args: []string{"suspend"}}),
	}
	if user != "" {
		out = append(out, c("logout", "Sign Out", []string{"log out", "logout"}, true, Run{File: "loginctl", Args: []string{"terminate-user", user}}))
	}
	return append(out,
		c("restart", "Restart", []string{"reboot"}, true, Run{File: "systemctl", Args: []string{"reboot"}}),
		c("shutdown", "Shut Down", []string{"power off"}, true, Run{File: "systemctl", Args: []string{"poweroff"}}),
		c("trash", "Empty Trash", []string{"bin"}, true, Run{File: "gio", Args: []string{"trash", "--empty"}}))
}

func NewSystem() *Live {
	cmds := SystemCommands(runtime.GOOS, os.Getenv("USER"))
	var idx matcher.Index[SysCommand]
	for _, c := range cmds {
		idx.Add(strings.Join(append([]string{c.Title}, c.Keywords...), " "), c)
	}
	l := &Live{ProviderInfo: core.ProviderInfo{ID: "system", Name: "System", Mode: core.ModeGlobal, Weight: 1}}
	l.Compute = func(_ context.Context, q core.ParsedQuery, _ *core.Context) ([]core.ResultItem, error) {
		if q.Trigger != "" || len(q.Text) < 2 {
			return nil, nil
		}
		var out []core.ResultItem
		for _, h := range idx.Search(q.Text, 5) {
			c := h.Item
			var payload any = Steps{c.Steps}
			if len(c.Steps) == 1 {
				payload = c.Steps[0]
			}
			sub := ""
			if c.Confirm {
				sub = "Asks for confirmation"
			}
			out = append(out, Item(l.ID, core.ResultItem{ID: "sys:" + c.ID, Title: c.Title, Kind: "system",
				Score: float64(h.Score + 50), Subtitle: sub,
				Primary: core.Action{ID: "run", Title: c.Title, Kind: core.KindRun, Confirm: c.Confirm, Payload: payload}}))
		}
		return out, nil
	}
	return l
}

// ---------- timers ----------

type TimerRec struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	EndsAt    int64  `json:"endsAt"` // epoch ms when it fires
	StartedAt int64  `json:"startedAt"`
}

var (
	plainMinRe = regexp.MustCompile(`^\d+(\.\d+)?$`)
	durRe      = regexp.MustCompile(`^(\d+(\.\d+)?\s*[hms]\s*)+$`)
	durPartRe  = regexp.MustCompile(`(\d+(?:\.\d+)?)\s*([hms])`)
)

// ParseDuration accepts "25m", "1h30m", "90s", "1.5h", "45" (minutes). ok=false when invalid.
func ParseDuration(s string) (int64, bool) {
	t := strings.ToLower(strings.TrimSpace(s))
	var total float64
	switch {
	case plainMinRe.MatchString(t):
		n, _ := strconv.ParseFloat(t, 64)
		total = n * 60_000
	case durRe.MatchString(t):
		for _, m := range durPartRe.FindAllStringSubmatch(t, -1) {
			n, _ := strconv.ParseFloat(m[1], 64)
			total += n * map[string]float64{"h": 3_600_000, "m": 60_000, "s": 1000}[m[2]]
		}
	default:
		return 0, false
	}
	ms := int64(math.Round(total))
	return ms, ms > 0 && ms <= 7*86_400_000
}

func FormatRemaining(ms int64) string {
	s := int64(math.Max(0, math.Ceil(float64(ms)/1000)))
	h, m, sec := s/3600, (s%3600)/60, s%60
	switch {
	case h > 0:
		return fmt.Sprintf("%dh %dm", h, m)
	case m > 0:
		return fmt.Sprintf("%dm %02ds", m, sec)
	}
	return fmt.Sprintf("%ds", sec)
}

type TimerHooks struct {
	Now      func() time.Time
	OnFire   func(TimerRec)
	OnChange func([]TimerRec)
	// AfterFunc schedules fn (nil = time.AfterFunc); returns a stop function. Tests inject a fake clock.
	AfterFunc func(d time.Duration, fn func()) (stop func())
}

type TimerStore struct {
	h       TimerHooks
	mu      sync.Mutex
	timers  map[string]TimerRec
	handles map[string]func()
	seq     int
}

func NewTimerStore(h TimerHooks) *TimerStore {
	if h.Now == nil {
		h.Now = time.Now
	}
	if h.AfterFunc == nil {
		h.AfterFunc = func(d time.Duration, fn func()) func() { t := time.AfterFunc(d, fn); return func() { t.Stop() } }
	}
	return &TimerStore{h: h, timers: map[string]TimerRec{}, handles: map[string]func(){}}
}

func (s *TimerStore) listLocked() []TimerRec {
	out := make([]TimerRec, 0, len(s.timers))
	for _, t := range s.timers {
		out = append(out, t)
	}
	slices.SortFunc(out, func(a, b TimerRec) int { return cmp.Compare(a.EndsAt, b.EndsAt) })
	return out
}

func (s *TimerStore) List() []TimerRec {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listLocked()
}

// Restore re-schedules saved timers, dropping ones that expired while Beacon was closed.
func (s *TimerStore) Restore(recs []TimerRec) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range recs {
		if r.EndsAt > s.h.Now().UnixMilli() {
			s.scheduleLocked(r)
		}
	}
}

func (s *TimerStore) changed() {
	if s.h.OnChange != nil {
		s.h.OnChange(s.List())
	}
}

func (s *TimerStore) Start(ms int64, label string) TimerRec {
	s.mu.Lock()
	now := s.h.Now().UnixMilli()
	s.seq++
	if label == "" {
		label = "Timer"
	}
	r := TimerRec{ID: fmt.Sprintf("t%d-%d", now, s.seq), Label: label, StartedAt: now, EndsAt: now + ms}
	s.scheduleLocked(r)
	s.mu.Unlock()
	s.changed()
	return r
}

func (s *TimerStore) scheduleLocked(r TimerRec) {
	s.timers[r.ID] = r
	d := time.Duration(max(0, r.EndsAt-s.h.Now().UnixMilli())) * time.Millisecond
	s.handles[r.ID] = s.h.AfterFunc(d, func() {
		s.mu.Lock()
		_, live := s.timers[r.ID]
		delete(s.timers, r.ID)
		delete(s.handles, r.ID)
		s.mu.Unlock()
		if !live {
			return
		}
		s.changed()
		if s.h.OnFire != nil {
			s.h.OnFire(r)
		}
	})
}

func (s *TimerStore) Cancel(id string) bool {
	s.mu.Lock()
	_, had := s.timers[id]
	if had {
		delete(s.timers, id)
		if stop := s.handles[id]; stop != nil {
			stop()
		}
		delete(s.handles, id)
	}
	s.mu.Unlock()
	if had {
		s.changed()
	}
	return had
}

type timerPayload struct {
	Ms    int64  `json:"ms,omitempty"`
	Label string `json:"label,omitempty"`
	ID    string `json:"id,omitempty"`
}

func NewTimers(store *TimerStore) *Live {
	l := &Live{ProviderInfo: core.ProviderInfo{ID: "timer", Name: "Timers", Mode: core.ModePrefixOnly, Weight: 1, Triggers: []string{"timer ", "timers"}}}
	l.Compute = func(_ context.Context, q core.ParsedQuery, pc *core.Context) ([]core.ResultItem, error) {
		var out []core.ResultItem
		if len(q.Terms) > 0 {
			if ms, ok := ParseDuration(q.Terms[0]); ok {
				label := strings.Join(q.Terms[1:], " ")
				title := "Start " + FormatRemaining(ms) + " timer"
				if label != "" {
					title += ": " + label
				}
				out = append(out, Item(l.ID, core.ResultItem{ID: "new:" + q.Terms[0] + ":" + label, Title: title, Kind: "timer", Score: 900,
					Primary: core.Action{ID: "start", Title: "Start timer", Kind: core.KindCustom, Payload: timerPayload{Ms: ms, Label: label}}}))
			}
		}
		for _, t := range store.List() {
			out = append(out, Item(l.ID, core.ResultItem{ID: "run:" + t.ID, Kind: "timer", Score: 500,
				Title:   fmt.Sprintf("%s · %s left", t.Label, FormatRemaining(t.EndsAt-pc.Now().UnixMilli())),
				Primary: core.Action{ID: "cancel", Title: "Cancel timer", Kind: core.KindCustom, Payload: timerPayload{ID: t.ID}}}))
		}
		return out, nil
	}
	l.Custom = func(a core.Action, _ core.ResultItem, _ *core.Context) error {
		p, _ := a.Payload.(timerPayload)
		switch {
		case a.ID == "start" && p.Ms > 0:
			store.Start(p.Ms, p.Label)
		case a.ID == "cancel" && p.ID != "":
			store.Cancel(p.ID)
		}
		return nil
	}
	return l
}

// ---------- processes ----------

type Proc struct {
	PID  int
	Name string
}

var critical = map[string]bool{}

func init() {
	for _, n := range strings.Fields("launchd kernel_task windowserver loginwindow systemd init kthreadd dbus-daemon system smss.exe csrss.exe wininit.exe winlogon.exe services.exe lsass.exe svchost.exe dwm.exe explorer.exe registry xorg gnome-shell sshd") {
		critical[n] = true
	}
}

func IsCritical(p Proc, self []int) bool {
	return p.PID <= 1 || slices.Contains(self, p.PID) || critical[strings.ToLower(p.Name)]
}

var (
	psRe       = regexp.MustCompile(`^\s*(\d+)\s+(.+)$`)
	tasklistRe = regexp.MustCompile(`^"([^"]+)","(\d+)"`)
)

// ParsePs parses `ps -axo pid=,comm=` output.
func ParsePs(out string) []Proc {
	var ps []Proc
	for _, line := range strings.Split(out, "\n") {
		if m := psRe.FindStringSubmatch(line); m != nil {
			pid, _ := strconv.Atoi(m[1])
			parts := strings.Split(m[2], "/")
			ps = append(ps, Proc{pid, parts[len(parts)-1]})
		}
	}
	return ps
}

// ParseTasklist parses `tasklist /FO CSV /NH` output.
func ParseTasklist(out string) []Proc {
	var ps []Proc
	for _, line := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		if m := tasklistRe.FindStringSubmatch(line); m != nil {
			pid, _ := strconv.Atoi(m[2])
			ps = append(ps, Proc{pid, m[1]})
		}
	}
	return ps
}

func FilterProcs(all []Proc, needle string, self []int) []Proc {
	n := strings.ToLower(strings.TrimSpace(needle))
	if n == "" {
		return []Proc{}
	}
	out := []Proc{}
	for _, p := range all {
		if strings.Contains(strings.ToLower(p.Name), n) && !IsCritical(p, self) {
			out = append(out, p)
		}
	}
	slices.SortFunc(out, func(a, b Proc) int {
		if c := strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); c != 0 {
			return c
		}
		return a.PID - b.PID
	})
	if len(out) > 20 {
		out = out[:20]
	}
	return out
}

func listProcs(ctx context.Context) []Proc {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if runtime.GOOS == "windows" {
		cmd := exec.CommandContext(ctx, "tasklist", "/FO", "CSV", "/NH")
		hideWindow(cmd)
		out, err := cmd.Output()
		if err != nil {
			return nil
		}
		return ParseTasklist(string(out))
	}
	out, err := exec.CommandContext(ctx, "ps", "-axo", "pid=,comm=").Output()
	if err != nil {
		return nil
	}
	return ParsePs(string(out))
}

type pidPayload struct {
	PID int `json:"pid"`
}

func NewProcesses() *Live {
	l := &Live{ProviderInfo: core.ProviderInfo{ID: "processes", Name: "Processes", Mode: core.ModePrefixOnly, Weight: 1, Triggers: []string{"kill "}}}
	l.Compute = func(ctx context.Context, q core.ParsedQuery, _ *core.Context) ([]core.ResultItem, error) {
		procs := FilterProcs(listProcs(ctx), q.Text, []int{os.Getpid(), os.Getppid()})
		out := make([]core.ResultItem, len(procs))
		for i, p := range procs {
			out[i] = Item(l.ID, core.ResultItem{ID: fmt.Sprintf("p:%d", p.PID), Title: p.Name,
				Subtitle: fmt.Sprintf("PID %d · asks for confirmation", p.PID), Kind: "process", Score: float64(500 - i),
				Primary: core.Action{ID: "kill", Title: "Quit " + p.Name, Kind: core.KindCustom, Confirm: true, Payload: pidPayload{p.PID}}})
		}
		return out, nil
	}
	l.Custom = func(a core.Action, _ core.ResultItem, _ *core.Context) error {
		p, _ := a.Payload.(pidPayload)
		if p.PID <= 1 {
			return errors.New("bad pid")
		}
		return terminate(p.PID)
	}
	return l
}

// ---------- quicklinks ----------

type Quicklink struct {
	Keyword string `json:"keyword"`
	Name    string `json:"name"`
	URL     string `json:"url"` // template with {query}
}

var DefaultQuicklinks = []Quicklink{
	{"g", "Search the web", "https://www.google.com/search?q={query}"},
	{"ddg", "DuckDuckGo", "https://duckduckgo.com/?q={query}"},
	{"yt", "YouTube", "https://www.youtube.com/results?search_query={query}"},
	{"gh", "GitHub", "https://github.com/search?q={query}"},
	{"mdn", "MDN Web Docs", "https://developer.mozilla.org/en-US/search?q={query}"},
	{"wiki", "Wikipedia", "https://en.wikipedia.org/w/index.php?search={query}"},
	{"maps", "Maps", "https://www.openstreetmap.org/search?query={query}"},
}

// BuildURL fills {query}; only http(s) results are allowed.
func BuildURL(template, query string) (string, bool) {
	u, err := url.Parse(strings.ReplaceAll(template, "{query}", EncodeURIComponent(query)))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return "", false
	}
	return u.String(), true
}

type QuicklinkProvider struct {
	*Live
	mu    sync.RWMutex
	links []Quicklink
}

func NewQuicklinks(links []Quicklink) *QuicklinkProvider {
	if links == nil {
		links = DefaultQuicklinks
	}
	p := &QuicklinkProvider{Live: &Live{ProviderInfo: core.ProviderInfo{ID: "quicklinks", Name: "Web quicklinks", Mode: core.ModePrefixOnly, Weight: 1}}}
	p.SetLinks(links)
	p.Compute = func(_ context.Context, q core.ParsedQuery, _ *core.Context) ([]core.ResultItem, error) {
		kw := strings.ToLower(strings.TrimSpace(q.Trigger))
		p.mu.RLock()
		i := slices.IndexFunc(p.links, func(l Quicklink) bool { return strings.ToLower(l.Keyword) == kw })
		var link Quicklink
		if i >= 0 {
			link = p.links[i]
		}
		p.mu.RUnlock()
		if i < 0 || q.Text == "" {
			return nil, nil
		}
		u, ok := BuildURL(link.URL, strings.TrimSpace(q.Raw[len(q.Trigger):]))
		if !ok {
			return nil, nil
		}
		host := ""
		if pu, err := url.Parse(u); err == nil {
			host = pu.Hostname()
		}
		return []core.ResultItem{Item(p.ID, core.ResultItem{ID: link.Keyword + ":" + q.Text, Title: link.Name + ": " + q.Text,
			Subtitle: host, Kind: "web", Score: 500,
			Primary: core.Action{ID: "open", Title: "Open in browser", Kind: core.KindURL, Payload: URLPayload{u}},
			Actions: []core.Action{{ID: "copy", Title: "Copy URL", Kind: core.KindCopy, Payload: TextPayload{u}}}})}, nil
	}
	return p
}

func (p *QuicklinkProvider) Info() core.ProviderInfo {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.ProviderInfo
}

func (p *QuicklinkProvider) SetLinks(links []Quicklink) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.links = links
	p.Triggers = make([]string, len(links))
	for i, l := range links {
		p.Triggers[i] = l.Keyword + " "
	}
}

// ---------- emoji ----------

var tones = []string{"🏻", "🏼", "🏽", "🏾", "🏿"}

// Emoji that accept a Fitzpatrick skin-tone modifier.
var toneable = map[string]bool{"👍": true, "👎": true, "👏": true, "🙌": true, "👋": true, "🤝": true, "💪": true, "✌️": true, "🤞": true, "👌": true, "🙏": true}

func WithTone(ch string, tone int) string {
	t := ""
	if tone >= 0 && tone < len(tones) {
		t = tones[tone]
	}
	return strings.ReplaceAll(ch, "️", "") + t
}

func NewEmoji() *Live {
	var idx matcher.Index[[2]string]
	for _, e := range Emoji {
		idx.Add(e[1], e)
	}
	l := &Live{ProviderInfo: core.ProviderInfo{ID: "emoji", Name: "Emoji & symbols", Mode: core.ModePrefixOnly, Weight: 1, Triggers: []string{"emoji ", ": "}}}
	l.Compute = func(_ context.Context, q core.ParsedQuery, _ *core.Context) ([]core.ResultItem, error) {
		var hits [][2]string
		if q.Text != "" {
			for _, h := range idx.Search(q.Text, 30) {
				hits = append(hits, h.Item)
			}
		} else {
			hits = Emoji[:min(30, len(Emoji))]
		}
		out := make([]core.ResultItem, len(hits))
		for i, e := range hits {
			ch, kw := e[0], e[1]
			var acts []core.Action
			if toneable[ch] {
				for t := range tones {
					a := CopyAction(WithTone(ch, t), fmt.Sprintf("Copy skin tone %d %s", t+1, WithTone(ch, t)))
					a.ID = fmt.Sprintf("tone%d", t)
					acts = append(acts, a)
				}
			}
			out[i] = Item(l.ID, core.ResultItem{ID: "e:" + ch, Title: ch + "  " + strings.Fields(kw)[0], Subtitle: kw,
				Kind: "emoji", Score: float64(300 - i), Primary: CopyAction(ch, ""), Actions: acts})
		}
		return out, nil
	}
	return l
}
