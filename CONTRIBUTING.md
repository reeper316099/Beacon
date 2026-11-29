# Contributing

- `npm ci && npm run build:ui`, then `go test ./...`, `go vet ./...`, `npm run lint`, `go run ./cmd/bench`.
- Keep Beacon local-first: no telemetry, no network calls, no shell-string execution (`spawn(file, argv)` only).
- Never commit personal data. Fixtures must be synthetic; `go run ./cmd/guard` runs in CI.
- Do not copy the look, wording, icons or APIs of other launchers.
