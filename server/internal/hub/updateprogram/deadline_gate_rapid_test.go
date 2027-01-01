package updateprogram

import (
	"fmt"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// The shared deadline starts once the program is ready and never moves with
// backup duration or repeated refusals; a cutover plan keeps the zero deadline
// that demands positive proof.
func TestRapidDeadlineBudgetIsFixedAtReadyTime(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ready := time.Now().Add(time.Duration(rapid.IntRange(-3600, 3600).Draw(rt, "ready_offset_s")) * time.Second)
		wait := time.Duration(rapid.IntRange(1, 30).Draw(rt, "wait_min")) * time.Minute
		p := pipeline{deps: InstallDeps{MaxWait: wait}, artifacts: Artifacts{ready: ready}}

		want := ready.Add(wait)
		for range 3 {
			if got := p.deadline(); !got.Equal(want) {
				rt.Fatalf("deadline %v, want fixed %v (ready=%v, wait=%v)", got, want, ready, wait)
			}
		}
	})
}

// Across repeated refusals, including a last-minute change of the busy
// computer, the ordinary update switch names the current computer while the
// deadline is ahead and releases once it has passed. The deadline itself is not
// extended by refusals and is cleared when the handover returns.
func TestRapidHandoverDeadlineAcrossRefusalsAndPlanChanges(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		now := time.Now()
		var until time.Time
		switch rapid.IntRange(0, 2).Draw(rt, "deadline_kind") {
		case 0:
			until = now.Add(-time.Duration(rapid.IntRange(10, 3600).Draw(rt, "past_s")) * time.Second)
		case 1:
			until = now.Add(time.Duration(rapid.IntRange(10, 3600).Draw(rt, "future_s")) * time.Second)
		default:
			until = time.Time{}
		}
		refusals := rapid.IntRange(1, 6).Draw(rt, "refusals")
		computers := rapid.IntRange(1, 3).Draw(rt, "computers")
		items := make([]BusyItem, 0, computers)
		for i := range computers {
			items = append(items, BusyItem{MachineID: fmt.Sprintf("box%d", i), Machine: "Box", Code: BusyConversationTurn})
		}
		activity := &deadlineActivity{items: items}
		u := &coordinator{FrontWait: NewFrontWait(nil, nil)}
		u.hub = HubPorts{Activity: activity}
		watch := u.FrontWait.Watch(func() error { return u.CanHandoverIdle(false) })

		var last error
		_, err := u.FrontWait.Handover(until, func() error {
			for i := range refusals {
				if i > 0 {
					// Last-minute plan change: another computer is now the blocker.
					activity.items = []BusyItem{items[i%len(items)]}
				}
				if got := u.FrontWait.Deadline(); !got.Equal(until) {
					rt.Fatalf("deadline moved during refusals: %v want %v", got, until)
				}
				last = watch()
			}
			return nil
		})
		if err != nil {
			rt.Fatalf("Handover reported a switch error: %v", err)
		}
		if got := u.FrontWait.Deadline(); !got.IsZero() {
			rt.Fatalf("deadline leaked after handover: %v", got)
		}

		if !until.IsZero() && !time.Now().Before(until) {
			if last != nil {
				rt.Fatalf("the switch must be released past the deadline, got %v", last)
			}
			return
		}
		device, reason, ok := IdleRefusalParts(last)
		wantID := items[(refusals-1)%len(items)].MachineID
		if !ok || device != wantID || reason != BusyConversationTurn {
			rt.Fatalf("refusal=%v (%q,%q,%v), want %s/%s", last, device, reason, ok, wantID, BusyConversationTurn)
		}
	})
}
