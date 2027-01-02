package projection

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestProjectionPendingReviewNeverEscalatesRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		base := time.Date(2026, 11, 10, 8, 0, 0, 0, time.UTC)
		since := base.Add(time.Duration(rapid.IntRange(0, 72*60).Draw(rt, "sinceOffsetMin")) * time.Minute)
		elapsed := time.Duration(rapid.Int64Range(0, int64(30*24*time.Hour)).Draw(rt, "elapsedNs"))
		now := since.Add(elapsed)
		prioritizeOwner := rapid.Bool().Draw(rt, "prioritizeOwner")
		canWaitHours := rapid.SampledFrom([]int{0, 24, 48, 72}).Draw(rt, "canWaitHours")
		useCanonical := rapid.Bool().Draw(rt, "canonical")
		hasNonOwnerDelivery := rapid.Bool().Draw(rt, "nonOwnerDelivery")
		hasPendingSince := rapid.Bool().Draw(rt, "hasPendingSince")

		sv := &Supervision{
			Supervisor: "conv_lead",
			State:      reviewPending,
			UpdatedAt:  since,
		}
		if hasPendingSince {
			s := since
			sv.PendingSince = &s
		}

		f := Facts{
			ID:          "todo_pr_prop",
			Title:       "Pending review invariant",
			Project:     "alpha",
			CreatedAt:   since.Add(-time.Hour),
			UpdatedAt:   since,
			Origin:      "conv_main",
			Agents:      []Agent{{MachineID: "m1", SessionID: "s1", Title: "Worker"}},
			Sessions:    []proto.Session{{MachineID: "m1", SessionID: "s1", State: proto.StateIdle, StateSince: since, UpdatedAt: since}},
			Supervision: sv,
		}
		f.ApplySLA(prioritizeOwner, canWaitHours)
		if hasNonOwnerDelivery {
			f.Delivery = &Delivery{Owner: false, State: "staged", At: since}
		}
		if useCanonical {
			f.Canonical = &assistantwire.TodoDisplayState{
				Section:        "pending_review",
				Lifecycle:      "open",
				ExecutionState: "idle",
			}
		}

		var gotBoard string
		VisitRows([]Facts{f}, now, func(_ int, v assistantwire.TodoSummary, _ *assistantwire.TodoWait, board string, _ assistantwire.TodoBlockerID) {
			gotBoard = board
			if v.Phase == assistantwire.TodoPhaseNeedsYou || v.Section == assistantwire.TodoListSectionNeedsYou {
				rt.Fatalf("pending_review escalated to needs_you at elapsed=%v: view=%+v", elapsed, v)
			}
			if v.Phase != assistantwire.TodoPhaseWorking || v.Section != assistantwire.TodoListSectionWorking || v.Reason != assistantwire.TodoReasonPersonaWorking {
				rt.Fatalf("pending_review unexpected placement at elapsed=%v: view=%+v", elapsed, v)
			}
			if !v.NextChangeAt.IsZero() {
				rt.Fatalf("pending_review scheduled unexpected next_change_at=%v", v.NextChangeAt)
			}
			counts := Counts([]Facts{f}, []assistantwire.TodoSummary{v})
			if counts.NeedsYou != 0 || counts.InProgress != 1 || counts.Sections.Of(assistantwire.TodoListSectionNeedsYou) != 0 {
				rt.Fatalf("counts inconsistent at elapsed=%v: %+v", elapsed, counts)
			}
			places := Places([]Facts{f}, []assistantwire.TodoSummary{v}, map[string]string{"alpha": "Alpha"})
			if places.Counts.NeedsYou != 0 || places.Places[0].NeedsYou != 0 {
				rt.Fatalf("places badge inconsistent at elapsed=%v: %+v", elapsed, places)
			}
		})
		if gotBoard != string(assistantwire.TodoBoardSectionKeyPendingReview) {
			rt.Fatalf("board section = %q, want %q", gotBoard, assistantwire.TodoBoardSectionKeyPendingReview)
		}

		// Legacy and canonical views must agree on phase, section, reason, and counts.
		legacy := f
		legacy.Canonical = nil
		canon := f
		canon.Canonical = &assistantwire.TodoDisplayState{Section: "pending_review", Lifecycle: "open", ExecutionState: "idle"}
		lv, cv := View(legacy, now), View(canon, now)
		if lv.Phase != cv.Phase || lv.Section != cv.Section || lv.Reason != cv.Reason {
			rt.Fatalf("legacy/canonical mismatch: legacy=%+v canonical=%+v", lv, cv)
		}
	})
}

func TestProjectionRealOwnerWaitsRemainNeedsYouRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		since := time.Date(2026, 11, 10, 8, 0, 0, 0, time.UTC)
		elapsed := time.Duration(rapid.Int64Range(0, int64(14*24*time.Hour)).Draw(rt, "elapsedNs"))
		now := since.Add(elapsed)
		kind := rapid.SampledFrom([]string{"open_decision", "owner_delivery", "needs_user_state"}).Draw(rt, "kind")

		s := since
		f := Facts{
			ID:        "todo_owner_wait",
			Title:     "Real owner wait",
			CreatedAt: since.Add(-time.Hour),
			UpdatedAt: since,
			Origin:    "conv_main",
			Supervision: &Supervision{
				Supervisor:   "conv_lead",
				State:        reviewPending,
				PendingSince: &s,
				UpdatedAt:    since,
			},
		}
		switch kind {
		case "open_decision":
			f.Ask = &Ask{
				Outcome:  outcomeDecide,
				Verdict:  reviewNeedsUser,
				Question: "Approve change?",
				AskedAt:  since,
			}
		case "owner_delivery":
			f.Delivery = &Delivery{
				Owner: true,
				Gate:  "Confirm rollout",
				At:    since,
			}
		case "needs_user_state":
			f.Supervision.State = reviewNeedsUser
			f.Supervision.Reviews = []Review{{At: since, Verdict: reviewNeedsUser, Reason: "Need owner input"}}
		}

		v := View(f, now)
		if v.Phase != assistantwire.TodoPhaseNeedsYou || v.Section != assistantwire.TodoListSectionNeedsYou || v.Reason != assistantwire.TodoReasonOwnerDecides {
			rt.Fatalf("%s lost needs_you at elapsed=%v: view=%+v", kind, elapsed, v)
		}
		counts := Counts([]Facts{f}, []assistantwire.TodoSummary{v})
		if counts.NeedsYou != 1 {
			rt.Fatalf("%s counts.NeedsYou = %d, want 1", kind, counts.NeedsYou)
		}
	})
}
