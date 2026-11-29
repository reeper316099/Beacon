package scripts

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

type Interpreter struct {
	File string
	Args []string // placed before the script path
}

type InterpreterConfig struct {
	ByExt    map[string]string // per-extension override, e.g. {".py": "/opt/venv/bin/python"}
	TSRunner []string          // runner for .ts files, e.g. ["tsx"] or ["bun"]
}

var ScriptExts = map[string]bool{}

func init() {
	for _, e := range strings.Fields(".py .js .mjs .cjs .ts .sh .bash .zsh .ps1 .bat .cmd .rb .pl") {
		ScriptExts[e] = true
	}
}

// FindInPath returns the full path of bin (or bin itself when it is a path), "" when missing.
func FindInPath(bin string) string {
	if strings.ContainsAny(bin, `/\`) {
		if _, err := os.Stat(bin); err == nil {
			return bin
		}
		return ""
	}
	p, err := exec.LookPath(bin)
	if err != nil {
		return ""
	}
	return p
}

var shebangRe = regexp.MustCompile(`^#!\s*(\S.*?)\s*\r?\n`)

func ParseShebang(head string) []string {
	m := shebangRe.FindStringSubmatch(head)
	if m == nil {
		return nil
	}
	parts := strings.Fields(m[1])
	if strings.HasSuffix(parts[0], "/env") {
		var rest []string
		for _, p := range parts[1:] {
			if p != "-S" {
				rest = append(rest, p)
			}
		}
		return rest
	}
	return parts
}

var defaults = map[string]struct {
	candidates []string
	args       []string
}{
	".py": {[]string{"python3", "python", "py"}, nil}, ".js": {[]string{"node"}, nil}, ".mjs": {[]string{"node"}, nil},
	".cjs": {[]string{"node"}, nil}, ".sh": {[]string{"bash", "sh"}, nil}, ".bash": {[]string{"bash"}, nil},
	".zsh": {[]string{"zsh"}, nil}, ".rb": {[]string{"ruby"}, nil}, ".pl": {[]string{"perl"}, nil},
	".ps1": {[]string{"pwsh", "powershell"}, []string{"-NoProfile", "-NonInteractive", "-File"}},
}

// ResolveInterpreter picks the program that runs a script. Precedence: shebang, then a configured
// override, then auto-detected defaults for the extension.
func ResolveInterpreter(scriptPath, head string, cfg InterpreterConfig, executable bool, goos string, find func(string) string) (Interpreter, error) {
	if find == nil {
		find = FindInPath
	}
	ext := strings.ToLower(filepath.Ext(scriptPath))
	if goos == "windows" && (ext == ".bat" || ext == ".cmd") {
		return Interpreter{"cmd.exe", []string{"/d", "/s", "/c"}}, nil
	}
	if she := ParseShebang(head); len(she) > 0 && (goos != "windows" || !strings.HasPrefix(she[0], "/")) {
		prog := she[0]
		if goos == "windows" {
			base := prog[strings.LastIndex(prog, "/")+1:]
			if f := find(base); f != "" {
				return Interpreter{f, she[1:]}, nil
			}
		} else if find(prog) != "" {
			return Interpreter{prog, she[1:]}, nil
		} else {
			return Interpreter{}, errors.New("shebang interpreter not found: " + prog)
		}
	}
	if o := cfg.ByExt[ext]; o != "" {
		f := strings.Fields(o)
		if p := find(f[0]); p != "" {
			return Interpreter{p, f[1:]}, nil
		}
		return Interpreter{}, errors.New("configured interpreter not found: " + f[0])
	}
	if ext == ".ts" {
		r := cfg.TSRunner
		if len(r) == 0 {
			r = []string{"tsx"}
		}
		if p := find(r[0]); p != "" {
			return Interpreter{p, r[1:]}, nil
		}
		return Interpreter{}, errors.New(`no TypeScript runner: set tsRunner (e.g. ["tsx"]) in config/scripts.json`)
	}
	if d, ok := defaults[ext]; ok {
		for _, c := range d.candidates {
			if p := find(c); p != "" {
				return Interpreter{p, d.args}, nil
			}
		}
		return Interpreter{}, errors.New("no interpreter found for " + ext + " (tried " + strings.Join(d.candidates, ", ") + ")")
	}
	if executable && goos != "windows" {
		return Interpreter{scriptPath, nil}, nil // runs itself
	}
	what := ext
	if what == "" {
		what = "this file"
	}
	return Interpreter{}, errors.New("don't know how to run " + what)
}

var internalEnvRe = regexp.MustCompile(`(?i)^(BEACON|ELECTRON)`)

// BuildEnv is a minimal environment: no Beacon internals, no tokens. Extra vars only via the allow-list.
func BuildEnv(allow, extraPath []string, getenv func(string) (string, bool), goos string, extra map[string]string) []string {
	if getenv == nil {
		getenv = os.LookupEnv
	}
	keys := []string{"PATH", "HOME", "USER", "LOGNAME", "LANG", "LC_ALL", "LC_CTYPE", "TMPDIR", "TZ", "SHELL"}
	if goos == "windows" {
		keys = append(keys, "SystemRoot", "SYSTEMROOT", "ComSpec", "PATHEXT", "USERPROFILE", "USERNAME", "APPDATA", "LOCALAPPDATA", "TEMP", "TMP", "windir")
	}
	out := map[string]string{}
	var order []string
	set := func(k, v string) {
		if _, ok := out[k]; !ok {
			order = append(order, k)
		}
		out[k] = v
	}
	for _, k := range append(keys, allow...) {
		if internalEnvRe.MatchString(k) {
			continue
		}
		if v, ok := getenv(k); ok {
			set(k, v)
		}
	}
	if len(extraPath) > 0 {
		parts := append([]string{}, extraPath...)
		if p := out["PATH"]; p != "" {
			parts = append(parts, p)
		}
		set("PATH", strings.Join(parts, string(os.PathListSeparator)))
	}
	for k, v := range extra {
		set(k, v)
	}
	set("TERM", "dumb")
	set("NO_COLOR", out["NO_COLOR"])
	env := make([]string, 0, len(order))
	for _, k := range order {
		env = append(env, k+"="+out[k])
	}
	return env
}

// ShQuote single-quotes a word for a POSIX shell (used only for `ssh host cmd...`, where the remote
// shell re-parses the command).
func ShQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// SafeCmdArg: cmd.exe re-parses arguments; anything that could be interpreted is refused.
var SafeCmdArg = regexp.MustCompile(`^[^&|<>^%"!()\r\n]*$`)
