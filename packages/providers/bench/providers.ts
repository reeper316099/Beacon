// Phase-2 benchmark of the TypeScript providers (compare: go run ./cmd/bench-providers <tree>).
// Run: node --expose-gc --import tsx packages/providers/bench/providers.ts <dir with many files>
import { execFile } from 'node:child_process'
import { performance } from 'node:perf_hooks'
import { discoverApps } from '@beacon/apps'
import { calculate, crawl, makeIgnore, FileIndex } from '../src/index'
const exec = (f: string, a: string[]) =>
  new Promise<string | undefined>((res) =>
    execFile(f, a, { maxBuffer: 16 << 20 }, (e, o) => res(e ? undefined : o)),
  )
const convertPlist = (p: string) => exec('plutil', ['-convert', 'xml1', '-o', '-', p])
const med = (a: number[]) => [...a].sort((x, y) => x - y)[Math.floor(a.length / 2)]!
const gc = (globalThis as { gc?: () => void }).gc!
let ds: number[] = []
let n = 0
for (let i = 0; i < 5; i++) {
  const t = performance.now()
  n = (await discoverApps(process.platform as 'darwin', { convertPlist })).length
  ds.push(performance.now() - t)
}
console.log(`apps: ${n} found, discovery median ${med(ds).toFixed(1)}ms`)
const root = process.argv[2]!
ds = []
let entries: Awaited<ReturnType<typeof crawl>> | null = []
gc()
const before = process.memoryUsage().heapUsed
for (let i = 0; i < 5; i++) {
  entries = null
  const t = performance.now()
  entries = await crawl({ roots: [root], ignore: makeIgnore(), maxFiles: 1_000_000 })
  ds.push(performance.now() - t)
}
console.log(`crawl: ${entries!.length} entries, median ${med(ds).toFixed(1)}ms`)
const idx = new FileIndex()
idx.set(entries!)
entries = null
gc()
console.log(`file index heap: ${((process.memoryUsage().heapUsed - before) / 1e6).toFixed(1)}MB`)
ds = []
for (const q of [
  'rep',
  'inv',
  'chr',
  'alpha beta',
  'ph pdf',
  'zzzz',
  'dsgn bdg',
  'term 12',
  'notes md',
  'backup',
]) {
  idx.search(q, 100, Infinity)
  const t = performance.now()
  idx.search(q, 100, Infinity)
  ds.push(performance.now() - t)
}
console.log(`file search: median ${med(ds).toFixed(1)}ms, max ${Math.max(...ds).toFixed(1)}ms`)
const exprs = [
  '23*1.08',
  'sqrt(144)+2^10',
  '15% of 80',
  '5 km to mile',
  '100 fahrenheit to celsius',
  '(1+2)*3/7',
  '255 to hex',
  'chrome',
]
const now = new Date()
for (const e of exprs) calculate(e, now)
const t = performance.now()
const rounds = 2000
for (let i = 0; i < rounds; i++) for (const e of exprs) calculate(e, now)
console.log(
  `calc: ${(((performance.now() - t) * 1000) / (rounds * exprs.length)).toFixed(2)}µs per expression`,
)
