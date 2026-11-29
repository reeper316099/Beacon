# Phase 1: matcher, search engine, JSON store

## What was ported

| TypeScript                                  | Go                      |
| ------------------------------------------- | ----------------------- |
| `packages/matcher`                          | `go/internal/matcher`   |
| `packages/core` (+ `packages/shared` types) | `go/internal/core`      |
| `packages/jsonstore`                        | `go/internal/jsonstore` |
| `packages/core/bench/*.ts`                  | `go/cmd/bench`          |

Behaviour is kept, including the details that matter to the UI:

- **Matcher:** the same scoring constants, sparse DP, diacritic folding, multi-token AND and the lean
  prefiltered search with a time budget. It works on Unicode code points instead of UTF-16 units, which
  only differs for characters outside the Basic Multilingual Plane (e.g. emoji count as one position).
  Scratch buffers come from a pool, so it is safe to call from many goroutines at once (the TypeScript
  version relied on running in a single thread).
- **Engine:** every provider runs in its own goroutine with its own timeout; a provider that hangs is
  abandoned, never waited on; a panic in a provider becomes an error on its batch. Batches are
  ranked the same way (match × weight × frecency boost, deterministic tie-break).
- **Protocol:** the same JSON messages (`query`, `cancel`, `activate`, `pin`, `forget`, `script-run`,
  `script-cancel` → `batch`, `done`, …), the cancel-on-next-keystroke rule and the re-run on
  `invalidate()` that fixed the app-index race.
- **Frecency:** same decay, prefix lookup, per-item query cap and the same JSON shape on disk, so
  existing history carries over.
- **JSON store:** atomic tmp → fsync → rename writes, per-file lock, `schemaVersion` + migrations,
  rolling backups and corrupt-file quarantine with restore. Validation is a Go function instead of a
  zod schema.

Tests: every TypeScript test for these packages has a Go counterpart (the fast-check properties became
seeded random loops). All pass, also under `go test -race`. Coverage: matcher 96.8 %, core 76.4 %,
jsonstore 82.6 %. CI now has a `go` job on Linux, macOS and Windows.

## Speed

50,000 synthetic items, the same 12 queries × 5 rounds after a warm-up round (`npm run bench` vs
`go run ./cmd/bench`), and the lean matcher over plain strings:

| Workload                        | TypeScript | Go       | Go is       |
| ------------------------------- | ---------- | -------- | ----------- |
| Query p50 (50k items)           | 8.9 ms     | 4.9 ms   | 1.8× faster |
| Query p95 (50k items)           | 13.0 ms    | 7.6 ms   | 1.7× faster |
| Query p99 (50k items)           | 13.9 ms    | 7.9 ms   | 1.8× faster |
| Lean search p50, 50k strings    | 14.2 ms    | 6.8 ms   | 2.1× faster |
| Lean search p50, 300k strings   | 79.6 ms    | 37.8 ms  | 2.1× faster |
| Lean search worst, 300k strings | 200.3 ms   | 102.6 ms | 2.0× faster |

Query figures are the median of three runs; the lean TypeScript figures are from one run. Both are
under the 16 ms p95 budget, but one TypeScript run hit p95 15.9 ms and p99 54.8 ms (a GC pause); the
worst Go run's p99 was 9.4 ms.

## Size

| Measure                           | TypeScript | Go      | Go is        |
| --------------------------------- | ---------- | ------- | ------------ |
| Memory held by the 50k-item index | 48.6 MB    | 30.8 MB | 37 % smaller |
| Source lines (non-test)           | 1,275      | 1,727   | 35 % larger  |
| Test lines                        | 552        | 655     | 19 % larger  |

Go is more verbose (explicit error handling, no zod, hand-written JSON tags), so the source is larger;
what ships is what matters, and that comparison starts in phase 4 when there is a Go app to measure.

## Not done yet / known differences

- Nothing uses the Go code at runtime yet; the app still runs on Electron.
- Code points vs UTF-16: match positions for astral characters differ (see above). The renderer
  highlights by position, so phase 4 converts them or the UI indexes by code point.
