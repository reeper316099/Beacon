// Package desktop is Beacon's desktop shell on Wails v3: the launcher, settings and onboarding
// windows, tray, global hotkeys, clipboard watcher, the local API and the bridge the UI talks to.
package desktop

import (
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
	"github.com/wailsapp/wails/v3/pkg/services/notifications"

	"beacon/internal/api"
	"beacon/internal/app"
	"beacon/internal/core"
	"beacon/internal/extensions"
	"beacon/internal/jsonstore"
)

const (
	appName = "Beacon"
	width   = 720
	height  = 560
)

type Options struct {
	DataDir  string
	CacheDir string
	Version  string
	Assets   fs.FS
	// SpawnExtension starts one extension process.
	SpawnExtension func(extensions.Loaded) extensions.Proc
}

type perfStats struct {
	mu            sync.Mutex
	bootAt        time.Time
	coldStartMs   int64
	workerIndexed map[string]int64
	shown         []float64
	keystroke     []float64
	paint         []float64
	lastHotkeyAt  time.Time
}

type hotkeyStatus struct {
	OK          bool   `json:"ok"`
	Message     string `json:"message"`
	Accelerator string `json:"accelerator"`
}

type shell struct {
	o        Options
	app      *application.App
	be       *app.Backend
	settings *jsonstore.File[app.Settings]
	notifier *notifications.NotificationService
	hotkeys  *itemHotkeys
	tray     *application.SystemTray
	e2e      bool
	wayland  bool

	launcher, settingsWin, onboardingWin *application.WebviewWindow

	mu      sync.Mutex
	e2eWait map[int]chan e2eResult
	e2eSeq  int
	svc     *core.Service
	hotkey  hotkeyStatus
	perf    perfStats
	running int
	fileMu  sync.Mutex
}

func (s *shell) settingsData() app.Settings { return s.settings.Data() }

func (s *shell) appendLine(file string, b []byte) {
	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	os.MkdirAll(filepath.Dir(file), 0o755)
	f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	f.Write(append(b, '\n'))
}

// Run starts the app and blocks until it quits.
func Run(o Options) error {
	s := &shell{o: o, e2e: os.Getenv("BEACON_E2E") != ""}
	s.perf.bootAt = time.Now()
	s.wayland = runtime.GOOS == "linux" && (os.Getenv("XDG_SESSION_TYPE") == "wayland" || os.Getenv("WAYLAND_DISPLAY") != "")
	s.settings = app.SettingsFile(o.DataDir)
	s.settings.Load()

	services := []application.Service{application.NewService(&Bridge{s})}
	// The notification centre needs a bundle identifier on macOS; development runs of the bare binary
	// use the OS notification tool instead (see shell.notify).
	if exe, _ := os.Executable(); runtime.GOOS != "darwin" || strings.Contains(exe, ".app/Contents/MacOS/") {
		s.notifier = notifications.New()
		services = append(services, application.NewService(s.notifier))
	}
	s.app = application.New(application.Options{
		Name:        appName,
		Description: "Local-first, keyboard-first command bar",
		Services:    services,
		Assets:      application.AssetOptions{Handler: application.AssetFileServerFS(o.Assets)},
		Mac: application.MacOptions{
			ActivationPolicy: application.ActivationPolicyAccessory, // menu-bar app: no Dock icon
		},
		SingleInstance: &application.SingleInstanceOptions{
			UniqueID: "app.beacon.launcher",
			OnSecondInstanceLaunch: func(d application.SecondInstanceData) {
				for _, a := range d.Args {
					if strings.HasPrefix(a, "beacon://") {
						s.handleBeaconURL(a)
						return
					}
				}
				s.showLauncher()
			},
		},
		OnShutdown: func() {
			if s.be != nil {
				s.be.Close()
			}
		},
	})
	s.app.Event.OnApplicationEvent(events.Common.ApplicationLaunchedWithUrl, func(e *application.ApplicationEvent) {
		s.handleBeaconURL(e.Context().URL())
	})

	be, err := app.New(app.Options{DataDir: o.DataDir, CacheDir: o.CacheDir, Effects: effects{s}, SpawnExtension: o.SpawnExtension,
		AppsFixture: os.Getenv("BEACON_APPS_FIXTURE"), ClipPaused: s.settingsData().ClipboardPaused,
		OnIndexed: func(n int, ms int64) {
			s.perf.mu.Lock()
			s.perf.workerIndexed = map[string]int64{"apps": int64(n), "ms": ms}
			s.perf.mu.Unlock()
		},
		OnScriptsRunning: s.setRunning,
		OnDeleteImages:   s.deleteImages,
	})
	if err != nil {
		return err
	}
	s.be = be
	if be.Ext != nil {
		be.Ext.Confirm = s.confirm
		be.Ext.OpenDir = osOpen
	}

	s.launcher = s.createLauncher()
	s.svc = be.Attach(func(m core.ServerMessage) { s.launcher.EmitEvent("beacon:port", m) })
	s.registerHotkey()
	s.hotkeys = &itemHotkeys{s: s, file: filepath.Join(o.DataDir, "config", "hotkeys.json")}
	s.hotkeys.load()
	s.createTray()
	s.applyLaunchAtLogin()

	srv, err := api.Start(o.DataDir, api.Handlers{
		Toggle: s.toggleLauncher, Show: s.showLauncher, Hide: s.hideLauncher, Status: func() any { return s.status() },
		Query: be.HeadlessQuery, Run: func(script string, args []string) any { return be.HeadlessRun(script, args) },
		Reload: be.ReloadAll, E2E: s.e2eHandler(),
	})
	if err != nil {
		return fmt.Errorf("local API: %w", err)
	}
	defer srv.Close()
	// Things that need the main loop (clipboard, windows) start once the app is running.
	s.app.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(*application.ApplicationEvent) {
		go s.watchClipboard()
		if !s.settingsData().Onboarded && os.Getenv("BEACON_SMOKE") == "" {
			application.InvokeAsync(s.openOnboarding)
		}
		s.perf.mu.Lock()
		s.perf.coldStartMs = time.Since(s.perf.bootAt).Milliseconds()
		s.perf.mu.Unlock()
	})
	return s.app.Run()
}

// ---------- windows ----------

func (s *shell) createLauncher() *application.WebviewWindow {
	glass := s.settingsData().Glass
	opts := application.WebviewWindowOptions{
		Name: "launcher", Title: appName, Width: width, Height: height, URL: "/",
		Hidden: true, Frameless: true, DisableResize: true, AlwaysOnTop: true, DefaultContextMenuDisabled: true,
		BackgroundType:   application.BackgroundTypeSolid,
		BackgroundColour: application.NewRGBA(26, 28, 35, 255),
		Mac: application.MacWindow{
			// A non-activating panel: showing the launcher doesn't activate Beacon, so focus returns to
			// the previous app on hide, and it can appear over fullscreen apps on every Space.
			WindowClass:        application.MacWindowClassPanel,
			PanelPreferences:   application.MacPanelPreferences{NonActivating: true},
			CollectionBehavior: application.MacWindowCollectionBehaviorCanJoinAllSpaces | application.MacWindowCollectionBehaviorFullScreenAuxiliary,
			WindowLevel:        application.MacWindowLevelFloating,
			TitleBar:           application.MacTitleBar{AppearsTransparent: true, Hide: true},
		},
		Windows: application.WindowsWindow{HiddenOnTaskbar: true},
	}
	if glass {
		opts.BackgroundType = application.BackgroundTypeTranslucent
		opts.Mac.Backdrop = application.MacBackdropTranslucent
		opts.Windows.BackdropType = application.Acrylic
		opts.Linux.WindowIsTranslucent = true
	}
	w := s.app.Window.NewWithOptions(opts)
	w.OnWindowEvent(events.Common.WindowLostFocus, func(*application.WindowEvent) {
		if s.settingsData().HideOnBlur {
			s.hideLauncher()
		}
	})
	return w
}

func (s *shell) openSettings() {
	if s.settingsWin != nil {
		s.settingsWin.Show().Focus()
		return
	}
	s.settingsWin = s.app.Window.NewWithOptions(application.WebviewWindowOptions{Name: "settings", Title: appName + " Settings",
		Width: 760, Height: 560, URL: "/#settings", InitialPosition: application.WindowCentered})
	s.settingsWin.OnWindowEvent(events.Common.WindowClosing, func(*application.WindowEvent) { s.settingsWin = nil })
}

func (s *shell) openOnboarding() {
	if s.onboardingWin != nil {
		s.onboardingWin.Show().Focus()
		return
	}
	s.onboardingWin = s.app.Window.NewWithOptions(application.WebviewWindowOptions{Name: "onboarding", Title: "Welcome to " + appName,
		Width: 680, Height: 640, URL: "/#onboarding", InitialPosition: application.WindowCentered})
	s.onboardingWin.OnWindowEvent(events.Common.WindowClosing, func(*application.WindowEvent) { s.onboardingWin = nil })
}

func (s *shell) placeLauncher() {
	var scr *application.Screen
	if s.settingsData().Display != "primary" {
		if x, y, ok := cursorDIP(); ok {
			if cursorIsPhysical {
				scr = s.app.Screen.ScreenNearestPhysicalPoint(application.Point{X: x, Y: y})
			} else {
				scr = s.app.Screen.ScreenNearestDipPoint(application.Point{X: x, Y: y})
			}
		}
	}
	if scr == nil {
		scr = s.app.Screen.GetPrimary()
	}
	if scr == nil {
		s.launcher.Center()
		return
	}
	wa := scr.WorkArea
	s.launcher.SetPosition(wa.X+(wa.Width-width)/2, wa.Y+int(float64(wa.Height)*0.2))
}

func (s *shell) showLauncher() {
	s.perf.mu.Lock()
	s.perf.lastHotkeyAt = time.Now()
	at := s.perf.lastHotkeyAt.UnixMilli()
	s.perf.mu.Unlock()
	application.InvokeSync(func() {
		s.placeLauncher()
		s.launcher.Show().Focus()
	})
	s.launcher.EmitEvent("beacon:shown", map[string]int64{"at": at})
	if s.onboardingWin != nil {
		s.onboardingWin.EmitEvent("beacon:launcher-shown")
	}
}

func (s *shell) hideLauncher() {
	application.InvokeSync(func() {
		if s.launcher.IsVisible() {
			s.launcher.Hide()
		}
	})
}

func (s *shell) toggleLauncher() {
	visible := application.InvokeSyncWithResult(func() bool { return s.launcher.IsVisible() && s.launcher.IsFocused() })
	if visible {
		s.hideLauncher()
	} else {
		s.showLauncher()
	}
}

// handleBeaconURL handles beacon://toggle | show | hide | query?q=text (opened by other apps or the OS).
func (s *shell) handleBeaconURL(raw string) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "beacon" {
		return
	}
	action := u.Host
	if action == "" {
		action = strings.TrimLeft(u.Path, "/")
	}
	switch action {
	case "toggle":
		s.toggleLauncher()
	case "hide":
		s.hideLauncher()
	case "show", "query":
		s.showLauncher()
		if q := u.Query().Get("q"); action == "query" && q != "" {
			r := []rune(q)
			s.launcher.EmitEvent("beacon:set-query", string(r[:min(500, len(r))]))
		}
	}
}

// ---------- hotkey, tray, login item ----------

func (s *shell) registerHotkey() {
	accel := s.settingsData().Hotkey
	s.mu.Lock()
	old := s.hotkey.Accelerator
	s.mu.Unlock()
	if old != "" {
		s.app.GlobalShortcut.Unregister(old)
	}
	err := s.app.GlobalShortcut.Register(accel, s.toggleLauncher)
	st := hotkeyStatus{OK: err == nil, Accelerator: accel}
	if err != nil {
		if s.wayland {
			st.Message = `Global shortcuts aren't available here (Wayland). Bind your desktop's shortcut settings to the command "beacon toggle". See docs/PLATFORMS.md.`
		} else {
			st.Message = fmt.Sprintf(`"%s" couldn't be registered. Another app probably owns it; pick a different shortcut in Settings, or bind "beacon toggle" in your system shortcuts.`, accel)
		}
	}
	s.mu.Lock()
	s.hotkey = st
	s.mu.Unlock()
}

func (s *shell) createTray() {
	s.tray = s.app.SystemTray.New()
	if runtime.GOOS == "darwin" {
		s.tray.SetTemplateIcon(trayIcon(32))
	} else {
		s.tray.SetIcon(trayIcon(32))
	}
	s.tray.SetTooltip(appName)
	s.buildTrayMenu()
}

func (s *shell) buildTrayMenu() {
	m := s.app.NewMenu()
	m.Add("Show " + appName).OnClick(func(*application.Context) { s.showLauncher() })
	m.AddCheckbox("Pause clipboard history", s.settingsData().ClipboardPaused).OnClick(func(c *application.Context) {
		paused := c.ClickedMenuItem().Checked()
		s.settings.Update(func(d app.Settings) app.Settings { d.ClipboardPaused = paused; return d })
		s.be.Clip.SetPaused(paused)
		s.broadcastSettings()
	})
	m.Add("Settings…").OnClick(func(*application.Context) { s.openSettings() })
	m.Add("Run setup again…").OnClick(func(*application.Context) { s.openOnboarding() })
	m.AddSeparator()
	m.Add("Quit").OnClick(func(*application.Context) { s.app.Quit() })
	s.tray.SetMenu(m)
}

// setRunning shows how many scripts are running (they keep running when the launcher hides).
func (s *shell) setRunning(n int) {
	s.mu.Lock()
	s.running = n
	s.mu.Unlock()
	if s.tray == nil {
		return
	}
	tip := appName
	if n > 0 {
		plural := ""
		if n > 1 {
			plural = "s"
		}
		tip = fmt.Sprintf("%s: %d script%s running", appName, n, plural)
	}
	s.tray.SetTooltip(tip)
	if runtime.GOOS == "darwin" {
		label := ""
		if n > 0 {
			label = fmt.Sprintf(" %d", n)
		}
		s.tray.SetLabel(label)
	}
}

func (s *shell) applyLaunchAtLogin() {
	if s.e2e {
		return
	}
	if s.settingsData().LaunchAtLogin {
		s.app.Autostart.Enable()
	} else {
		s.app.Autostart.Disable()
	}
}

func (s *shell) broadcastSettings() { s.app.Event.Emit("beacon:settings", s.settingsData()) }

// confirm shows a native question dialog and waits for the answer.
func (s *shell) confirm(title, message, detail string) bool {
	ch := make(chan bool, 1)
	application.InvokeAsync(func() {
		d := s.app.Dialog.Warning().SetTitle(title).SetMessage(message + "\n\n" + detail)
		d.AddButton("Enable").OnClick(func() { ch <- true })
		cancel := d.AddButton("Cancel").OnClick(func() { ch <- false })
		d.SetDefaultButton(cancel).SetCancelButton(cancel)
		d.Show()
	})
	return <-ch
}

// ---------- status ----------

func median(a []float64) any {
	if len(a) == 0 {
		return nil
	}
	b := slices.Clone(a)
	slices.Sort(b)
	return b[len(b)/2]
}

func pct(a []float64, q float64) any {
	if len(a) == 0 {
		return nil
	}
	b := slices.Clone(a)
	slices.Sort(b)
	return b[min(len(b)-1, int(float64(len(b))*q))]
}

func (s *shell) status() map[string]any {
	s.perf.mu.Lock()
	defer s.perf.mu.Unlock()
	s.mu.Lock()
	hk := s.hotkey
	s.mu.Unlock()
	var worker any
	if s.perf.workerIndexed != nil {
		worker = s.perf.workerIndexed
	}
	files := s.be.FilesStatus()
	var last any
	if n := len(s.perf.shown); n > 0 {
		last = s.perf.shown[n-1]
	}
	return map[string]any{
		"app": appName, "version": s.o.Version, "platform": runtime.GOOS, "wayland": s.wayland, "hotkey": hk, "dataDir": s.o.DataDir,
		"perf": map[string]any{
			"coldStartMs": s.perf.coldStartMs, "worker": worker, "files": files,
			"hotkeyToVisibleMs":   map[string]any{"n": len(s.perf.shown), "p50": median(s.perf.shown), "last": last},
			"keystrokeToCommitMs": map[string]any{"n": len(s.perf.keystroke), "p50": median(s.perf.keystroke), "p95": pct(s.perf.keystroke, 0.95)},
			"keystrokeToPaintMs":  map[string]any{"n": len(s.perf.paint), "p50": median(s.perf.paint), "p95": pct(s.perf.paint, 0.95)},
			"rssMB":               rssMB(),
		},
	}
}

type e2eResult struct {
	value any
	err   string
}

func (s *shell) e2eHandler() func(string, string) (any, error) {
	if !s.e2e {
		return nil
	}
	return s.e2eEval
}

// e2eEval runs js (an async function body) in a window and returns its result.
func (s *shell) e2eEval(window, js string) (any, error) {
	var w *application.WebviewWindow
	switch window {
	case "launcher":
		w = s.launcher
	case "settings":
		w = s.settingsWin
	case "onboarding":
		w = s.onboardingWin
	}
	if w == nil {
		return nil, errors.New("no " + window + " window")
	}
	s.mu.Lock()
	if s.e2eWait == nil {
		s.e2eWait = map[int]chan e2eResult{}
	}
	s.e2eSeq++
	id := s.e2eSeq
	ch := make(chan e2eResult, 1)
	s.e2eWait[id] = ch
	s.mu.Unlock()
	w.ExecJS(fmt.Sprintf(`(async () => { let v = null, e = null; try { v = await (async () => { %s })() } catch (x) { e = String(x) } window.__beaconE2E(%d, v === undefined ? null : v, e) })()`, js, id))
	select {
	case r := <-ch:
		if r.err != "" {
			return nil, errors.New(r.err)
		}
		return r.value, nil
	case <-time.After(10 * time.Second):
		s.mu.Lock()
		delete(s.e2eWait, id)
		s.mu.Unlock()
		return nil, errors.New("timed out")
	}
}

func (s *shell) e2eDone(id int, v any, errMsg string) {
	s.mu.Lock()
	ch := s.e2eWait[id]
	delete(s.e2eWait, id)
	s.mu.Unlock()
	if ch != nil {
		ch <- e2eResult{v, errMsg}
	}
}
