package supervisequeue

import (
	"strings"
	"time"
)

// LegacyCardlessClaim reads since when a wait had no card, and when that was noted, out of an older signal's key.
func LegacyCardlessClaim(g Signal) (since, stamp time.Time, ok bool) {
	raw, legacy := strings.CutPrefix(g.Key, "cardless-legacy@")
	if !legacy {
		return
	}
	before, after, separated := strings.Cut(raw, "@")
	since, firstErr := time.Parse(time.RFC3339Nano, before)
	stamp, secondErr := time.Parse(time.RFC3339Nano, after)
	return since, stamp, separated && firstErr == nil && secondErr == nil && !stamp.Before(since)
}
