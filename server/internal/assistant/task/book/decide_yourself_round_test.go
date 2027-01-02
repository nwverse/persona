package book

import (
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestSameDecideYourselfRoundBoundaries(t *testing.T) {
	t0 := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	before := t0.Add(-time.Minute)
	after := t0.Add(time.Minute)
	prev := TaskReview{
		At:              before,
		Verdict:         ReviewNeedsUser,
		WhyOwner:        "priority",
		OwnerResponse:   "decide_yourself",
		OwnerResponseAt: t0,
	}

	base := func() Todo {
		return Todo{
			ID: "todo_1",
			Supervision: &Supervision{
				Reviews: []TaskReview{prev},
			},
		}
	}

	// Same round with no later activity or only earlier timestamps before t0.
	same := base()
	same.ReopenedAt = &before
	same.Supervision.PendingSince = &before
	same.Supervision.ResumedAt = &before
	same.Supervision.Waits = &OwnerWait{At: before}
	same.Supervision.Progress = &TaskProgress{At: before}
	same.Supervision.OwnerWork = []OwnerSessionWork{{MachineID: "box", SessionID: "s1", Instruction: &OwnerInstruction{At: before}}}
	if !SameDecideYourselfRound(same, prev) {
		t.Fatal("timestamps before OwnerResponseAt must stay in the same round")
	}

	// Each new-round or new-owner-instruction marker after OwnerResponseAt ends the restriction.
	cases := []struct {
		name  string
		apply func(*Todo)
	}{
		{"reopened", func(td *Todo) { td.ReopenedAt = &after }},
		{"pending_review", func(td *Todo) { td.Supervision.PendingSince = &after }},
		{"resumed_turn", func(td *Todo) { td.Supervision.ResumedAt = &after }},
		{"judge_wait", func(td *Todo) { td.Supervision.Waits = &OwnerWait{At: after} }},
		{"agent_progress", func(td *Todo) { td.Supervision.Progress = &TaskProgress{At: after} }},
		{"owner_instruction", func(td *Todo) {
			td.Supervision.OwnerWork = []OwnerSessionWork{{MachineID: "box", SessionID: "s1", Instruction: &OwnerInstruction{At: after}}}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			td := base()
			tc.apply(&td)
			if SameDecideYourselfRound(td, prev) {
				t.Fatalf("%s after OwnerResponseAt should start a new round", tc.name)
			}
			if err := RestatedDecisionError(td, ReviewNeedsUser, "priority", "decide", false, false, 2); err != nil {
				t.Fatalf("%s should lift the same-round restriction, got %v", tc.name, err)
			}
		})
	}
}

func TestRestatedDecisionBookInvariantsRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		anchor := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
		prevWhy := rapid.SampledFrom([]string{"priority", "acceptance", "only_owner_knows", "irreversible", "visible_to_others"}).Draw(rt, "prevWhy")
		newWhy := rapid.SampledFrom([]string{"priority", "acceptance", "only_owner_knows", "irreversible", "visible_to_others"}).Draw(rt, "newWhy")
		opts := rapid.IntRange(2, 4).Draw(rt, "opts")
		ownerWrote := rapid.Bool().Draw(rt, "ownerWrote")
		eventKind := rapid.IntRange(0, 6).Draw(rt, "eventKind")
		eventAfter := rapid.Bool().Draw(rt, "eventAfter")

		eventAt := anchor.Add(-time.Second)
		if eventAfter {
			eventAt = anchor.Add(time.Second)
		}

		td := Todo{
			ID: "todo_rapid",
			Supervision: &Supervision{
				Reviews: []TaskReview{{
					At:              anchor.Add(-2 * time.Second),
					Verdict:         ReviewNeedsUser,
					WhyOwner:        prevWhy,
					OwnerResponse:   "decide_yourself",
					OwnerResponseAt: anchor,
				}},
			},
		}
		switch eventKind {
		case 1:
			td.ReopenedAt = &eventAt
		case 2:
			td.Supervision.PendingSince = &eventAt
		case 3:
			td.Supervision.ResumedAt = &eventAt
		case 4:
			td.Supervision.Waits = &OwnerWait{At: eventAt}
		case 5:
			td.Supervision.Progress = &TaskProgress{At: eventAt}
		case 6:
			td.Supervision.OwnerWork = []OwnerSessionWork{{MachineID: "box", SessionID: "s1", Instruction: &OwnerInstruction{At: eventAt}}}
		}

		newRound := ownerWrote || (eventKind != 0 && eventAfter)
		newNeverDefault := newWhy == "irreversible" || newWhy == "visible_to_others"
		err := RestatedDecisionError(td, ReviewNeedsUser, newWhy, "decide", ownerWrote, newNeverDefault, opts)

		wantAllowed := newRound || (newNeverDefault && opts == 2)
		if (err == nil) != wantAllowed {
			rt.Fatalf("prevWhy=%s newWhy=%s opts=%d ownerWrote=%v eventKind=%d eventAfter=%v: err=%v wantAllowed=%v",
				prevWhy, newWhy, opts, ownerWrote, eventKind, eventAfter, err, wantAllowed)
		}
	})
}
