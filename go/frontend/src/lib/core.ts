// The UI side of the engine protocol (go/internal/core/protocol.go) and the StableList the launcher
// merges batches with (go/internal/core/stablelist.go has the same rules).
import type { ResultItem } from './shared'

/** Messages UI → engine. */
export type ClientMessage =
  | { type: 'query'; id: number; text: string }
  | { type: 'cancel'; id: number }
  | { type: 'pin'; id: number; item: ResultItem }
  | {
      type: 'script-run'
      runId: string
      scriptId: string
      args?: Record<string, string>
      trustHash?: string
      confirmed?: boolean
      selection?: string
    }
  | { type: 'script-cancel'; runId: string }
  | { type: 'forget'; id: number; providerId: string; itemId: string; frecencyKey?: string }
  | {
      type: 'activate'
      id: number
      providerId: string
      itemId: string
      actionId?: string
      /** Query text at selection time, for frecency. */
      query: string
      frecencyKey?: string
    }

/** Messages engine → UI. */
export type ServerMessage =
  | { type: 'batch'; id: number; providerId: string; items: ResultItem[]; error?: string }
  | { type: 'done'; id: number }
  | { type: 'activated'; id: number; ok: boolean; error?: string }
  | { type: 'pinned'; id: number; pinned: boolean }
  | { type: 'script-event'; runId: string; event: Record<string, unknown> }
  | { type: 'forgotten'; id: number }

/** Deterministic ordering: score desc, then provider id, then id. */
export function compareResults(a: ResultItem, b: ResultItem): number {
  if (a.score !== b.score) return b.score - a.score
  if (a.providerId !== b.providerId) return a.providerId < b.providerId ? -1 : 1
  return a.id < b.id ? -1 : a.id > b.id ? 1 : 0
}

/**
 * Result list that never reorders under the cursor. The first batch is sorted freely; later batches
 * are merged only into the region after the selection, so rows at or above the selected row never
 * move. A higher-scored duplicate (same provider + id) replaces its row in place.
 */
export class StableList {
  items: ResultItem[] = []

  clear(): void {
    this.items = []
  }

  merge(batch: ResultItem[], selectedIndex: number): void {
    const key = (i: ResultItem) => i.providerId + '\0' + i.id
    const at = new Map(this.items.map((i, n) => [key(i), n]))
    const fresh: ResultItem[] = []
    for (const it of batch) {
      const n = at.get(key(it))
      if (n === undefined) {
        fresh.push(it)
        at.set(key(it), -1) // later duplicates within the same batch are dropped
      } else if (n >= 0 && it.score > (this.items[n] as ResultItem).score) this.items[n] = it
    }
    const keep = Math.max(0, selectedIndex + 1)
    const head = this.items.slice(0, keep)
    const tail = this.items.slice(keep).concat(fresh).sort(compareResults)
    this.items = head.concat(tail)
  }
}
