// Package extensions runs third-party extensions: JavaScript in a separate, sandboxed process that can
// only reach the outside world through permission-checked ctx.* calls.
package extensions

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

type Permission struct {
	Kind  string   `json:"kind"` // clipboard.read | clipboard.write | notifications | storage | fs.read | fs.write | exec | network
	Scope string   `json:"scope,omitempty"`
	Bins  []string `json:"bins,omitempty"`
	Hosts []string `json:"hosts,omitempty"`
}

var simplePerms = []string{"clipboard.read", "clipboard.write", "notifications", "storage"}

var (
	binRe    = regexp.MustCompile(`^[A-Za-z0-9._/\\:-]{1,200}$`)
	hostRe   = regexp.MustCompile(`(?i)^(\*\.)?[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?$`)
	dblSepRe = regexp.MustCompile(`[^\\/][\\/]{2,}[^\\/]`)
	rootRe   = regexp.MustCompile(`^[\\/]+$`)
	driveRe  = regexp.MustCompile(`^[A-Za-z]:[\\/]?$`)
	winAbsRe = regexp.MustCompile(`^[A-Za-z]:[\\/]`)
	trailRe  = regexp.MustCompile(`[\\/]+$`)
)

// isAbsAnyOS accepts both POSIX and Windows absolute paths, so a manifest is judged the same on
// every OS.
func isAbsAnyOS(p string) bool {
	return strings.HasPrefix(p, "/") || strings.HasPrefix(p, `\`) || winAbsRe.MatchString(p) || filepath.IsAbs(p)
}

// ParsePermission parses a manifest permission string. Unknown or malformed permissions are rejected.
func ParsePermission(s string) (Permission, bool) {
	if slices.Contains(simplePerms, s) {
		return Permission{Kind: s}, true
	}
	kind, arg, ok := strings.Cut(s, ":")
	if !ok {
		return Permission{}, false
	}
	switch kind {
	case "fs.read", "fs.write":
		// A shape check that gives the same answer on every OS. Real resolution happens per platform
		// in the Grants.
		segs := regexp.MustCompile(`[\\/]`).Split(trailRe.ReplaceAllString(arg, ""), -1)
		if !isAbsAnyOS(arg) || slices.Contains(segs, "..") || slices.Contains(segs, ".") || dblSepRe.MatchString(arg) {
			return Permission{}, false
		}
		if rootRe.MatchString(arg) || driveRe.MatchString(arg) { // never the whole disk
			return Permission{}, false
		}
		return Permission{Kind: kind, Scope: trailRe.ReplaceAllString(arg, "")}, true
	case "exec":
		var bins []string
		for _, b := range strings.Split(arg, ",") {
			if b = strings.TrimSpace(b); b != "" {
				if !binRe.MatchString(b) || strings.Contains(b, "..") {
					return Permission{}, false
				}
				bins = append(bins, b)
			}
		}
		return Permission{Kind: kind, Bins: bins}, len(bins) > 0
	case "network":
		var hosts []string
		for _, h := range strings.Split(arg, ",") {
			if h = strings.ToLower(strings.TrimSpace(h)); h != "" {
				if !hostRe.MatchString(h) {
					return Permission{}, false
				}
				hosts = append(hosts, h)
			}
		}
		return Permission{Kind: kind, Hosts: hosts}, len(hosts) > 0
	}
	return Permission{}, false
}

func DescribePermission(p Permission) string {
	switch p.Kind {
	case "clipboard.read":
		return "Read your clipboard"
	case "clipboard.write":
		return "Write to your clipboard"
	case "notifications":
		return "Show notifications"
	case "storage":
		return "Keep its own small private storage"
	case "fs.read":
		return "Read files under " + p.Scope
	case "fs.write":
		return "Write files under " + p.Scope
	case "exec":
		return "Run these programs: " + strings.Join(p.Bins, ", ")
	case "network":
		return "Connect to: " + strings.Join(p.Hosts, ", ")
	}
	return p.Kind
}

type Command struct {
	Keyword string `json:"keyword"`
	Title   string `json:"title"`
}

type Manifest struct {
	ID          string
	Name        string
	Version     string
	APIVersion  int
	Main        string
	Description string
	Commands    []Command
	Permissions []Permission
	// PermissionStrings are the permissions exactly as written (shown to the user, hashed for re-consent).
	PermissionStrings []string
}

const MaxManifestBytes = 64 * 1024

var (
	extIDRe      = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,39}$`)
	versionRe    = regexp.MustCompile(`^\d+\.\d+\.\d+([-+][\w.]+)?$`)
	cmdKwRe      = regexp.MustCompile(`(?i)^[a-z0-9][a-z0-9_-]{0,19}$`)
	manifestKeys = []string{"id", "name", "version", "apiVersion", "main", "description", "commands", "permissions"}
)

func runeLen(s string) int { return len([]rune(s)) }

// ParseManifest validates manifest.json. A malicious manifest (path traversal, unknown permissions,
// unknown fields, oversized) is rejected.
func ParseManifest(text []byte) (Manifest, error) {
	if len(text) > MaxManifestBytes {
		return Manifest{}, errors.New("manifest too large")
	}
	var raw map[string]json.RawMessage
	if json.Unmarshal(text, &raw) != nil || raw == nil {
		return Manifest{}, errors.New("manifest is not valid JSON")
	}
	for k := range raw {
		if !slices.Contains(manifestKeys, k) {
			return Manifest{}, fmt.Errorf(": unrecognized key %q", k)
		}
	}
	var m struct {
		ID          *string   `json:"id"`
		Name        *string   `json:"name"`
		Version     *string   `json:"version"`
		APIVersion  *float64  `json:"apiVersion"`
		Main        *string   `json:"main"`
		Description *string   `json:"description"`
		Commands    []Command `json:"commands"`
		Permissions []string  `json:"permissions"`
	}
	dec := json.NewDecoder(bytes.NewReader(text))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return Manifest{}, fmt.Errorf("invalid manifest: %v", err)
	}
	switch {
	case m.ID == nil || !extIDRe.MatchString(*m.ID):
		return Manifest{}, errors.New("id: id must be 2-40 chars: a-z, 0-9, -")
	case m.Name == nil || *m.Name == "" || runeLen(*m.Name) > 60:
		return Manifest{}, errors.New("name: must be 1-60 characters")
	case m.Version == nil || !versionRe.MatchString(*m.Version):
		return Manifest{}, errors.New("version: invalid")
	case m.APIVersion == nil || *m.APIVersion != 1:
		return Manifest{}, errors.New("apiVersion: must be 1")
	case m.Main == nil || *m.Main == "" || runeLen(*m.Main) > 200:
		return Manifest{}, errors.New("main: required")
	case m.Description != nil && runeLen(*m.Description) > 300:
		return Manifest{}, errors.New("description: too long")
	case len(m.Commands) > 20:
		return Manifest{}, errors.New("commands: at most 20")
	case len(m.Permissions) > 20:
		return Manifest{}, errors.New("permissions: at most 20")
	}
	for i, c := range m.Commands {
		if !cmdKwRe.MatchString(c.Keyword) || c.Title == "" || runeLen(c.Title) > 80 {
			return Manifest{}, fmt.Errorf("commands.%d: invalid", i)
		}
	}
	main := *m.Main
	if isAbsAnyOS(main) || slices.Contains(regexp.MustCompile(`[\\/]`).Split(main, -1), "..") || !strings.HasSuffix(main, ".js") {
		return Manifest{}, errors.New("main must be a relative .js file inside the extension folder")
	}
	out := Manifest{ID: *m.ID, Name: *m.Name, Version: *m.Version, APIVersion: 1, Main: main, Commands: m.Commands,
		PermissionStrings: m.Permissions}
	if m.Description != nil {
		out.Description = *m.Description
	}
	if out.Commands == nil {
		out.Commands = []Command{}
	}
	if out.PermissionStrings == nil {
		out.PermissionStrings = []string{}
	}
	for _, s := range m.Permissions {
		if runeLen(s) > 500 {
			return Manifest{}, errors.New("permissions: too long")
		}
		p, ok := ParsePermission(s)
		if !ok {
			r := []rune(s)
			return Manifest{}, fmt.Errorf("unknown or invalid permission: %s", string(r[:min(80, len(r))]))
		}
		out.Permissions = append(out.Permissions, p)
	}
	return out, nil
}
