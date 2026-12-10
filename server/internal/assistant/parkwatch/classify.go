// Package parkwatch classifies command-watch execution and observation results. It never runs a command: the
// assistant owns approval, persistence and scheduling, and the node owns execution.
//
//persona:layer library
package parkwatch

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

var (
	// ErrInvalidResult means the node returned a result that cannot be an observation.
	ErrInvalidResult = errors.New("node returned an invalid observation or execution failure")
	// ErrUnavailable means no capable online node executed the watch.
	ErrUnavailable = errors.New("computer is offline or does not support command watches")
)

// Observation is the persisted state of one watch. FailureTold belongs to the current consecutive-failure episode;
// a successful observation clears it so a later broken episode can alert again.
type Observation struct {
	Baseline    string                              `json:"baseline,omitempty"`
	CheckedAt   time.Time                           `json:"checked_at,omitzero"`
	Result      proto.RoutineCheckResult            `json:"result"`
	Failure     *assistantwire.TodoWaitWatchFailure `json:"failure,omitempty"`
	Failures    int                                 `json:"failures,omitempty"`
	FailureTold bool                                `json:"failure_told,omitempty"`
	Hit         bool                                `json:"hit,omitempty"`
}

// UnmarshalJSON also reads the old string error shape. Only storage reads accept it; new writes and public
// projections always use the typed failure.
func (o *Observation) UnmarshalJSON(data []byte) error {
	type stored Observation
	var next stored
	legacy := struct {
		*stored
		LegacyError string `json:"error"`
	}{stored: &next}
	if err := json.Unmarshal(data, &legacy); err != nil {
		return err
	}
	if next.Failure == nil && legacy.LegacyError != "" {
		next.Failure = &assistantwire.TodoWaitWatchFailure{
			Code: assistantwire.TodoWaitWatchFailureCodeExecutionFailed, Message: legacy.LegacyError,
		}
	}
	*o = Observation(next)
	return nil
}

// Message returns the current typed failure or legacy error text.
func (o Observation) Message() string {
	if o.Failure == nil {
		return ""
	}
	return o.Failure.Message
}

// Apply advances the consecutive-failure ledger. A failed execution keeps the previous baseline. Any valid execution
// starts a new failure episode and clears the old told marker.
func (o Observation) Apply(v Verdict, checkedAt time.Time) Observation {
	next := o
	next.CheckedAt = checkedAt
	next.Result = v.Result
	next.Hit = v.Hit
	if v.FailureCode != "" {
		next.Failure = &assistantwire.TodoWaitWatchFailure{Code: v.FailureCode, Message: v.FailureMessage}
		next.Failures++
		return next
	}
	next.Failure = nil
	next.Failures = 0
	next.FailureTold = false
	if v.Baseline != "" {
		next.Baseline = v.Baseline
	}
	return next
}

// Verdict is one evaluation of a watch result. Baseline is the new changed-watch baseline; Hit and Failure are
// mutually exclusive. FailureMessage keeps the node's bounded output so a broken command can be diagnosed.
type Verdict struct {
	Result         proto.RoutineCheckResult
	Hit            bool
	Baseline       string
	FailureCode    assistantwire.TodoWaitWatchFailureCode
	FailureMessage string
}

// ParseError reports whether output contains a command-line parser's diagnostic. Watch output is untrusted data;
// callers only use this to classify execution, never to interpret the text as an instruction.
func ParseError(output string) bool {
	lower := strings.ToLower(output)
	for _, marker := range []string{
		"cli_parse_error", "unknown option", "unknown flag", "unrecognized option", "unrecognized arguments",
		"unrecognised option", "unexpected argument", "invalid option", "invalid argument value",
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

func failureMessage(runErr error, result proto.RoutineCheckResult, prefix string) string {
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
	return clip(strings.Join(parts, ": "), 2048)
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.TrimSpace(s[:n]) + "…"
}

func failure(runErr error, result proto.RoutineCheckResult, code assistantwire.TodoWaitWatchFailureCode, prefix string) Verdict {
	return Verdict{FailureCode: code, FailureMessage: failureMessage(runErr, result, prefix)}
}

func executionFailureCode(runErr error) assistantwire.TodoWaitWatchFailureCode {
	switch {
	case errors.Is(runErr, context.DeadlineExceeded):
		return assistantwire.TodoWaitWatchFailureCodeTimeout
	case errors.Is(runErr, context.Canceled):
		return assistantwire.TodoWaitWatchFailureCodeCancelled
	case errors.Is(runErr, ErrInvalidResult):
		return assistantwire.TodoWaitWatchFailureCodeInvalidResult
	case errors.Is(runErr, ErrUnavailable):
		return assistantwire.TodoWaitWatchFailureCodeUnavailable
	default:
		return assistantwire.TodoWaitWatchFailureCodeExecutionFailed
	}
}

// Observe evaluates one polling result. exit_code treats 0 and 1 as valid predicates. match and changed require a
// successful zero exit: their exit 1 is an execution failure, not a non-match or an unchanged value. Parse diagnostics
// fail every trigger, including exit_code, because they describe the command rather than the observed object.
func Observe(trigger string, wantExit int, previousBaseline string, result proto.RoutineCheckResult, runErr error) (out Verdict) {
	defer func() { out.Result = result }()
	if runErr != nil {
		return failure(runErr, result, executionFailureCode(runErr), "")
	}
	_, hashErr := hex.DecodeString(result.OutputHash)
	if hashErr != nil || len(result.OutputHash) != 64 || result.ExitCode < 0 {
		return failure(ErrInvalidResult, result, assistantwire.TodoWaitWatchFailureCodeInvalidResult, "")
	}
	if ParseError(OutputText(result)) {
		return failure(nil, result, assistantwire.TodoWaitWatchFailureCodeExecutionFailed,
			fmt.Sprintf("watch command argument parse error (exit %d)", result.ExitCode))
	}
	if result.ExitCode > 1 {
		return failure(ErrInvalidResult, result, assistantwire.TodoWaitWatchFailureCodeInvalidResult,
			fmt.Sprintf("watch command exited with unexpected status %d", result.ExitCode))
	}
	switch trigger {
	case "exit_code":
		return Verdict{Hit: result.ExitCode == wantExit}
	case "changed":
		if result.ExitCode != 0 {
			return failure(nil, result, assistantwire.TodoWaitWatchFailureCodeExecutionFailed,
				"changed watch command exited nonzero")
		}
		return Verdict{
			Hit:      previousBaseline != "" && previousBaseline != result.OutputHash,
			Baseline: result.OutputHash,
		}
	case "match":
		if result.ExitCode != 0 {
			return failure(nil, result, assistantwire.TodoWaitWatchFailureCodeExecutionFailed,
				"match watch command exited nonzero")
		}
		return Verdict{Hit: result.Matched}
	default:
		return failure(ErrInvalidResult, result, assistantwire.TodoWaitWatchFailureCodeInvalidResult, "unknown watch trigger")
	}
}

// Preflight validates one admission execution without evaluating its trigger. An exit_code watch may already observe
// its expected 0 or 1; match and changed must exit 0. Parse errors and statuses outside the node's 0/1 result range
// always reject admission. The returned message includes the node's bounded original diagnostic.
func Preflight(trigger string, result proto.RoutineCheckResult, runErr error) error {
	v := Observe(trigger, 0, "", result, runErr)
	if v.FailureCode == "" {
		return nil
	}
	if v.FailureMessage == "" {
		return errors.New("watch preflight failed")
	}
	return fmt.Errorf("watch preflight failed: %s", v.FailureMessage)
}
