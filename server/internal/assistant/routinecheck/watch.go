package routinecheck

import (
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/parkwatch"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

var errInvalidWatchResult = parkwatch.ErrInvalidResult

// ErrWatchUnavailable reports that the computer cannot run this observation.
var ErrWatchUnavailable = parkwatch.ErrUnavailable

// ValidateWatch checks the condition and fills in default timing.
func ValidateWatch(w *db.ParkWatchCondition) error {
	if w == nil {
		return errors.New("evidence.watch is required")
	}
	risk, interval, timeout, err := parkwatch.ValidateNewMatch(w.Machine, w.Command, w.Trigger, w.Match, w.MatchAny, w.MatchRegex, w.ExitCode, w.Interval, w.Timeout)
	w.Risk, w.Interval, w.Timeout = risk, interval, timeout
	return err
}

// ValidateStoredWatch preserves the literal match semantics of existing watches.
func ValidateStoredWatch(w *db.ParkWatchCondition) error {
	risk, interval, timeout, err := parkwatch.Validate(w.Machine, w.Command, w.Trigger, w.Match, w.MatchAny, w.MatchRegex, w.ExitCode, w.Interval, w.Timeout)
	w.Risk, w.Interval, w.Timeout = risk, interval, timeout
	return err
}

// ObserveWatch evaluates only a successful execution. The first changed result establishes the baseline.
func ObserveWatch(w db.ParkWatchCondition, prev db.ParkWatchObservation, result proto.RoutineCheckResult, runErr error, now time.Time) db.ParkWatchObservation {
	v := parkwatch.Observe(w.Trigger, w.ExitCode, prev.Baseline, result, runErr)
	next := prev
	next.CheckedAt, next.Result, next.Hit = now, result, v.Hit()
	if v.FailureCode() != "" {
		next.Failure = &assistantwire.TodoWaitWatchFailure{Code: v.FailureCode(), Message: v.FailureMessage()}
		next.Failures++
		return next
	}
	next.Failure, next.Failures, next.FailureTold = nil, 0, false
	if v.Baseline() != "" {
		next.Baseline = v.Baseline()
	}
	return next
}
