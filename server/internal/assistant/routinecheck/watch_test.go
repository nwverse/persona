package routinecheck

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestParkWatchObservation(t *testing.T) {
	now := time.Now()
	result := proto.RoutineCheckResult{OutputHash: strings.Repeat("a", 64)}
	w := db.ParkWatchCondition{Trigger: "changed"}
	first := ObserveWatch(w, db.ParkWatchObservation{}, result, nil, now)
	if first.Hit || first.Baseline != result.OutputHash {
		t.Fatal("first result did not establish baseline")
	}
	same := ObserveWatch(w, first, result, nil, now)
	if same.Hit {
		t.Fatal("same output woke supervisor")
	}
	result.OutputHash = strings.Repeat("b", 64)
	changed := ObserveWatch(w, same, result, nil, now)
	if !changed.Hit {
		t.Fatal("changed output did not wake supervisor")
	}
	for _, err := range []error{context.DeadlineExceeded, context.Canceled} {
		failed := ObserveWatch(w, first, result, err, now)
		if failed.Hit || failed.Baseline != first.Baseline || failed.Failures != 1 {
			t.Fatal("failed command changed evidence")
		}
	}
	for _, code := range []int{-1, 2, 126, 127} {
		result.ExitCode = code
		failed := ObserveWatch(db.ParkWatchCondition{Trigger: "exit_code", ExitCode: code}, first, result, nil, now)
		if failed.Hit || failed.Failures != 1 {
			t.Fatal("script failure counted as hit")
		}
	}
	result.ExitCode = 0
	result.Matched = true
	if !ObserveWatch(db.ParkWatchCondition{Trigger: "match"}, first, result, nil, now).Hit {
		t.Fatal("match ignored")
	}
	result.ExitCode = 1
	if ObserveWatch(db.ParkWatchCondition{Trigger: "match"}, first, result, nil, now).Hit {
		t.Fatal("failed match command woke supervisor")
	}
	if !ObserveWatch(db.ParkWatchCondition{Trigger: "exit_code", ExitCode: 1}, first, result, nil, now).Hit {
		t.Fatal("absence predicate ignored")
	}
}

func TestParkWatchTypedFailureAndLegacyStorage(t *testing.T) {
	for _, raw := range []string{`{"error":"old failure","baseline":"keep","failures":2}`, `{"failure":{"code":"timeout","message":"new failure"},"error":"ignored","baseline":"keep","failures":2}`} {
		var o db.ParkWatchObservation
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
		var again db.ParkWatchObservation
		if err := json.Unmarshal(encoded, &again); err != nil || again.Failure.Message != o.Failure.Message {
			t.Fatal("typed restart failed", err)
		}
	}
	for _, tc := range []struct {
		err  error
		code assistantwire.TodoWaitWatchFailureCode
	}{
		{context.DeadlineExceeded, assistantwire.TodoWaitWatchFailureCodeTimeout},
		{context.Canceled, assistantwire.TodoWaitWatchFailureCodeCancelled},
		{ErrWatchUnavailable, assistantwire.TodoWaitWatchFailureCodeUnavailable},
		{errInvalidWatchResult, assistantwire.TodoWaitWatchFailureCodeInvalidResult},
		{errors.New("runner failed"), assistantwire.TodoWaitWatchFailureCodeExecutionFailed},
	} {
		prev := db.ParkWatchObservation{Baseline: strings.Repeat("a", 64)}
		o := ObserveWatch(db.ParkWatchCondition{Trigger: "changed"}, prev, proto.RoutineCheckResult{}, tc.err, time.Now())
		if o.Failure == nil || o.Failure.Code != tc.code || o.Hit || o.Baseline != prev.Baseline {
			t.Fatalf("typed failure: %+v", o)
		}
		ok := ObserveWatch(db.ParkWatchCondition{Trigger: "changed"}, o, proto.RoutineCheckResult{OutputHash: prev.Baseline}, nil, time.Now())
		if ok.Failure != nil {
			t.Fatal("successful result retained stale failure")
		}
	}
}

func TestParkWatchAdmission(t *testing.T) {
	input := db.ParkWatchCondition{Machine: "computer", Command: "gh run list", Trigger: "changed"}
	if err := ValidateWatch(&input); err != nil || input.Interval != 300 || input.Timeout != 30 {
		t.Fatalf("admission: %+v %v", input, err)
	}
	for _, tc := range []struct {
		name   string
		mutate func(*db.ParkWatchCondition)
	}{
		{"short interval", func(w *db.ParkWatchCondition) { w.Interval = 59 }},
		{"long timeout", func(w *db.ParkWatchCondition) { w.Timeout = 121 }},
		{"missing match", func(w *db.ParkWatchCondition) { w.Trigger = "match" }},
		{"regex match", func(w *db.ParkWatchCondition) { w.Trigger, w.Match = "match", "succeed|failed|abort" }},
		{"forbidden", func(w *db.ParkWatchCondition) { w.Command = "rm file" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := input
			tc.mutate(&w)
			if ValidateWatch(&w) == nil {
				t.Fatal("invalid watch accepted")
			}
		})
	}
}
