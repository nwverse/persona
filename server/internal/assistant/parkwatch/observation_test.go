package parkwatch

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestObservePreservesBaselineAcrossFailuresAndExitCodes(t *testing.T) {
	first := proto.RoutineCheckResult{OutputHash: hash64(0)}
	base := Observe("changed", 0, "", first, nil)
	for _, err := range []error{context.DeadlineExceeded, context.Canceled} {
		// Observe itself does not carry the previous baseline on a failure; the root observation wrapper keeps it.
		failed := Observe("changed", 0, base.Baseline(), first, err)
		if failed.Hit() || failed.FailureCode() == "" {
			t.Fatalf("transport failure classified as hit/success: %+v", failed)
		}
	}
	for _, code := range []int{-1, 2, 126, 127} {
		res := proto.RoutineCheckResult{ExitCode: code, OutputHash: hash64(0)}
		v := Observe("exit_code", code, base.Baseline(), res, nil)
		if v.FailureCode() == "" || v.Hit() {
			t.Fatalf("exit %d must be a failure, not a predicate hit: %+v", code, v)
		}
	}
	m := Observe("match", 0, "", proto.RoutineCheckResult{ExitCode: 0, Matched: true, OutputHash: hash64(2)}, nil)
	if !m.Hit() {
		t.Fatal("match ignored")
	}
	e1 := Observe("match", 0, "", proto.RoutineCheckResult{ExitCode: 1, OutputHash: hash64(0)}, nil)
	if e1.Hit() || e1.FailureCode() == "" {
		t.Fatalf("match exit 1: %+v", e1)
	}
}

func TestObservationLegacyStringErrorMigration(t *testing.T) {
	for _, raw := range []string{
		`{"error":"old failure","baseline":"keep","failures":2}`,
		`{"failure":{"code":"timeout","message":"new failure"},"error":"ignored","baseline":"keep","failures":2}`,
	} {
		var o Observation
		if err := json.Unmarshal([]byte(raw), &o); err != nil {
			t.Fatal(err)
		}
		if o.Failure == nil || !o.Failure.Code.Valid() || o.Baseline != "keep" || o.Failures != 2 {
			t.Fatalf("migration lost state: %+v", o)
		}
		encoded, err := json.Marshal(o)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(encoded), `"error"`) {
			t.Fatal("legacy string escaped into new storage")
		}
		var again Observation
		if err := json.Unmarshal(encoded, &again); err != nil || again.FailureMessage() != o.FailureMessage() {
			t.Fatal("typed restart failed", err)
		}
	}
}

func TestObservationFailureCodesFromErrors(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code assistantwire.TodoWaitWatchFailureCode
	}{
		{context.DeadlineExceeded, assistantwire.TodoWaitWatchFailureCodeTimeout},
		{context.Canceled, assistantwire.TodoWaitWatchFailureCodeCancelled},
		{ErrUnavailable, assistantwire.TodoWaitWatchFailureCodeUnavailable},
		{ErrInvalidResult, assistantwire.TodoWaitWatchFailureCodeInvalidResult},
		{errors.New("runner failed"), assistantwire.TodoWaitWatchFailureCodeExecutionFailed},
	} {
		if got := ExecutionFailureCode(tc.err); got != tc.code {
			t.Fatalf("%v -> %q want %q", tc.err, got, tc.code)
		}
	}
}
