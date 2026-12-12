package routinecheck

import (
	"context"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

var errInvalidWatchResult = errors.New("node returned an invalid observation or execution failure")

// ErrWatchUnavailable reports that the computer cannot run this observation.
var ErrWatchUnavailable = errors.New("computer is offline or does not support command watches")

// ValidateWatch checks the condition and fills in default timing.
func ValidateWatch(w *db.ParkWatchCondition) error {
	if w == nil {
		return errors.New("evidence.watch is required")
	}
	if w.Interval == 0 {
		w.Interval = 300
	}
	if w.Timeout == 0 {
		w.Timeout = 30
	}
	if strings.TrimSpace(w.Machine) == "" || strings.TrimSpace(w.Command) == "" || len(w.Command) > 4096 || strings.ContainsRune(w.Command, 0) {
		return errors.New("watch requires a computer and a command of at most 4096 bytes")
	}
	if w.Interval < 60 || w.Interval > 30*24*60*60 || w.Timeout < 1 || w.Timeout > 120 {
		return errors.New("watch interval must be at least 60 seconds and timeout between 1 and 120 seconds")
	}
	switch w.Trigger {
	case "exit_code":
		if w.ExitCode < 0 || w.ExitCode > 1 {
			return errors.New("watch exit_code must be 0 or 1; other statuses are execution failures")
		}
	case "changed":
	case "match":
		if w.Match == "" || len(w.Match) > 2048 {
			return errors.New("watch match requires a literal of at most 2048 bytes")
		}
	default:
		return errors.New("watch trigger must be exit_code, changed or match")
	}
	return nil
}

// ObserveWatch evaluates only a successful execution. The first changed result establishes the baseline.
func ObserveWatch(w db.ParkWatchCondition, prev db.ParkWatchObservation, result proto.RoutineCheckResult, runErr error, now time.Time) db.ParkWatchObservation {
	next := prev
	next.CheckedAt = now
	next.Result = result
	next.Failure = nil
	next.Hit = false
	_, hashErr := hex.DecodeString(result.OutputHash)
	if runErr == nil && (hashErr != nil || len(result.OutputHash) != 64 || result.ExitCode < 0 || result.ExitCode > 1) {
		runErr = errInvalidWatchResult
	}
	if runErr != nil {
		code := assistantwire.TodoWaitWatchFailureCodeExecutionFailed
		switch {
		case errors.Is(runErr, context.DeadlineExceeded):
			code = assistantwire.TodoWaitWatchFailureCodeTimeout
		case errors.Is(runErr, context.Canceled):
			code = assistantwire.TodoWaitWatchFailureCodeCancelled
		case errors.Is(runErr, errInvalidWatchResult):
			code = assistantwire.TodoWaitWatchFailureCodeInvalidResult
		case errors.Is(runErr, ErrWatchUnavailable):
			code = assistantwire.TodoWaitWatchFailureCodeUnavailable
		}
		next.Failure = &assistantwire.TodoWaitWatchFailure{Code: code, Message: textfmt.Clip(runErr.Error(), 2048)}
		next.Failures++
		return next
	}
	next.Failures = 0
	switch w.Trigger {
	case "exit_code":
		next.Hit = result.ExitCode == w.ExitCode
	case "changed":
		if result.ExitCode == 0 {
			next.Hit = prev.Baseline != "" && prev.Baseline != result.OutputHash
			next.Baseline = result.OutputHash
		}
	case "match":
		next.Hit = result.ExitCode == 0 && result.Matched
	}
	return next
}
