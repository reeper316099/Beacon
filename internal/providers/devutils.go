package providers

import (
	"bytes"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"math/big"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type DevOut struct {
	Title    string
	Subtitle string
	Copy     string // text copied by the primary action
}

const b32 = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// ULID returns a ULID for the given time and 10 random bytes (nil = crypto/rand).
func ULID(now time.Time, rnd []byte) string {
	if rnd == nil {
		rnd = make([]byte, 10)
		rand.Read(rnd)
	}
	t := uint64(now.UnixMilli())
	tb := make([]byte, 10)
	for i := 9; i >= 0; i-- {
		tb[i] = b32[t%32]
		t /= 32
	}
	bits := new(big.Int).SetBytes(rnd)
	rb := make([]byte, 16)
	mask := big.NewInt(31)
	for i := 15; i >= 0; i-- {
		rb[i] = b32[new(big.Int).And(bits, mask).Int64()]
		bits.Rsh(bits, 5)
	}
	return string(tb) + string(rb)
}

func UUIDv4() string {
	b := make([]byte, 16)
	rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

var hashes = map[string]func() hash.Hash{"sha256": sha256.New, "sha1": sha1.New, "sha512": sha512.New, "md5": md5.New}

func Hash(algo, text string) string {
	h := hashes[algo]()
	h.Write([]byte(text))
	return hex.EncodeToString(h.Sum(nil))
}

func B64Enc(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

var b64Re = regexp.MustCompile(`^[A-Za-z0-9+/]*={0,2}$`)

func B64Dec(s string) (string, error) {
	t := strings.NewReplacer("-", "+", "_", "/").Replace(strings.TrimSpace(s))
	if !b64Re.MatchString(t) {
		return "", errors.New("not valid base64")
	}
	t = strings.TrimRight(t, "=")
	b, err := base64.RawStdEncoding.DecodeString(t)
	if err != nil {
		// Node tolerates trailing partial groups; drop the incomplete tail like it does.
		b, err = base64.RawStdEncoding.DecodeString(t[:len(t)/4*4])
		if err != nil {
			return "", errors.New("not valid base64")
		}
	}
	return string(bytes.ToValidUTF8(b, []byte("�"))), nil
}

func JWTDecode(token string) (header, payload any, err error) {
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) < 2 {
		return nil, nil, errors.New("not a JWT")
	}
	for i, dst := range []*any{&header, &payload} {
		s, err := B64Dec(parts[i])
		if err != nil {
			return nil, nil, err
		}
		if err := json.Unmarshal([]byte(s), dst); err != nil {
			return nil, nil, err
		}
	}
	return header, payload, nil
}

type Timestamp struct {
	ISO   string
	Epoch int64
	Ms    int64
}

var numTsRe = regexp.MustCompile(`^-?\d+(\.\d+)?$`)

func isoUTC(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

// ParseTimestamp accepts "", "now", epoch seconds/ms or a date string.
func ParseTimestamp(arg string, now time.Time) (Timestamp, error) {
	a := strings.TrimSpace(arg)
	var d time.Time
	switch {
	case a == "" || a == "now":
		d = now
	case numTsRe.MatchString(a):
		n, _ := strconv.ParseFloat(a, 64)
		if n < 0 {
			if -n < 1e11 {
				n *= 1000
			}
		} else if n < 1e11 {
			n *= 1000
		}
		d = time.UnixMilli(int64(n))
	default:
		var err error
		d, err = parseDate(a)
		if err != nil {
			return Timestamp{}, errors.New("unrecognized date")
		}
	}
	return Timestamp{isoUTC(d), d.Unix(), d.UnixMilli()}, nil
}

func parseDate(s string) (time.Time, error) {
	for _, f := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02 15:04:05", "2006-01-02 15:04", time.RFC1123, time.RFC1123Z, time.RFC850, time.ANSIC} {
		if t, err := time.ParseInLocation(f, s, time.Local); err == nil {
			return t, nil
		}
	}
	if t, err := time.Parse("2006-01-02", s); err == nil { // date-only is UTC, like JavaScript
		return t, nil
	}
	return time.Time{}, errors.New("unrecognized date")
}

var loremWords = strings.Fields("lorem ipsum dolor sit amet consectetur adipiscing elit sed do eiusmod tempor incididunt ut labore et dolore magna aliqua enim ad minim veniam quis nostrud exercitation ullamco laboris nisi aliquip ex ea commodo consequat duis aute irure in reprehenderit voluptate velit esse cillum fugiat nulla pariatur")

func Lorem(words int) string {
	n := max(1, min(words, 500))
	out := make([]string, n)
	for i := range out {
		out[i] = loremWords[i%len(loremWords)]
	}
	s := strings.Join(out, " ")
	return strings.ToUpper(s[:1]) + s[1:] + "."
}

const pwChars = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789!@#$%^&*-_=+"

func Password(length int) string {
	n := max(8, min(length, 128))
	b := make([]byte, n)
	for i := range b {
		k, _ := rand.Int(rand.Reader, big.NewInt(int64(len(pwChars))))
		b[i] = pwChars[k.Int64()]
	}
	return string(b)
}

var flagsRe = regexp.MustCompile(`^[dgimsuvy]*$`)

// RegexTest returns up to 50 matches. Go's regexp is RE2 (linear time), so there is no
// catastrophic backtracking to time out; JavaScript-only syntax (lookaround, backreferences) is an error.
func RegexTest(pattern, flags, text string) ([]string, error) {
	if len(text) > 20_000 || len(pattern) > 500 {
		return nil, errors.New("input too large")
	}
	if !flagsRe.MatchString(flags) {
		return nil, errors.New("bad flags")
	}
	var pre string
	for _, f := range []string{"i", "m", "s"} {
		if strings.Contains(flags, f) {
			pre += f
		}
	}
	if pre != "" {
		pattern = "(?" + pre + ")" + pattern
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, fmt.Errorf("unsupported pattern: %v", err)
	}
	out := re.FindAllString(text, 50)
	if out == nil {
		out = []string{}
	}
	return out, nil
}

type devCmd struct {
	usage string
	run   func(args []string, raw string, clip func() (string, error)) ([]DevOut, error)
}

func cut(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func one(title, copy, subtitle string) []DevOut {
	return []DevOut{{Title: title, Copy: copy, Subtitle: subtitle}}
}

func atoiOr(s string, d int) int {
	if n, err := strconv.Atoi(s); err == nil && n != 0 {
		return n
	}
	return d
}

func first(a []string) string {
	if len(a) > 0 {
		return a[0]
	}
	return ""
}

var regexCmdRe = regexp.MustCompile(`(?is)^regex\s+/((?:\\.|[^/\\])+)/([a-z]*)\s+(.+)$`)

// DevCommands are the developer utilities, keyed by command word.
var DevCommands = map[string]devCmd{
	"uuid": {"uuid", func([]string, string, func() (string, error)) ([]DevOut, error) {
		u := UUIDv4()
		return one(u, u, "UUID v4"), nil
	}},
	"ulid": {"ulid", func([]string, string, func() (string, error)) ([]DevOut, error) {
		u := ULID(time.Now(), nil)
		return one(u, u, "ULID"), nil
	}},
	"pw": {"pw [length]", func(a []string, _ string, _ func() (string, error)) ([]DevOut, error) {
		p := Password(atoiOr(first(a), 20))
		return one(p, p, "Random password (CSPRNG)"), nil
	}},
	"lorem": {"lorem [words]", func(a []string, _ string, _ func() (string, error)) ([]DevOut, error) {
		t := Lorem(atoiOr(first(a), 30))
		return one(cut(t, 80), t, "Lorem ipsum"), nil
	}},
	"hash": {"hash [sha256|sha1|sha512|md5] <text|clipboard>", func(a []string, _ string, clip func() (string, error)) ([]DevOut, error) {
		algo := "sha256"
		if len(a) > 0 {
			if _, ok := hashes[strings.ToLower(a[0])]; ok {
				algo, a = strings.ToLower(a[0]), a[1:]
			}
		}
		text := strings.Join(a, " ")
		if text == "clipboard" {
			var err error
			if text, err = clip(); err != nil {
				return nil, err
			}
		}
		if text == "" {
			return nil, nil
		}
		h := Hash(algo, text)
		return one(h, h, strings.ToUpper(algo)), nil
	}},
	"b64": {"b64 enc|dec <text>", func(a []string, _ string, _ func() (string, error)) ([]DevOut, error) {
		if len(a) < 2 {
			return nil, nil
		}
		text := strings.Join(a[1:], " ")
		if strings.HasPrefix(a[0], "d") {
			r, err := B64Dec(text)
			if err != nil {
				return nil, err
			}
			return one(cut(r, 80), r, "Base64 decoded"), nil
		}
		r := B64Enc(text)
		return one(cut(r, 80), r, "Base64 encoded"), nil
	}},
	"url": {"url enc|dec <text>", func(a []string, _ string, _ func() (string, error)) ([]DevOut, error) {
		if len(a) < 2 {
			return nil, nil
		}
		text := strings.Join(a[1:], " ")
		if strings.HasPrefix(a[0], "d") {
			r, err := url.PathUnescape(text)
			if err != nil {
				return nil, errors.New("URI malformed")
			}
			return one(cut(r, 80), r, "URL decoded"), nil
		}
		r := EncodeURIComponent(text)
		return one(cut(r, 80), r, "URL encoded"), nil
	}},
	"jwt": {"jwt <token|clipboard>", func(a []string, _ string, clip func() (string, error)) ([]DevOut, error) {
		t := first(a)
		if t == "" || t == "clipboard" {
			var err error
			if t, err = clip(); err != nil {
				return nil, err
			}
		}
		h, p, err := JWTDecode(t)
		if err != nil {
			return nil, err
		}
		pj, _ := json.Marshal(p)
		pp, _ := json.MarshalIndent(p, "", "  ")
		hj, _ := json.Marshal(h)
		hp, _ := json.MarshalIndent(h, "", "  ")
		sub := "JWT payload (decoded offline, signature not verified)"
		if m, ok := p.(map[string]any); ok {
			if exp, ok := m["exp"].(float64); ok && exp != 0 {
				sub += " · exp " + isoUTC(time.UnixMilli(int64(exp*1000)))
			}
		}
		return []DevOut{
			{Title: cut(string(pj), 80), Subtitle: sub, Copy: string(pp)},
			{Title: cut(string(hj), 80), Subtitle: "JWT header", Copy: string(hp)},
		}, nil
	}},
	"json": {"json [min] (formats clipboard)", func(a []string, _ string, clip func() (string, error)) ([]DevOut, error) {
		s, err := clip()
		if err != nil {
			return nil, err
		}
		var v any
		if err := json.Unmarshal([]byte(s), &v); err != nil {
			return nil, errors.New("clipboard is not JSON")
		}
		minB, _ := json.Marshal(v)
		pretty, _ := json.MarshalIndent(v, "", "  ")
		if strings.HasPrefix(first(a), "m") {
			return one(cut(string(minB), 80), string(minB), "Minified JSON from clipboard"), nil
		}
		return one(cut(string(minB), 80), string(pretty), "Formatted JSON from clipboard (copy)"), nil
	}},
	"ts": {"ts [epoch|ISO date|now]", func(a []string, _ string, _ func() (string, error)) ([]DevOut, error) {
		t, err := ParseTimestamp(strings.Join(a, " "), time.Now())
		if err != nil {
			return nil, err
		}
		e, ms := strconv.FormatInt(t.Epoch, 10), strconv.FormatInt(t.Ms, 10)
		return []DevOut{
			{Title: t.ISO, Subtitle: "ISO 8601 (UTC)", Copy: t.ISO},
			{Title: e, Subtitle: "Epoch seconds", Copy: e},
			{Title: ms, Subtitle: "Epoch milliseconds", Copy: ms},
		}, nil
	}},
	"regex": {"regex /pattern/flags text", func(_ []string, raw string, _ func() (string, error)) ([]DevOut, error) {
		m := regexCmdRe.FindStringSubmatch(strings.TrimSpace(raw))
		if m == nil {
			return nil, nil
		}
		r, err := RegexTest(m[1], m[2], m[3])
		if err != nil {
			return nil, err
		}
		if len(r) == 0 {
			return one("No matches", "", "regex"), nil
		}
		out := make([]DevOut, len(r))
		for i, x := range r {
			t := cut(x, 80)
			if x == "" {
				t = "(empty match)"
			}
			out[i] = DevOut{Title: t, Subtitle: fmt.Sprintf("Match %d", i+1), Copy: x}
		}
		return out, nil
	}},
}

// noArgDev are the commands that fire without a space after their name.
var noArgDev = []string{"uuid", "ulid", "pw", "lorem", "ts", "json"}

func isNoArgDev(name string) bool { return slices.Contains(noArgDev, name) }

// EncodeURIComponent matches JavaScript's encodeURIComponent.
func EncodeURIComponent(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-_.!~*'()", c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}
