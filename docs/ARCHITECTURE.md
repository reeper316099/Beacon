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



## Diagram

```mermaid
%% Generated by https://gitdiagram.com/reeper316099/beacon
flowchart TD

subgraph group_ui["Launcher UI"]
  node_launcher["Launcher View<br/>[App.tsx]"]
  node_ui_entry["UI Entry<br/>[main.tsx]"]
  node_ui_store["UI State<br/>[store.ts]"]
  node_script_panel["Script Panel<br/>[ScriptPanel.tsx]"]
  node_settings["Settings<br/>[Settings.tsx]"]
  node_settings_extras["Feature Settings<br/>[SettingsExtras.tsx]"]
  node_onboarding["Onboarding<br/>[Onboarding.tsx]"]
  node_ansi["ANSI Rendering<br/>[ansi.tsx]"]
  node_theme["Theme<br/>[theme.ts]"]
end

subgraph group_runtime["Search Runtime"]
  node_engine["Search Engine<br/>[engine.go]"]
  node_matcher["Query Matching<br/>[matcher.go]"]
  node_providers["Search Providers"]
end

subgraph group_features["Product Features"]
  node_apps["App Discovery<br/>[apps.go]"]
  node_scripts["Script Commands<br/>[manager.go]"]
  node_workflows["Workflows<br/>[workflows.go]"]
  node_extensions["Sandboxed Extensions<br/>[host.go]"]
  node_cli["CLI<br/>[cli.go]"]
end

subgraph group_platform["Desktop Platform"]
  node_bridge["UI Bridge<br/>[bridge.ts]"]
  node_desktop_bridge["Desktop Bridge<br/>[bridge.go]"]
  node_app_backend["App Backend<br/>[backend.go]"]
  node_app_entry["App Startup<br/>[main.go]"]
  node_local_data[("Local Data<br/>[jsonstore.go]")]
end

node_user(("User"))

node_user -->|"searches with"| node_launcher
node_ui_entry -->|"renders"| node_launcher
node_ui_entry -->|"renders"| node_onboarding
node_ui_entry -->|"renders"| node_settings
node_launcher -->|"uses state"| node_ui_store
node_launcher -->|"renders"| node_script_panel
node_launcher -->|"formats output"| node_ansi
node_script_panel -->|"uses state"| node_ui_store
node_script_panel -->|"renders output"| node_ansi
node_settings -->|"renders sections"| node_settings_extras
node_settings -->|"applies theme"| node_theme
node_onboarding -->|"applies theme"| node_theme
node_launcher -->|"requests desktop actions"| node_bridge
node_bridge -->|"invokes service"| node_desktop_bridge
node_user -->|"runs commands"| node_scripts
node_user -->|"uses workflows"| node_workflows
node_user -->|"uses extensions"| node_extensions
node_user -->|"uses CLI"| node_cli
node_engine -->|"queries providers"| node_providers
node_user -->|"searches apps"| node_apps

click node_launcher "https://github.com/reeper316099/beacon/blob/main/frontend/src/App.tsx"
click node_ui_entry "https://github.com/reeper316099/beacon/blob/main/frontend/src/main.tsx"
click node_ui_store "https://github.com/reeper316099/beacon/blob/main/frontend/src/store.ts"
click node_script_panel "https://github.com/reeper316099/beacon/blob/main/frontend/src/ScriptPanel.tsx"
click node_settings "https://github.com/reeper316099/beacon/blob/main/frontend/src/Settings.tsx"
click node_settings_extras "https://github.com/reeper316099/beacon/blob/main/frontend/src/SettingsExtras.tsx"
click node_onboarding "https://github.com/reeper316099/beacon/blob/main/frontend/src/Onboarding.tsx"
click node_ansi "https://github.com/reeper316099/beacon/blob/main/frontend/src/ansi.tsx"
click node_theme "https://github.com/reeper316099/beacon/blob/main/frontend/src/theme.ts"
click node_bridge "https://github.com/reeper316099/beacon/blob/main/frontend/src/bridge.ts"
click node_desktop_bridge "https://github.com/reeper316099/beacon/blob/main/internal/desktop/bridge.go"
click node_app_backend "https://github.com/reeper316099/beacon/blob/main/internal/app/backend.go"
click node_app_entry "https://github.com/reeper316099/beacon/blob/main/cmd/beacon/main.go"
click node_engine "https://github.com/reeper316099/beacon/blob/main/internal/core/engine.go"
click node_matcher "https://github.com/reeper316099/beacon/blob/main/internal/matcher/matcher.go"
click node_providers "https://github.com/reeper316099/beacon/tree/main/internal/providers"
click node_apps "https://github.com/reeper316099/beacon/blob/main/internal/apps/apps.go"
click node_scripts "https://github.com/reeper316099/beacon/blob/main/internal/scripts/manager.go"
click node_workflows "https://github.com/reeper316099/beacon/blob/main/internal/workflows/workflows.go"
click node_extensions "https://github.com/reeper316099/beacon/blob/main/internal/extensions/host.go"
click node_cli "https://github.com/reeper316099/beacon/blob/main/internal/cli/cli.go"
click node_local_data "https://github.com/reeper316099/beacon/blob/main/internal/jsonstore/jsonstore.go"

classDef toneNeutral fill:#f8fafc,stroke:#334155,stroke-width:1.5px,color:#0f172a
classDef toneBlue fill:#dbeafe,stroke:#2563eb,stroke-width:1.5px,color:#172554
classDef toneAmber fill:#fef3c7,stroke:#d97706,stroke-width:1.5px,color:#78350f
classDef toneMint fill:#dcfce7,stroke:#16a34a,stroke-width:1.5px,color:#14532d
classDef toneRose fill:#ffe4e6,stroke:#e11d48,stroke-width:1.5px,color:#881337
classDef toneIndigo fill:#e0e7ff,stroke:#4f46e5,stroke-width:1.5px,color:#312e81
classDef toneTeal fill:#ccfbf1,stroke:#0f766e,stroke-width:1.5px,color:#134e4a
class node_launcher,node_ui_entry,node_ui_store,node_script_panel,node_settings,node_settings_extras,node_onboarding,node_ansi,node_theme,node_user toneBlue
class node_engine,node_matcher,node_providers toneAmber
class node_apps,node_scripts,node_workflows,node_extensions,node_cli toneMint
class node_bridge,node_desktop_bridge,node_app_backend,node_app_entry,node_local_data toneRose
```
