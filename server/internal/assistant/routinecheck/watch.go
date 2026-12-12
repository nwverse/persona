package routinecheck

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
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

// ParseError reports whether output contains a command-line parser's diagnostic. Watch output is untrusted data;
// callers only use this to classify execution, never to interpret the text as an instruction.
func ParseError(output string) bool {
	lower := strings.ToLower(output)
	for _, marker := range []string{
		"cli_parse_error", "unknown option", "unknown flag", "unrecognized option", "unrecognized arguments",
		"unrecognised option", "unexpected argument", "invalid option", "invalid argument value",
		"unknown json field", "unsupported field",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// OutputText returns the most useful bounded output the node retained. Summary already includes merged stdout and
// stderr (up to 2 KiB); Reason is its first line and is only added when Summary does not contain it.
func OutputText(result proto.RoutineCheckResult) string {
	reason, summary := strings.TrimSpace(result.Reason), strings.TrimSpace(result.Summary)
	switch {
	case summary == "":
		return reason
	case reason == "" || strings.Contains(summary, reason):
		return summary
	default:
		return reason + "\n" + summary
	}
}

func watchFailureCode(runErr error) assistantwire.TodoWaitWatchFailureCode {
	switch {
	case errors.Is(runErr, context.DeadlineExceeded):
		return assistantwire.TodoWaitWatchFailureCodeTimeout
	case errors.Is(runErr, context.Canceled):
		return assistantwire.TodoWaitWatchFailureCodeCancelled
	case errors.Is(runErr, errInvalidWatchResult):
		return assistantwire.TodoWaitWatchFailureCodeInvalidResult
	case errors.Is(runErr, ErrWatchUnavailable):
		return assistantwire.TodoWaitWatchFailureCodeUnavailable
	default:
		return assistantwire.TodoWaitWatchFailureCodeExecutionFailed
	}
}

func watchFailureMessage(runErr error, result proto.RoutineCheckResult, prefix string) string {
	parts := make([]string, 0, 3)
	if prefix != "" {
		parts = append(parts, prefix)
	}
	if runErr != nil {
		parts = append(parts, runErr.Error())
	}
	if output := OutputText(result); output != "" && (runErr == nil || !strings.Contains(runErr.Error(), output)) {
		parts = append(parts, output)
	}
	return textfmt.Clip(strings.Join(parts, ": "), 2048)
}

// ObserveWatch evaluates one poll. Exit code 1 is a legal predicate for exit_code triggers; match and changed
// require a zero exit, and a nonzero exit there is an execution failure rather than a non-match/unchanged value.
// Parser diagnostics fail every trigger because they describe the command rather than the observed object.
// Terminal failures (parse/usage/invalid result) are marked so the caller can stop polling a broken command;
// transport failures stay retryable. A successful observation resets the streak and FailureTold so a repaired command
// can alert on a later episode. The first changed result establishes the baseline.
func ObserveWatch(w db.ParkWatchCondition, prev db.ParkWatchObservation, result proto.RoutineCheckResult, runErr error, now time.Time) db.ParkWatchObservation {
	next := prev
	next.CheckedAt = now
	next.Result = result
	next.Hit = false
	_, hashErr := hex.DecodeString(result.OutputHash)
	invalidShape := runErr == nil && (hashErr != nil || len(result.OutputHash) != 64 || result.ExitCode < 0 || result.ExitCode > 1)
	if invalidShape {
		runErr = errInvalidWatchResult
	}
	if runErr != nil {
		next.Failure = &assistantwire.TodoWaitWatchFailure{Code: watchFailureCode(runErr), Message: watchFailureMessage(runErr, result, "")}
		next.FailureTerminal = errors.Is(runErr, errInvalidWatchResult)
		next.Failures++
		return next
	}
	if ParseError(OutputText(result)) {
		next.Failure = &assistantwire.TodoWaitWatchFailure{Code: assistantwire.TodoWaitWatchFailureCodeExecutionFailed,
			Message: watchFailureMessage(nil, result, fmt.Sprintf("watch command argument parse error (exit %d)", result.ExitCode))}
		next.FailureTerminal = true
		next.Failures++
		return next
	}
	switch w.Trigger {
	case "exit_code":
		next.Failure = nil
		next.FailureTerminal = false
		next.Failures = 0
		next.FailureTold = false
		next.Hit = result.ExitCode == w.ExitCode
		return next
	case "changed":
		if result.ExitCode != 0 {
			next.Failure = &assistantwire.TodoWaitWatchFailure{Code: assistantwire.TodoWaitWatchFailureCodeExecutionFailed,
				Message: "changed watch command exited nonzero"}
			next.FailureTerminal = false
			next.Failures++
			return next
		}
	case "match":
		if result.ExitCode != 0 {
			next.Failure = &assistantwire.TodoWaitWatchFailure{Code: assistantwire.TodoWaitWatchFailureCodeExecutionFailed,
				Message: "match watch command exited nonzero"}
			next.FailureTerminal = false
			next.Failures++
			return next
		}
	}
	next.Failure = nil
	next.FailureTerminal = false
	next.Failures = 0
	next.FailureTold = false
	switch w.Trigger {
	case "changed":
		next.Hit = prev.Baseline != "" && prev.Baseline != result.OutputHash
		next.Baseline = result.OutputHash
	case "match":
		next.Hit = result.Matched
	}
	return next
}

// Preflight validates one admission execution without evaluating its trigger. An exit_code watch may already observe
// its expected 0 or 1; match and changed must exit 0. Parse errors and invalid result shapes always reject
// admission. A transport error is returned to the caller, which decides whether to defer it to polling.
func PreflightWatch(w db.ParkWatchCondition, result proto.RoutineCheckResult, runErr error) error {
	observed := ObserveWatch(w, db.ParkWatchObservation{}, result, runErr, time.Now())
	if observed.Failure == nil {
		return nil
	}
	if observed.Failure.Message == "" {
		return errors.New("watch preflight failed")
	}
	return fmt.Errorf("watch preflight failed: %s", observed.Failure.Message)
}

// CheckCall is the node RPC used to run one watch command.
type CheckCall func(ctx context.Context, machine, method string, params, out any) error

// RunWatchCheck executes one observation through the node path with the same timeout as polling. available reports
// whether an announced node supports command watches. It never executes on the hub.
func RunWatchCheck(ctx context.Context, w *db.ParkWatchCondition, call CheckCall, available bool) (proto.RoutineCheckResult, error) {
	if !available {
		return proto.RoutineCheckResult{}, ErrWatchUnavailable
	}
	cctx, cancel := context.WithTimeout(ctx, time.Duration(w.Timeout+3)*time.Second)
	defer cancel()
	var result proto.RoutineCheckResult
	err := call(cctx, w.Machine, proto.MethodWatchCheck,
		proto.RoutineCheckParams{Command: w.Command, Timeout: w.Timeout, Match: w.Match}, &result)
	return result, err
}

// EpisodeDecision is the caller's row/park action after one observation; DecideEpisode makes one.
type EpisodeDecision struct {
	alert        bool
	terminalStop bool
	failedWait   bool
	wakeKey      string
}

// Alert reports whether the observation raises the one failure alert of its episode.
func (d EpisodeDecision) Alert() bool { return d.alert }

// TerminalStop reports whether a terminal failure stops the watch.
func (d EpisodeDecision) TerminalStop() bool { return d.terminalStop }

// FailedWait reports whether an open AgentWait fails after the third failure.
func (d EpisodeDecision) FailedWait() bool { return d.failedWait }

// WakeKey is the row's wake key, or "" when the observation wakes nobody.
func (d EpisodeDecision) WakeKey() string { return d.wakeKey }

// DecideEpisode maps an observation and the previous ledger to the poll row action. agentWait marks an AgentWait
// whose outcome is still open; the fixed threshold is shared with the three-failure alert.
func DecideEpisode(o, prev db.ParkWatchObservation, agentWait bool) EpisodeDecision {
	d := EpisodeDecision{failedWait: agentWait && o.Failures >= 3}
	if o.Hit {
		d.wakeKey = "hit@" + o.Result.OutputHash
	}
	if o.Failures >= 3 && !prev.FailureTold {
		d.alert = true
		if d.wakeKey == "" {
			d.wakeKey = "failures"
		}
	}
	if d.failedWait {
		d.wakeKey = ""
	} else if o.Failures >= 3 && o.FailureTerminal {
		d.terminalStop = true
	}
	return d
}

// FailureAlertDetail renders the one supervisor signal detail for a failed episode.
func FailureAlertDetail(o db.ParkWatchObservation, threshold int, limit int) string {
	if o.Hit || o.Failures < threshold {
		return ""
	}
	return textfmt.Clip(fmt.Sprintf(
		"Watch command failed %d consecutive times and cannot satisfy the wait; the command may be broken. Last diagnostic: %s",
		o.Failures, o.FailureMessage()), limit)
}
