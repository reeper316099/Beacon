# Beacon v1.0.4

A local-first, keyboard-first command bar for Windows, macOS and Linux. No telemetry, no accounts, no network calls. **Builds are unsigned**: see "Installing (unsigned builds)" in `docs/PLATFORMS.md`.

## What's new: Beacon is now a Go app

Beacon was rewritten in Go on [Wails v3](https://v3.wails.io/). It no longer ships Electron or Node: the same React UI now runs in your operating system's own web view. Your data folder (settings, history, snippets, notes, scripts, workflows, extensions) carries over as is.

| On macOS (Apple silicon)   | v1.0.3 (Electron) | v1.0.4 (Go) |
| -------------------------- | ----------------- | ----------- |
| App size                   | 299 MB            | 26.9 MB     |
| Download                   | 137.5 MB          | 10.2 MB     |
| Memory at idle             | 181 MB            | 98 MB       |
| Launch → ready             | 935 ms            | 170 ms      |
| Search over 50k items, p95 | 13.0 ms           | 7.6 ms      |

Details and method: `docs/go-port/`.

Also in this release:

- Clipboard history shows a new copy in an open `cb ` search right away.
- Extensions run in a [goja](https://github.com/dop251/goja) sandbox, still one process per extension with default-deny permissions. Scaffold and test them with `beacon ext new` and `beacon ext dev`.
- Accessibility fix for the results list on Linux.

## Highlights

- **Summon anywhere**: Alt+Space / Option+Space (changeable, conflicts reported), < 60 ms to a typeable bar; Wayland users get `beacon toggle` for their compositor's shortcut settings.
- **Apps, files, calculator** (math, units, percent, dates, timezones), **clipboard history** (private by default), **snippets, notes, todos, timers, emoji, color, dev utilities, quicklinks, system commands, processes, bookmarks, SSH hosts**.
- **Hub for your own apps**: read-only search of Lorekeeper, Cipherkeep (copy command syntax), Worldloom (spoiler-safe) and Classpad (deadlines; grades never shown).
- **Script Commands**: point at a folder; output streams live in the launcher, with trust-on-first-use per script version, cancel/re-run, list mode, secret arguments and optional ssh remote runs.
- **Workflows** (no code) and **sandboxed extensions** (default-deny permissions, crash watchdog).
- **CLI**: `beacon toggle|show|hide|status|reload|query|run`.
- Calm, glassy UI with light/dark/system themes, accent colour, high-contrast mode, screen-reader semantics and a first-run setup wizard.

## Downloads

Windows: NSIS installer and portable `.exe` · macOS: universal `.dmg` · Linux: `.deb`, `.rpm` (need GTK 4 and WebKitGTK 6), `.tar.gz`. Verify with `SHA256SUMS.txt`. Windows needs the WebView2 runtime, which Windows 10 and 11 normally include.

## Known limits

- Unsigned builds (SmartScreen / Gatekeeper prompts; some antivirus false positives).
- No AppImage any more: it would have to bundle WebKitGTK. Use the `.deb`, `.rpm` or `.tar.gz`.
- Wayland: global shortcuts don't work; use `beacon toggle` from your desktop's shortcut settings.
- Clipboard images are recorded on macOS only; Windows and Linux record text.
- App icons on Windows are letter icons.
- On Linux the launcher opens on the primary display.
- Clipboard history is not encrypted at rest yet.
- Worldloom/Classpad/Lorekeeper/Cipherkeep don't handle `lorekeeper://`-style deep links yet; "Open" launches the app (shapes documented in `docs/INTEGRATIONS.md`).
