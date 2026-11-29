# Go port

Beacon was rewritten in Go so it no longer needs Electron or Node at runtime. The desktop shell is
[Wails v3](https://v3.wails.io/), which uses the operating system's own webview (WebView2 on Windows,
WKWebView on macOS, WebKitGTK on Linux), so the React launcher UI is kept. Node is only needed at build
time, to bundle that UI.

The port ran in five phases. Until phase 5 the Go code lived in `go/` next to the TypeScript app; phase 5
moved it to the repository root and deleted the Electron app and the TypeScript engine. Each phase ended
with a report in this folder comparing the Go code with the TypeScript code it replaced, measured on the
same machine. **[Phase 5](phase-5.md) has the summary of the whole port.**

| Phase | Scope                                                                                      | Report                   |
| ----- | ------------------------------------------------------------------------------------------ | ------------------------ |
| 1     | Fuzzy matcher, search engine (parser, frecency, ranking, StableList, protocol), JSON store | [phase-1.md](phase-1.md) |
| 2     | Providers, app discovery, hub integrations                                                 | [phase-2.md](phase-2.md) |
| 3     | Script Commands, workflows, sandboxed extensions, loopback API, CLI                        | [phase-3.md](phase-3.md) |
| 4     | Wails v3 desktop shell: window, hotkey, tray, settings, the React UI on the Go engine      | [phase-4.md](phase-4.md) |
| 5     | Packaging, CI, e2e on the Go build, removal of Electron/Node runtime code                  | [phase-5.md](phase-5.md) |

## How things are measured

- **Speed:** the same synthetic workloads in both languages (`npm run bench`, `packages/core/bench/lean.ts`
  and `go run ./cmd/bench` generate identical items with the same seeded generator and run the same queries).
  The TypeScript side is in the git history: check out commit `76218b9` to run it.
- **Size:** source lines (non-test), memory held by the same data, and, from phase 4, the size of the
  shipped app and its idle memory.
- All numbers are from one Apple M2 laptop (Node 22.15, Go 1.27). They are indicative, not lab-grade:
  where a report says so, a figure is the median of three runs.
