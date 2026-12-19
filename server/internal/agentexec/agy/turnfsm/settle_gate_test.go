package turnfsm_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/agy/turnfsm"
)

// TestSettleGate_MatchesProductionPredicate is the cross-language对照 test.
// Each row names the exact reject code selectForegroundCompletion /
// evaluateForegroundSettle emits in integrations/antigravity/src/turn-lifecycle.ts
// (and the turn-machine.ts cycle gate), and asserts the Go kernel returns the
// same decision. The first rows reproduce the REPORT §4.6 predicate witness.
func TestSettleGate_MatchesProductionPredicate(t *testing.T) {
	// A fully due, aligned, idle-evidenced settle that must be allowed.
	allowedEvidence := func() turnfsm.SettleEvidence {
		return turnfsm.SettleEvidence{
			Now: 10_000, QuietMs: 5_000, GraceMs: 5_000,
			HasBase: true, HasCompletedReply: true, StepAligned: true,
			StreamMatchesReply: true, NativeIdle: true,
		}
	}
	dueLatch := func() turnfsm.SettleLatch {
		return turnfsm.SettleLatch{ForegroundAt: 0, HasLatestEnded: true, LatestEndedAt: 1_000}
	}

	cases := []struct {
		name    string
		latch   turnfsm.SettleLatch
		ev      turnfsm.SettleEvidence
		want    turnfsm.SettleReason
		allowed bool
	}{
		{
			// REPORT §4.6 ACTUAL: stale bgSettledIndex survives the steer; the hard
			// selection gate rejects with unsettled_or_no_base.
			name: "stale_marker_after_steer_rejects_unsettled_or_no_base",
			latch: func() turnfsm.SettleLatch {
				l := dueLatch()
				l.HasSettledIndex = true
				l.SettledIndex = 5
				return l
			}(),
			ev:   allowedEvidence(),
			want: turnfsm.SettleUnsettledOrNoBase,
		},
		{
			// REPORT §4.6 FIXED: steer atomically cleared the marker; the same
			// aligned transcript settles Turn 2.
			name:    "cleared_marker_aligned_settles",
			latch:   dueLatch(),
			ev:      allowedEvidence(),
			allowed: true,
			want:    turnfsm.SettleAllowed,
		},
		{
			name:  "no_base_rejects_unsettled_or_no_base",
			latch: dueLatch(),
			ev: func() turnfsm.SettleEvidence {
				e := allowedEvidence()
				e.HasBase = false
				return e
			}(),
			want: turnfsm.SettleUnsettledOrNoBase,
		},
		{
			name: "cancelled_rejects_unsettled_or_no_base_at_selection",
			latch: func() turnfsm.SettleLatch {
				l := dueLatch()
				l.Cancelled = true
				return l
			}(),
			ev:   allowedEvidence(),
			want: turnfsm.SettleUnsettledOrNoBase,
		},
		{
			name: "not_due",
			latch: func() turnfsm.SettleLatch {
				l := turnfsm.SettleLatch{ForegroundAt: 9_990, StreamingText: "x"}
				return l // silence 10ms < quiet/grace, no latest-ended
			}(),
			ev: func() turnfsm.SettleEvidence {
				e := allowedEvidence()
				e.Now = 10_000
				return e
			}(),
			want: turnfsm.SettleNotDue,
		},
		{
			name:  "no_completed_reply",
			latch: dueLatch(),
			ev: func() turnfsm.SettleEvidence {
				e := allowedEvidence()
				e.HasCompletedReply = false
				return e
			}(),
			want: turnfsm.SettleNoCompletedReply,
		},
		{
			name:  "foreground_work_active",
			latch: dueLatch(),
			ev: func() turnfsm.SettleEvidence {
				e := allowedEvidence()
				e.Work = turnfsm.ForegroundWork{RunningToolCalls: 1}
				e.LastCreatedMs = 5_000
				return e
			}(),
			want: turnfsm.SettleForegroundWork,
		},
		{
			name:  "step_unaligned",
			latch: dueLatch(),
			ev: func() turnfsm.SettleEvidence {
				e := allowedEvidence()
				e.StepAligned = false
				return e
			}(),
			want: turnfsm.SettleStepUnaligned,
		},
		{
			name: "grace_fast_path_stream_mismatch",
			latch: func() turnfsm.SettleLatch {
				// Not latest-ended; grace-due via silence + non-empty stream.
				return turnfsm.SettleLatch{ForegroundAt: 0, StreamingText: "partial"}
			}(),
			ev: func() turnfsm.SettleEvidence {
				e := allowedEvidence()
				e.Now = 10_000     // silence 10s >= grace 5s ...
				e.QuietMs = 30_000 // ... but below the long quiet window
				e.GraceMs = 5_000
				e.StreamMatchesReply = false
				return e
			}(),
			want: turnfsm.SettleStreamMismatch,
		},
		{
			name: "grace_fast_path_needs_bg_or_native_idle",
			latch: func() turnfsm.SettleLatch {
				return turnfsm.SettleLatch{ForegroundAt: 0, StreamingText: "partial"}
			}(),
			ev: func() turnfsm.SettleEvidence {
				e := allowedEvidence()
				e.Now = 10_000
				e.QuietMs = 30_000
				e.GraceMs = 5_000
				e.StreamMatchesReply = true
				e.FreshBackgroundTask = false
				e.NativeIdle = false
				return e
			}(),
			want: turnfsm.SettleNoBGOrNativeIdle,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := turnfsm.SelectCompletion(tc.latch, tc.ev)
			if d.Allowed != tc.allowed {
				t.Fatalf("Allowed=%v want %v (reason %q)", d.Allowed, tc.allowed, d.Reason)
			}
			if d.Reason != tc.want {
				t.Fatalf("reason=%q want %q", d.Reason, tc.want)
			}
			// The cycle gate must independently name the latch/guard codes.
			if tc.latch.HasSettledIndex {
				if c := turnfsm.EvaluateCycle(tc.latch, tc.ev); c.Reason != turnfsm.SettleAlreadySettled {
					t.Fatalf("cycle gate reason=%q want already_settled", c.Reason)
				}
			}
		})
	}

	// The alignedStep conjunction is part of the same production-predicate
	//对照: it pins the exact cursor comparison used by the TS selector.
	t.Run("aligned_step_cursor", func(t *testing.T) {
		cursor := turnfsm.AlignedStep
		if !cursor(7, true, 5, 2, 2, "branch-a", "branch-a") {
			t.Fatal("step 7 > base 5, same branch and input count must align")
		}
		if cursor(5, true, 5, 2, 2, "b", "b") {
			t.Fatal("step equal to baseMax must not align")
		}
		if cursor(8, false, 5, 2, 2, "b", "b") {
			t.Fatal("non-integer step index must not align")
		}
		if cursor(8, true, 5, 2, 3, "b", "b") {
			t.Fatal("input count drift must not align")
		}
		if cursor(8, true, 5, 2, 2, "a", "b") {
			t.Fatal("branch drift must not align")
		}
	})
}
