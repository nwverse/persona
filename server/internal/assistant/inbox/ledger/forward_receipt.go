package ledger

import (
	"maps"
	"slices"
	"time"
)

// PruneForwardRecords keeps the most recent forwarding receipts.
func PruneForwardRecords[T any](m map[string]T, keep int, at func(T) time.Time) {
	keys := slices.SortedFunc(maps.Keys(m), func(a, b string) int { return at(m[b]).Compare(at(m[a])) })
	for _, key := range keys[min(keep, len(keys)):] {
		delete(m, key)
	}
}
