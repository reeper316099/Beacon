package matcher

import (
	"fmt"
	"math/rand"
	"reflect"
	"strings"
	"testing"
	"time"
)

var raceEnabled bool // timing checks are meaningless under -race

func sc(t, q string) (int, bool) {
	m, ok := Fuzzy(t, q)
	return m.Score, ok
}

func rank(q string, items []string) []string {
	var x Index[string]
	for _, it := range items {
		x.Add(it, it)
	}
	var out []string
	for _, r := range x.Search(q, 50) {
		out = append(out, r.Item)
	}
	return out
}

func TestGoldenRanking(t *testing.T) {
	cases := []struct {
		q     string
		items []string
		want  string
	}{
		{"chr", []string{"Archer", "Chrome", "Orchard"}, "Chrome"},
		{"vsc", []string{"Visual Studio Code", "Vascular Scan"}, "Visual Studio Code"},
		{"ff", []string{"Firefox", "Safari Offline"}, "Firefox"},
		{"gc", []string{"getCwd", "segment"}, "getCwd"},
		{"term", []string{"Terminal Emulator Pro", "Terminal"}, "Terminal"},
	}
	for _, c := range cases {
		if got := rank(c.q, c.items); len(got) == 0 || got[0] != c.want {
			t.Errorf("%q: got %v want %s first", c.q, got, c.want)
		}
	}
	a, _ := sc("abc", "abc")
	b, _ := sc("a-b-c", "abc")
	c, _ := sc("xabcx", "abc")
	d, _ := sc("xaxbxcx", "abc")
	if a <= b || c <= d {
		t.Error("contiguous should beat scattered")
	}
	if _, ok := sc("Visual Studio Code", "vis code"); !ok {
		t.Error("all tokens present")
	}
	if _, ok := sc("Visual Studio", "vis code"); ok {
		t.Error("missing token must not match")
	}
	for _, p := range [][2]string{{"Café Résumé", "cafe resume"}, {"naïve", "NAIVE"}} {
		if _, ok := sc(p[0], p[1]); !ok {
			t.Errorf("diacritics: %v", p)
		}
	}
	for _, p := range [][2]string{{"abc", "cba"}, {"ab", "abc"}} {
		if _, ok := sc(p[0], p[1]); ok {
			t.Errorf("non-subsequence matched: %v", p)
		}
	}
	m, _ := Fuzzy("Visual Studio Code", "vsc")
	if !reflect.DeepEqual(m.Positions, []int{0, 7, 14}) {
		t.Errorf("positions %v", m.Positions)
	}
}

func randStr(r *rand.Rand, alphabet []rune, maxLen int) string {
	n := r.Intn(maxLen + 1)
	b := make([]rune, n)
	for i := range b {
		b[i] = alphabet[r.Intn(len(alphabet))]
	}
	return string(b)
}

func TestProperties(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	var any []rune
	for i := 0; i < 300; i++ {
		any = append(any, rune(r.Intn(0x2FFFF)))
	}
	for i := 0; i < 3000; i++ { // never panics on weird input
		Fuzzy(randStr(r, any, 300), randStr(r, any, 300))
	}
	ascii := []rune("abcdefgh XYZ-_1ÉéüÜ")
	for i := 0; i < 2000; i++ {
		tx, q := randStr(r, ascii, 40), randStr(r, ascii, 8)
		a, aok := sc(tx, strings.ToLower(q))
		b, bok := sc(tx, strings.ToUpper(q))
		if aok != bok || a != b {
			t.Fatalf("case-insensitive: %q %q", tx, q)
		}
		if m, ok := Fuzzy(tx, "  "); !ok || m.Score != 0 || len(m.Positions) != 0 {
			t.Fatal("empty query")
		}
	}
	sub := []rune("abcdefgh XYZ-_1")
	for i := 0; i < 2000; i++ {
		tx := randStr(r, sub, 40)
		rs := []rune(tx)
		if len(rs) == 0 {
			continue
		}
		a := r.Intn(len(rs))
		b := a + 1 + r.Intn(len(rs)-a)
		q := strings.Join(strings.Fields(string(rs[a:b])), "")
		if q == "" {
			continue
		}
		m, ok := Fuzzy(tx, q)
		if !ok {
			t.Fatalf("substring %q of %q did not match", q, tx)
		}
		for k := 1; k < len(m.Positions); k++ {
			if m.Positions[k] <= m.Positions[k-1] {
				t.Fatal("positions not ascending")
			}
		}
	}
	abc := []rune("abcdefg")
	for i := 0; i < 2000; i++ {
		tx := randStr(r, abc, 20)
		if len(tx) < 2 {
			continue
		}
		p := tx[:1+r.Intn(len(tx)-1)]
		a, aok := sc(tx, p)
		b, bok := sc("z "+tx, p)
		if !aok || !bok || a < b {
			t.Fatalf("prefix %q %q: %d %d", tx, p, a, b)
		}
	}
	ae := []rune("abcde")
	for i := 0; i < 2000; i++ {
		tx, q := randStr(r, ae, 30), randStr(r, ae, 5)
		if q == "" {
			continue
		}
		m, ok := Fuzzy(tx, q)
		if !ok {
			continue
		}
		var got []byte
		for _, p := range m.Positions {
			got = append(got, tx[p])
		}
		if string(got) != q {
			t.Fatalf("positions spell %q, want %q", got, q)
		}
	}
}

func TestDeterministic(t *testing.T) {
	var x Index[int]
	for i := 0; i < 100; i++ {
		x.Add(fmt.Sprintf("item%d", i%3), i)
	}
	a, b := x.Search("item", 100), x.Search("item", 100)
	if !reflect.DeepEqual(a, b) {
		t.Fatal("not deterministic")
	}
	eq := x.Search("item0", 100)
	for k := 1; k < len(eq); k++ {
		if eq[k].Item < eq[k-1].Item {
			t.Fatal("equal scores not in insertion order")
		}
	}
	p, q := Prepare("Visual Studio Code"), Compile("vsc")
	m, _ := MatchPrepared(p, q)
	s, _ := Score(p, q)
	if m.Score != s {
		t.Fatal("match and score disagree")
	}
}

func TestSearchLean(t *testing.T) {
	items := []string{"Visual Studio Code", "Vascular Scan", "Café Résumé", "notes.md", "Firefox", "Safari Offline"}
	for _, q := range []string{"vsc", "cafe", "ff", "notes md", "zzz"} {
		a := rank(q, items)
		var b []string
		for _, h := range SearchLean(items, q, 10, 0) {
			b = append(b, items[h.Index])
		}
		if !reflect.DeepEqual(a, b) {
			t.Errorf("%q: lean %v vs index %v", q, b, a)
		}
	}
	big := make([]string, 200_000)
	for i := range big {
		big[i] = fmt.Sprintf("file-%d-name", i)
	}
	FoldRune('é') // build the fold table outside the timed section
	st := time.Now()
	SearchLean(big, "fn", 5, 5*time.Millisecond)
	if !raceEnabled && time.Since(st) > 200*time.Millisecond {
		t.Fatal("budget ignored")
	}
}
