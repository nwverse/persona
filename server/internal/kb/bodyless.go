package kb

import "time"

// bodylessFilter narrows a bodyless-item read before its limit is applied. Hide receives the same effective
// sensitivity and category that kb.list derives from the item's own metadata, so callers never need a body read.
type bodylessFilter struct {
	observedSince time.Time
	hide          func(sensitive bool, category string) bool
}

// allows applies visibility first, then the observation-time floor. The memo is request-local and avoids resolving
// the same kind/id more than once when a caller evaluates linked evidence as well.
func (f bodylessFilter) allows(kind string, it *Item, memo *VisibilityMemo) bool {
	if f.hide != nil {
		en := itemEntry(kind, it)
		if memo.Hidden(kind, it.ID, func() bool { return f.hide(en.Sensitive, en.Category) }) {
			return false
		}
	}
	return f.observedSince.IsZero() || !bodylessObservedAt(it).Before(f.observedSince)
}

// bodylessObservedAt is the later of the item's event time and the last time the source observed it.
func bodylessObservedAt(it *Item) time.Time {
	if it.At.After(it.Seen) {
		return it.At
	}
	return it.Seen
}
