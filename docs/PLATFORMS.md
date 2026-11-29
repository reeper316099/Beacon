# Platform notes

## Global shortcut

Default `Alt+Space` (Option+Space on macOS), changeable in Settings. If registration fails (another app owns it) Beacon says so and suggests an alternative.

### Wayland

Global shortcuts generally don't work on Wayland: apps can't grab keys there. Beacon detects Wayland (`XDG_SESSION_TYPE=wayland` / `WAYLAND_DISPLAY`) and says so in Settings. Bind a shortcut in your desktop to the CLI instead:

```bash
beacon toggle
```

- GNOME: Settings → Keyboard → Custom Shortcuts → command `beacon toggle`.
- KDE: System Settings → Shortcuts → Add Command.
- Sway: `bindsym Alt+space exec beacon toggle`
- Hyprland: `bind = ALT, SPACE, exec, beacon toggle`

The CLI reads `<dataDir>/runtime/api.json` (port + per-launch token, mode 0600) and calls the loopback API.

## Window effects

macOS: translucent backdrop. Windows 11: acrylic. Linux: a translucent window if your compositor supports transparency, otherwise a solid themed surface; glass is off by default there and can be turned on in Settings.

## Wayland window shadow

Frameless windows can get GTK shadows on Wayland; Beacon draws its own rounded surface, so turning glass off gives the cleanest result there.

## macOS permissions

Indexing Home touches Desktop/Documents/Downloads; macOS asks for permission the first time and blocks that folder's read until you answer (we read a few folders at once so the rest of the crawl continues). Grant it, or remove those roots in `config/files.json`.

## Files: external sources

`config/files.json` → `"source"`: `builtin` (default), `spotlight` (macOS `mdfind -name`), `everything` (Windows `es.exe`), `locate` (`plocate`/`locate`). Queries are passed as a single argv element.

## Bookmarks

Opt-in per profile via `bm ` (nothing is read until you enable a profile). Chromium-family (Chrome, Edge, Brave, Vivaldi, Chromium) read the Bookmarks JSON. Firefox's `places.sqlite` is copied to a temp dir and read with a pure-Go SQLite (no native library); recent bookmarks still in Firefox's write-ahead log may not appear until Firefox checkpoints. No history is read.

## SSH

`ssh ` lists hosts from `~/.ssh/config` (Include supported; wildcard hosts ignored). Connecting opens a terminal with `ssh <alias>` (argv; on macOS via Terminal + AppleScript with the alias strictly validated). Set `config/terminal.json` → `{"command": ["kitty"]}` to use another terminal. Private keys are never read.

## Installing (unsigned builds)

Release builds are **not code-signed** yet. Expect these one-time prompts:

- **Windows**: SmartScreen shows "Windows protected your PC" → _More info_ → _Run anyway_. Antivirus products occasionally flag unsigned apps; the build is reproducible from source and SHA-256 sums are published with each release.
- **macOS**: Gatekeeper blocks the first launch. Right-click the app → _Open_, or run `xattr -dr com.apple.quarantine /Applications/Beacon.app`. Beacon is a menu-bar app (no Dock icon). macOS may ask for Accessibility permission only if you enable optional features that need it (paste-to-previous-app is not enabled in v0.1).
- **Linux**: `.deb`/`.rpm` install normally; the `.tar.gz` holds the binary, a `.desktop` file and the icon. On Wayland follow the shortcut section above.

### Adding signing later

- **Windows**: add a code-signing certificate as repository secrets and run `signtool sign` on `build/Beacon.exe` (before `cmd/package`) and on the installer in `.github/workflows/release.yml`.
- **macOS**: `cmd/package` signs ad hoc (`codesign -s -`). Swap in a Developer ID Application identity with `--options runtime`, then notarize the `.dmg` with `xcrun notarytool submit --wait` and `xcrun stapler staple` (secrets: the certificate, `APPLE_ID`, an app-specific password, `APPLE_TEAM_ID`).
- **Linux**: optionally GPG-sign the checksums file.

## Launch at login and tray

Tray / menu-bar icon: Show, Pause clipboard history, Settings, Run setup again, Quit. "Launch at login" is a setting; macOS may refuse it for unsigned apps (harmless, logged once).
