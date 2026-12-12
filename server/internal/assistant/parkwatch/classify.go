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

// Observation is the persisted result of one poll. Older observations stored a string error; only storage reads
// accept that shape, and new writes always use the typed failure.
type Observation struct {
	Baseline        string                              `json:"baseline,omitempty"`
	CheckedAt       time.Time                           `json:"checked_at,omitzero"`
	Result          proto.RoutineCheckResult            `json:"result"`
	Failure         *assistantwire.TodoWaitWatchFailure `json:"failure,omitempty"`
	Failures        int                                 `json:"failures,omitempty"`
	FailureTold     bool                                `json:"failure_told,omitempty"`
	FailureTerminal bool                                `json:"failure_terminal,omitempty"`
	Hit             bool                                `json:"hit,omitempty"`
}

// UnmarshalJSON reads both the current typed failure and the legacy string error shape.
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
		next.Failure = &assistantwire.TodoWaitWatchFailure{Code: assistantwire.TodoWaitWatchFailureCodeExecutionFailed, Message: legacy.LegacyError}
	}
	*o = Observation(next)
	return nil
}

// FailureMessage returns the bounded typed diagnostic, or "" when the observation succeeded.
func (o Observation) FailureMessage() string {
	if o.Failure == nil {
		return ""
	}
	return o.Failure.Message
}

// ErrInvalidResult means the node returned a result that cannot be an observation.
var ErrInvalidResult = errors.New("node returned an invalid observation or execution failure")

// ErrUnavailable means no capable online node executed the watch.
var ErrUnavailable = errors.New("computer is offline or does not support command watches")

// Verdict is one evaluation of a watch result. Hit and failure are mutually exclusive.
type Verdict struct {
	result         proto.RoutineCheckResult
	hit            bool
	baseline       string
	failureCode    assistantwire.TodoWaitWatchFailureCode
	failureMessage string
	// terminal marks a failure that retrying the same command cannot fix (a parse/usage error or an invalid
	// result shape). Three consecutive terminal failures end that watch episode; transport failures stay retryable.
	terminal bool
}

// Result returns the node result the verdict was built from.
func (v Verdict) Result() proto.RoutineCheckResult { return v.result }

// Hit reports whether the observation satisfies the trigger.
func (v Verdict) Hit() bool { return v.hit }

// Baseline is the output hash a changed trigger stores after this observation.
func (v Verdict) Baseline() string { return v.baseline }

// FailureCode is the typed failure code, empty for a successful observation.
func (v Verdict) FailureCode() assistantwire.TodoWaitWatchFailureCode { return v.failureCode }

// FailureMessage is the bounded, sanitized failure diagnostic.
func (v Verdict) FailureMessage() string { return v.failureMessage }

// Terminal reports whether retrying the same command cannot fix the failure (a parse/usage error or an invalid
// result shape). Transport failures are transient and stay retryable.
func (v Verdict) Terminal() bool { return v.terminal }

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

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.TrimSpace(s[:n]) + "…"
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

func failure(runErr error, result proto.RoutineCheckResult, code assistantwire.TodoWaitWatchFailureCode, prefix string) Verdict {
	return Verdict{failureCode: code, failureMessage: failureMessage(runErr, result, prefix)}
}

func terminalFailure(result proto.RoutineCheckResult, code assistantwire.TodoWaitWatchFailureCode, prefix string) Verdict {
	v := failure(nil, result, code, prefix)
	v.terminal = true
	return v
}

// ExecutionFailureCode maps a Go execution error to the closed wire failure set.
func ExecutionFailureCode(runErr error) assistantwire.TodoWaitWatchFailureCode {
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
// successful zero exit: their exit 1 is an execution failure, not a non-match or an unchanged value. Parse
// diagnostics fail every trigger, including exit_code, because they describe the command rather than the observed
// object.
func Observe(trigger string, wantExit int, previousBaseline string, result proto.RoutineCheckResult, runErr error) Verdict {
	out := Verdict{result: result}
	if runErr != nil {
		return failure(runErr, result, ExecutionFailureCode(runErr), "")
	}
	_, hashErr := hex.DecodeString(result.OutputHash)
	if hashErr != nil || len(result.OutputHash) != 64 || result.ExitCode < 0 {
		return terminalFailure(result, assistantwire.TodoWaitWatchFailureCodeInvalidResult, "")
	}
	if ParseError(OutputText(result)) {
		return terminalFailure(result, assistantwire.TodoWaitWatchFailureCodeExecutionFailed,
			fmt.Sprintf("watch command argument parse error (exit %d)", result.ExitCode))
	}
	if result.ExitCode > 1 {
		return terminalFailure(result, assistantwire.TodoWaitWatchFailureCodeInvalidResult,
			fmt.Sprintf("watch command exited with unexpected status %d", result.ExitCode))
	}
	switch trigger {
	case "exit_code":
		out.hit = result.ExitCode == wantExit
		return out
	case "changed":
		if result.ExitCode != 0 {
			return failure(nil, result, assistantwire.TodoWaitWatchFailureCodeExecutionFailed,
				"changed watch command exited nonzero")
		}
		out.hit = previousBaseline != "" && previousBaseline != result.OutputHash
		out.baseline = result.OutputHash
		return out
	case "match":
		if result.ExitCode != 0 {
			return failure(nil, result, assistantwire.TodoWaitWatchFailureCodeExecutionFailed,
				"match watch command exited nonzero")
		}
		out.hit = result.Matched
		return out
	default:
		return terminalFailure(result, assistantwire.TodoWaitWatchFailureCodeInvalidResult, "unknown watch trigger")
	}
}

// Preflight validates one admission execution without evaluating its trigger. An exit_code watch may already observe
// its expected 0 or 1; match and changed must exit 0. Parse errors and statuses outside the node's 0/1 result range
// always reject admission. The returned message includes the node's bounded original diagnostic.
func Preflight(trigger string, wantExit int, result proto.RoutineCheckResult, runErr error) error {
	v := Observe(trigger, wantExit, "", result, runErr)
	if v.failureCode == "" {
		return nil
	}
	if v.failureMessage == "" {
		return errors.New("watch preflight failed")
	}
	return fmt.Errorf("watch preflight failed: %s", v.failureMessage)
}
