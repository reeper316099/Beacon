package main

import (
	"fmt"
	"os"
)

// runApp starts the desktop app. The Wails shell arrives in phase 4 of the port (docs/go-port).
func runApp() {
	fmt.Fprintln(os.Stderr, "beacon: the Go desktop app is not ready yet (docs/go-port); the CLI works: beacon toggle|show|hide|status|reload|query|run")
	os.Exit(1)
}
