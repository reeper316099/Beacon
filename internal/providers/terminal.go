package providers

import (
	"errors"
	"regexp"
	"strings"
)

type TerminalConfig struct {
	// Command is the Linux/other argv prefix that runs the rest as a command, e.g. ["kitty"] or
	// ["gnome-terminal", "--"].
	Command []string `json:"command,omitempty"`
}

// SafeHost matches host/alias names we are willing to hand to a terminal: no spaces, quotes or
// shell metacharacters.
var SafeHost = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._@:-]*$`)

var safeWord = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)

// TerminalRun builds argv that opens a terminal running argv. No shell strings; the one place text
// reaches a script language is the macOS AppleScript, so every word is validated first.
func TerminalRun(goos string, argv []string, cfg TerminalConfig) (Run, error) {
	if len(argv) == 0 {
		return Run{}, errors.New("empty command")
	}
	if len(cfg.Command) > 0 {
		return Run{File: cfg.Command[0], Args: append(append([]string{}, cfg.Command[1:]...), argv...)}, nil
	}
	switch goos {
	case "darwin":
		for _, a := range argv {
			if !SafeHost.MatchString(a) && !safeWord.MatchString(a) {
				return Run{}, errors.New("unsafe argument for Terminal")
			}
		}
		line := strings.Join(argv, " ")
		return Run{File: "osascript", Args: []string{"-e", `tell application "Terminal" to activate`,
			"-e", `tell application "Terminal" to do script "` + line + `"`}}, nil
	case "windows":
		return Run{File: "wt.exe", Args: argv}, nil
	}
	return Run{File: "x-terminal-emulator", Args: append([]string{"-e"}, argv...)}, nil
}

// TerminalHere opens a terminal with its working directory set to dir.
func TerminalHere(goos, dir string, cfg TerminalConfig) Run {
	if len(cfg.Command) > 0 {
		return Run{File: cfg.Command[0], Args: cfg.Command[1:], Cwd: dir}
	}
	switch goos {
	case "darwin":
		return Run{File: "open", Args: []string{"-a", "Terminal", dir}}
	case "windows":
		return Run{File: "wt.exe", Args: []string{"-d", dir}}
	}
	return Run{File: "x-terminal-emulator", Args: []string{}, Cwd: dir}
}
