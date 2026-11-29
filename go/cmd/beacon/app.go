package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"beacon/frontend"
	"beacon/internal/cli"
	"beacon/internal/desktop"
	"beacon/internal/extensions"
)

// version is set at build time (-ldflags "-X main.version=1.2.3").
var version = "dev"

// cacheDir is the OS cache folder (safe to delete): index caches live here, not in the data folder.
func cacheDir() string {
	if d := os.Getenv("BEACON_CACHE_DIR"); d != "" {
		return d
	}
	base, err := os.UserCacheDir()
	if err != nil {
		base = os.TempDir()
	}
	return filepath.Join(base, "Beacon")
}

func runApp() {
	if !frontend.Built() {
		fmt.Fprintln(os.Stderr, "beacon: the UI is not built: run `npm run build -w @beacon/frontend` first")
		os.Exit(1)
	}
	exe, err := os.Executable()
	if err != nil {
		exe = os.Args[0]
	}
	err = desktop.Run(desktop.Options{
		DataDir:        cli.DataDir(),
		CacheDir:       cacheDir(),
		Version:        version,
		Assets:         frontend.Dist(),
		SpawnExtension: extensions.SpawnChild(exe, ExtensionHostArg),
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "beacon:", err)
		os.Exit(1)
	}
	_ = runtime.GOOS
}
