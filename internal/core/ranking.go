package core

import (
	"math"
	"sort"
)

type RankContext struct {
	Query    string
	Weights  map[string]float64
	Frecency *Frecency
}

// FinalScore = matchScore × providerWeight × frecencyBoost. Negative scores are floored at 1.
func FinalScore(it ResultItem, ctx RankContext) float64 {
	w := 1.0
	if v, ok := ctx.Weights[it.ProviderID]; ok {
		w = v
	}
	f := 1.0
	if ctx.Frecency != nil {
		key := it.FrecencyKey
		if key == "" {
			key = it.ID
		}
		f = ctx.Frecency.Boost(ctx.Query, key)
	}
	return math.Max(it.Score, 1) * w * f
}

// Less is the deterministic ordering: score desc, then provider id, then id.
func Less(a, b ResultItem) bool {
	if a.Score != b.Score {
		return a.Score > b.Score
	}
	if a.ProviderID != b.ProviderID {
		return a.ProviderID < b.ProviderID
	}
	return a.ID < b.ID
}

// Rank rescores and sorts a copy of items.
func Rank(items []ResultItem, ctx RankContext) []ResultItem {
	out := make([]ResultItem, len(items))
	for i, it := range items {
		it.Score = FinalScore(it, ctx)
		out[i] = it
	}
	sort.SliceStable(out, func(a, b int) bool { return Less(out[a], out[b]) })
	return out
}
