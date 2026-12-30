package kb

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/recordingwire"
)

func entryInObservedRangeInZone(en Entry, zone *time.Location, since, until time.Time) bool {
	if en.RecordingDate != "" && en.Seen.IsZero() {
		if zone == nil {
			zone = time.UTC
		}
		start, end, ok := recordingwire.DayStart(en.RecordingDate, zone)
		return ok && !start.Before(since) && (until.IsZero() || !end.After(until))
	}
	at := EntryObservedAt(en)
	return !at.Before(since) && (until.IsZero() || at.Before(until))
}

// ObservedRecentEntries applies the EntryObservedAt semantics to the recent
// window using UTC for civil-date day-recording fallbacks: it keeps entries
// whose max(updated, first seen) lies in [since, until) (or whose full civil
// recording day lies in [since, until) when RecordingDate is set and Seen is
// zero) and returns them newest observed first, with the update time as a
// stable tie breaker. The input slice is not modified.
func ObservedRecentEntries(entries []Entry, since, until time.Time) []Entry {
	return ObservedRecentEntriesInZone(entries, time.UTC, since, until)
}

// ObservedRecentEntriesInZone applies ObservedRecentEntries using zone for
// civil-date day-recording boundaries when an entry has RecordingDate set and
// Seen is zero. A nil zone defaults to UTC.
func ObservedRecentEntriesInZone(entries []Entry, zone *time.Location, since, until time.Time) []Entry {
	out := slices.Clone(entries)
	out = slices.DeleteFunc(out, func(en Entry) bool {
		return !entryInObservedRangeInZone(en, zone, since, until)
	})
	slices.SortStableFunc(out, func(a, b Entry) int {
		if c := EntryObservedAt(b).Compare(EntryObservedAt(a)); c != 0 {
			return c
		}
		return b.Updated.Compare(a.Updated)
	})
	return out
}
