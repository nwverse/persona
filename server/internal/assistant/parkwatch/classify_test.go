package parkwatch

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func hash64(seed byte) string {
	return strings.Repeat(string(rune('a'+seed)), 64)
}

func TestObserveExitCodeKeepsOneLegalForExitCodeTrigger(t *testing.T) {
	// A plain predicate failure (test/grep style): exit 1 with output and no parser diagnostic.
	res := proto.RoutineCheckResult{ExitCode: 1, OutputHash: hash64(0)}
	v := Observe("exit_code", 1, "", res, nil)
	if v.FailureCode() != "" || !v.Hit() {
		t.Fatalf("exit 1 must satisfy exit_code=1: %+v", v)
	}
	v = Observe("exit_code", 0, "", res, nil)
	if v.FailureCode() != "" || v.Hit() {
		t.Fatalf("exit 1 must not satisfy exit_code=0 without failure: %+v", v)
	}
}

func TestObserveNonZeroIsFailureForMatchAndChanged(t *testing.T) {
	// gh-style usage error: exit 1 plus an unknown JSON field diagnostic. The node always hashes output.
	res := proto.RoutineCheckResult{ExitCode: 1, OutputHash: hash64(3), Reason: "Unknown JSON field", Summary: "Unknown JSON field: \"closedByPullRequestsReferences\"\nAvailable fields:"}
	for _, trigger := range []string{"match", "changed"} {
		v := Observe(trigger, 0, hash64(0), res, nil)
		if v.FailureCode() == "" {
			t.Fatalf("%s: exit 1 parse diagnostic classified as success", trigger)
		}
		if v.Hit() {
			t.Fatalf("%s: failure counted as hit", trigger)
		}
		if v.FailureCode() != assistantwire.TodoWaitWatchFailureCodeExecutionFailed {
			t.Fatalf("%s: code = %q", trigger, v.FailureCode())
		}
	}
}

func TestObservePlainExitOneForChangedIsExecutionFailure(t *testing.T) {
	// A bare exit 1 with no parser marker is still a failure for changed/match: the command did not produce a
	// comparable zero-exit observation.
	res := proto.RoutineCheckResult{ExitCode: 1, OutputHash: hash64(0)}
	v := Observe("changed", 0, "", res, nil)
	if v.FailureCode() != assistantwire.TodoWaitWatchFailureCodeExecutionFailed || v.Hit() {
		t.Fatalf("bare exit 1 changed: %+v", v)
	}
}

func TestObserveParserErrorFailsExitCodeTriggerToo(t *testing.T) {
	res := proto.RoutineCheckResult{ExitCode: 0, Summary: "unknown flag: --bogus"}
	v := Observe("exit_code", 0, "", res, nil)
	if v.FailureCode() == "" {
		t.Fatal("parser diagnostic with exit 0 must still fail")
	}
}

func TestObserveSuccessPathAndBaseline(t *testing.T) {
	first := proto.RoutineCheckResult{ExitCode: 0, OutputHash: hash64(0)}
	v := Observe("changed", 0, "", first, nil)
	if v.FailureCode() != "" || v.Hit() || v.Baseline() != hash64(0) {
		t.Fatalf("first changed observation: %+v", v)
	}
	same := Observe("changed", 0, v.Baseline(), first, nil)
	if same.Hit() {
		t.Fatal("unchanged output hit")
	}
	second := proto.RoutineCheckResult{ExitCode: 0, OutputHash: hash64(1)}
	changed := Observe("changed", 0, v.Baseline(), second, nil)
	if !changed.Hit() || changed.Baseline() != hash64(1) {
		t.Fatalf("changed output: %+v", changed)
	}
	match := Observe("match", 0, "", proto.RoutineCheckResult{ExitCode: 0, Matched: true, OutputHash: hash64(2)}, nil)
	if !match.Hit() {
		t.Fatal("match not honored")
	}
}

func TestObserveTransportErrorsMapToClosedCodes(t *testing.T) {
	cases := []struct {
		err  error
		code assistantwire.TodoWaitWatchFailureCode
	}{
		{context.DeadlineExceeded, assistantwire.TodoWaitWatchFailureCodeTimeout},
		{context.Canceled, assistantwire.TodoWaitWatchFailureCodeCancelled},
		{ErrInvalidResult, assistantwire.TodoWaitWatchFailureCodeInvalidResult},
		{ErrUnavailable, assistantwire.TodoWaitWatchFailureCodeUnavailable},
		{errors.New("boom"), assistantwire.TodoWaitWatchFailureCodeExecutionFailed},
	}
	for _, tc := range cases {
		v := Observe("changed", 0, "", proto.RoutineCheckResult{}, tc.err)
		if v.FailureCode() != tc.code || v.Hit() {
			t.Fatalf("err %v -> %q want %q", tc.err, v.FailureCode(), tc.code)
		}
	}
}

func TestObserveInvalidResultShape(t *testing.T) {
	for _, res := range []proto.RoutineCheckResult{
		{ExitCode: 0, OutputHash: "short"},
		{ExitCode: -1, OutputHash: hash64(0)},
		{ExitCode: 2, OutputHash: hash64(0)},
	} {
		v := Observe("changed", 0, "", res, nil)
		if v.FailureCode() == "" {
			t.Fatalf("invalid result accepted: %+v", res)
		}
	}
}

func TestPreflightRejectsBrokenCommandAndAcceptsValid(t *testing.T) {
	broken := proto.RoutineCheckResult{ExitCode: 1, OutputHash: hash64(9), Summary: "Unknown JSON field: closedByPullRequestsReferences"}
	if err := Preflight("changed", 0, broken, nil); err == nil || !strings.Contains(err.Error(), "preflight failed") {
		t.Fatalf("broken preflight: %v", err)
	}
	// A parser diagnostic describes the command itself, so it rejects even an exit_code trigger.
	if err := Preflight("exit_code", 1, broken, nil); err == nil {
		t.Fatal("parse-broken command must be rejected for exit_code too")
	}
	// A plain exit 1 (grep/test style) is a legitimate exit_code predicate.
	plainOne := proto.RoutineCheckResult{ExitCode: 1, OutputHash: hash64(1)}
	if err := Preflight("exit_code", 1, plainOne, nil); err != nil {
		t.Fatalf("plain exit_code 1 should be admissible: %v", err)
	}
	ok := proto.RoutineCheckResult{ExitCode: 0, OutputHash: hash64(0)}
	if err := Preflight("changed", 0, ok, nil); err != nil {
		t.Fatalf("valid preflight: %v", err)
	}
	// The pure preflight reports transport errors to its caller; the Service admission layer chooses to defer
	// them to the poll ledger instead of rejecting registration.
	if err := Preflight("changed", 0, proto.RoutineCheckResult{}, ErrUnavailable); err == nil {
		t.Fatal("pure preflight should surface a transport error")
	}
}

func TestParseErrorMarkers(t *testing.T) {
	for _, out := range []string{
		"Unknown option: --foo",
		"unknown flag: --bar",
		"error: unrecognized arguments: --baz",
		"Unknown JSON field: \"x\"",
	} {
		if !ParseError(out) {
			t.Fatalf("ParseError missed %q", out)
		}
	}
	if ParseError("all checks passed\n0 failures") {
		t.Fatal("ordinary output misclassified as parse error")
	}
}
