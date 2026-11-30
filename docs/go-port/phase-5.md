# Phase 5: Go at the root, Electron and Node gone

## What changed

- **The Go code moved to the repository root** (`go/` → `.`): `cmd/`, `internal/`, `frontend/`, `sdk/`,
  `e2e/`. The module is still `beacon`.
- **The Electron app and the TypeScript engine were deleted:** `apps/desktop`, `packages/*`, the
  Playwright tests, electron-builder and Vitest. Nothing in Beacon runs on Node any more. Node is only
  used at build time, to bundle the React UI (`npm run build:ui`) and to lint and format it.
- **Packaging is `go run ./cmd/package`** instead of electron-builder:
  - macOS: a universal `.app` (arm64 + amd64 joined with `lipo`), signed ad hoc, in a `.dmg`. The
    `Info.plist` registers `beacon://` and hides the Dock icon.
  - Windows: an NSIS installer (Start menu entry, uninstaller, `beacon://` in the registry) and a
    portable `.exe`. The icon, version info and DPI manifest are added with go-winres.
  - Linux: `.deb` and `.rpm` (nfpm), which depend on GTK 4 and WebKitGTK 6 instead of bundling a
    browser, plus a `.tar.gz`. The AppImage is gone: it would have to bundle WebKitGTK, which takes
    away most of the size win.
- **CI** (`ci.yml`) has three jobs:
  - `ui`: lint, format, type-check and build the React UI.
  - `go`: `go vet`, `go test -race` and the query benchmark on Linux, macOS and Windows, plus the
    privacy guard (`go run ./cmd/guard`, the Go port of `guard.mjs`).
  - `e2e`: builds the real binary and drives it on all three systems (Linux under `xvfb-run`).
- **The end-to-end tests are Go** (`e2e/`, build tag `e2e`). They cover:
  - onboarding
  - the launcher (apps, files, calculator, snippets, clipboard history, aliases, pins)
  - settings that survive a restart
  - axe-core accessibility checks on the launcher and Settings
  - hotkey → visible timing
  - the local API's token and `Origin` checks

  They drive the app through the end-to-end hook (`POST /v1/e2e/eval`, only with `BEACON_E2E=1`).
  Locally nothing pops up and the clipboard is left alone unless you ask for it
  (`BEACON_E2E_VISIBLE=1`, `BEACON_E2E_CLIPBOARD=1`).

- **Release** (`release.yml`) builds from the tag on all three systems with the Go toolchain and
  publishes the installers with SHA-256 sums.
- **The docs** describe the Go app: architecture, developer guide, platform notes, extensions,
  providers, scripts and integrations.

The TypeScript benchmark sources were deleted with the engine. To re-run the TypeScript side of any
comparison in these reports, check out commit `76218b9` (the last one with both versions).

## The whole port: TypeScript/Electron vs Go

All numbers are from the same Apple M2 laptop. Phases 1–4 have the details and the method.

### Speed

| Measure                              | TypeScript / Electron | Go      | Go is       |
| ------------------------------------ | --------------------- | ------- | ----------- |
| Query over 50k items, p95            | 13.0 ms               | 7.6 ms  | 1.7× faster |
| File crawl (60,519 entries)          | 169.9 ms              | 58.4 ms | 2.9× faster |
| File search, median query            | 10.6 ms               | 5.6 ms  | 1.9× faster |
| Calculator, per expression           | 38.3 µs               | 3.2 µs  | 12× faster  |
| App discovery (168 apps)             | 90.8 ms               | 57.3 ms | 1.6× faster |
| CLI start-up (`beacon status`)       | 82.5 ms               | 12.0 ms | 6.9× faster |
| Extension sandbox, load an extension | 0.80 ms               | 0.37 ms | 2.2× faster |
| Script spawn and first output        | 1.67 ms               | 2.36 ms | 1.4× slower |
| App launch → ready (warm)            | 935 ms                | 170 ms  | 5.5× faster |
| App launch → ready (cold, first run) | 2,634 ms              | 533 ms  | 4.9× faster |

The one place Go is slower is starting a script: `os/exec` on macOS does a little more work per
spawn than Node's `child_process` (2.2 ms vs 1.6 ms for `/bin/echo` alone). That is under a millisecond on
top of an interpreter that takes tens of milliseconds to start.

### Size

| Measure                            | TypeScript / Electron | Go      | Go is         |
| ---------------------------------- | --------------------- | ------- | ------------- |
| App on disk (macOS, arm64)         | 299 MB                | 26.9 MB | 11× smaller   |
| Download (zipped app)              | 137.5 MB              | 10.2 MB | 13.5× smaller |
| Memory at idle, all processes      | 181 MB                | 98 MB   | 46 % less     |
| Memory held by the search index    | 48.6 MB               | 30.8 MB | 37 % less     |
| Memory held by the 60k-file index  | 71.6 MB               | 13.9 MB | 81 % less     |
| npm packages installed for a build | 649                   | 164     | 75 % fewer    |
| Source lines, engine + shell       | 12,163                | 16,230  | 33 % more     |
| Test lines (unit + end-to-end)     | 3,951                 | 3,972   | about equal   |

The UI is the same React code in both (1,903 lines under Electron, 2,484 now, because the matcher,
`StableList` and shared types it imported from the engine packages are vendored into
`frontend/src/lib`, plus the 63-line `bridge.ts`).

Go needs more lines for the same behaviour. Most of that is explicit error handling. The rest is the
things Electron and Node gave for free and Go has to do itself: tray, window placement, the
clipboard watcher and the per-OS bits behind them. The Go binary is still a tenth of the Electron
app's size, because it doesn't carry Chromium and Node: the UI runs in the operating system's own web
view.

## How it was checked

- `go vet`, `go test -race ./...` and the guard pass locally on macOS, and in CI on Linux, macOS and
  Windows.
- The end-to-end tests pass in full in CI on all three systems: real windows, the real clipboard, and
  Linux under a virtual display. Locally the tests that show windows or use the clipboard are
  skipped, by design.
- A universal DMG was built locally with `go run ./cmd/package -target darwin`.

### Hotkey → visible on CI

From `TestShowPerformance` (15 show/hide cycles through the local API, median), over the last four
green runs on GitHub's shared runners:

| System  | Hotkey → visible, p50 | Target       |
| ------- | --------------------- | ------------ |
| Linux   | 33–40 ms              | < 60 ms warm |
| macOS   | 37–63 ms              | < 60 ms warm |
| Windows | 65–77 ms              | < 60 ms warm |

Shared runners are noisy and have no GPU, so CI only enforces a 400 ms budget. The Electron build
measured 22–24 ms on the M2 laptop (`docs/PERFORMANCE.md`); it never reported per-system CI figures,
so there is no like-for-like comparison here. Windows is over the 60 ms target on CI and hasn't been
measured on real hardware.

### What the end-to-end tests caught

Running the full suite on all three systems found three bugs that unit tests couldn't:

- **Clipboard history on macOS and Linux** recorded nothing. The watcher read a baseline through the
  UI toolkit's clipboard from a background goroutine, which stalls on GTK 4 and was unreliable on
  macOS. Each platform's reader now handles the baseline itself; on Linux it reads the text with
  `wl-paste`/`xclip`, with a 2 s limit per call.
- **A `cb ` query typed right after a copy** could miss it for good, because the watcher polls. Recording
  an entry now re-runs the open query.
- **Accessibility on Linux:** the results list scrolled inside a plain wrapper, so axe reported a
  scrollable region keyboard users couldn't reach. The scrolling element is now the listbox itself
  (the combobox's popup, reached with the arrow keys).

## Not done / differences that remain

- **Clipboard images** are recorded on macOS only; Windows and Linux record text.
- **App icons on Windows** are letter icons; Electron could read a `.lnk`'s icon from the shell.
- **Linux** shows the launcher on the primary display, and global shortcuts don't work on Wayland
  (use `beacon toggle` from your desktop's shortcut settings, as before).
- **No AppImage**: see above.
- **Builds are unsigned**, as before. `docs/PLATFORMS.md` describes how to add signing.
