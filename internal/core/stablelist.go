package core

import "sort"

// StableList never reorders under the cursor. The first batch is sorted freely; later batches are
// merged only into the region after the selection, so rows at or above the selected row never move.
type StableList struct{ Items []ResultItem }

func (l *StableList) Clear() { l.Items = nil }

// Merge merges a batch. selected is -1 when nothing is selected yet. A duplicate (same provider + id)
// with a higher score replaces the existing row in place.
func (l *StableList) Merge(batch []ResultItem, selected int) {
	key := func(i ResultItem) string { return i.ProviderID + "\x00" + i.ID }
	at := make(map[string]int, len(l.Items))
	for n, it := range l.Items {
		at[key(it)] = n
	}
	var fresh []ResultItem
	for _, it := range batch {
		n, ok := at[key(it)]
		switch {
		case !ok:
			fresh = append(fresh, it)
			at[key(it)] = -1 // later duplicates within the same batch are dropped
		case n >= 0 && it.Score > l.Items[n].Score:
			l.Items[n] = it
		}
	}
	keep := max(0, selected+1)
	keep = min(keep, len(l.Items))
	tail := append(append([]ResultItem{}, l.Items[keep:]...), fresh...)
	sort.SliceStable(tail, func(a, b int) bool { return Less(tail[a], tail[b]) })
	l.Items = append(l.Items[:keep:keep], tail...)
}
