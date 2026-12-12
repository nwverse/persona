package routinecheck

import (
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// StallKind names which watch stall rule fired.
type StallKind string

const (
	// StallNone means the watch is not stalled by either bound.
	StallNone StallKind = ""
	// StallMaxWait means the watch has run past its independent maximum wait.
	StallMaxWait StallKind = "max_wait"
	// StallUnchanged means every recent successful reading carried the same output hash.
	StallUnchanged StallKind = "unchanged"
)

// StallDecision is the pure result of evaluating one watch round against its bounds.
type StallDecision struct {
	Kind     StallKind
	Since    time.Time
	Elapsed  time.Duration
	Expected time.Duration
	Key      string
}

// WatchStall evaluates whether an active, successfully observed watch is stalled. It is pure: the
// caller resolves effective bounds (per-watch values, setting defaults and explicit off) and supplies
// the current time. maxWait and stallAfter of zero disable their respective rule. The unchanged rule
// wins when both hold because it names the more specific failure; its key stays stable while the hash
// is unchanged, so one frozen stretch alerts and escalates once.
func WatchStall(parkAt time.Time, next db.ParkWatchObservation, maxWait, stallAfter time.Duration, now time.Time) (StallDecision, bool) {
	if next.Failure != nil || next.CheckedAt.IsZero() {
		return StallDecision{}, false
	}
	// A condition hit is handled by the existing review wake, never by the stall guard.
	if next.Hit {
		return StallDecision{}, false
	}
	if stallAfter > 0 && !next.LastChangeAt.IsZero() {
		since := next.LastChangeAt
		if elapsed := now.Sub(since); elapsed >= stallAfter {
			hash := next.Result.OutputHash
			return StallDecision{
				Kind: StallUnchanged, Since: since, Elapsed: elapsed, Expected: stallAfter,
				Key: fmt.Sprintf("watch_stall@%s@%s", parkAt.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano), hashPrefix(hash)),
			}, true
		}
	}
	if maxWait > 0 && !parkAt.IsZero() {
		if elapsed := now.Sub(parkAt); elapsed >= maxWait {
			return StallDecision{
				Kind: StallMaxWait, Since: parkAt, Elapsed: elapsed, Expected: maxWait,
				Key: "watch_max_wait@" + parkAt.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano),
			}, true
		}
	}
	return StallDecision{}, false
}

func hashPrefix(hash string) string {
	hash = strings.TrimSpace(hash)
	if len(hash) > 12 {
		return hash[:12]
	}
	if hash == "" {
		return "nohash"
	}
	return hash
}
