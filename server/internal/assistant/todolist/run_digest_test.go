package todolist_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/proto"
)

func sampleRunSessions(n int) (map[[2]string]proto.Session, map[string]bool, map[[2]string][]proto.Interaction) {
	base := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	sessions := make(map[[2]string]proto.Session, n)
	for i := range n {
		machine := fmt.Sprintf("m-%02d", i%4)
		id := fmt.Sprintf("s-%04d", i)
		sessions[[2]string{machine, id}] = proto.Session{
			MachineID:  machine,
			SessionID:  id,
			State:      proto.StateWorking,
			Status:     proto.StatusWorking,
			StateSince: base,
			UpdatedAt:  base.Add(time.Duration(i) * time.Second),
			Title:      "Sample task",
			Activity:   "running tests",
			LastText:   "checking output",
		}
	}
	return sessions, map[string]bool{}, nil
}

func TestObservingInputs(t *testing.T) {
	if todolist.ObservingInputs(t.Context()) {
		t.Fatal("ObservingInputs must be false without Inputs attached")
	}

	validatingCtx := todolist.WithInputs(t.Context(), todolist.NewInputs(true))
	if todolist.ObservingInputs(validatingCtx) {
		t.Fatal("ObservingInputs must be false while validating")
	}

	observerCtx := todolist.WithInputs(t.Context(), todolist.NewInputs(false))
	if !todolist.ObservingInputs(observerCtx) {
		t.Fatal("ObservingInputs must be true for an active non-validating observer")
	}
}

func TestRunInputsDigestSkippedWithoutActiveObserver(t *testing.T) {
	sessions, failed, cards := sampleRunSessions(16)
	readCalls := 0
	read := func(context.Context) map[[2]string]proto.Session {
		readCalls++
		return sessions
	}
	parts := func(s map[[2]string]proto.Session) (map[[2]string]proto.Session, map[string]bool, map[[2]string][]proto.Interaction) {
		return s, failed, cards
	}

	for _, tc := range []struct {
		name string
		ctx  context.Context
	}{
		{"unobserved", t.Context()},
		{"validating", todolist.WithInputs(t.Context(), todolist.NewInputs(true))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			digestCalls := 0
			if todolist.ObservingInputs(tc.ctx) {
				digestCalls++
				todolist.ObserveInput(tc.ctx, todolist.RunInputsDigest(tc.ctx, sessions, failed, cards), todolist.RunInputsDigestOf(read, parts))
			}
			if digestCalls != 0 || readCalls != 0 {
				t.Fatalf("digestCalls=%d readCalls=%d, want 0/0", digestCalls, readCalls)
			}
		})
	}
}

func TestRunInputsDigestObservedAndCanceled(t *testing.T) {
	sessions, failed, cards := sampleRunSessions(8)
	key := [2]string{"m-00", "s-0000"}
	currentSessions := sessions

	inputs := todolist.NewInputs(false)
	ctx := todolist.WithInputs(t.Context(), inputs)
	if !todolist.ObservingInputs(ctx) {
		t.Fatal("expected active observer")
	}
	rechecks := 0
	todolist.ObserveInput(ctx, todolist.RunInputsDigest(ctx, sessions, failed, cards), todolist.RunInputsDigestOf(
		func(checkCtx context.Context) map[[2]string]proto.Session {
			rechecks++
			if checkCtx.Err() != nil {
				todolist.RejectInput(checkCtx)
				return nil
			}
			return currentSessions
		},
		func(s map[[2]string]proto.Session) (map[[2]string]proto.Session, map[string]bool, map[[2]string][]proto.Interaction) {
			return s, failed, cards
		},
	))

	if reason := inputs.InvalidReason(t.Context()); reason != "" {
		t.Fatalf("unchanged sessions invalidated cache: %q", reason)
	}
	if rechecks != 1 {
		t.Fatalf("rechecks=%d, want 1", rechecks)
	}

	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	if reason := inputs.InvalidReason(canceledCtx); reason != todolist.LookupInput && reason != todolist.LookupIncomplete {
		t.Fatalf("canceled validation reason=%q, want input or incomplete", reason)
	}

	changed := make(map[[2]string]proto.Session, len(sessions))
	for k, v := range sessions {
		changed[k] = v
	}
	s := changed[key]
	s.State = proto.StateNeedsYou
	s.PendingInteractions = 1
	changed[key] = s
	currentSessions = changed
	if reason := inputs.InvalidReason(t.Context()); reason != todolist.LookupInput {
		t.Fatalf("changed session reason=%q, want %q", reason, todolist.LookupInput)
	}
}

func BenchmarkRunInputsDigestObserve(b *testing.B) {
	sessions, failed, cards := sampleRunSessions(100)
	parts := func(s map[[2]string]proto.Session) (map[[2]string]proto.Session, map[string]bool, map[[2]string][]proto.Interaction) {
		return s, failed, cards
	}
	read := func(context.Context) map[[2]string]proto.Session { return sessions }
	unobservedCtx := context.Background()
	validatingCtx := todolist.WithInputs(unobservedCtx, todolist.NewInputs(true))

	b.Run("eager_unobserved", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			todolist.ObserveInput(unobservedCtx, todolist.RunInputsDigest(unobservedCtx, sessions, failed, cards), todolist.RunInputsDigestOf(read, parts))
		}
	})
	b.Run("guarded_unobserved", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if todolist.ObservingInputs(unobservedCtx) {
				todolist.ObserveInput(unobservedCtx, todolist.RunInputsDigest(unobservedCtx, sessions, failed, cards), todolist.RunInputsDigestOf(read, parts))
			}
		}
	})
	b.Run("eager_validating", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			todolist.ObserveInput(validatingCtx, todolist.RunInputsDigest(validatingCtx, sessions, failed, cards), todolist.RunInputsDigestOf(read, parts))
		}
	})
	b.Run("guarded_validating", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if todolist.ObservingInputs(validatingCtx) {
				todolist.ObserveInput(validatingCtx, todolist.RunInputsDigest(validatingCtx, sessions, failed, cards), todolist.RunInputsDigestOf(read, parts))
			}
		}
	})
	b.Run("guarded_observed", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			obsCtx := todolist.WithInputs(unobservedCtx, todolist.NewInputs(false))
			if todolist.ObservingInputs(obsCtx) {
				todolist.ObserveInput(obsCtx, todolist.RunInputsDigest(obsCtx, sessions, failed, cards), todolist.RunInputsDigestOf(read, parts))
			}
		}
	})
}
