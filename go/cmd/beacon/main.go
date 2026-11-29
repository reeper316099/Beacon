// Command beacon is the app, its CLI and its extension host in one binary:
//
//	beacon                       start the app (phase 4)
//	beacon toggle|show|hide|...  drive the running app (see internal/cli)
//	beacon __extension-host      internal: one sandboxed extension process
package main

import (
	"fmt"
	"os"

	"beacon/internal/cli"
	"beacon/internal/extensions"
)

// ExtensionHostArg starts the binary as an extension process. Not for people to run.
const ExtensionHostArg = "__extension-host"

func main() {
	args := os.Args[1:]
	switch {
	case len(args) > 0 && args[0] == ExtensionHostArg:
		extensions.ChildMain()
	case len(args) > 0 && cli.IsCommand(args[0]):
		os.Exit(cli.Run(args, os.Stdout, os.Stderr))
	case len(args) > 0:
		fmt.Fprintf(os.Stderr, "beacon: unknown command %q\n", args[0])
		cli.Run(nil, os.Stdout, os.Stderr)
		os.Exit(2)
	default:
		runApp()
	}
}
