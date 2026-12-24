package rolepipeline

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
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

type hubGuardReminderHost struct {
	*fencedReminder
	hubUnknown map[string]bool
	methods    []string
}

func (h *hubGuardReminderHost) Call(ctx context.Context, machine, method string, params, out any) error {
	if method == assistantwire.DeviceSessionSendOnce || method == proto.MethodSessionSendUnseen {
		h.methods = append(h.methods, method)
		key, _ := params.(map[string]any)["client_msg_id"].(string)
		if method == assistantwire.DeviceSessionSendOnce && h.hubUnknown[key] {
			return &rpc.Error{Code: assistantwire.CodeChannelSendInDoubt, Message: "send outcome unknown", Data: []byte(`{"delivered":"unknown"}`)}
		}
		err := h.fencedReminder.Call(ctx, machine, method, params, out)
		if method == assistantwire.DeviceSessionSendOnce && err != nil {
			h.hubUnknown[key] = true
		}
		return err
	}
	return h.fencedReminder.Call(ctx, machine, method, params, out)
}

func TestManualNudgeTakeoverUnseenBeforeWaitingPreservesGuardedRetry(t *testing.T) {
	for _, path := range []string{"release_on_waiting", "prepare_on_waiting_after_crash"} {
		t.Run(path, func(t *testing.T) {
			now := time.Now().UTC().Add(time.Hour)
			h, route, key, now := interruptedSecondReminder(t, now, false)
			guarded := &hubGuardReminderHost{fencedReminder: h, hubUnknown: map[string]bool{}}
			route.NudgeReceiptFn = func(ctx context.Context, id string, op assistantwire.RolePipelineRecoveryOp, at time.Time) error {
				return NudgeReceiptFor(ctx, id, op, "en", at, guarded, route.LoadFn)
			}

			// 1) Manual takeover sends original key via send_once -> unknown (Hub keeps key unknown).
			h.writeErr = context.DeadlineExceeded
			if _, _, err := Recover(t.Context(), route, "t1", manualNudgeRequest(), now); !errors.Is(err, ErrConflict) {
				t.Fatalf("first manual send = %v, want ErrConflict", err)
			}
			if !guarded.hubUnknown[key] {
				t.Fatalf("expected Hub guard to mark key %q unknown", key)
			}

			// 2) Node authoritatively confirms unseen, while task enters Waiting.
			p := h.restartManager(t)
			h.echo = proto.EchoKnownUnseen
			h.writeErr, h.reply = nil, proto.SessionSendReceipt{OK: true}
			h.facts.Waiting = true
			now = p.RecoveryOps[0].NudgeRetryAt
			if path == "prepare_on_waiting_after_crash" {
				// Simulate crash right after deferAttempt persisted NudgeRetryUnseen + NotSent before lease release.
				p.RecoveryOps[0].NudgeSubmitted = false
				p.RecoveryOps[0].NudgeDispatching = false
				p.RecoveryOps[0].NudgeRetryUnseen = true
				p.RecoveryOps[0].NudgeDelivery = proto.SessionDeliveryNotSent
				p.RecoveryOps[0].ClaimedAt, p.RecoveryOps[0].ClaimUntil = time.Time{}, time.Time{}
				if _, err := h.Save(t.Context(), p, p.Revision, now); err != nil {
					t.Fatal(err)
				}
			}
			if err := ReconcileRecovery(t.Context(), route, "t1", now); !errors.Is(err, ErrConflict) {
				t.Fatalf("reconcile while waiting = %v, want ErrConflict (stale)", err)
			}

			// 3) Manual op is retired AND guarded retry evidence + attempt count atomically returned to ReceiptNudge.
			p = h.restartManager(t)
			op, n := p.RecoveryOps[0], p.ReceiptNudge
			if HasPendingRecovery(p) || !op.Stale || op.Pending || !op.ClaimedAt.IsZero() {
				t.Fatalf("manual op was not cleanly retired: %+v", op)
			}
			if n == nil || n.LastKey != key || !n.RetryUnseen || n.Attempts != 1 || n.Count != 2 || n.Dispatching ||
				n.Delivery != proto.SessionDeliveryNotSent || !n.SentAt.IsZero() {
				t.Fatalf("automatic reminder lost guarded retry evidence or attempts: %+v", n)
			}

			// 4) Wait clears: automatic self-heal MUST use session.send_unseen (not send_once) and deliver once.
			h.facts.Waiting = false
			if err := SelfHealReceiptMissing(t.Context(), guarded, p, now.Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			p = h.restartManager(t)
			n = p.ReceiptNudge
			if n == nil || n.LastKey != key || n.SentAt.IsZero() || n.Delivery != proto.SessionDeliveryDelivered ||
				n.Count != 2 || n.Attempts != 2 || !n.RetryUnseen {
				t.Fatalf("automatic guarded retry did not settle cleanly: %+v", n)
			}
			if got := guarded.methods[len(guarded.methods)-1]; got != proto.MethodSessionSendUnseen {
				t.Fatalf("automatic retry method = %q, want %q (all=%v)", got, proto.MethodSessionSendUnseen, guarded.methods)
			}
			if h.writes != 2 {
				t.Fatalf("real writes = %d, want 2", h.writes)
			}
		})
	}
}
