package rolepipeline

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// The first reminder succeeds. A late gate stops a later automatic dispatch,
// but its compensation fails, leaving the exact second key to be taken over.
func interruptedSecondReminder(t *testing.T, now time.Time, retry bool) (*fencedReminder, *routeHostAdapter, string, time.Time) {
	t.Helper()
	_, h, route := manualFencedReminder(t, now)
	h.testCASStore = newTestCASStore(stoppedStagePipeline(t, now))
	step := func(at time.Time) *assistantwire.RolePipelineReceiptNudge {
		p, _ := h.load()
		if err := SelfHealReceiptMissing(t.Context(), h, p, at); err != nil {
			t.Fatal(err)
		}
		p, _ = h.load()
		return p.ReceiptNudge
	}
	first := step(now)
	now = first.NextAt
	h.echo = proto.EchoKnownUnseen
	if retry {
		// One automatic timeout has already been charged to the second key.
		h.writeErr = context.DeadlineExceeded
		now = step(now).NextAt
		if n := step(now); !n.RetryUnseen || n.Attempts != 1 || n.Count != 2 {
			t.Fatalf("missing first timeout: %+v", n)
		}
	}
	h.afterClaim = func(*assistantwire.RolePipeline) { h.failWrites, h.facts.Waiting = true, true }
	n := step(now)
	if h.failedWrites == 0 || !n.Dispatching || n.LastKey == first.LastKey || h.writes != 1 {
		t.Fatalf("missing interrupted reservation: %+v writes=%d", n, h.writes)
	}
	h.restartManager(t)
	return h, route, n.LastKey, now.Add(time.Second)
}

func TestManualNudgeTakeoverTerminalIsAtomic(t *testing.T) {
	for _, path := range []string{"rejected", "guarded rejection", "exhausted", "last attempt queued"} {
		t.Run(path, func(t *testing.T) {
			h, route, key, now := interruptedSecondReminder(t, time.Now().UTC().Add(time.Hour), path != "rejected")
			attempts, terminal := 1, proto.SessionDeliveryRejected
			switch path {
			case "guarded rejection":
				attempts = 2
			case "exhausted", "last attempt queued":
				attempts, terminal = receiptNudgeAttemptsMax, proto.SessionDeliveryNotSent
			}
			if terminal == proto.SessionDeliveryRejected {
				h.reply, h.writeErr = proto.SessionSendReceipt{Delivered: "none"}, nil
			}
			// Inspect every committed snapshot, including the window before lease release.
			h.afterSave = func(p *assistantwire.RolePipeline) {
				op, n := p.RecoveryOps[0], p.ReceiptNudge
				if op.Stale || op.NudgeDelivery == proto.SessionDeliveryRejected || op.NudgeDelivery == proto.SessionDeliveryNotSent && op.NudgeAttempts == receiptNudgeAttemptsMax {
					if op.Pending || !op.Stale || !op.ClaimedAt.IsZero() || n.Dispatching || n.LastKey != key ||
						n.Attempts != op.NudgeAttempts || n.Delivery != op.NudgeDelivery || !n.SentAt.IsZero() {
						t.Fatalf("manual and automatic outcomes split: %+v / %+v", op, n)
					}
				}
			}
			if _, _, err := Recover(t.Context(), route, "t1", manualNudgeRequest(), now); err == nil {
				t.Fatal("unconfirmed takeover reported success")
			}
			reconcile := func(echo proto.SessionEchoState) error {
				p := h.restartManager(t)
				h.echo, now = echo, p.RecoveryOps[0].NudgeRetryAt
				return ReconcileRecovery(t.Context(), route, "t1", now)
			}
			if attempts == receiptNudgeAttemptsMax {
				if path == "last attempt queued" {
					h.reply.Queued, h.writeErr = true, nil
				}
				if err := reconcile(proto.EchoKnownUnseen); !errors.Is(err, ErrConflict) {
					t.Fatalf("last attempt: %v", err)
				}
				if err := reconcile(proto.EchoUnknown); !errors.Is(err, ErrConflict) {
					t.Fatalf("unresolved final write: %v", err)
				}
				p := h.restartManager(t)
				if !pendingManualNudge(p) || p.RecoveryOps[0].NudgeAttempts != attempts || len(h.keys) != attempts+1 {
					t.Fatalf("last attempt lost or repeated: %+v keys=%v", p.RecoveryOps, h.keys)
				}
				if path == "last attempt queued" {
					if err := reconcile(proto.EchoKnownUnseen); !errors.Is(err, ErrConflict) {
						t.Fatalf("queue released early: %v", err)
					}
					if err := reconcile(proto.EchoSeen); err != nil {
						t.Fatal(err)
					}
					p = h.restartManager(t)
					if HasPendingRecovery(p) || p.ReceiptNudge.LastKey != key || p.ReceiptNudge.SentAt.IsZero() ||
						p.ReceiptNudge.Count != 2 || p.ReceiptNudge.Attempts != attempts || h.writes != 2 || len(h.keys) != attempts+1 {
						t.Fatalf("queue result: %+v calls=%v writes=%d", p.ReceiptNudge, h.keys, h.writes)
					}
					return
				}
				if err := reconcile(proto.EchoKnownUnseen); err == nil {
					t.Fatal("exhausted reminder reported success")
				}
			}
			p := h.restartManager(t)
			op, n := p.RecoveryOps[0], p.ReceiptNudge
			if HasPendingRecovery(p) || !op.Stale || op.NudgeSubmitted || op.NudgeDispatching || op.NudgeDelivery != terminal ||
				op.NudgeAttempts != attempts || !op.NudgeRetryAt.IsZero() || n.Dispatching || n.LastKey != key || n.Delivery != terminal ||
				n.Count != 2 || n.Attempts != attempts || !n.SentAt.IsZero() || h.writes != 1 || len(h.keys) != attempts+1 {
				t.Fatalf("terminal takeover: %+v / %+v keys=%v writes=%d", op, n, h.keys, h.writes)
			}
			checks, admissions := h.checks, h.admissions
			h.writeErr, h.reply = nil, proto.SessionSendReceipt{OK: true}
			for i := 1; i <= 2; i++ {
				p = h.restartManager(t)
				if err := SelfHealReceiptMissing(t.Context(), h, p, now.Add(time.Duration(i)*time.Hour)); err != nil {
					t.Fatal(err)
				}
				p, _ = h.load()
				if p.State != assistantwire.RolePipelineNeedsUser || !p.ReceiptNudge.Escalated || p.ReceiptNudge.LastKey != key ||
					p.ReceiptNudge.Attempts != attempts || h.checks != checks || h.admissions != admissions || h.writes != 1 || len(h.keys) != attempts+1 {
					t.Fatalf("terminal key re-entered: %+v calls=%v probes=%d", p.ReceiptNudge, h.keys, h.checks)
				}
			}
		})
	}
}
