package providers

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"

	"beacon/internal/core"
	"beacon/internal/matcher"
)

type SshHost struct {
	Alias        string
	HostName     string
	User         string
	Port         string
	IdentityFile string
}

func home() string {
	h, _ := os.UserHomeDir()
	return h
}

// globToRegexp turns * and ? within one name into a regexp.
func globToRegexp(g string) *regexp.Regexp {
	var b strings.Builder
	b.WriteString("^")
	for _, c := range g {
		switch c {
		case '*':
			b.WriteString(".*")
		case '?':
			b.WriteString(".")
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	return regexp.MustCompile(b.String())
}

// expandInclude is a minimal glob for Include lines: * and ? within the last path segment.
func expandInclude(pattern, baseDir string) []string {
	p := pattern
	switch {
	case strings.HasPrefix(p, "~"):
		p = filepath.Join(home(), p[1:])
	case !filepath.IsAbs(p):
		p = filepath.Join(baseDir, p)
	}
	if !strings.ContainsAny(p, "*?") {
		return []string{p}
	}
	dir := filepath.Dir(p)
	re := globToRegexp(filepath.Base(p))
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		if re.MatchString(e.Name()) {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	slices.Sort(out)
	return out
}

var (
	sshLineRe    = regexp.MustCompile(`^(\S+?)(?:\s*=\s*|\s+)(.+)$`)
	sshCommentRe = regexp.MustCompile(`\s+#.*$`)
	sshQuotedRe  = regexp.MustCompile(`^"(.*)"$`)
)

// ParseSshConfig parses an ssh_config (and its Includes). Wildcard/negated Host patterns are
// ignored. Private keys are never read; IdentityFile is only shown as a path.
func ParseSshConfig(file string) []SshHost { return parseSshConfig(file, 0, map[string]bool{}) }

func parseSshConfig(file string, depth int, seen map[string]bool) []SshHost {
	if depth > 5 || seen[file] {
		return nil
	}
	seen[file] = true
	data, err := os.ReadFile(file)
	if err != nil {
		return nil
	}
	var hosts []*SshHost
	var cur []*SshHost
	for _, raw := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		m := sshLineRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		key := strings.ToLower(m[1])
		val := strings.TrimSpace(sshQuotedRe.ReplaceAllString(sshCommentRe.ReplaceAllString(m[2], ""), "$1"))
		switch key {
		case "include":
			for _, pat := range strings.Fields(val) {
				for _, f := range expandInclude(pat, filepath.Join(home(), ".ssh")) {
					for _, h := range parseSshConfig(f, depth+1, seen) {
						h := h
						hosts = append(hosts, &h)
					}
				}
			}
		case "host":
			cur = nil
			for _, h := range strings.Fields(val) {
				if !strings.ContainsAny(h, "*?!") && SafeHost.MatchString(h) {
					cur = append(cur, &SshHost{Alias: h})
				}
			}
			hosts = append(hosts, cur...)
		case "match":
			cur = nil
		default:
			for _, h := range cur {
				set := func(p *string) {
					if *p == "" {
						*p = val
					}
				}
				switch key {
				case "hostname":
					set(&h.HostName)
				case "user":
					set(&h.User)
				case "port":
					set(&h.Port)
				case "identityfile":
					set(&h.IdentityFile)
				}
			}
		}
	}
	out := make([]SshHost, len(hosts))
	for i, h := range hosts {
		out[i] = *h
	}
	return out
}

var bracketHostRe = regexp.MustCompile(`^\[(.+)\]:\d+$`)

// ParseKnownHosts returns host names from known_hosts (plain entries only; hashed ones are skipped).
func ParseKnownHosts(file string) []string {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || strings.HasPrefix(f[0], "#") || strings.HasPrefix(f[0], "|") || strings.HasPrefix(f[0], "@") {
			continue
		}
		for _, h := range strings.Split(f[0], ",") {
			name := bracketHostRe.ReplaceAllString(h, "$1")
			if SafeHost.MatchString(name) && !seen[name] {
				seen[name] = true
				out = append(out, name)
			}
		}
	}
	return out
}

type aliasPayload struct {
	Alias string `json:"alias"`
}

type SshProvider struct {
	*Live
	ConfigPath        string
	GOOS              string
	Terminal          func() TerminalConfig
	IncludeKnownHosts bool

	mu    sync.RWMutex
	hosts []SshHost
}

func NewSsh(configPath string, terminal func() TerminalConfig, includeKnownHosts bool) *SshProvider {
	if configPath == "" {
		configPath = filepath.Join(home(), ".ssh", "config")
	}
	if terminal == nil {
		terminal = func() TerminalConfig { return TerminalConfig{} }
	}
	p := &SshProvider{ConfigPath: configPath, GOOS: runtime.GOOS, Terminal: terminal, IncludeKnownHosts: includeKnownHosts,
		Live: &Live{ProviderInfo: core.ProviderInfo{ID: "ssh", Name: "SSH hosts", Mode: core.ModePrefixOnly, Weight: 1, Triggers: []string{"ssh ", "ssh"}}}}
	p.Compute = p.compute
	p.Custom = p.custom
	return p
}

func (p *SshProvider) Refresh(context.Context) error {
	hosts := ParseSshConfig(p.ConfigPath)
	if p.IncludeKnownHosts {
		have := map[string]bool{}
		for _, h := range hosts {
			have[h.Alias] = true
		}
		for _, n := range ParseKnownHosts(filepath.Join(filepath.Dir(p.ConfigPath), "known_hosts")) {
			if !have[n] {
				hosts = append(hosts, SshHost{Alias: n})
			}
		}
	}
	p.mu.Lock()
	p.hosts = hosts
	p.mu.Unlock()
	return nil
}

func (p *SshProvider) compute(ctx context.Context, q core.ParsedQuery, _ *core.Context) ([]core.ResultItem, error) {
	p.mu.RLock()
	empty := len(p.hosts) == 0
	p.mu.RUnlock()
	if empty {
		p.Refresh(ctx)
	}
	p.mu.RLock()
	hosts := p.hosts
	p.mu.RUnlock()
	var found []SshHost
	if q.Text != "" {
		var idx matcher.Index[SshHost]
		for _, h := range hosts {
			idx.Add(strings.Join([]string{h.Alias, h.HostName, h.User}, " "), h)
		}
		for _, r := range idx.Search(q.Text, 30) {
			found = append(found, r.Item)
		}
	} else {
		found = hosts[:min(30, len(hosts))]
	}
	out := make([]core.ResultItem, len(found))
	for i, h := range found {
		target := h.HostName
		if target == "" {
			target = h.Alias
		}
		if h.User != "" {
			target = h.User + "@" + target
		}
		if h.Port != "" {
			target += ":" + h.Port
		}
		out[i] = Item(p.ID, core.ResultItem{ID: "ssh:" + h.Alias, Title: h.Alias, Subtitle: target, Kind: "ssh", Score: float64(500 - i),
			Primary: core.Action{ID: "connect", Title: "ssh " + h.Alias, Kind: core.KindCustom, Payload: aliasPayload{h.Alias}},
			Actions: []core.Action{CopyAction("ssh "+h.Alias, "Copy ssh command")}})
	}
	return out, nil
}

func (p *SshProvider) custom(a core.Action, _ core.ResultItem, _ *core.Context) error {
	pl, _ := a.Payload.(aliasPayload)
	p.mu.RLock()
	known := slices.ContainsFunc(p.hosts, func(h SshHost) bool { return h.Alias == pl.Alias })
	p.mu.RUnlock()
	if a.ID != "connect" || pl.Alias == "" || !known {
		return errors.New("unknown host")
	}
	// argv, never a shell string; the alias comes from the user's own config and is validated.
	r, err := TerminalRun(p.GOOS, []string{"ssh", pl.Alias}, p.Terminal())
	if err != nil {
		return err
	}
	return SpawnArgv(r, false)
}
