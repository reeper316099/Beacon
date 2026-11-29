# Phase 2: providers, app discovery, hub

## What was ported

| TypeScript                                                              | Go                       |
| ----------------------------------------------------------------------- | ------------------------ |
| `packages/providers` (everything except scripts, extensions, workflows) | `go/internal/providers`  |
| `packages/apps`                                                         | `go/internal/apps`       |
| `packages/providers/bench/providers.ts` (new)                           | `go/cmd/bench-providers` |

Ported providers: calculator (math, units, percentages, bases, dates, time zones, currency), colors,
developer utilities, system commands, processes, timers, quicklinks, emoji, files (crawler, index,
watcher, Spotlight/Everything/locate), SSH hosts, browser bookmarks (Chromium and Firefox), clipboard
history, snippets, notes, todos, pins, aliases and hotkey binding, and the hub with its four
read-only adapters (Lorekeeper, Cipherkeep, Worldloom, Classpad). App discovery covers macOS bundles,
Linux `.desktop` files and Windows Start Menu shortcuts plus packaged apps, with the per-root watcher.

Every TypeScript test for these modules has a Go counterpart, including the security ones: shell
metacharacters stay argv data, the calculator rejects every injection attempt, Worldloom never leaks a
spoiler-gated title (also checked end to end through the engine), Classpad never leaks a grade, and
Cipherkeep never reads lab write-ups or an encrypted vault. All pass, also under `go test -race`.
Coverage: providers 78.5 %, apps 71.4 %.

## Speed

Same machine, same data, median of three runs (each run is itself a median of five, except search
and the calculator). `go run ./cmd/bench-providers <tree>` vs
`node --import tsx packages/providers/bench/providers.ts <tree>`; the tree is 60,000 generated files
in 300 folders.

| Workload                             | TypeScript | Go      | Go is       |
| ------------------------------------ | ---------- | ------- | ----------- |
| App discovery (168 apps on this Mac) | 90.8 ms    | 57.3 ms | 1.6× faster |
| File crawl (60,519 entries)          | 169.9 ms   | 58.4 ms | 2.9× faster |
| File search, median of 10 queries    | 10.6 ms    | 5.6 ms  | 1.9× faster |
| File search, slowest query           | 23.9 ms    | 11.0 ms | 2.2× faster |
| Calculator, per expression           | 38.3 µs    | 3.2 µs  | 12× faster  |

The first Go calculator measurement was 7× _slower_ than TypeScript (276 µs). The profile showed why:
"5 km to mile" also looks like a time-zone conversion, and every failed zone lookup read the zone
database from disk. Lookups (misses included) are now cached.

## Size

| Measure                           | TypeScript | Go      | Go is        |
| --------------------------------- | ---------- | ------- | ------------ |
| Memory held by the 60k-file index | 71.6 MB    | 13.9 MB | 81 % smaller |
| Source lines (non-test)           | 4,976      | 6,424   | 29 % larger  |
| Test lines                        | 1,673      | 1,352   | 19 % smaller |

The file index is where the memory goes in the real app (the default cap is 100k files), so this is
the most important number in this phase.

## Behaviour changes

- **Calculator:** mathjs is replaced by a small evaluator: `+ - * / ^ % mod`, parentheses, implicit
  multiplication (`2pi`), `sqrt cbrt abs sin cos tan asin acos atan sinh cosh tanh exp ln log log10
log2 floor ceil round sign pow atan2 hypot min max sum`, and `pi e tau phi`. Unit conversion takes
  the form `<expression> <unit> to <unit>` over length, mass, time, speed, volume, area, data and
  temperature. Not supported any more: matrices, mixed-unit arithmetic (`5 km/h * 2 h`) and showing a
  bare quantity (`5 km`) as a result. There is nothing to sandbox: the evaluator only knows numbers.
- **Regex tester (`regex /…/ text`):** Go's RE2 engine runs in linear time, so there is no
  catastrophic backtracking to time out. JavaScript-only syntax (lookaround, backreferences) now gives
  an "unsupported pattern" error.
- **Time zones:** results read "Tue 7:00 AM JST" instead of "Tue 7:00 AM GMT+9". City names resolve
  against the IANA database, which is now built into the binary (so it works on Windows too).
- **macOS app discovery:** binary `Info.plist` files are parsed in-process instead of running
  `plutil` once per app.
- **Firefox bookmarks:** SQLite compiled to pure Go replaces sql.js (no cgo, no WebAssembly loader).
- **File watching:** fsnotify replaces chokidar, same shallow layout.

## Not done yet

- Script Commands, workflows and sandboxed extensions are phase 3.
- Nothing is wired into a running app yet; the Electron app still uses the TypeScript code.
