# Developer guide

## Setup

Go 1.26+ and Node 20.11+ (Node only builds the UI; the app doesn't need it). On Linux, install the GTK 4 and
WebKitGTK 6 development packages (`libgtk-4-dev libwebkitgtk-6.0-dev` on Debian/Ubuntu).

```bash
npm ci && npm run build:ui     # bundle the React UI into frontend/dist (embedded into the binary)
go run ./cmd/beacon            # run the app
npm run dev:ui                 # Vite dev server for UI work
go test ./...                  # unit and property tests
go vet ./... && npm run lint && npm run typecheck && go run ./cmd/guard
go run ./cmd/bench             # 50k-item query latency (budget p95 < 16 ms)
go run ./cmd/measure-app       # app size, start-up and idle memory
```

The UI must be built once before `go build` or `go test ./...`, since the binary embeds `frontend/dist`.
Keep dependencies pure Go where possible (SQLite is `ncruces/go-sqlite3`, the extension sandbox is goja);
cgo is only used by Wails itself.

## Conventions

- **Never** execute shell strings: `exec.Command(file, argv...)`; arguments are data. The UI never calls `eval` / `new Function` (lint errors).
- Logs must not contain queries, clipboard contents, file names or note text.
- Tests use synthetic fixtures only. Per-OS adapters get fake `.desktop` trees, `.app` bundles, `places.sqlite` files, etc.
- Frecency/time logic takes an injected clock. Provider tests use a fake `Effects`.
- No personal data in the repo: `go run ./cmd/guard` (also in CI) fails on home paths, keys, tracked `private-fixtures/` files, and on any string in your untracked `.git/guard-deny.txt`.

## End-to-end tests

`e2e/` (build tag `e2e`) drives a **built** binary: real windows, real UI.

```bash
go build -o /tmp/beacon ./cmd/beacon
BEACON_E2E_BIN=/tmp/beacon go test -tags e2e -count=1 ./e2e
```

Each test starts the app with `BEACON_E2E=1` (which swaps "open" effects and app launches for a JSONL log and lets the
test run JavaScript in a window over the local API), `BEACON_APPS_FIXTURE` for fake apps and its own
`BEACON_DATA_DIR` / `BEACON_CACHE_DIR`. By default nothing pops up and your clipboard is left alone: tests that show
windows need `BEACON_E2E_VISIBLE=1`, and the clipboard checks need `BEACON_E2E_CLIPBOARD=1` (CI sets both).
The accessibility test uses `node_modules/axe-core` (`npm ci`).

## Releasing

1. Update `docs/RELEASE_NOTES.md`.
2. `git tag v1.0.4 && git push --tags`. The **Release** workflow builds Windows (NSIS + portable), macOS (universal dmg) and Linux (deb, rpm, tar.gz) with `go run ./cmd/package`, then publishes a GitHub release with SHA-256 sums. The version comes from the tag. Builds are **unsigned** (see `docs/PLATFORMS.md`).
