package providers

import (
	"errors"
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	_ "time/tzdata" // zone database for Windows and minimal Linux installs
	"unicode"
)

// CalcResult is one computed answer.
type CalcResult struct {
	Raw       string // machine-friendly value (what "copy raw" copies)
	Formatted string // human-friendly formatting
	Kind      string // math | unit | percent | base | date | timezone
}

const maxExpr = 200

// ---------- expression evaluator ----------
// A small recursive-descent evaluator replaces mathjs. It only knows numbers, a fixed list of pure
// functions and constants, so there is nothing to escape from: no variables, assignment, strings,
// matrices, or user-defined anything.

type evalErr struct{ msg string }

func (e evalErr) Error() string { return e.msg }

var calcFuncs = map[string]func(a []float64) (float64, error){
	"sqrt":  f1(math.Sqrt),
	"cbrt":  f1(math.Cbrt),
	"abs":   f1(math.Abs),
	"sin":   f1(math.Sin),
	"cos":   f1(math.Cos),
	"tan":   f1(math.Tan),
	"asin":  f1(math.Asin),
	"acos":  f1(math.Acos),
	"atan":  f1(math.Atan),
	"sinh":  f1(math.Sinh),
	"cosh":  f1(math.Cosh),
	"tanh":  f1(math.Tanh),
	"exp":   f1(math.Exp),
	"log10": f1(math.Log10),
	"log2":  f1(math.Log2),
	"ln":    f1(math.Log),
	"floor": f1(math.Floor),
	"ceil":  f1(math.Ceil),
	"sign": f1(func(x float64) float64 {
		if x > 0 {
			return 1
		} else if x < 0 {
			return -1
		}
		return 0
	}),
	"log": func(a []float64) (float64, error) { // log(x) natural, log(x, base)
		switch len(a) {
		case 1:
			return math.Log(a[0]), nil
		case 2:
			return math.Log(a[0]) / math.Log(a[1]), nil
		}
		return 0, evalErr{"log takes 1 or 2 arguments"}
	},
	"round": func(a []float64) (float64, error) {
		switch len(a) {
		case 1:
			return math.Round(a[0]), nil
		case 2:
			if a[1] < 0 || a[1] > 15 {
				return 0, evalErr{"bad precision"}
			}
			p := math.Pow(10, math.Round(a[1]))
			return math.Round(a[0]*p) / p, nil
		}
		return 0, evalErr{"round takes 1 or 2 arguments"}
	},
	"pow":   f2(math.Pow),
	"atan2": f2(math.Atan2),
	"mod":   f2(jsMod),
	"hypot": f2(math.Hypot),
	"min":   fn(math.Min),
	"max":   fn(math.Max),
	"sum":   fn(func(a, b float64) float64 { return a + b }),
}

func f1(f func(float64) float64) func([]float64) (float64, error) {
	return func(a []float64) (float64, error) {
		if len(a) != 1 {
			return 0, evalErr{"wrong number of arguments"}
		}
		return f(a[0]), nil
	}
}
func f2(f func(float64, float64) float64) func([]float64) (float64, error) {
	return func(a []float64) (float64, error) {
		if len(a) != 2 {
			return 0, evalErr{"wrong number of arguments"}
		}
		return f(a[0], a[1]), nil
	}
}
func fn(f func(float64, float64) float64) func([]float64) (float64, error) {
	return func(a []float64) (float64, error) {
		if len(a) == 0 || len(a) > 64 {
			return 0, evalErr{"wrong number of arguments"}
		}
		v := a[0]
		for _, x := range a[1:] {
			v = f(v, x)
		}
		return v, nil
	}
}

// jsMod is mathjs' mod: the result has the sign of the divisor.
func jsMod(a, b float64) float64 {
	if b == 0 {
		return a
	}
	return a - b*math.Floor(a/b)
}

var calcConsts = map[string]float64{"pi": math.Pi, "e": math.E, "tau": 2 * math.Pi, "phi": math.Phi}

type parser struct {
	s     []rune
	i     int
	depth int
}

func (p *parser) ws() {
	for p.i < len(p.s) && unicode.IsSpace(p.s[p.i]) {
		p.i++
	}
}
func (p *parser) peek() rune {
	p.ws()
	if p.i < len(p.s) {
		return p.s[p.i]
	}
	return 0
}
func (p *parser) word() string { // identifier at the cursor, without consuming
	p.ws()
	j := p.i
	for j < len(p.s) && (unicode.IsLetter(p.s[j]) || (j > p.i && unicode.IsDigit(p.s[j]))) {
		j++
	}
	return string(p.s[p.i:j])
}

// expr := term (('+'|'-') term)*
func (p *parser) expr() (float64, error) {
	if p.depth++; p.depth > 64 {
		return 0, evalErr{"too deep"}
	}
	defer func() { p.depth-- }()
	v, err := p.term()
	for err == nil {
		switch p.peek() {
		case '+':
			p.i++
			var r float64
			r, err = p.term()
			v += r
		case '-':
			p.i++
			var r float64
			r, err = p.term()
			v -= r
		default:
			return v, nil
		}
	}
	return 0, err
}

// term := unary (('*'|'/'|'%'|'mod'|implicit) unary)*
func (p *parser) term() (float64, error) {
	v, err := p.unary()
	for err == nil {
		c := p.peek()
		var r float64
		switch {
		case c == '*':
			p.i++
			r, err = p.unary()
			v *= r
		case c == '/':
			p.i++
			r, err = p.unary()
			v /= r
		case c == '%':
			p.i++
			r, err = p.unary()
			v = jsMod(v, r)
		case strings.EqualFold(p.word(), "mod"):
			p.i += 3
			r, err = p.unary()
			v = jsMod(v, r)
		case c == '(' || unicode.IsLetter(c): // implicit multiplication: 2pi, 3(4)
			r, err = p.power()
			v *= r
		default:
			return v, nil
		}
	}
	return 0, err
}

// unary := ('-'|'+') unary | power
func (p *parser) unary() (float64, error) {
	switch p.peek() {
	case '-':
		p.i++
		v, err := p.unary()
		return -v, err
	case '+':
		p.i++
		return p.unary()
	}
	return p.power()
}

// power := primary ('^' unary)?   (right-associative, binds tighter than unary minus on its left)
func (p *parser) power() (float64, error) {
	v, err := p.primary()
	if err != nil {
		return 0, err
	}
	if p.peek() == '^' {
		p.i++
		e, err := p.unary()
		if err != nil {
			return 0, err
		}
		return math.Pow(v, e), nil
	}
	return v, nil
}

func (p *parser) primary() (float64, error) {
	c := p.peek()
	switch {
	case c == '(':
		p.i++
		v, err := p.expr()
		if err != nil {
			return 0, err
		}
		if p.peek() != ')' {
			return 0, evalErr{"missing )"}
		}
		p.i++
		return v, nil
	case unicode.IsDigit(c) || c == '.':
		j := p.i
		for j < len(p.s) && (unicode.IsDigit(p.s[j]) || p.s[j] == '.') {
			j++
		}
		if j < len(p.s) && (p.s[j] == 'e' || p.s[j] == 'E') {
			k := j + 1
			if k < len(p.s) && (p.s[k] == '+' || p.s[k] == '-') {
				k++
			}
			if k < len(p.s) && unicode.IsDigit(p.s[k]) {
				for k < len(p.s) && unicode.IsDigit(p.s[k]) {
					k++
				}
				j = k
			}
		}
		v, err := strconv.ParseFloat(string(p.s[p.i:j]), 64)
		if err != nil && !errors.Is(err, strconv.ErrRange) {
			return 0, evalErr{"bad number"}
		}
		p.i = j
		return v, nil
	case unicode.IsLetter(c):
		w := p.word()
		lw := strings.ToLower(w)
		p.i += len([]rune(w))
		if f, ok := calcFuncs[lw]; ok {
			if p.peek() != '(' {
				return 0, evalErr{"expected ("}
			}
			p.i++
			var args []float64
			for p.peek() != ')' {
				a, err := p.expr()
				if err != nil {
					return 0, err
				}
				args = append(args, a)
				if p.peek() == ',' {
					p.i++
				} else if p.peek() != ')' {
					return 0, evalErr{"expected , or )"}
				}
			}
			p.i++
			return f(args)
		}
		if v, ok := calcConsts[lw]; ok && (lw != "e" || w == "e") {
			return v, nil
		}
		return 0, evalErr{"unknown name " + w}
	}
	return 0, evalErr{"unexpected input"}
}

// Evaluate computes a plain arithmetic expression.
func Evaluate(src string) (float64, error) {
	p := &parser{s: []rune(src)}
	v, err := p.expr()
	if err != nil {
		return 0, err
	}
	if p.peek() != 0 {
		return 0, evalErr{"unexpected " + string(p.s[p.i:])}
	}
	return v, nil
}

// ---------- units ----------

type unitDef struct {
	dim    string
	factor float64 // to the dimension's base unit
	offset float64 // for temperatures: base = (v + offset) * factor
}

var units = map[string]unitDef{}

func addUnits(dim string, factor float64, names ...string) {
	for _, n := range names {
		units[n] = unitDef{dim: dim, factor: factor}
	}
}

func init() {
	addUnits("length", 1, "m", "meter", "metre")
	addUnits("length", 1000, "km", "kilometer", "kilometre")
	addUnits("length", 0.01, "cm", "centimeter", "centimetre")
	addUnits("length", 0.001, "mm", "millimeter", "millimetre")
	addUnits("length", 1e-6, "um", "micrometer")
	addUnits("length", 1e-9, "nm", "nanometer")
	addUnits("length", 1609.344, "mile", "mi")
	addUnits("length", 0.9144, "yard", "yd")
	addUnits("length", 0.3048, "foot", "ft", "feet")
	addUnits("length", 0.0254, "inch")
	addUnits("length", 1852, "nmi")
	addUnits("mass", 1, "kg", "kilogram")
	addUnits("mass", 0.001, "g", "gram")
	addUnits("mass", 1e-6, "mg", "milligram")
	addUnits("mass", 1000, "t", "tonne")
	addUnits("mass", 0.45359237, "lb", "lbm", "pound")
	addUnits("mass", 0.028349523125, "oz", "ounce")
	addUnits("mass", 6.35029318, "stone")
	addUnits("time", 1, "s", "sec", "second")
	addUnits("time", 0.001, "ms", "millisecond")
	addUnits("time", 60, "min", "minute")
	addUnits("time", 3600, "h", "hr", "hour")
	addUnits("time", 86400, "day")
	addUnits("time", 604800, "week")
	addUnits("time", 31557600, "year")
	addUnits("speed", 1, "m/s")
	addUnits("speed", 1000.0/3600, "km/hour", "km/h")
	addUnits("speed", 1609.344/3600, "mile/hour")
	addUnits("speed", 1852.0/3600, "knot", "kn")
	addUnits("volume", 1, "l", "L", "liter", "litre")
	addUnits("volume", 0.001, "ml", "mL", "milliliter")
	addUnits("volume", 3.785411784, "gallon", "gal")
	addUnits("volume", 0.946352946, "quart", "qt")
	addUnits("volume", 0.473176473, "pint")
	addUnits("volume", 0.2365882365, "cup")
	addUnits("volume", 0.0295735295625, "floz")
	addUnits("area", 1, "m2", "sqm")
	addUnits("area", 1e6, "km2")
	addUnits("area", 4046.8564224, "acre")
	addUnits("area", 10000, "hectare", "ha")
	addUnits("area", 0.09290304, "sqft", "ft2")
	addUnits("data", 1, "B", "byte")
	addUnits("data", 0.125, "b", "bit")
	for i, p := range []string{"k", "M", "G", "T", "P"} {
		addUnits("data", math.Pow(1000, float64(i+1)), p+"B")
		addUnits("data", math.Pow(1024, float64(i+1)), strings.ToUpper(p)+"iB")
	}
	units["kB"] = unitDef{dim: "data", factor: 1000}
	units["degC"] = unitDef{dim: "temp", factor: 1, offset: 273.15}
	units["degF"] = unitDef{dim: "temp", factor: 5.0 / 9, offset: 459.67}
	units["K"] = unitDef{dim: "temp", factor: 1}
}

func lookupUnit(name string) (string, unitDef, bool) {
	for _, n := range []string{name, strings.TrimSuffix(name, "s"), strings.TrimSuffix(name, "es")} {
		if n == "" {
			continue
		}
		if u, ok := units[n]; ok {
			return n, u, true
		}
	}
	if u, ok := units[strings.ToLower(name)]; ok && len(name) > 2 { // "Mile", "KILOGRAM"
		return strings.ToLower(name), u, true
	}
	return "", unitDef{}, false
}

var unitConvRe = regexp.MustCompile(`^(.+?)\s*([A-Za-z][A-Za-z0-9/]*)\s+(?:to|in)\s+([A-Za-z][A-Za-z0-9/]*)$`)

func evalUnits(src string) (*CalcResult, bool) {
	m := unitConvRe.FindStringSubmatch(strings.TrimSpace(src))
	if m == nil {
		return nil, false
	}
	_, from, ok1 := lookupUnit(m[2])
	toName, to, ok2 := lookupUnit(m[3])
	if !ok1 || !ok2 {
		return nil, false
	}
	if from.dim != to.dim {
		return nil, true // looks like a conversion but can't be one: no result
	}
	v, err := Evaluate(m[1])
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return nil, true
	}
	out := ((v+from.offset)*from.factor)/to.factor - to.offset
	s := formatPrecision(out, 8) + " " + toName
	return &CalcResult{Raw: s, Formatted: s, Kind: "unit"}, true
}

// ---------- number formatting ----------

func formatPrecision(v float64, digits int) string {
	r, _ := strconv.ParseFloat(strconv.FormatFloat(v, 'g', digits, 64), 64)
	return jsNumber(r)
}

// jsNumber formats like JavaScript's String(number) for the ranges we produce.
func jsNumber(v float64) string {
	if math.IsInf(v, 1) {
		return "Infinity"
	}
	if math.IsInf(v, -1) {
		return "-Infinity"
	}
	if v == 0 {
		return "0"
	}
	a := math.Abs(v)
	if a >= 1e21 || a < 1e-6 {
		s := strconv.FormatFloat(v, 'e', -1, 64)
		return strings.Replace(strings.Replace(s, "e+0", "e+", 1), "e-0", "e-", 1)
	}
	return strconv.FormatFloat(v, 'f', -1, 64)
}

func calcFmt(v float64) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return jsNumber(v)
	}
	a := math.Abs(v)
	if a != 0 && (a >= 1e15 || a < 1e-6) {
		return strconv.FormatFloat(v, 'e', 6, 64)
	}
	return formatPrecision(v, 12)
}

func group(s string) string {
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	intPart, frac, hasFrac := strings.Cut(s, ".")
	var b strings.Builder
	for i, c := range intPart {
		if i > 0 && (len(intPart)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	out := b.String()
	if hasFrac {
		out += "." + frac
	}
	if neg {
		out = "-" + out
	}
	return out
}

// ---------- evaluators ----------

var unitAliases = map[string]string{
	"fahrenheit": "degF", "celsius": "degC", "kelvin": "K", "f": "degF", "c": "degC",
	"miles": "mile", "mph": "mile/hour", "kph": "km/hour", "kmh": "km/hour", "kmph": "km/hour",
	"lbs": "lb", "pounds": "lb", "kilos": "kg", "gb": "GB", "mb": "MB", "kb": "kB", "tb": "TB",
}

var (
	toUnitRe   = regexp.MustCompile(`(?i)\b(to|in)\s+([A-Za-z]+)\b`)
	numUnitRe  = regexp.MustCompile(`(?i)(\d)\s*(fahrenheit|celsius|kelvin|mph|kph|kmh)\b`)
	digitRe    = regexp.MustCompile(`\d`)
	constRe    = regexp.MustCompile(`(?i)\b(pi|e|tau|phi)\b`)
	opRe       = regexp.MustCompile(`[\d()+\-*/^%]`)
	plainNumRe = regexp.MustCompile(`^[\d.,\s]+$`)
	badCharsRe = regexp.MustCompile("[\\[\\]{};=`\\\\]")
)

func alias(u string) string {
	if a, ok := unitAliases[strings.ToLower(u)]; ok {
		return a
	}
	return u
}

func normalizeUnits(expr string) string {
	expr = toUnitRe.ReplaceAllStringFunc(expr, func(m string) string {
		s := toUnitRe.FindStringSubmatch(m)
		return s[1] + " " + alias(s[2])
	})
	return numUnitRe.ReplaceAllStringFunc(expr, func(m string) string {
		s := numUnitRe.FindStringSubmatch(m)
		return s[1] + " " + alias(s[2])
	})
}

func evalMath(expr string) *CalcResult {
	if !digitRe.MatchString(expr) && !constRe.MatchString(expr) {
		return nil
	}
	src := normalizeUnits(expr)
	src = strings.NewReplacer("×", "*", "÷", "/").Replace(src)
	// A bare word like "chrome" must not become a lookup; require some operator/number/call.
	if !opRe.MatchString(src) {
		return nil
	}
	if r, handled := evalUnits(src); handled {
		return r
	}
	v, err := Evaluate(src)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	raw := calcFmt(v)
	// Don't echo a literal number back as a "result".
	if plainNumRe.MatchString(strings.TrimSpace(expr)) {
		if n, err := strconv.ParseFloat(strings.NewReplacer(",", "", " ", "").Replace(expr), 64); err == nil && n == v {
			return nil
		}
	}
	formatted := raw
	if !strings.Contains(raw, "e") {
		formatted = group(raw)
	}
	return &CalcResult{Raw: raw, Formatted: formatted, Kind: "math"}
}

var (
	baseRe = regexp.MustCompile(`(?i)^(\S+)\s+(?:to|in|as)\s+(hex|bin|oct|dec|decimal|binary|hexadecimal|octal)$`)
	hexRe  = regexp.MustCompile(`^0x[0-9a-f]+$`)
	binRe  = regexp.MustCompile(`^0b[01]+$`)
	octRe  = regexp.MustCompile(`^0o[0-7]+$`)
	decRe  = regexp.MustCompile(`^\d+$`)
)

func parseNum(s string) (int64, bool) {
	t := strings.ToLower(strings.ReplaceAll(s, "_", ""))
	var n int64
	var err error
	switch {
	case hexRe.MatchString(t):
		n, err = strconv.ParseInt(t[2:], 16, 64)
	case binRe.MatchString(t):
		n, err = strconv.ParseInt(t[2:], 2, 64)
	case octRe.MatchString(t):
		n, err = strconv.ParseInt(t[2:], 8, 64)
	case decRe.MatchString(t):
		n, err = strconv.ParseInt(t, 10, 64)
	default:
		return 0, false
	}
	return n, err == nil && n <= 1<<53-1 // JavaScript's safe-integer range, like the TS version
}

func evalBase(expr string) *CalcResult {
	m := baseRe.FindStringSubmatch(expr)
	if m == nil {
		return nil
	}
	n, ok := parseNum(m[1])
	if !ok {
		return nil
	}
	t := strings.ToLower(m[2])
	var out string
	switch {
	case strings.HasPrefix(t, "hex"):
		out = "0x" + strconv.FormatInt(n, 16)
	case strings.HasPrefix(t, "bin"):
		out = "0b" + strconv.FormatInt(n, 2)
	case strings.HasPrefix(t, "oct"):
		out = "0o" + strconv.FormatInt(n, 8)
	default:
		out = strconv.FormatInt(n, 10)
	}
	return &CalcResult{Raw: out, Formatted: out, Kind: "base"}
}

var percentRe = regexp.MustCompile(`(?i)^(-?[\d.]+)\s*%\s+(of|off|on)\s+(-?[\d.]+)$`)

func evalPercent(expr string) *CalcResult {
	m := percentRe.FindStringSubmatch(expr)
	if m == nil {
		return nil
	}
	p, err1 := strconv.ParseFloat(m[1], 64)
	b, err2 := strconv.ParseFloat(m[3], 64)
	if err1 != nil || err2 != nil {
		return nil
	}
	var v float64
	switch strings.ToLower(m[2]) {
	case "of":
		v = b * p / 100
	case "off":
		v = b - b*p/100
	default:
		v = b + b*p/100
	}
	return &CalcResult{Raw: calcFmt(v), Formatted: group(calcFmt(v)), Kind: "percent"}
}

var (
	relDateRe = regexp.MustCompile(`(?i)^(today|now|tomorrow|yesterday)?\s*([+-])\s*(\d+)\s*(minute|hour|day|week|month|year)s?$`)
	agoDateRe = regexp.MustCompile(`(?i)^(\d+)\s*(minute|hour|day|week|month|year)s?\s+(ago|from now)$`)
	nowRe     = regexp.MustCompile(`(?i)^now`)
)

func fmtDate(d time.Time, withTime bool) string {
	if withTime {
		return d.Format("Monday, 2006-01-02 15:04")
	}
	return d.Format("Monday, 2006-01-02")
}

// EvalDate handles "today + 45 days", "3 days ago", "now + 2 hours", ...
func EvalDate(expr string, now time.Time) *CalcResult {
	var base time.Time
	var sign, n int
	var unit string
	if m := relDateRe.FindStringSubmatch(expr); m != nil {
		if m[1] == "" {
			return nil
		}
		base = now
		switch strings.ToLower(m[1]) {
		case "tomorrow":
			base = base.AddDate(0, 0, 1)
		case "yesterday":
			base = base.AddDate(0, 0, -1)
		}
		sign = 1
		if m[2] == "-" {
			sign = -1
		}
		n, _ = strconv.Atoi(m[3])
		unit = strings.ToLower(m[4])
	} else if m := agoDateRe.FindStringSubmatch(expr); m != nil {
		base = now
		sign = 1
		if strings.ToLower(m[3]) == "ago" {
			sign = -1
		}
		n, _ = strconv.Atoi(m[1])
		unit = strings.ToLower(m[2])
	} else {
		return nil
	}
	if n > 100_000 {
		return nil
	}
	var d time.Time
	switch unit {
	case "month":
		d = base.AddDate(0, sign*n, 0)
	case "year":
		d = base.AddDate(sign*n, 0, 0)
	default:
		step := map[string]time.Duration{"minute": time.Minute, "hour": time.Hour, "day": 24 * time.Hour, "week": 7 * 24 * time.Hour}[unit]
		d = base.Add(time.Duration(sign*n) * step)
	}
	s := fmtDate(d, unit == "minute" || unit == "hour" || nowRe.MatchString(expr))
	return &CalcResult{Raw: s, Formatted: s, Kind: "date"}
}

var zoneAliases = map[string]string{
	"utc": "UTC", "gmt": "UTC", "z": "UTC",
	"pst": "America/Los_Angeles", "pdt": "America/Los_Angeles", "pt": "America/Los_Angeles",
	"mst": "America/Denver", "mdt": "America/Denver", "mt": "America/Denver",
	"cst": "America/Chicago", "cdt": "America/Chicago", "ct": "America/Chicago",
	"est": "America/New_York", "edt": "America/New_York", "et": "America/New_York",
	"cet": "Europe/Paris", "cest": "Europe/Paris", "bst": "Europe/London", "jst": "Asia/Tokyo",
	"ist": "Asia/Kolkata", "aest": "Australia/Sydney", "nyc": "America/New_York",
	"sf": "America/Los_Angeles", "la": "America/Los_Angeles", "london": "Europe/London",
	"paris": "Europe/Paris", "berlin": "Europe/Berlin", "tokyo": "Asia/Tokyo", "sydney": "Australia/Sydney",
	"mumbai": "Asia/Kolkata", "delhi": "Asia/Kolkata", "dubai": "Asia/Dubai", "singapore": "Asia/Singapore",
	"seoul": "Asia/Seoul", "shanghai": "Asia/Shanghai", "hong kong": "Asia/Hong_Kong",
}

var zoneRegions = []string{"America", "Europe", "Asia", "Africa", "Australia", "Pacific", "Atlantic", "Indian", "Antarctica"}

func titleWords(s, sep string) string {
	parts := strings.Fields(strings.ReplaceAll(s, "_", " "))
	for i, p := range parts {
		r := []rune(strings.ToLower(p))
		r[0] = unicode.ToUpper(r[0])
		parts[i] = string(r)
	}
	return strings.Join(parts, sep)
}

// zoneCache remembers lookups, misses included: "5 km to mile" looks like a time-zone conversion, and
// each miss would otherwise read the zone database from disk.
var zoneCache sync.Map // lowercased name -> *time.Location (nil for a miss)

// ResolveZone maps an alias, IANA name (any case) or city ("new york") to a location.
func ResolveZone(name string) *time.Location {
	k := strings.ToLower(strings.TrimSpace(name))
	if k == "" || strings.Contains(k, "..") {
		return nil
	}
	if v, ok := zoneCache.Load(k); ok {
		return v.(*time.Location)
	}
	loc := resolveZone(k)
	zoneCache.Store(k, loc)
	return loc
}

func resolveZone(k string) *time.Location {
	cands := []string{}
	if z, ok := zoneAliases[k]; ok {
		cands = append(cands, z)
	}
	if strings.Contains(k, "/") {
		segs := strings.Split(k, "/")
		for i, s := range segs {
			segs[i] = titleWords(s, "_")
		}
		cands = append(cands, strings.Join(segs, "/"), strings.ToUpper(k))
	} else {
		city := titleWords(k, "_")
		for _, r := range zoneRegions {
			cands = append(cands, r+"/"+city)
		}
		cands = append(cands, strings.ToUpper(k))
	}
	for _, c := range cands {
		if loc, err := time.LoadLocation(c); err == nil && c != "Local" && c != "" {
			return loc
		}
	}
	return nil
}

var tzRe = regexp.MustCompile(`(?i)^(\d{1,2})(?::(\d{2}))?\s*(am|pm)?\s+([A-Za-z_/ ]+?)\s+(?:in|to)\s+([A-Za-z_/ ]+)$`)

// EvalTimezone handles "3pm PST in Tokyo".
func EvalTimezone(expr string, now time.Time) *CalcResult {
	m := tzRe.FindStringSubmatch(expr)
	if m == nil {
		return nil
	}
	h, _ := strconv.Atoi(m[1])
	mi := 0
	if m[2] != "" {
		mi, _ = strconv.Atoi(m[2])
	}
	switch strings.ToLower(m[3]) {
	case "pm":
		if h < 12 {
			h += 12
		}
	case "am":
		if h == 12 {
			h = 0
		}
	}
	if h > 23 || mi > 59 {
		return nil
	}
	from, to := ResolveZone(m[4]), ResolveZone(m[5])
	if from == nil || to == nil {
		return nil
	}
	inst := time.Date(now.Year(), now.Month(), now.Day(), h, mi, 0, 0, from)
	out := inst.In(to).Format("Mon 3:04 PM MST")
	return &CalcResult{Raw: out, Formatted: out, Kind: "timezone"}
}

// Calculate tries every evaluator; nil when the input isn't something we can compute.
func Calculate(input string, now time.Time) (r *CalcResult) {
	defer func() {
		if recover() != nil {
			r = nil
		}
	}()
	expr := strings.TrimSpace(input)
	if expr == "" || len([]rune(expr)) > maxExpr || badCharsRe.MatchString(expr) {
		return nil
	}
	for _, f := range []func() *CalcResult{
		func() *CalcResult { return evalPercent(expr) },
		func() *CalcResult { return evalBase(expr) },
		func() *CalcResult { return EvalDate(expr, now) },
		func() *CalcResult { return EvalTimezone(expr, now) },
		func() *CalcResult { return evalMath(expr) },
	} {
		if r := f(); r != nil {
			return r
		}
	}
	return nil
}

var currencyRe = regexp.MustCompile(`(?i)^([\d.]+)\s*([a-z]{3})\s+(?:to|in)\s+([a-z]{3})$`)

// ConvertCurrency uses a user-edited table of rates per USD ("100 usd to eur"); no network.
func ConvertCurrency(input string, rates map[string]float64) *CalcResult {
	m := currencyRe.FindStringSubmatch(strings.TrimSpace(input))
	if m == nil {
		return nil
	}
	a, b := rates[strings.ToUpper(m[2])], rates[strings.ToUpper(m[3])]
	n, err := strconv.ParseFloat(m[1], 64)
	if a == 0 || b == 0 || err != nil {
		return nil
	}
	v := n / a * b
	return &CalcResult{Raw: calcFmt(v), Formatted: group(calcFmt(v)) + " " + strings.ToUpper(m[3]), Kind: "unit"}
}
