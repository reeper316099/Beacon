// Command guard is the public-repo guard: it fails if tracked files contain personal paths, secrets
// or private fixtures. Run: go run ./cmd/guard
//
// An optional local deny-list (never committed) lives in .git/guard-deny.txt: one case-insensitive
// string per line, e.g. your username or email.
package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
)

var patterns = []struct {
	re    *regexp.Regexp
	label string
}{
	{regexp.MustCompile(`/Users/([A-Za-z0-9._-]+)/`), "personal macOS home path"},
	{regexp.MustCompile(`C:\\Users\\([A-Za-z0-9._-]+)\\`), "personal Windows home path"},
	{regexp.MustCompile(`-----BEGIN (RSA |EC |OPENSSH )?PRIVATE KEY-----`), "private key"},
	{regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`), "AWS access key"},
	{regexp.MustCompile(`\bghp_[A-Za-z0-9]{36}\b`), "GitHub token"},
}

// placeholderUsers are names used in docs and tests, not real home folders.
var placeholderUsers = map[string]bool{"example": true, "you": true, "user": true, "runner": true}

func main() {
	out, err := exec.Command("git", "ls-files", "-z").Output()
	if err != nil {
		fmt.Fprintln(os.Stderr, "guard: git ls-files failed:", err)
		os.Exit(2)
	}
	files := strings.Split(strings.TrimRight(string(out), "\x00"), "\x00")
	var deny []string
	if b, err := os.ReadFile(".git/guard-deny.txt"); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			if l = strings.ToLower(strings.TrimSpace(l)); l != "" {
				deny = append(deny, l)
			}
		}
	}
	failed := false
	fail := func(format string, a ...any) {
		fmt.Fprintf(os.Stderr, "guard: "+format+"\n", a...)
		failed = true
	}
	for _, f := range files {
		if strings.HasPrefix(f, "private-fixtures/") && f != "private-fixtures/.gitkeep" {
			fail("private fixture tracked: %s", f)
			continue
		}
		if f == "cmd/guard/main.go" || f == "package-lock.json" {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil || bytes.IndexByte(b, 0) >= 0 {
			continue
		}
		lower := strings.ToLower(string(b))
		for _, w := range deny {
			if strings.Contains(lower, w) {
				fail("local deny-list term in %s", f)
			}
		}
		for _, p := range patterns {
			for _, m := range p.re.FindAllStringSubmatch(string(b), -1) {
				if len(m) > 1 && placeholderUsers[m[1]] {
					continue
				}
				fail("%s in %s", p.label, f)
				break
			}
		}
	}
	if failed {
		os.Exit(1)
	}
	fmt.Printf("guard: ok (%d files)\n", len(files))
}
