package core

import (
	"slices"
	"sort"
	"strings"
	"unicode"
)

// FilterKeys are the key:value filters the parser recognises by default.
var FilterKeys = []string{"type", "in", "ext", "app"}

// Tokenize splits on whitespace, honoring "double" and 'single' quotes. Unterminated quotes run to the end.
func Tokenize(input string) []string {
	out := []string{}
	var cur strings.Builder
	var quote rune
	has := false
	for _, ch := range input {
		switch {
		case quote != 0:
			if ch == quote {
				quote = 0
			} else {
				cur.WriteRune(ch)
			}
		case ch == '"' || ch == '\'':
			quote, has = ch, true
		case unicode.IsSpace(ch):
			if has || cur.Len() > 0 {
				out = append(out, cur.String())
			}
			cur.Reset()
			has = false
		default:
			cur.WriteRune(ch)
			has = true
		}
	}
	if has || cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

// ParseQuery is the pure query parser. A trigger must match the start of the input (case-insensitive,
// longest wins) and, if it ends in a space, that space must be present. filterKeys nil = FilterKeys.
func ParseQuery(raw string, triggers []string, filterKeys []string) ParsedQuery {
	if filterKeys == nil {
		filterKeys = FilterKeys
	}
	rest := raw
	trigger := ""
	ts := slices.Clone(triggers)
	sort.SliceStable(ts, func(a, b int) bool { return len(ts[a]) > len(ts[b]) })
	for _, t := range ts {
		if t != "" && len(t) <= len(raw) && strings.EqualFold(raw[:len(t)], t) {
			trigger, rest = t, raw[len(t):]
			break
		}
	}
	filters := map[string]string{}
	terms := []string{}
	for _, tok := range Tokenize(rest) {
		if i := strings.IndexByte(tok, ':'); i > 0 && i < len(tok)-1 {
			if key := strings.ToLower(tok[:i]); slices.Contains(filterKeys, key) {
				filters[key] = tok[i+1:]
				continue
			}
		}
		terms = append(terms, tok)
	}
	q := ParsedQuery{Raw: raw, Text: strings.Join(terms, " "), Terms: terms, Filters: filters, Args: []string{}}
	if trigger != "" {
		q.Trigger = trigger
		if len(terms) > 0 {
			q.Command = terms[0]
			q.Args = terms[1:]
		}
	}
	return q
}
