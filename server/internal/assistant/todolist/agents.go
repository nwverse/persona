package todolist

import (
	"slices"
	"time"
)

// OrderAgents filters dismissed agents and orders active links newest-linked first,
// followed by released links latest-released first.
func OrderAgents[T any](agents []T, dismissed func(T) bool, linked func(T) time.Time, released func(T) *time.Time) []T {
	if len(agents) == 0 {
		return []T{}
	}
	var curr, past []T
	for _, a := range agents {
		if dismissed(a) {
			continue
		}
		if released(a) == nil {
			curr = append(curr, a)
		} else {
			past = append(past, a)
		}
	}
	if len(curr) > 1 {
		slices.SortStableFunc(curr, func(a, b T) int {
			la, lb := linked(a), linked(b)
			switch {
			case la.After(lb):
				return -1
			case lb.After(la):
				return 1
			default:
				return 0
			}
		})
	}
	if len(past) > 1 {
		slices.SortStableFunc(past, func(a, b T) int {
			ra, rb := released(a), released(b)
			if ra == nil || rb == nil {
				return 0
			}
			switch {
			case ra.After(*rb):
				return -1
			case rb.After(*ra):
				return 1
			default:
				return 0
			}
		})
	}
	out := make([]T, 0, len(curr)+len(past))
	out = append(out, curr...)
	out = append(out, past...)
	return out
}
