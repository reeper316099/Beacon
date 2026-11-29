# Phase 4: the desktop app on Wails v3

## What was built

| Electron (TypeScript)                                                                               | Go                                             |
| --------------------------------------------------------------------------------------------------- | ---------------------------------------------- |
| `apps/desktop/src/worker/search.ts` (search worker)                                                 | `go/internal/app` (backend, no GUI dependency) |
| `apps/desktop/src/main/extensions.ts`                                                               | `go/internal/app/extmanager.go`                |
| `apps/desktop/src/main/index.ts`, `clipboardWatcher.ts`, `itemHotkeys.ts`, `icon.ts`, `settings.ts` | `go/internal/desktop` (Wails shell)            |
| `apps/desktop/src/preload/index.ts` (contextBridge)                                                 | `go/frontend/src/bridge.ts` + `desktop.Bridge` |
| `apps/desktop/src/renderer` (React)                                                                 | `go/frontend/src` (the same React code)        |

**The UI is the same React code.** `go/frontend` holds the renderer files unchanged except for one
added import (`./bridge`) and a Content-Security-Policy line for the Wails runtime. `bridge.ts` implements `window.beacon` on Wails calls and events, and it
hands the launcher the same `MessagePort` it had under Electron, relaying it to Go. The three
TypeScript packages the UI imported (the matcher for highlighting, `StableList` and the shared types)
are vendored into `go/frontend/src/lib`, so the UI no longer depends on the TypeScript engine. The
built UI is embedded into the binary (`go/frontend/embed.go`).

**The shell** does what Electron's main process did:

- a hidden, frameless launcher window that is always on top, placed on the cursor's display. On macOS
  it is a non-activating panel on every Space and over full-screen apps, so focus stays with your app.
- the tray menu, including the running-scripts count
- the global hotkey, with the same conflict and Wayland messages, and per-item hotkeys
- launch at login, through Wails' autostart manager
- a single instance, and `beacon://` links
- the Settings and Onboarding windows, the extension consent dialog, the folder picker
- the clipboard history watcher, which skips copies marked secret by password managers
- app icons, notifications, and the local API with the CLI

**The backend** wires every provider to the same files in the same data folder, so an existing
Beacon data folder works as is: settings, frecency, pins, aliases, snippets, notes, todos, clipboard
history, script trust, workflows, extensions and integration settings.

## How it was checked

- `go/internal/app` has a headless test. It covers a query typed before the app index is ready (the
  re-run fix from before the port), the file index, the calculator through the CLI path, and settings
  defaults.
- The packaged binary was run hidden with a test data folder and an apps fixture, and driven through
  the end-to-end hook (`POST /v1/e2e/eval`, only with `BEACON_E2E=1`), which runs JavaScript in the
  launcher. Typing "fire" showed Firefox plus matching files, `23*1.08` showed 24.84, and Enter on
  Safari recorded the launch and cleared the query. Enter on the calculator copied the result, the
  CLI answered, and the Settings APIs responded.
- The window was never shown during these checks, so hotkey → visible and keystroke → paint are not
  measured yet. Phase 5 adds them to the end-to-end tests on CI.

## Size and speed

Both apps were built for Apple silicon on the same Mac: `npm run pack` (electron-builder `--dir`) for
Electron, `go build -trimpath -ldflags "-s -w"` for Go. `go run ./cmd/measure-app` started each app
the same way: the same 60,000-file folder to index, the same app fixture and a fresh data folder.

"Ready" is the time from launch until the API answers and both the app index and the file index are
built. Memory is the private footprint (macOS `footprint`) of every process the app uses, measured
after 20 s idle. For the Go app that includes the WebKit helper processes macOS starts for its web
view. Each figure is the median of three runs; the first run of each was cold, which is why it was
slower.

| Measure                          | Electron | Go      | Go is         |
| -------------------------------- | -------- | ------- | ------------- |
| App on disk (arm64)              | 299 MB   | 26.9 MB | 11× smaller   |
| Download (zipped)                | 137.5 MB | 10.2 MB | 13.5× smaller |
| Memory at idle, all processes    | 181 MB   | 98 MB   | 46 % less     |
| Processes                        | 5        | 4       | one fewer     |
| Launch → ready (warm)            | 935 ms   | 170 ms  | 5.5× faster   |
| Launch → ready (first, cold run) | 2,634 ms | 533 ms  | 4.9× faster   |

The Go app does not ship a browser engine. It uses the operating system's web view (WebKit on macOS,
WebView2 on Windows 10/11, WebKitGTK on Linux), which is why it is so much smaller. On Linux, WebKitGTK
becomes a package dependency instead of being bundled.

The memory figure for Electron (181 MB) is lower than the ~205 MB in `docs/PERFORMANCE.md`, because
that number was taken with a 100,000-file index and all providers in use; both apps here had the same
60,000-file index.

## Not done yet / differences

- **Clipboard images** are recorded on macOS only for now. Windows and Linux record text; the
  Electron app recorded images there too.
- **App icons** come from the `.icns` file on macOS and from the icon theme on Linux. Windows shows
  letter icons; Electron could ask the shell for a `.lnk` icon.
- **Linux display placement** uses the primary display, because there is no portable way to read the
  cursor position.
- **`beacon://` links** need the URL scheme registered in the app bundle or installer, which is phase 5.
- Notifications use the system notification centre in a bundled app. An unbundled development build
  on macOS falls back to `osascript` (text passed as arguments).
