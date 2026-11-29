// Package matcher is a small Smith-Waterman-style fuzzy scorer in the spirit of fzf.
//
//   - Case-insensitive and diacritic-insensitive.
//   - Bonuses for word boundaries, camelCase humps, consecutive runs and prefix hits.
//   - Multi-token queries: every whitespace-separated token must match (AND).
//   - Never panics; inputs are length-capped. Safe for concurrent use.
package matcher

import (
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

const (
	maxText    = 256
	maxPattern = 64
	neg        = -1_000_000

	scoreMatch       = 16
	gapStart         = -3
	gapExt           = -1
	bonusBoundary    = 20
	bonusCamel       = 16
	bonusDigit       = 8
	bonusConsecutive = 6
	firstCharMult    = 2
	bonusExact       = 40
	bonusPrefix      = 20
)

var (
	foldOnce  sync.Once
	foldTable []rune // BMP fold table, built on first use
)

func buildFold() {
	foldTable = make([]rune, 0x10000)
	for c := 0; c < 0x10000; c++ {
		r := rune(c)
		switch {
		case c < 128:
			if c >= 'A' && c <= 'Z' {
				r = r + 32
			}
		case c >= 0xD800 && c <= 0xDFFF:
		default:
			d := []rune(norm.NFD.String(string(r)))
			if len(d) > 0 {
				r = unicode.ToLower(d[0])
			}
		}
		foldTable[c] = r
	}
}

// FoldRune strips diacritics from and lowercases one rune.
func FoldRune(r rune) rune {
	if r < 128 {
		if r >= 'A' && r <= 'Z' {
			return r + 32
		}
		return r
	}
	if r < 0x10000 {
		foldOnce.Do(buildFold)
		return foldTable[r]
	}
	return unicode.ToLower(r)
}

// Fold folds every rune of s (one rune in, one rune out).
func Fold(s string) string {
	rs := []rune(s)
	for i, r := range rs {
		rs[i] = FoldRune(r)
	}
	return string(rs)
}

// Prepared is a precomputed haystack.
type Prepared struct {
	Raw    []rune
	folded []rune
	bonus  []int8
}

func classOf(c rune) int { // 0 other/space, 1 lower, 2 upper, 3 digit
	switch {
	case c >= 'a' && c <= 'z':
		return 1
	case c >= 'A' && c <= 'Z':
		return 2
	case c >= '0' && c <= '9':
		return 3
	case c > 127:
		if unicode.IsUpper(c) {
			return 2
		}
		return 1 // like the TS port: any other non-ASCII rune counts as a lowercase letter
	}
	return 0
}

// Prepare precomputes the folded haystack and per-position boundary bonuses.
func Prepare(text string) *Prepared {
	raw := []rune(text)
	if len(raw) > maxText {
		raw = raw[:maxText]
	}
	p := &Prepared{Raw: raw, folded: make([]rune, len(raw)), bonus: make([]int8, len(raw))}
	prev := 0
	for i, c := range raw {
		p.folded[i] = FoldRune(c)
		cls := classOf(c)
		var b int8
		if cls != 0 {
			switch {
			case prev == 0:
				b = bonusBoundary
			case prev == 1 && cls == 2:
				b = bonusCamel
			case prev != 3 && cls == 3:
				b = bonusDigit
			}
		}
		p.bonus[i] = b
		prev = cls
	}
	return p
}

// Compiled is a compiled query: folded tokens.
type Compiled struct{ Tokens [][]rune }

// Compile folds and splits a query into tokens.
func Compile(query string) Compiled {
	rs := []rune(query)
	if len(rs) > 256 {
		rs = rs[:256]
	}
	var toks [][]rune
	for _, f := range strings.Fields(Fold(string(rs))) {
		t := []rune(f)
		if len(t) > maxPattern {
			t = t[:maxPattern]
		}
		toks = append(toks, t)
	}
	return Compiled{Tokens: toks}
}

// Match is a score plus matched rune positions (ascending).
type Match struct {
	Score     int
	Positions []int
}

type scratch struct {
	prevM, curM [maxText]int32
	back        [maxPattern * maxText]int16
	slotOf      [0x10000]int8
	slotChar    [maxPattern]rune
	pSlot       [maxPattern]uint8
	occN        [maxPattern]int16
	occ         [maxPattern * maxText]int16
}

var pool = sync.Pool{New: func() any {
	s := &scratch{}
	for i := range s.slotOf {
		s.slotOf[i] = -1
	}
	return s
}}

func scoreSingle(pc rune, p *Prepared) (int, int, bool) {
	t := p.folded
	n := len(t)
	best, bestJ := neg, -1
	for j := 0; j < n; j++ {
		if t[j] != pc {
			continue
		}
		start := int(p.bonus[j])
		if j == 0 {
			start = bonusBoundary
		}
		v := scoreMatch + start*firstCharMult
		if j > 0 {
			v += gapStart + gapExt*min(j-1, 8)
		}
		if v > best {
			best, bestJ = v, j
		}
	}
	if bestJ < 0 {
		return 0, 0, false
	}
	score := best
	if n == 1 {
		score += bonusExact
	} else if bestJ == 0 {
		score += bonusPrefix
	}
	score -= min(n-1, 40) >> 2
	return score, bestJ, true
}

func hasPrefix(t, p []rune) bool {
	if len(p) > len(t) {
		return false
	}
	for i := range p {
		if t[i] != p[i] {
			return false
		}
	}
	return true
}

// slot returns the pattern slot of c (-1 if none). Runes outside the BMP use a linear scan.
func (s *scratch) slot(c rune, ns int) int {
	if c < 0x10000 {
		return int(s.slotOf[c])
	}
	for i := 0; i < ns; i++ {
		if s.slotChar[i] == c {
			return i
		}
	}
	return -1
}

// scoreToken scores one token. The DP only visits positions where the pattern character occurs
// (sparse); the gap penalty is linear so the best predecessor is a running prefix-max.
func scoreToken(p []rune, prep *Prepared, wantPos bool, s *scratch) (int, []int, bool) {
	t := prep.folded
	n, m := len(t), len(p)
	if m == 0 {
		return 0, nil, true
	}
	if m > n {
		return 0, nil, false
	}
	if m == 1 {
		sc, j, ok := scoreSingle(p[0], prep)
		if !ok {
			return 0, nil, false
		}
		return sc, []int{j}, true
	}
	bonus := prep.bonus
	ns := 0
	defer func() {
		for i := 0; i < ns; i++ {
			if c := s.slotChar[i]; c < 0x10000 {
				s.slotOf[c] = -1
			}
		}
	}()
	for i := 0; i < m; i++ {
		c := p[i]
		sl := s.slot(c, ns)
		if sl < 0 {
			sl = ns
			ns++
			if c < 0x10000 {
				s.slotOf[c] = int8(sl)
			}
			s.slotChar[sl] = c
			s.occN[sl] = 0
		}
		s.pSlot[i] = uint8(sl)
	}
	for j := 0; j < n; j++ {
		if sl := s.slot(t[j], ns); sl >= 0 {
			c := s.occN[sl]
			s.occ[sl*maxText+int(c)] = int16(j)
			s.occN[sl] = c + 1
		}
	}
	prevM, curM := &s.prevM, &s.curM
	for i := 0; i < m; i++ {
		sl := int(s.pSlot[i])
		cnt := int(s.occN[sl])
		if cnt == 0 {
			return 0, nil, false
		}
		base := sl * maxText
		if i == 0 {
			for a := 0; a < cnt; a++ {
				j := int(s.occ[base+a])
				start := int(bonus[j])
				if j == 0 {
					start = bonusBoundary
				}
				mv := scoreMatch + start*firstCharMult
				if j > 0 {
					mv += gapStart + gapExt*min(j-1, 8)
				}
				curM[j] = int32(mv)
				if wantPos {
					s.back[j] = -1
				}
			}
		} else {
			ps := int(s.pSlot[i-1])
			pbase := ps * maxText
			pcnt := int(s.occN[ps])
			prevChar := s.slotChar[ps]
			pa := 0
			bestH, bestK := int32(neg), -1
			for a := 0; a < cnt; a++ {
				j := int(s.occ[base+a])
				for pa < pcnt && int(s.occ[pbase+pa]) < j {
					k := int(s.occ[pbase+pa])
					if mk := prevM[k]; mk > neg {
						if h := mk - gapExt*int32(k); h >= bestH {
							bestH, bestK = h, k
						}
					}
					pa++
				}
				start := int32(bonus[j])
				if j == 0 {
					start = bonusBoundary
				}
				mv, from := int32(neg), -1
				if j > 0 && t[j-1] == prevChar {
					if d := prevM[j-1]; d > neg {
						mv = d + scoreMatch + max(start, bonusConsecutive)
						from = j - 1
					}
				}
				if bestK >= 0 {
					if v := bestH + gapStart + gapExt*int32(j-1) + scoreMatch + start; v > mv {
						mv, from = v, bestK
					}
				}
				curM[j] = mv
				if wantPos {
					s.back[i*maxText+j] = int16(from)
				}
			}
		}
		prevM, curM = curM, prevM
	}
	ls := int(s.pSlot[m-1])
	lcnt := int(s.occN[ls])
	best, bestJ := int32(neg), -1
	for a := 0; a < lcnt; a++ {
		j := int(s.occ[ls*maxText+a])
		if v := prevM[j]; v > best {
			best, bestJ = v, j
		}
	}
	if bestJ < 0 {
		return 0, nil, false
	}
	score := int(best)
	// Whole-string and prefix bonuses; shorter haystacks edge out longer ones.
	if m == n {
		score += bonusExact
	} else if hasPrefix(t, p) {
		score += bonusPrefix
	}
	score -= min(n-m, 40) >> 2
	var pos []int
	if wantPos {
		pos = make([]int, 0, m)
		j := bestJ
		for i := m - 1; i >= 0 && j >= 0; i-- {
			pos = append(pos, j)
			j = int(s.back[i*maxText+j])
		}
		for a, b := 0, len(pos)-1; a < b; a, b = a+1, b-1 {
			pos[a], pos[b] = pos[b], pos[a]
		}
	}
	return score, pos, true
}

// Score scores a prepared haystack against a compiled query; ok=false means no match.
func Score(p *Prepared, q Compiled) (int, bool) {
	if len(q.Tokens) == 0 {
		return 0, true
	}
	s := pool.Get().(*scratch)
	defer pool.Put(s)
	total := 0
	for _, tok := range q.Tokens {
		sc, _, ok := scoreToken(tok, p, false, s)
		if !ok {
			return 0, false
		}
		total += sc
	}
	return total, true
}

// MatchPrepared is like Score but also returns matched positions (for highlighting).
func MatchPrepared(p *Prepared, q Compiled) (Match, bool) {
	if len(q.Tokens) == 0 {
		return Match{Positions: []int{}}, true
	}
	s := pool.Get().(*scratch)
	defer pool.Put(s)
	total := 0
	set := map[int]struct{}{}
	for _, tok := range q.Tokens {
		sc, pos, ok := scoreToken(tok, p, true, s)
		if !ok {
			return Match{}, false
		}
		total += sc
		for _, x := range pos {
			set[x] = struct{}{}
		}
	}
	out := make([]int, 0, len(set))
	for x := range set {
		out = append(out, x)
	}
	sort.Ints(out)
	return Match{Score: total, Positions: out}, true
}

// Fuzzy is a one-shot match of a string.
func Fuzzy(text, query string) (Match, bool) { return MatchPrepared(Prepare(text), Compile(query)) }

// Ranked is one search hit.
type Ranked[T any] struct {
	Item  T
	Score int
	Index int
}

// Index is a list of prepared strings with top-k search. Equal scores keep insertion order.
type Index[T any] struct {
	prepared []*Prepared
	items    []T
}

func (x *Index[T]) Len() int { return len(x.items) }
func (x *Index[T]) Add(text string, item T) {
	x.prepared = append(x.prepared, Prepare(text))
	x.items = append(x.items, item)
}
func (x *Index[T]) Clear() { x.prepared, x.items = nil, nil }

// Search returns the top `limit` items for query.
func (x *Index[T]) Search(query string, limit int) []Ranked[T] {
	q := Compile(query)
	top := make([]Ranked[T], 0, limit+1)
	for i, p := range x.prepared {
		sc, ok := Score(p, q)
		if !ok {
			continue
		}
		if len(top) >= limit && sc <= top[len(top)-1].Score {
			continue
		}
		k := len(top)
		for k > 0 && sc > top[k-1].Score {
			k--
		}
		top = append(top, Ranked[T]{})
		copy(top[k+1:], top[k:])
		top[k] = Ranked[T]{Item: x.items[i], Score: sc, Index: i}
		if len(top) > limit {
			top = top[:limit]
		}
	}
	return top
}

// LeanHit is a searchLean result.
type LeanHit struct{ Index, Score int }

func subseqLean(raw string, tok []rune) bool {
	j, m := 0, len(tok)
	for _, r := range raw {
		if j >= m {
			break
		}
		if FoldRune(r) == tok[j] {
			j++
		}
	}
	return j == m
}

// SearchLean is a top-k search over raw strings without per-item prepared state. Only candidates that
// pass a subsequence prefilter are prepared. budget > 0 stops early and returns the best so far.
func SearchLean(texts []string, query string, limit int, budget time.Duration) []LeanHit {
	q := Compile(query)
	top := make([]LeanHit, 0, limit+1)
	start := time.Now()
	for i, t := range texts {
		if budget > 0 && i&4095 == 0 && time.Since(start) > budget {
			break
		}
		ok := true
		for _, tok := range q.Tokens {
			if !subseqLean(t, tok) {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		sc, ok := Score(Prepare(t), q)
		if !ok || (len(top) >= limit && sc <= top[len(top)-1].Score) {
			continue
		}
		k := len(top)
		for k > 0 && top[k-1].Score < sc {
			k--
		}
		top = append(top, LeanHit{})
		copy(top[k+1:], top[k:])
		top[k] = LeanHit{Index: i, Score: sc}
		if len(top) > limit {
			top = top[:limit]
		}
	}
	return top
}
