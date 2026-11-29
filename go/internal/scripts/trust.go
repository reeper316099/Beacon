package scripts

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"time"

	"beacon/internal/jsonstore"
)

type TrustRec struct {
	Hash string `json:"hash"`
	At   int64  `json:"at"`
}

type TrustFile = map[string]TrustRec

func HashContent(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// DiffLines is a line diff (LCS) for the "what changed" preview. Small inputs only.
func DiffLines(oldText, newText string, maxLines int) string {
	a := strings.Split(oldText, "\n")
	b := strings.Split(newText, "\n")
	a, b = a[:min(maxLines, len(a))], b[:min(maxLines, len(b))]
	dp := make([][]int, len(a)+1)
	for i := range dp {
		dp[i] = make([]int, len(b)+1)
	}
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else {
				dp[i][j] = max(dp[i+1][j], dp[i][j+1])
			}
		}
	}
	var out []string
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		switch {
		case a[i] == b[j]:
			i++
			j++
		case dp[i+1][j] >= dp[i][j+1]:
			out = append(out, "- "+a[i])
			i++
		default:
			out = append(out, "+ "+b[j])
			j++
		}
	}
	for ; i < len(a); i++ {
		out = append(out, "- "+a[i])
	}
	for ; j < len(b); j++ {
		out = append(out, "+ "+b[j])
	}
	return strings.Join(out, "\n")
}

// Trust is trust-on-first-use per script: the content hash is what is trusted, so any edit
// re-confirms. The trusted text is snapshotted so a later change can show a diff.
type Trust struct {
	File        *jsonstore.File[TrustFile]
	SnapshotDir string
}

func (t *Trust) IsTrusted(path, hash string) bool {
	return t.File.Data()[path].Hash == hash && hash != ""
}

func (t *Trust) HasHistory(path string) bool { _, ok := t.File.Data()[path]; return ok }

func (t *Trust) Trust(path, hash, content string) error {
	if err := os.MkdirAll(t.SnapshotDir, 0o755); err != nil {
		return err
	}
	if len(content) > 64_000 {
		content = content[:64_000]
	}
	if err := os.WriteFile(filepath.Join(t.SnapshotDir, hash+".txt"), []byte(content), 0o644); err != nil {
		return err
	}
	return t.File.Update(func(d TrustFile) TrustFile {
		if d == nil {
			d = TrustFile{}
		}
		d[path] = TrustRec{Hash: hash, At: time.Now().UnixMilli()}
		return d
	})
}

type Review struct {
	Kind string `json:"kind"` // new | changed
	Text string `json:"text"`
}

func firstLines(s string, n int) string {
	l := strings.Split(s, "\n")
	return strings.Join(l[:min(n, len(l))], "\n")
}

// Review diffs against the last trusted version, or shows the first lines when never trusted.
func (t *Trust) Review(path, content string) Review {
	prev, ok := t.File.Data()[path]
	if !ok {
		return Review{"new", firstLines(content, 40)}
	}
	old, err := os.ReadFile(filepath.Join(t.SnapshotDir, prev.Hash+".txt"))
	if err != nil {
		return Review{"changed", "(previous version unavailable)\n" + firstLines(content, 40)}
	}
	d := DiffLines(string(old), content, 400)
	if d == "" {
		d = "(no textual difference)"
	}
	return Review{"changed", d}
}
