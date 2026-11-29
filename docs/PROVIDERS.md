# Providers

Everything searchable is a `core.Provider` (`internal/core/types.go`): built-ins, the sibling-app adapters, and extensions all use the same contract.

```go
type ProviderInfo struct {
	ID, Name, Icon string
	Triggers       []string      // e.g. "cb ", "snip ", "> "
	Mode           string        // "global" (contributes to the default list) or "prefix-only"
	Timeout        time.Duration // 0 = the engine's default
	Weight         float64       // 0 = 1
}

type Provider interface {
	Info() ProviderInfo
	Query(ctx context.Context, q ParsedQuery, pc *Context) ([]ResultItem, error) // ctx is cancelled by the next query
}

// Optional: Activate(ctx, itemID, actionID, pc) error · Forget(itemID) error (Ctrl/Cmd+Backspace) · Refresh(ctx) error
```

`ParsedQuery` = trigger prefix, free text, `key:value` filters (`type:` `in:` `ext:` `app:`), and `command` + `args` after a trigger. The parser is a pure, tested function.

**Ranking** = match score × provider weight × frecency boost (decayed per-(query-prefix, item) selection history; half-life configurable; resettable). Ties are deterministic. Items flagged `sensitive` (clipboard) are never shown in the default list.

## Built-in providers

| Provider                        | Trigger / how                                          | Notes                                                                                      |
| ------------------------------- | ------------------------------------------------------ | ------------------------------------------------------------------------------------------ |
| Apps                            | type a name                                            | Win Start Menu + UWP, macOS bundles, Linux `.desktop` (field codes, actions, Flatpak/Snap) |
| Files                           | 3+ chars, or `f `                                      | built-in index (100k default) or Spotlight / Everything / plocate; `ext: in: type:`        |
| Calculator                      | an expression                                          | math, units, bases, percent, date math, timezones; own parser, no eval                     |
| Clipboard                       | `cb `                                                  | text + images, dedupe, retention, pin, exclusions; never in the default list               |
| Snippets / Notes / Todos        | `snip ` `note ` `todo `                                | placeholders `{clipboard} {date:…} {cursor} {prompt:x}`; `due:today`                       |
| Quicklinks                      | `g ` `yt ` `gh ` …                                     | opens the browser, never fetches                                                           |
| System, Processes               | `lock`, `kill `                                        | per-OS argv; destructive ones confirm                                                      |
| Bookmarks, SSH                  | `bm `, `ssh `                                          | opt-in per browser profile; argv-only terminal launch                                      |
| Emoji, Color, Dev utils, Timers | `emoji `, `#ff8800`, `uuid`/`hash`/`jwt`…, `timer 25m` | all offline                                                                                |
| My apps hub                     | `lk ` `cmd ` `wl ` `cp `                               | read-only adapters (`docs/INTEGRATIONS.md`)                                                |
| Scripts / Workflows             | your keywords                                          | `docs/SCRIPTS.md`, `docs/EXTENSIONS.md`                                                    |
| Extensions                      | their keywords                                         | sandboxed; `ext` to manage                                                                 |

Each provider can be switched off in Settings → Providers (or `config/providers.json` → `{"disabled": ["clipboard"]}`).

## Writing a provider

1. Implement the interface in `internal/providers/` (embed `Live` for computed results: it remembers the last results so `Activate` can find the action).
2. Return `ResultItem`s with a primary `Action` (`copy`, `url`, `open`, `reveal`, `run`, `deeplink`, `custom`); mark anything dangerous `confirm: true`.
3. Register it in the provider list in `internal/app/backend.go`.
4. Test it with a `core.SearchEngine` and fake `Effects` (see `internal/providers/*_test.go`). No test may touch the network, the real clipboard or the user's files.
