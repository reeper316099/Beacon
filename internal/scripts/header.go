// Package scripts runs the user's Script Commands: header parsing, trust-on-first-use, interpreter
// selection, sandboxed environment, streaming output and the provider.
package scripts

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type OutputMode = string

var OutputModes = []string{"inline", "list", "copy", "silent", "terminal"}
var argTypes = []string{"text", "number", "choice", "file", "folder", "clipboard", "selection", "secret"}

type ArgSpec struct {
	Name     string   `json:"name"`
	Type     string   `json:"type"`
	Choices  []string `json:"choices,omitempty"`
	Optional bool     `json:"optional"`
	Default  *string  `json:"default,omitempty"`
	Prompt   string   `json:"prompt,omitempty"`
}

type Meta struct {
	Title      string    `json:"title,omitempty"`
	Desc       string    `json:"desc,omitempty"`
	Keyword    string    `json:"keyword,omitempty"`
	Icon       string    `json:"icon,omitempty"`
	Output     string    `json:"output"`
	Args       []ArgSpec `json:"args"`
	TimeoutSec float64   `json:"timeoutSec,omitempty"`
	Confirm    bool      `json:"confirm"`
	OS         []string  `json:"os,omitempty"`
	SSH        string    `json:"ssh,omitempty"`
	SaveOutput bool      `json:"saveOutput"` // save output into run history (off by default; scripts may print secrets)
	Stdin      string    `json:"stdin,omitempty"`
}

func EmptyMeta() Meta { return Meta{Output: "inline", Args: []ArgSpec{}} }

var argSpecRe = regexp.MustCompile(`^([A-Za-z_][\w-]*):([a-z]+)(?:\(([^)]*)\))?(\?)?(?:=("[^"]*"|\S+))?\s*(?:"([^"]*)")?\s*$`)

// ParseArgSpec parses one `@beacon.arg` value: `name:type(opts)?=default "prompt"`, e.g.
// `target:choice(nas,usb)=nas "Where to?"`, `note:text? "Optional note"`, `pw:secret`.
func ParseArgSpec(s string) (ArgSpec, bool) {
	m := argSpecRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil || !slices.Contains(argTypes, m[2]) {
		return ArgSpec{}, false
	}
	spec := ArgSpec{Name: m[1], Type: m[2], Optional: m[4] == "?"}
	if spec.Type == "choice" {
		for _, c := range strings.Split(m[3], ",") {
			if c = strings.TrimSpace(c); c != "" {
				spec.Choices = append(spec.Choices, c)
			}
		}
		if len(spec.Choices) == 0 {
			return ArgSpec{}, false
		}
	}
	// The optional groups: a present-but-empty default still counts ("=" followed by "").
	if idx := argSpecRe.FindStringSubmatchIndex(strings.TrimSpace(s)); idx[10] >= 0 {
		d := strings.TrimSuffix(strings.TrimPrefix(m[5], `"`), `"`)
		spec.Default = &d
		spec.Optional = true
	}
	spec.Prompt = m[6]
	return spec, true
}

var lineRe = regexp.MustCompile(`(?i)^\s*(?:#|//|--|;|::|REM\b|\*|/\*+|<!--|%)+\s*@beacon\.([a-z][a-z.-]*)\s*(.*?)\s*(?:\*/|-->)?\s*$`)
var boolRe = regexp.MustCompile(`(?i)^(true|yes|1|on)$`)
var sshAliasRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// apply sets one key/value from a header line or sidecar. Unknown keys are ignored.
func apply(m *Meta, key, value string) {
	switch strings.ToLower(key) {
	case "title":
		m.Title = value
	case "desc", "description":
		m.Desc = value
	case "keyword":
		if f := strings.Fields(value); len(f) > 0 {
			m.Keyword = f[0]
		} else {
			m.Keyword = ""
		}
	case "icon":
		m.Icon = value
	case "output":
		if v := strings.ToLower(value); slices.Contains(OutputModes, v) {
			m.Output = v
		}
	case "arg":
		if a, ok := ParseArgSpec(value); ok {
			m.Args = append(m.Args, a)
		}
	case "timeout":
		if n, err := strconv.ParseFloat(value, 64); err == nil && n > 0 && n <= 86_400 {
			m.TimeoutSec = n
		}
	case "confirm":
		m.Confirm = boolRe.MatchString(value)
	case "os":
		m.OS = nil
		for _, o := range strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' }) {
			m.OS = append(m.OS, strings.ToLower(o))
		}
	case "ssh":
		if sshAliasRe.MatchString(value) {
			m.SSH = value
		}
	case "save-output", "saveoutput":
		m.SaveOutput = boolRe.MatchString(value)
	case "stdin":
		if value == "clipboard" || value == "selection" {
			m.Stdin = value
		}
	}
}

// ParseHeader reads @beacon.* lines in any comment style (first 80 lines). Missing or bad headers fall
// back to defaults (the filename becomes the title).
func ParseHeader(text string) Meta {
	m := EmptyMeta()
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for _, l := range lines[:min(80, len(lines))] {
		if s := lineRe.FindStringSubmatch(l); s != nil {
			apply(&m, s[1], s[2])
		}
	}
	return m
}

// ParseSidecar reads `<script>.beacon.json` for languages without comments. Same keys; `args` is a
// list of spec strings.
func ParseSidecar(data []byte) (Meta, bool) {
	var v map[string]any
	if json.Unmarshal(data, &v) != nil || v == nil {
		return Meta{}, false
	}
	m := EmptyMeta()
	keys := make([]string, 0, len(v))
	for k := range v {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		switch val := v[k].(type) {
		case []any:
			if k == "args" {
				for _, a := range val {
					if s, ok := a.(string); ok {
						apply(&m, "arg", s)
					}
				}
			} else {
				parts := make([]string, len(val))
				for i, x := range val {
					parts[i] = fmt.Sprint(x)
				}
				apply(&m, k, strings.Join(parts, ","))
			}
		case string:
			apply(&m, k, val)
		case float64:
			apply(&m, k, strconv.FormatFloat(val, 'f', -1, 64))
		case bool:
			apply(&m, k, strconv.FormatBool(val))
		}
	}
	return m, true
}

// ReadMeta reads a script's metadata (sidecar first, then header) and its first 4 KB.
func ReadMeta(file string) (Meta, string) {
	data, err := os.ReadFile(file)
	if err != nil {
		return EmptyMeta(), ""
	}
	ext := filepath.Ext(file)
	if sc, err := os.ReadFile(strings.TrimSuffix(file, ext) + ".beacon.json"); err == nil {
		if m, ok := ParseSidecar(sc); ok {
			return m, head(data)
		}
	}
	return ParseHeader(string(data)), head(data)
}

func head(b []byte) string { return strings.ToValidUTF8(string(b[:min(4096, len(b))]), "�") }

var sepRunRe = regexp.MustCompile(`[_-]+`)

// TitleFromFile turns "backup_home-lab.sh" into "backup home lab".
func TitleFromFile(file string) string {
	b := filepath.Base(file)
	if t := strings.TrimSpace(sepRunRe.ReplaceAllString(strings.TrimSuffix(b, filepath.Ext(b)), " ")); t != "" {
		return t
	}
	return b
}
