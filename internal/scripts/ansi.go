package scripts

import (
	"regexp"
	"strings"
)

const esc = '\x1b'

// AnsiSanitizer keeps SGR colour sequences (ESC[...m) and drops everything else that could move the
// cursor, change the title, write the clipboard, or otherwise act as a terminal escape. Streaming-safe:
// an escape sequence split across chunks is held back until complete.
type AnsiSanitizer struct{ pending string }

func (a *AnsiSanitizer) Push(chunk string) string {
	s := a.pending + chunk
	a.pending = ""
	// Hold back a trailing incomplete escape sequence.
	if i := strings.LastIndexByte(s, esc); i >= 0 && i > len(s)-64 {
		if tail := s[i:]; !isComplete(tail) {
			a.pending = tail
			s = s[:i]
		}
	}
	return Clean(s)
}

func (a *AnsiSanitizer) Flush() string {
	rest := strings.ReplaceAll(a.pending, string(esc), "")
	a.pending = ""
	return Clean(rest)
}

var csiCompleteRe = regexp.MustCompile("^\x1b\\[[0-?]*[ -/]*[@-~]")

func isComplete(tail string) bool {
	if len(tail) == 1 {
		return false // lone ESC
	}
	switch tail[1] {
	case '[':
		return csiCompleteRe.MatchString(tail)
	case ']', 'P', '_', '^', 'X':
		return strings.ContainsRune(tail[2:], '\a') || strings.Contains(tail[2:], "\x1b\\")
	}
	return true
}

func in(c rune, lo, hi rune) bool { return c >= lo && c <= hi }

// Clean sanitizes complete text (see AnsiSanitizer).
func Clean(s string) string {
	rs := []rune(s)
	var b strings.Builder
	b.Grow(len(s))
	n := len(rs)
	for i := 0; i < n; i++ {
		c := rs[i]
		switch {
		case c == esc:
			if i+1 < n && strings.ContainsRune("]PX^_", rs[i+1]) {
				// OSC / DCS / APC / PM / SOS strings (titles, clipboard, hyperlinks...)
				j := i + 2
				for j < n && rs[j] != '\a' && !(rs[j] == esc && j+1 < n && rs[j+1] == '\\') {
					j++
				}
				if j < n && rs[j] == esc {
					j++
				}
				i = j
				continue
			}
			if i+1 < n && rs[i+1] == '[' {
				// CSI: keep only SGR (final byte 'm', digits and ; only)
				j := i + 2
				for j < n && in(rs[j], 0x30, 0x3F) {
					j++
				}
				p := j
				for j < n && in(rs[j], 0x20, 0x2F) {
					j++
				}
				if j < n && in(rs[j], 0x40, 0x7E) {
					params := string(rs[i+2 : p])
					if rs[j] == 'm' && p == j && strings.Trim(params, "0123456789;") == "" {
						b.WriteString(string(rs[i : j+1]))
					}
					i = j
					continue
				}
			}
			// any other escape: drop ESC, intermediates and one final byte
			j := i + 1
			for j < n && in(rs[j], 0x20, 0x2F) {
				j++
			}
			if j < n && in(rs[j], 0x30, 0x7E) {
				j++
			}
			i = j - 1
		case in(c, 0x80, 0x9F): // 8-bit CSI/OSC introducers
		case c == '\r':
			if i+1 < n && rs[i+1] == '\n' {
				continue
			}
			b.WriteByte('\n')
		case c == '\n' || c == '\t':
			b.WriteRune(c)
		case c < 0x20 || c == 0x7F: // other C0 controls
		default:
			b.WriteRune(c)
		}
	}
	return b.String()
}

var sgrRe = regexp.MustCompile("\x1b\\[[0-9;]*m")

// StripAnsi removes colours, e.g. for "copy all".
func StripAnsi(s string) string { return sgrRe.ReplaceAllString(s, "") }
