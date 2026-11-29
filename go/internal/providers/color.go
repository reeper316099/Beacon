package providers

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

type RGB struct{ R, G, B int }

var (
	hexColorRe = regexp.MustCompile(`^#?([0-9a-f]{3}|[0-9a-f]{6})$`)
	rgbRe      = regexp.MustCompile(`^rgba?\(\s*(\d{1,3})[\s,]+(\d{1,3})[\s,]+(\d{1,3})\s*(?:[,/]\s*[\d.]+%?\s*)?\)$`)
	hslRe      = regexp.MustCompile(`^hsla?\(\s*(-?[\d.]+)(?:deg)?[\s,]+([\d.]+)%[\s,]+([\d.]+)%\s*(?:[,/]\s*[\d.]+%?\s*)?\)$`)
)

func clampF(n, lo, hi float64) float64 { return math.Min(hi, math.Max(lo, n)) }

// ParseColor understands #rgb, #rrggbb, rrggbb, rgb()/rgba() and hsl()/hsla().
func ParseColor(input string) (RGB, bool) {
	s := strings.ToLower(strings.TrimSpace(input))
	if m := hexColorRe.FindStringSubmatch(s); m != nil && (strings.HasPrefix(s, "#") || len(m[1]) == 6) {
		h := m[1]
		if len(h) == 3 {
			h = string([]byte{h[0], h[0], h[1], h[1], h[2], h[2]})
		}
		r, _ := strconv.ParseInt(h[0:2], 16, 0)
		g, _ := strconv.ParseInt(h[2:4], 16, 0)
		b, _ := strconv.ParseInt(h[4:6], 16, 0)
		return RGB{int(r), int(g), int(b)}, true
	}
	num := func(s string) float64 { v, _ := strconv.ParseFloat(s, 64); return v }
	if m := rgbRe.FindStringSubmatch(s); m != nil {
		return RGB{int(clampF(num(m[1]), 0, 255)), int(clampF(num(m[2]), 0, 255)), int(clampF(num(m[3]), 0, 255))}, true
	}
	if m := hslRe.FindStringSubmatch(s); m != nil {
		h, err := strconv.ParseFloat(m[1], 64)
		if err != nil {
			return RGB{}, false
		}
		return HSLToRGB(math.Mod(math.Mod(h, 360)+360, 360), clampF(num(m[2]), 0, 100), clampF(num(m[3]), 0, 100)), true
	}
	return RGB{}, false
}

func jsRound(x float64) int { return int(math.Floor(x + 0.5)) }

func HSLToRGB(h, s, l float64) RGB {
	S, L := s/100, l/100
	k := func(n float64) float64 { return math.Mod(n+h/30, 12) }
	a := S * math.Min(L, 1-L)
	f := func(n float64) float64 { return L - a*math.Max(-1, math.Min(k(n)-3, math.Min(9-k(n), 1))) }
	return RGB{jsRound(f(0) * 255), jsRound(f(8) * 255), jsRound(f(4) * 255)}
}

func RGBToHSL(c RGB) (h, s, l int) {
	R, G, B := float64(c.R)/255, float64(c.G)/255, float64(c.B)/255
	mx, mn := math.Max(R, math.Max(G, B)), math.Min(R, math.Min(G, B))
	L := (mx + mn) / 2
	d := mx - mn
	if d == 0 {
		return 0, 0, jsRound(L * 100)
	}
	S := d / (1 - math.Abs(2*L-1))
	var H float64
	switch mx {
	case R:
		H = math.Mod((G-B)/d, 6)
	case G:
		H = (B-R)/d + 2
	default:
		H = (R-G)/d + 4
	}
	return jsRound(math.Mod(H*60+360, 360)) % 360, jsRound(S * 100), jsRound(L * 100)
}

func ToHex(c RGB) string { return fmt.Sprintf("#%02x%02x%02x", c.R, c.G, c.B) }

type Conversion struct{ Label, Value string }

func Conversions(c RGB) []Conversion {
	h, s, l := RGBToHSL(c)
	return []Conversion{
		{"HEX", ToHex(c)},
		{"RGB", fmt.Sprintf("rgb(%d, %d, %d)", c.R, c.G, c.B)},
		{"HSL", fmt.Sprintf("hsl(%d, %d%%, %d%%)", h, s, l)},
	}
}
