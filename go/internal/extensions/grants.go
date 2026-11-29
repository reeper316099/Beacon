package extensions

import (
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
)

// Op is one capability request from an extension.
type Op struct {
	Op   string // clipboard.read | clipboard.write | notify | storage | fs.read | fs.write | exec | fetch
	Path string
	File string
	URL  string
}

func inScope(scope, target string) bool {
	return target == scope || strings.HasPrefix(target, scope+string(filepath.Separator))
}

// Grants is the default-deny capability check. Realpath must resolve symlinks.
type Grants struct {
	perms    []Permission
	realpath func(string) (string, error)
}

func NewGrants(perms []Permission, realpath func(string) (string, error)) *Grants {
	if realpath == nil {
		realpath = filepath.EvalSymlinks
	}
	return &Grants{perms, realpath}
}

// resolveReal is realpath that also works for files that don't exist yet: it resolves the nearest
// existing parent.
func (g *Grants) resolveReal(p string) (string, error) {
	cur, err := filepath.Abs(p) // also collapses ".." before any symlink resolution
	if err != nil {
		return "", err
	}
	var tail []string
	for i := 0; i < 64; i++ {
		if real, err := g.realpath(cur); err == nil {
			slices.Reverse(tail)
			return filepath.Join(append([]string{real}, tail...)...), nil
		}
		up := filepath.Dir(cur)
		if up == cur {
			break
		}
		tail = append(tail, filepath.Base(cur))
		cur = up
	}
	return "", errors.New("unresolvable")
}

func (g *Grants) has(kind string) bool {
	return slices.ContainsFunc(g.perms, func(p Permission) bool { return p.Kind == kind })
}

// Check returns "" when allowed, otherwise a short reason.
func (g *Grants) Check(o Op) string {
	switch o.Op {
	case "clipboard.read", "clipboard.write":
		if g.has(o.Op) {
			return ""
		}
		return "needs the " + o.Op + " permission"
	case "notify":
		if g.has("notifications") {
			return ""
		}
		return "needs the notifications permission"
	case "storage":
		if g.has("storage") {
			return ""
		}
		return "needs the storage permission"
	case "fs.read", "fs.write":
		var scopes []string
		for _, p := range g.perms {
			if p.Kind == o.Op {
				scopes = append(scopes, p.Scope)
			}
		}
		if len(scopes) == 0 {
			return "needs the " + o.Op + " permission"
		}
		target, err := g.resolveReal(o.Path)
		if err != nil {
			return "path could not be resolved"
		}
		// The real path (after symlinks) must be inside a granted scope that is itself resolved.
		for _, s := range scopes {
			rs := s
			if r, err := g.resolveReal(s); err == nil {
				rs = r
			}
			if inScope(rs, target) {
				return ""
			}
		}
		return "path is outside the granted " + o.Op + " scope"
	case "exec":
		var bins []string
		for _, p := range g.perms {
			if p.Kind == "exec" {
				bins = append(bins, p.Bins...)
			}
		}
		switch {
		case slices.Contains(bins, o.File):
			return ""
		case len(bins) > 0:
			return fmt.Sprintf(`"%s" is not an allowed program`, o.File)
		}
		return "needs the exec permission"
	case "fetch":
		u, err := url.Parse(o.URL)
		if err != nil || u.Host == "" {
			return "invalid URL"
		}
		if u.Scheme != "https" && u.Scheme != "http" {
			return "only http(s) is allowed"
		}
		var hosts []string
		for _, p := range g.perms {
			if p.Kind == "network" {
				hosts = append(hosts, p.Hosts...)
			}
		}
		if len(hosts) == 0 {
			return "needs the network permission (network is off by default)"
		}
		h := strings.ToLower(u.Hostname())
		for _, x := range hosts {
			if strings.HasPrefix(x, "*.") {
				if strings.HasSuffix(h, x[1:]) && len(h) > len(x)-1 {
					return ""
				}
			} else if h == x {
				return ""
			}
		}
		return fmt.Sprintf(`host "%s" is not allowed`, h)
	}
	return "unknown capability"
}
