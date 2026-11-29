# Architecture

Beacon is one Go binary with a React UI, on [Wails v3](https://v3.wails.io/). The UI runs in the
operating system's own web view (WebKit on macOS, WebView2 on Windows, WebKitGTK on Linux), so no
browser engine ships with the app. Everything is local: no telemetry, no accounts, no network calls.

```
                    ┌──────────────────────────── beacon (one process) ──────────────────────────┐
 global hotkey ────▶│ shell (internal/desktop): hidden launcher window, tray, settings windows,   │
 beacon:// links    │ single instance, clipboard watcher, effects, local API 127.0.0.1 + token    │
 CLI (beacon …) ───▶│                                                                             │
                    │ backend (internal/app): engine, providers, frecency, file + app indexes,    │
                    │ scripts, workflows, extension host                                          │
                    └──────┬───────────────────────────┬──────────────────────────────┬──────────┘
        Wails calls +      │                           │ stdin/stdout JSON lines      │ exec(file, argv)
        events (Bridge)    ▼                           ▼                              ▼
              ┌─────────────────────┐      ┌───────────────────────────┐     scripts / programs
              │ web view: React UI  │      │ beacon __extension-host   │
              │ (frontend/), same   │      │ one per extension: goja   │
              │ code as before      │      │ sandbox, ctx.* host-checked│
              └─────────────────────┘      └───────────────────────────┘
```

```mermaid
flowchart LR
  UI["frontend/ (React)"] -- "Bridge.Send / Invoke" --> Shell["internal/desktop"]
  Shell -- "beacon:* events" --> UI
  Shell --> Backend["internal/app"]
  Backend --> Engine["internal/core"]
  Engine --> Providers["internal/providers, apps, scripts, workflows"]
  Backend --> Ext["internal/extensions"]
  Ext -- "JSON lines" --> Child["beacon __extension-host (goja)"]
  CLI["beacon status / query / run"] -- "HTTP + token" --> API["internal/api"]
  API --> Backend
```

## Layout

| Path                  | Purpose                                                                                              |
| --------------------- | ---------------------------------------------------------------------------------------------------- |
| `cmd/beacon`          | the binary: app, CLI (`toggle`, `query`, `run`, …), `ext new/dev`, extension host                    |
| `internal/matcher`    | fzf-style fuzzy scorer (boundary/camelCase/consecutive/prefix bonuses), lean search for big indexes  |
| `internal/core`       | result types, query parser, frecency, ranking, `StableList`, `SearchEngine`, the UI message protocol |
| `internal/jsonstore`  | atomic writes (tmp → fsync → rename), per-file lock, schema versions, corruption quarantine, backups |
| `internal/apps`       | app discovery for Windows/macOS/Linux, launch, incremental refresh                                   |
| `internal/providers`  | built-in providers (calculator, files, clipboard, snippets, bookmarks, SSH, hub adapters, …)         |
| `internal/scripts`    | Script Commands: headers, trust, interpreters, streaming runner, provider                            |
| `internal/workflows`  | JSON/YAML workflows                                                                                  |
| `internal/extensions` | manifests, permission grants, the host (crash backoff) and the goja sandbox                          |
| `internal/app`        | the backend: wires everything to the data folder (no GUI dependency)                                 |
| `internal/desktop`    | the Wails shell and the `Bridge` service the UI calls                                                |
| `internal/api`, `cli` | local control API and the CLI                                                                        |
| `frontend/`           | the React UI; `bridge.ts` implements `window.beacon` on Wails; built and embedded into the binary    |
| `sdk/`                | extension template and types, Script Command helpers (Node, Python, shell)                           |
| `e2e/`                | end-to-end tests that drive a built binary                                                           |
| `cmd/package`         | installers (dmg, NSIS + portable, deb/rpm/tar.gz)                                                    |

## The hot path

Keystroke → React → `MessagePort` (same as under Electron) → `bridge.ts` → `Bridge.Send` → the engine.
Providers run concurrently, each in its own goroutine with a timeout; a provider that hangs is
abandoned, never waited on. Results stream back **per provider** as Wails events. The UI merges them
with `StableList`, which never reorders rows at or above the selection (late results append; a
higher-scored duplicate upgrades its row in place). A new query cancels the previous one, and when an
index finishes building, the last query re-runs under the same id.

The launcher window is created hidden at start-up and only shown and hidden, never rebuilt. On macOS
it is a non-activating panel, so summoning it doesn't take focus away from your app's menu bar.

## Processes

- **beacon**: the app. Indexes, providers and the UI bridge share one process; goroutines keep slow
  work (crawling, app discovery) off the UI.
- **The web view's helper processes**, started by the OS web view.
- **One `beacon __extension-host` per enabled extension**: crash isolation, a memory limit and a
  restart watchdog. The extension's code runs in [goja](https://github.com/dop251/goja), a JavaScript
  engine in Go, with nothing but `module`, `exports` and a frozen `ctx` (see `docs/EXTENSIONS.md`).

## Side effects

Providers never touch the clipboard, browser or notifications directly; they ask the shell
(`core.Effects`), which performs a fixed set of operations with validation: http(s)-only URLs,
allow-listed deep-link schemes, absolute paths. Programs are always run as `exec(file, argv)`; there
is no shell-string execution anywhere.

## Storage

`<dataDir>` (`%APPDATA%\Beacon`, `~/Library/Application Support/Beacon`,
`$XDG_CONFIG_HOME|~/.config/Beacon`; override with `BEACON_DATA_DIR`) holds `config/` (hand-editable
JSON), `data/`, `scripts/`, `workflows/`, `extensions/`. Indexes live in the OS cache folder. The
files are the same as in the Electron versions, so an existing data folder keeps working. See
`docs/PRIVACY.md`.

## Local API

The standard library's HTTP server on `127.0.0.1` (ephemeral port), with a per-launch bearer token in
`runtime/api.json` (0600). Requests with an `Origin` header or a wrong `Host` are rejected (CSRF / DNS
rebinding). Used by the CLI (`toggle|show|hide|status|reload|query|run`); not on the search hot path.
With `BEACON_E2E=1` (tests only) it also runs JavaScript in a window for the end-to-end tests.
