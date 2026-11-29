// Phase-3 benchmark of the TypeScript runtime pieces (compare: go run ./cmd/bench-runtime).
// Run: node --expose-gc --import tsx packages/providers/bench/runtime.ts
import { execFileSync } from 'node:child_process'
import { performance } from 'node:perf_hooks'
import { AnsiSanitizer, buildEnv, runProcess } from '../src/scripts'
import { createSandbox } from '../src/extensions/sandbox-entry'

const med = (a: number[]) => [...a].sort((x, y) => x - y)[Math.floor(a.length / 2)]!
const gc = (globalThis as { gc?: () => void }).gc!
const echo = execFileSync(process.platform === 'win32' ? 'where' : 'which', ['echo'])
  .toString()
  .split('\n')[0]!
  .trim()

let ds: number[] = []
for (let i = 0; i < 40; i++) {
  const t = performance.now()
  await runProcess({
    file: echo,
    args: ['hello'],
    env: buildEnv(),
    timeoutMs: 5000,
    maxOutput: 1 << 20,
    onOutput: () => {},
  }).promise
  if (i >= 5) ds.push(performance.now() - t)
}
console.log(`script run (echo): median ${med(ds).toFixed(2)}ms`)

const line = '\x1b[32mok\x1b[0m line with \x1b]0;title\x07 some text and \x1b[2K cursor codes\n'
const big = line.repeat(Math.floor((1 << 20) / line.length))
let t = performance.now()
for (let i = 0; i < 10; i++) {
  const s = new AnsiSanitizer()
  for (let j = 0; j < big.length; j += 4096) s.push(big.slice(j, j + 4096))
  s.flush()
}
console.log(
  `ansi sanitize: ${((10 * big.length) / 1e6 / ((performance.now() - t) / 1000)).toFixed(1)} MB/s`,
)

const code = `module.exports = { query: async (q, ctx) => { const out = []; for (let i = 0; i < 20; i++) out.push({ id: String(i), title: q.text + ' ' + i, primary: { id: 'c', title: 'Copy', kind: 'copy', payload: { text: 'x' } } }); return out } }`
const onCall = async () => '{"ok":true,"value":null}'
await (await createSandbox({ code, onCall })).invoke('query', [{ text: 'module warm-up' }]) // loads the WASM module once
ds = []
gc()
const before = process.memoryUsage().heapUsed + process.memoryUsage().arrayBuffers
const keep = []
for (let i = 0; i < 10; i++) {
  t = performance.now()
  const s = await createSandbox({ code, onCall })
  await s.invoke('query', [{ text: 'warm' }])
  ds.push(performance.now() - t)
  keep.push(s)
}
console.log(`extension cold start (load + first query): median ${med(ds).toFixed(2)}ms`)
gc()
const after = process.memoryUsage().heapUsed + process.memoryUsage().arrayBuffers
console.log(`extension sandbox memory: ${((after - before) / 1e6 / 10).toFixed(2)}MB each`)
ds = []
for (let i = 0; i < 300; i++) {
  t = performance.now()
  await keep[0]!.invoke('query', [{ text: 'q' }])
  ds.push(performance.now() - t)
}
console.log(`extension query (20 items): median ${med(ds).toFixed(2)}ms`)
for (const s of keep) s.dispose()
