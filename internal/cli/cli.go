// Package cli drives the running app over its local API. It is built into the beacon binary:
//
//	beacon toggle|show|hide|status|reload
//	beacon query <text...> [--json]
//	beacon run <script> [-- args...]
package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"beacon/internal/api"
)

var simple = map[string][2]string{
	"toggle": {"POST", "toggle"}, "show": {"POST", "show"}, "hide": {"POST", "hide"}, "reload": {"POST", "reload"}, "status": {"GET", "status"},
}

// IsCommand reports whether args[0] is a CLI command (otherwise the binary starts the app).
func IsCommand(cmd string) bool {
	_, ok := simple[cmd]
	return ok || cmd == "query" || cmd == "run" || cmd == "help" || cmd == "--help" || cmd == "-h"
}

// DataDir is where the app keeps its data (BEACON_DATA_DIR overrides it).
func DataDir() string {
	if d := os.Getenv("BEACON_DATA_DIR"); d != "" {
		return d
	}
	h, _ := os.UserHomeDir()
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(h, "Library", "Application Support", "Beacon")
	case "windows":
		if a := os.Getenv("APPDATA"); a != "" {
			return filepath.Join(a, "Beacon")
		}
		return filepath.Join(h, "Beacon")
	}
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "Beacon")
	}
	return filepath.Join(h, ".config", "Beacon")
}

const usage = "usage: beacon toggle|show|hide|status|reload\n       beacon query <text...> [--json]\n       beacon run <script> [-- args...]"

// Run executes one CLI command and returns the process exit code.
func Run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || !IsCommand(args[0]) || strings.HasPrefix(args[0], "-") || args[0] == "help" {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	cmd, rest := args[0], args[1:]
	b, err := os.ReadFile(filepath.Join(DataDir(), "runtime", "api.json"))
	var info api.Info
	if err != nil || json.Unmarshal(b, &info) != nil {
		fmt.Fprintln(stderr, "Beacon is not running (no runtime/api.json).")
		return 1
	}
	client := &http.Client{Timeout: 60 * time.Second}
	call := func(method, path string, body any, out any) error {
		var rd io.Reader
		if body != nil {
			j, _ := json.Marshal(body)
			rd = bytes.NewReader(j)
		}
		req, _ := http.NewRequest(method, fmt.Sprintf("http://127.0.0.1:%d/v1/%s", info.Port, path), rd)
		req.Header.Set("Authorization", "Bearer "+info.Token)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := client.Do(req)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			return fmt.Errorf("HTTP %d", res.StatusCode)
		}
		return json.NewDecoder(res.Body).Decode(out)
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "beacon %s failed: %v\n", cmd, err)
		return 1
	}
	switch {
	case simple[cmd] != [2]string{}:
		var out any
		if err := call(simple[cmd][0], simple[cmd][1], nil, &out); err != nil {
			return fail(err)
		}
		if cmd == "status" {
			j, _ := json.MarshalIndent(out, "", "  ")
			fmt.Fprintln(stdout, string(j))
		}
	case cmd == "query":
		asJSON := slices.Contains(rest, "--json")
		text := strings.Join(slices.DeleteFunc(slices.Clone(rest), func(a string) bool { return a == "--json" }), " ")
		var out struct {
			Items []map[string]any `json:"items"`
		}
		if err := call("POST", "query", map[string]string{"text": text}, &out); err != nil {
			return fail(err)
		}
		if asJSON {
			j, _ := json.MarshalIndent(out.Items, "", "  ")
			fmt.Fprintln(stdout, string(j))
			break
		}
		for _, i := range out.Items {
			line := fmt.Sprint(i["title"])
			if s, _ := i["subtitle"].(string); s != "" {
				line += "  —  " + s
			}
			fmt.Fprintf(stdout, "%s  [%v]\n", line, i["provider"])
		}
	case cmd == "run":
		if len(rest) == 0 || rest[0] == "--" {
			fmt.Fprintln(stderr, usage)
			return 2
		}
		script := rest[0]
		var sargs []string
		if dd := slices.Index(rest, "--"); dd >= 0 {
			sargs = rest[dd+1:]
		} else {
			sargs = rest[1:]
		}
		if sargs == nil {
			sargs = []string{}
		}
		var r struct {
			OK       bool   `json:"ok"`
			ExitCode *int   `json:"exitCode"`
			Output   string `json:"output"`
			Error    string `json:"error"`
		}
		if err := call("POST", "run", map[string]any{"script": script, "args": sargs}, &r); err != nil {
			return fail(err)
		}
		if r.Output != "" {
			if !strings.HasSuffix(r.Output, "\n") {
				r.Output += "\n"
			}
			io.WriteString(stdout, r.Output)
		}
		if r.Error != "" {
			fmt.Fprintln(stderr, r.Error)
		}
		switch {
		case r.OK:
			return 0
		case r.ExitCode != nil && *r.ExitCode > 0:
			return *r.ExitCode
		}
		return 1
	}
	return 0
}
