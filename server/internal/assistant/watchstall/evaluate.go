package watchstall

import (
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/routinecheck"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Cause strings are the stuck-ledger causes the root package and supervisequeue share. They are
// declared here too so the component can name the case it produces without importing the root.
const (
	CauseMaxWait   = "watch_max_wait"
	CauseUnchanged = "watch_unchanged"
)

// IsCause reports whether a ledger cause is one of the watch-stall causes.
func IsCause(cause string) bool { return cause == CauseMaxWait || cause == CauseUnchanged }

// Case is the evaluated stall the root turns into a stuckCase and ledger incident.
type Case struct {
	Cause    string
	Since    time.Time
	Elapsed  time.Duration
	Expected time.Duration
	Key      string
	Detail   string
}

// Input is the neutral view of one parked watch the root derives from a Todo. It keeps the
// component free of root types and I/O.
type Input struct {
	Config      Settings
	ParkAt      time.Time
	Until       time.Time
	Watch       db.ParkWatchCondition
	Observation *db.ParkWatchObservation
	Now         time.Time
}

// Evaluate reports the watch-stall case for one watch round, or ok=false when the guard is off,
// the park deadline already owns the wake (Until reached), there is no observation yet, or neither
// bound is reached. The unchanged rule wins when both hold (routinecheck.WatchStall).
func Evaluate(in Input) (Case, bool) {
	if !GuardOn(in.Config) {
		return Case{}, false
	}
	// Once the park deadline arrives, parked_due owns the wake and the generic stuck watch is the
	// backstop; the stall guard only warns strictly before Until so the two ladders never double-fire.
	if !in.Until.IsZero() && !in.Now.Before(in.Until) {
		return Case{}, false
	}
	o := in.Observation
	if o == nil {
		return Case{}, false
	}
	maxWait, stallAfter := Bounds(in.Config, in.Watch)
	d, ok := routinecheck.WatchStall(in.ParkAt, *o, maxWait, stallAfter, in.Now)
	if !ok {
		return Case{}, false
	}
	cause := CauseMaxWait
	if d.Kind == routinecheck.StallUnchanged {
		cause = CauseUnchanged
	}
	return Case{
		Cause: cause, Since: d.Since, Elapsed: d.Elapsed, Expected: d.Expected, Key: d.Key,
		Detail: Detail(cause, d, o),
	}, true
}

// Detail renders the supervisor-facing explanation with elapsed time, bound, overrun and the latest
// bounded reading. It is English prose carried in the supervision prompt detail.
func Detail(cause string, d routinecheck.StallDecision, o *db.ParkWatchObservation) string {
	var b []byte
	switch cause {
	case CauseUnchanged:
		b = append(b, fmt.Sprintf("The watch reading stayed unchanged for %s (limit %s).",
			d.Elapsed.Round(time.Minute), d.Expected.Round(time.Minute))...)
	default:
		b = append(b, fmt.Sprintf("The watch has waited %s past its maximum wait of %s.",
			d.Elapsed.Round(time.Minute), d.Expected.Round(time.Minute))...)
	}
	if o != nil {
		if summary := clipOneLine(o.Result.Summary, 300); summary != "" {
			b = append(b, " Latest reading: "+summary...)
		} else if reason := clipOneLine(o.Result.Reason, 200); reason != "" {
			b = append(b, " Latest reading: "+reason...)
		}
		if !o.CheckedAt.IsZero() {
			b = append(b, fmt.Sprintf(" (checked %s).", o.CheckedAt.Format(time.RFC3339))...)
		}
	}
	b = append(b, " Check the external job, repark with a longer bound, change the command, or stop the watch."...)
	return string(b)
}

func clipOneLine(s string, n int) string {
	return textfmt.Clip(textfmt.OneLine(s), n)
}
