# Phase 3: Script Commands, workflows, extensions, API, CLI

## What was ported

| TypeScript                                    | Go                                   |
| --------------------------------------------- | ------------------------------------ |
| `packages/providers/src/scripts`              | `go/internal/scripts`                |
| `packages/providers/src/workflows.ts`         | `go/internal/workflows`              |
| `packages/providers/src/extensions`           | `go/internal/extensions`             |
| `apps/desktop/src/main/api.ts` (Fastify)      | `go/internal/api` (standard library) |
| `apps/desktop/cli/beacon.mjs` (a Node script) | `go/internal/cli` + `go/cmd/beacon`  |
| (new) `packages/providers/bench/runtime.ts`   | `go/cmd/bench-runtime`               |

- **Script Commands:** header and sidecar parsing, arg specs and validation, trust-on-first-use by
  content hash with a diff of what changed, interpreter resolution (shebang → override → defaults),
  the minimal environment (no Beacon or Electron variables, no tokens), streaming output through the
  ANSI sanitizer, the `@@beacon` SDK control lines, timeouts, the output cap, killing the whole process
  tree, SSH runs with the script on stdin, list mode, headless runs for aliases/hotkeys/CLI, run
  history (metadata only), scaffolding and the folder watcher.
- **Workflows:** JSON and YAML files with the same validation rules, the same step kinds, values
  substituted as data (URL values encoded), no shell anywhere.
- **Extensions:** manifest validation (strict, same rules), the default-deny permission gate with
  symlink-safe path scopes, the host with per-call capability checks, output sanitising, crash
  recovery with backoff, and the `ext` admin and per-extension providers.
- **API and CLI:** same routes, same protections (loopback only, per-launch token compared in constant
  time, no `Origin`, `Host` must be the loopback address, body limits), same `runtime/api.json`.

`go/cmd/beacon` is now the one binary: `beacon` starts the app (phase 4), `beacon toggle|show|hide|
status|reload|query|run` is the CLI, and `beacon __extension-host` is an internal mode used for
extension processes.

All TypeScript tests for these modules are ported. They pass, also under `go test -race`. That
includes the security ones:

- shell metacharacters stay argument data
- secrets are never stored or logged
- an approval for an old hash doesn't authorise an edited script
- every sandbox escape attempt fails
- the time and memory limits stop runaway code
- permissions are enforced per call

One extra test starts a real extension child process. Coverage: scripts 72.2 %, workflows 82.5 %,
extensions 73.0 %, api 86.7 % (the CLI is tested through the API test).

## The extension sandbox changed engine

The TypeScript app ran extensions in QuickJS compiled to WebAssembly, inside an Electron utility
process. The Go app runs them in [goja](https://github.com/dop251/goja), a JavaScript engine written in
Go, inside a separate `beacon __extension-host` process per extension. That process gets an empty
environment, its own process group, a Go memory limit, and talks to Beacon only over stdin/stdout.
Inside the engine there is still nothing but the standard library and the frozen `ctx` object:
no `process`, `require`, `fetch`, timers or WebAssembly. Run time is bounded by an interrupt; memory by
a heap watchdog plus the process limit.

goja implements ES2017-and-later features such as `async`/`await`, classes, destructuring and spread,
which is what the extension SDK uses. Newer syntax that goja lacks fails at load time with a clear
"extension failed to load" error.

## Speed

Same machine, median of three runs. `go run ./cmd/bench-runtime` vs
`node --expose-gc --import tsx packages/providers/bench/runtime.ts`.

| Workload                                        | TypeScript | Go       | Go is         |
| ----------------------------------------------- | ---------- | -------- | ------------- |
| CLI start-up (`beacon status`, app not running) | 82.5 ms    | 12.0 ms  | 6.9× faster   |
| ANSI sanitizer throughput                       | 118 MB/s   | 170 MB/s | 1.4× faster   |
| Extension sandbox: load + first query           | 0.80 ms    | 0.37 ms  | 2.2× faster   |
| Extension query returning 20 items              | 0.14 ms    | 0.13 ms  | about equal   |
| Start a script and collect its output (`echo`)  | 1.67 ms    | 2.36 ms  | 1.4× _slower_ |

The script start-up difference is Go's own process spawning on macOS (`exec.Command("/bin/echo").Run()`
alone takes 2.2 ms, Node's `spawn` 1.6 ms); the runner adds nothing measurable. It is 0.7 ms on top of
a script whose interpreter takes tens of milliseconds to start, so it is not worth working around.
The TypeScript sandbox figure excludes the one-time WebAssembly module load.

## Size

| Measure                                     | TypeScript                             | Go                         |
| ------------------------------------------- | -------------------------------------- | -------------------------- |
| What the CLI needs to run                   | a Node.js install (222 MB binary here) | nothing: it is in `beacon` |
| Sandbox engine shipped                      | QuickJS WASM + wrapper, 3.8 MB         | goja, compiled in          |
| HTTP server for the API                     | Fastify, 3.7 MB                        | standard library           |
| The whole `beacon` binary so far (stripped) | –                                      | 15.5 MB                    |
| Source lines (non-test)                     | 3,170                                  | 4,716 (49 % larger)        |
| Test lines                                  | 1,234                                  | 1,278                      |

The 15.5 MB binary already contains everything from phases 1–3: the engine, every provider, SQLite
for Firefox bookmarks, the YAML parser, the JavaScript engine, the API and the CLI. Phase 4 adds the
window, the UI and Wails, and compares the finished app with the Electron build.

## Behaviour changes

- The CLI no longer needs Node installed; `beacon` is the CLI.
- Extension memory is limited per process (64 MB Go limit, sandbox watchdog at 32 MB of growth)
  rather than by QuickJS's allocator; the user-facing behaviour (the call fails, the extension is
  restarted if its process dies) is the same.
