// Command beacon is the app, its CLI and its extension host in one binary:
//
//	beacon                       start the app (phase 4)
//	beacon toggle|show|hide|...  drive the running app (see internal/cli)
//	beacon ext new <folder> [name]   scaffold an extension
//	beacon ext dev <folder> <query>  run an extension locally in the app's sandbox
//	beacon __extension-host      internal: one sandboxed extension process
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"beacon/internal/cli"
	"beacon/internal/extensions"
	"beacon/internal/sdkdev"
)

// ExtensionHostArg starts the binary as an extension process. Not for people to run.
const ExtensionHostArg = "__extension-host"

func main() {
	args := os.Args[1:]
	if len(args) > 0 && args[0] != ExtensionHostArg {
		attachConsole()
	}
	switch {
	case len(args) > 0 && args[0] == ExtensionHostArg:
		extensions.ChildMain()
	case len(args) > 0 && args[0] == "ext":
		os.Exit(extCommand(args[1:]))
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

func extCommand(args []string) int {
	usage := "usage: beacon ext new <folder> [Display Name]\n       beacon ext dev <extension-folder> \"<query>\""
	if len(args) < 2 {
		fmt.Fprintln(os.Stderr, usage)
		return 2
	}
	switch args[0] {
	case "new":
		dir := args[1]
		id := strings.Trim(nonID.ReplaceAllString(strings.ToLower(filepath.Base(dir)), "-"), "-")
		name := strings.Join(args[2:], " ")
		if name == "" {
			name = id
		}
		if err := sdkdev.Scaffold(dir, id, name); err != nil {
			fmt.Fprintln(os.Stderr, "beacon ext new:", err)
			return 1
		}
		fmt.Printf("Created %s. Try: beacon ext dev %s \"hello\"\n", dir, dir)
	case "dev":
		if _, err := sdkdev.RunDev(args[1], strings.Join(args[2:], " "), func(s string) { fmt.Println(s) }); err != nil {
			fmt.Fprintln(os.Stderr, "beacon ext dev:", err)
			return 1
		}
	default:
		fmt.Fprintln(os.Stderr, usage)
		return 2
	}
	return 0
}

var nonID = regexp.MustCompile(`[^a-z0-9-]+`)
