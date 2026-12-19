package turnfsm_test

import (
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/agentexec/agy/turnfsm"
)

// TestCancelEscape_BusyStillCancelsAndAdmits_Rapid is property #6 (I4 /
// #32423). It pins the corrected sendNow escape matrix and the StopGate
// fail-closed matrix, then proves a cancel-and-admit decision preserves the FIFO
// head instead of dropping it or permanently rejecting it.
func TestCancelEscape_BusyStillCancelsAndAdmits_Rapid(t *testing.T) {
	// --- SendNow escape ---------------------------------------------------
	rapid.Check(t, func(rt *rapid.T) {
		in := turnfsm.SendNowInput{
			HasHead:         rapid.Bool().Draw(rt, "has-head"),
			Waiting:         rapid.Bool().Draw(rt, "waiting"),
			FinishPending:   rapid.Bool().Draw(rt, "finish-pending"),
			Released:        rapid.Bool().Draw(rt, "released"),
			NativeOpen:      rapid.Bool().Draw(rt, "native-open"),
			HandoffEligible: rapid.Bool().Draw(rt, "eligible"),
			CancelAvailable: rapid.Bool().Draw(rt, "cancel-available"),
		}
		d := turnfsm.DecideSendNow(in)

		// Closed vocabulary.
		switch d.Action {
		case turnfsm.SendNowNoHead, turnfsm.SendNowWake,
			turnfsm.SendNowCancelAndAdmit, turnfsm.SendNowFallthroughCancel,
			turnfsm.SendNowRejectBusy:
		default:
			rt.Fatalf("unknown action %q", d.Action)
		}

		waitingGate := in.Waiting && (!in.FinishPending || in.Released)
		conflict := waitingGate && in.NativeOpen && !in.HandoffEligible

		// Independent truth table for the decision.
		var want turnfsm.SendNowAction
		switch {
		case !in.HasHead:
			want = turnfsm.SendNowNoHead
		case conflict && !in.CancelAvailable:
			want = turnfsm.SendNowRejectBusy
		case conflict:
			want = turnfsm.SendNowCancelAndAdmit
		case waitingGate:
			want = turnfsm.SendNowWake
		default:
			want = turnfsm.SendNowFallthroughCancel
		}
		if d.Action != want {
			rt.Fatalf("DecideSendNow(%+v)=%s want %s (%s)", in, d.Action, want, d.Reason)
		}

		// The #32423 core invariant: an open, non-handoff-eligible prompt in the
		// waiting gate is cancel-and-admit whenever cancellation is available.
		// The old code threw queuedPromptBusy for this whole cell.
		if in.HasHead && conflict && in.CancelAvailable && d.Action != turnfsm.SendNowCancelAndAdmit {
			rt.Fatalf("escape violated: conflict with cancel available gave %s", d.Action)
		}
		// RejectBusy is reachable ONLY when cancellation is unavailable.
		if d.Action == turnfsm.SendNowRejectBusy && in.CancelAvailable {
			rt.Fatalf("busy rejection with cancellation available: %+v", in)
		}
		// Eligible steers must wake, never cancel (and only with a head).
		if in.HasHead && waitingGate && in.NativeOpen && in.HandoffEligible && d.Action != turnfsm.SendNowWake {
			rt.Fatalf("eligible steer became %s", d.Action)
		}
	})

	// --- FIFO preservation across the cancel-and-admit escape -------------
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 8).Draw(rt, "queue-depth")
		q := turnfsm.NewDispatchQueue()
		for i := 0; i < n; i++ {
			id := string(rune('a'+i)) + "-msg"
			if _, r := q.Enqueue(id, "c-"+id); r != turnfsm.QueueOK {
				rt.Fatalf("enqueue %s: %q", id, r)
			}
		}
		head, ok := q.Head()
		if !ok {
			rt.Fatal("expected a head")
		}
		// The runtime decides cancel-and-admit for the non-handoff cell.
		d := turnfsm.DecideSendNow(turnfsm.SendNowInput{
			HasHead: true, Waiting: true, FinishPending: false,
			NativeOpen: true, HandoffEligible: false, CancelAvailable: true,
		})
		if d.Action != turnfsm.SendNowCancelAndAdmit {
			rt.Fatalf("expected cancel_and_admit, got %s", d.Action)
		}
		// Cancellation of the held wait must NOT remove the preserved queue
		// head: the FIFO pump releases it as a fresh turn.
		stillHead, ok := q.Head()
		if !ok || stillHead.ID != head.ID {
			rt.Fatalf("head lost after cancel escape: before=%s after=%+v ok=%v", head.ID, stillHead, ok)
		}
		got, r := q.DispatchHead()
		if r != turnfsm.QueueOK || got.ID != head.ID {
			rt.Fatalf("preserved head not dispatchable: got=%+v reason=%q want %s", got, r, head.ID)
		}
		if q.Counts().Queued != n-1 || q.Counts().InFlight != 1 {
			rt.Fatalf("ledger wrong after admit: %+v", q.Counts())
		}
	})

	// --- StopGate fail-closed matrix --------------------------------------
	rapid.Check(t, func(rt *rapid.T) {
		statuses := []turnfsm.StopStatus{
			turnfsm.StopStatusWorking, turnfsm.StopStatusBlocked,
			turnfsm.StopStatusDone, turnfsm.StopStatusIdle, turnfsm.StopStatusOther,
		}
		st := statuses[rapid.IntRange(0, len(statuses)-1).Draw(rt, "status")]
		e := turnfsm.StopEvidence{
			Status:           st,
			ApprovalPending:  rapid.Bool().Draw(rt, "approval"),
			ForegroundActive: rapid.Bool().Draw(rt, "fg-active"),
			BackgroundHeld:   rapid.Bool().Draw(rt, "bg-held"),
		}
		d := turnfsm.DecideStopBackground(e)

		// Independent oracle.
		var wantAllow bool
		var wantReason turnfsm.StopReason
		switch {
		case e.ApprovalPending || st == turnfsm.StopStatusBlocked:
			wantAllow, wantReason = false, turnfsm.StopDenyApproval
		case st == turnfsm.StopStatusWorking:
			switch {
			case e.ForegroundActive:
				wantAllow, wantReason = false, turnfsm.StopDenyTurn
			case e.BackgroundHeld:
				wantAllow, wantReason = true, turnfsm.StopAllow
			default:
				wantAllow, wantReason = false, turnfsm.StopDenyTurn
			}
		default:
			wantAllow, wantReason = true, turnfsm.StopAllow
		}
		if d.Allow != wantAllow || d.Reason != wantReason {
			rt.Fatalf("DecideStopBackground(%+v)=%+v want allow=%v reason=%s", e, d, wantAllow, wantReason)
		}

		// Hard safety invariants.
		if e.ApprovalPending || st == turnfsm.StopStatusBlocked {
			if d.Allow {
				rt.Fatalf("approval/blocked session allowed to stop background: %+v", e)
			}
		}
		if st == turnfsm.StopStatusWorking && e.ForegroundActive && d.Allow {
			rt.Fatalf("foreground-active Working allowed: %+v", e)
		}
		// The one new allow path.
		if st == turnfsm.StopStatusWorking && !e.ForegroundActive && e.BackgroundHeld && !e.ApprovalPending {
			if !d.Allow || d.Reason != turnfsm.StopAllow {
				rt.Fatalf("background-held Working not allowed: %+v %+v", e, d)
			}
		}
	})

	// Deterministic anchors for the exact #32423 node regression shape:
	// Working + BackgroundWaiting projection + no foreground step => allow.
	if d := turnfsm.DecideStopBackground(turnfsm.StopEvidence{
		Status: turnfsm.StopStatusWorking, BackgroundHeld: true,
	}); !d.Allow {
		t.Fatalf("background-waiting Working must be allowed, got %+v", d)
	}
	// The pre-existing pinned shape: Working with background tasks but no
	// positive background-held projection and unknown foreground => deny.
	if d := turnfsm.DecideStopBackground(turnfsm.StopEvidence{
		Status: turnfsm.StopStatusWorking,
	}); d.Allow || d.Reason != turnfsm.StopDenyTurn {
		t.Fatalf("ambiguous Working must fail closed, got %+v", d)
	}
}
