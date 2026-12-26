package turnresume

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type implicitCapableTurnHost struct {
	Host
	disabledCalls      atomic.Int64
	replyAttemptCalls  atomic.Int64
	finishRestartCalls atomic.Int64
}

func (h *implicitCapableTurnHost) ConversationDisabled(context.Context, string, string) bool {
	h.disabledCalls.Add(1)
	return true
}

func (h *implicitCapableTurnHost) ReplyAttempted(context.Context, db.TurnExecution) (bool, error) {
	h.replyAttemptCalls.Add(1)
	return true, nil
}

func (h *implicitCapableTurnHost) FinishRestart(context.Context, db.TurnExecution, string, string) (bool, error) {
	h.finishRestartCalls.Add(1)
	return true, nil
}

func TestExplicitRecoveryOptionsControlDisabledReplyBudgetAndNotice(t *testing.T) {
	t.Run("conversation disabled skips recovery", func(t *testing.T) {
		started := time.Now()
		h := longTurn(started, 5*time.Minute, time.Minute)
		var disabledCalls atomic.Int64
		comp := New(h.host,
			WithConversationDisabled(func(_ context.Context, machine, session string) bool {
				disabledCalls.Add(1)
				return machine == "m1" && session == "s1"
			}),
			WithFinishRestart(h.fh.FinishRestart),
		)
		comp.Sweep(t.Context(), started)
		if disabledCalls.Load() != 1 {
			t.Fatalf("disabled calls = %d, want 1", disabledCalls.Load())
		}
		h.expect(t, db.TurnPending, 0, 0)
	})

	t.Run("reply attempted routes to manual notice without resending", func(t *testing.T) {
		started := time.Now()
		h := longTurn(started, 5*time.Minute, time.Minute)
		var checkCalls atomic.Int64
		comp := New(h.host,
			WithReplyAttempted(func(context.Context, db.TurnExecution) (bool, error) {
				checkCalls.Add(1)
				return true, nil
			}),
			WithFinishRestart(h.fh.FinishRestart),
		)
		comp.Sweep(t.Context(), started)
		if checkCalls.Load() != 1 {
			t.Fatalf("reply attempted calls = %d, want 1", checkCalls.Load())
		}
		h.expect(t, db.TurnNeedsManual, 0, 1)
		if got := h.row().Reason; got != db.TurnClaimBudget {
			t.Fatalf("reason = %q, want %q", got, db.TurnClaimBudget)
		}
	})

	t.Run("reply attempted error defers without settling", func(t *testing.T) {
		started := time.Now()
		h := longTurn(started, 5*time.Minute, time.Minute)
		comp := New(h.host,
			WithReplyAttempted(func(context.Context, db.TurnExecution) (bool, error) {
				return false, errors.New("ledger read failed")
			}),
			WithFinishRestart(h.fh.FinishRestart),
		)
		comp.Sweep(t.Context(), started)
		h.expect(t, db.TurnPending, 0, 0)
	})

	t.Run("NewHost options are inherited and overridable by New", func(t *testing.T) {
		started := time.Now()
		h := longTurn(started, 5*time.Minute, time.Minute)
		var inheritedDisabled, overrideDisabled atomic.Int64
		host := NewHost(h.fh,
			WithReadOnlyPhysical(h.fh.ReadOnlyPhysical),
			WithSameMachine(h.fh.SameMachine),
			WithHistorySession(h.fh.HistorySession),
			WithConversationDisabled(func(context.Context, string, string) bool {
				inheritedDisabled.Add(1)
				return true
			}),
		)
		New(host).Sweep(t.Context(), started)
		if inheritedDisabled.Load() != 1 {
			t.Fatalf("inherited NewHost disabled calls = %d, want 1", inheritedDisabled.Load())
		}
		New(host, WithConversationDisabled(func(context.Context, string, string) bool {
			overrideDisabled.Add(1)
			return true
		})).Sweep(t.Context(), started)
		if inheritedDisabled.Load() != 1 || overrideDisabled.Load() != 1 {
			t.Fatalf("override calls: inherited=%d override=%d, want 1/1", inheritedDisabled.Load(), overrideDisabled.Load())
		}
	})
}

func TestExplicitRecoveryOptionsNeverAssertHostImplicitly(t *testing.T) {
	started := time.Now()
	h := longTurn(started, 5*time.Minute, time.Minute)
	wrapped := &implicitCapableTurnHost{Host: h.host}

	// Eligible turn proceeds directly to continuation without consulting implicit ConversationDisabled or ReplyAttempted.
	New(wrapped).Sweep(t.Context(), started)
	if wrapped.disabledCalls.Load() != 0 || wrapped.replyAttemptCalls.Load() != 0 || wrapped.finishRestartCalls.Load() != 0 {
		t.Fatalf("implicit host methods called: disabled=%d replyAttempt=%d finishRestart=%d",
			wrapped.disabledCalls.Load(), wrapped.replyAttemptCalls.Load(), wrapped.finishRestartCalls.Load())
	}
	if row := h.row(); row.State != db.TurnResuming || h.sends() != 1 {
		t.Fatalf("state=%s sends=%d, want resuming/1", row.State, h.sends())
	}

	// Manual-only turn without WithFinishRestart must not implicitly assert FinishRestart on the host.
	h2 := longTurn(started, 5*time.Minute, time.Minute)
	h2.fh.items = append(h2.fh.items, proto.Item{
		ID: "write#0", Seq: 13, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "write", ToolName: "Bash",
		TS: started.Add(-30 * time.Second),
	})
	wrapped2 := &implicitCapableTurnHost{Host: h2.host}
	New(wrapped2).Sweep(t.Context(), started)
	if wrapped2.finishRestartCalls.Load() != 0 {
		t.Fatalf("implicit FinishRestart called %d times", wrapped2.finishRestartCalls.Load())
	}
	if row := h2.row(); row.State != db.TurnPending {
		t.Fatalf("state without WithFinishRestart = %q, want %q", row.State, db.TurnPending)
	}
}

func TestExplicitRecoveryOptionsConcurrentDisabledRace(t *testing.T) {
	started := time.Now()
	h := longTurn(started, 5*time.Minute, time.Minute)
	var calls atomic.Int64
	comp := New(h.host, WithConversationDisabled(func(context.Context, string, string) bool {
		calls.Add(1)
		return true
	}))
	row := h.row()
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			comp.RecoverOne(t.Context(), row)
		})
	}
	wg.Wait()
	if calls.Load() != 8 {
		t.Fatalf("concurrent disabled calls = %d, want 8", calls.Load())
	}
	h.expect(t, db.TurnPending, 0, 0)
}
