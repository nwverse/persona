package projection

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/state"
	"github.com/nwverse/persona/server/internal/assistant/todo/state/stateadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCanWaitOwnerDecisionIsImmediatelyVisibleAndCounted(t *testing.T) {
	now := testNow
	for _, canonical := range []bool{false, true} {
		f := Facts{ID: "decision", Project: "release", CreatedAt: now, UpdatedAt: now,
			Ask: &Ask{Outcome: outcomeDecide, Verdict: reviewNeedsUser, AskedAt: now, Question: "Which release window?", ForBriefing: true}}
		if canonical {
			canWait := true
			var completion state.LegacyCompletion
			var activity state.LegacyActivity
			snap, err := stateadapt.Restore(stateadapt.Record{Lifecycle: "open", ExecutionState: "waiting_owner", AskID: DecisionAskID(now), CanWait: &canWait}, completion, activity)
			if err != nil {
				t.Fatal(err)
			}
			display := stateadapt.DisplayOf(snap)
			f.Canonical = &display
		}
		views := Views([]Facts{f}, now.Add(time.Minute))
		v := views[0]
		if v.Section != assistantwire.TodoListSectionNeedsYou || !v.CanWait || len(v.Asks) != 1 || !v.Asks[0].CanWait || v.Asks[0].ID != DecisionAskID(now) {
			t.Fatalf("canonical=%v: deferred decision is not visible with its original ask: %+v", canonical, v)
		}
		counts := Counts([]Facts{f}, views)
		places := Places([]Facts{f}, views, nil)
		if counts.NeedsYou != 1 || counts.Open != 1 || places.Counts.NeedsYou != 1 || places.Places[len(places.Places)-1].NeedsYou != 1 {
			t.Fatalf("canonical=%v: counts=%+v places=%+v", canonical, counts, places)
		}
		// Removing the original decision, not creating a second ask, clears the count.
		f.Ask = nil
		f.Canonical = nil
		if got := Counts([]Facts{f}, Views([]Facts{f}, now)); got.NeedsYou != 0 {
			t.Fatalf("closed ask stayed counted: %+v", got)
		}
	}
}

func TestCanonicalCanWaitRespectsBriefingSLAAndLiveWork(t *testing.T) {
	now := testNow
	asked := now.Add(-time.Hour)
	canWait := true
	heldState := func(at time.Time) *assistantwire.TodoDisplayState {
		var completion state.LegacyCompletion
		var activity state.LegacyActivity
		snap, err := stateadapt.Restore(stateadapt.Record{Lifecycle: "open", ExecutionState: "waiting_owner", AskID: DecisionAskID(at), CanWait: &canWait}, completion, activity)
		if err != nil {
			t.Fatal(err)
		}
		display := stateadapt.DisplayOf(snap)
		return &display
	}
	base := Facts{ID: "decision", CreatedAt: asked, UpdatedAt: now, Canonical: heldState(asked),
		Ask: &Ask{Outcome: outcomeDecide, Verdict: reviewNeedsUser, AskedAt: asked, Question: "Which release window?", ForBriefing: true}}
	if v := View(base, now); v.Reason != assistantwire.TodoReasonCanWait || !v.CanWait || len(v.Asks) != 1 || !v.Asks[0].CanWait ||
		!v.NextChangeAt.Equal(asked.Add(48*time.Hour)) {
		t.Fatalf("held canonical decision = %+v, want can_wait with deferred ask waking at the SLA", v)
	}
	released := base
	releasedAsk := *base.Ask
	releasedAsk.ForBriefing = false
	released.Ask = &releasedAsk
	if v := View(released, now); v.Reason != assistantwire.TodoReasonOwnerDecides || v.CanWait || len(v.Asks) != 1 || v.Asks[0].CanWait {
		t.Fatalf("released canonical decision = %+v, want immediate owner_decides", v)
	}
	expiredAt := now.Add(-49 * time.Hour)
	expired := base
	expired.Canonical = heldState(expiredAt)
	expiredAsk := *base.Ask
	expiredAsk.AskedAt = expiredAt
	expired.Ask = &expiredAsk
	if v := View(expired, now); v.Reason != assistantwire.TodoReasonOwnerDecides || v.CanWait || len(v.Asks) != 1 || v.Asks[0].CanWait {
		t.Fatalf("SLA-expired canonical decision = %+v, want immediate owner_decides", v)
	}
	running := base
	running.Agents = []Agent{{MachineID: "computer", SessionID: "worker"}}
	running.Sessions = []proto.Session{{MachineID: "computer", SessionID: "worker", State: proto.StateWorking, UpdatedAt: now}}
	if v := View(running, now); v.Section != assistantwire.TodoListSectionWorking || v.Reason != assistantwire.TodoReasonAgentRunning || v.CanWait || len(v.Asks) != 0 {
		t.Fatalf("canonical held decision with live work = %+v, want working without the held ask", v)
	}
	legacyRunning := running
	legacyRunning.Canonical = nil
	if v := View(legacyRunning, now); v.Section != assistantwire.TodoListSectionWorking || v.Reason != assistantwire.TodoReasonAgentRunning || v.CanWait {
		t.Fatalf("legacy held decision with live work = %+v, want working", v)
	}
}
