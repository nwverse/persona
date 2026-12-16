package devices

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
)

// TestTaskOutcomesHandoffRoundMatching pins the round/interval hand-off
// accounting the supervisor review requires. Real sources:
//   - rework_escalated events carry todo/round and are emitted only after a
//     successful continuation (one event per executed quality hand-off);
//   - accepted ledger reviews carry no Round, so pairing is by task + ordered
//     ledger reviews inside the hand-off's exclusive interval, not nearest time;
//   - handoff_taken is message delivery and has no todo, so it never counts.
func TestTaskOutcomesHandoffRoundMatching(t *testing.T) {
	base := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	from := base.Add(-time.Hour)
	to := base.Add(6 * time.Hour)
	link := base.Add(-30 * time.Minute)

	// Two independent hand-offs on one task:
	//  h1 @10:10 -> first re-review rework @10:20 (first verification fails),
	//              accepted @10:40 belongs to h1 interval and counts as a later
	//              pass but the FIRST review determines first_pass=false;
	//  h2 @12:00 -> accepted @12:20 (first verification passes).
	// A third escalation @14:00 has no review before window end -> unresolved.
	reviews := `[
		{"at":"2026-12-16T10:05:00Z","verdict":"rework","quality_defect":true,"round":1},
		{"at":"2026-12-16T10:20:00Z","verdict":"rework","quality_defect":true,"round":2},
		{"at":"2026-12-16T10:40:00Z","verdict":"accepted"},
		{"at":"2026-12-16T12:20:00Z","verdict":"accepted"}
	]`
	st := &fakeTaskStore{
		enabled: true,
		buckets: []db.UsageBucketRow{{MachineID: "m1", Ts: base, Step: 60, Model: "m", Agent: "claude", Dir: "~/work/h",
			Input: 100, Output: 10, Requests: 1}},
		shards: []db.UsageSessionShardRow{{MachineID: "m1", Ts: base, Model: "m", Agent: "claude", Dir: "~/work/h", SessionID: "s1",
			Input: 100, Output: 10, Requests: 1}},
		agents: []db.TodoAgentRow{{TodoID: "h1", MachineID: "m1", SessionID: "s1", LinkedAt: link}},
		todos:  []db.TodoRow{{ID: "h1", CreatedAt: link, DoneAt: ptrTime(base.Add(3 * time.Hour)), DoneBy: db.DoneByReview}},
		sup:    []db.TodoSupervisionRow{{TodoID: "h1", State: "accepted", Reviews: json.RawMessage(reviews)}},
		events: []db.WorkEvent{
			{At: base.Add(10 * time.Minute), Kind: "rework_escalated", Detail: map[string]any{"todo": "h1", "round": 2, "action": "next"}},
			{At: base.Add(120 * time.Minute), Kind: "rework_escalated", Detail: map[string]any{"todo": "h1", "round": 3, "action": "next"}},
			{At: base.Add(240 * time.Minute), Kind: "rework_escalated", Detail: map[string]any{"todo": "h1", "round": 4, "action": "next"}},
			// Real message-delivery event shape: no todo correlation.
			{At: base.Add(15 * time.Minute), Kind: "handoff_taken", Detail: map[string]any{"kind": "return", "handed_at": "2026-12-16T10:15:00Z"}},
		},
		firstDispatches: map[string]time.Time{"h1": link},
	}
	d := newTaskTestDevices(st)
	ans, err := d.buildTaskOutcomes(context.Background(), usageTaskQuery{Days: 7}, from, to, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	var tw *devicewire.UsageTask
	for i := range ans.Tasks {
		if string(ans.Tasks[i].TodoID) == "h1" {
			tw = &ans.Tasks[i]
		}
	}
	if tw == nil {
		for i := range ans.OpenTasks {
			if string(ans.OpenTasks[i].TodoID) == "h1" {
				tw = &ans.OpenTasks[i]
			}
		}
	}
	if tw == nil {
		t.Fatalf("h1 missing: %+v %+v", ans.Tasks, ans.OpenTasks)
	}
	o := tw.Outcome
	if o.Upgrades != 3 || o.Handoffs != 3 {
		t.Fatalf("three quality hand-offs expected, got %+v", o)
	}
	if o.UpgradeConcluded != 2 {
		t.Fatalf("concluded=%d want 2 (third unresolved)", o.UpgradeConcluded)
	}
	if o.UpgradeFirstPassed != 1 {
		t.Fatalf("first-pass hand-offs=%d want 1 (h1 first re-review failed; h2 passed)", o.UpgradeFirstPassed)
	}
	if o.UpgradeUnresolved != 1 {
		t.Fatalf("unresolved=%d want 1", o.UpgradeUnresolved)
	}
	// Window-level resolution rate is 1/2, not 2/3 and not task-level boolean.
	if ans.Rates.UpgradeResolutionRate.Denominator != 2 || ans.Rates.UpgradeResolutionRate.Numerator != 1 {
		t.Fatalf("resolution rate %+v want 1/2", ans.Rates.UpgradeResolutionRate)
	}
}

// TestTaskOutcomesHandoffAmbiguousPairingUnknown covers the conflict case: two
// escalations at the same instant (duplicate emit) bracket the same first
// review, so the pairing is not unique. Both hand-offs stay out of the
// resolution denominator rather than being resolved by nearest-time guesses.
func TestTaskOutcomesHandoffAmbiguousPairingUnknown(t *testing.T) {
	base := time.Date(2026, 12, 16, 11, 0, 0, 0, time.UTC)
	from := base.Add(-time.Hour)
	to := base.Add(3 * time.Hour)
	link := base.Add(-30 * time.Minute)
	reviews := `[{"at":"2026-12-16T11:30:00Z","verdict":"accepted"}]`
	st := &fakeTaskStore{
		enabled: true,
		buckets: []db.UsageBucketRow{{MachineID: "m1", Ts: base, Step: 60, Model: "m", Agent: "claude", Dir: "~/work/a", Input: 1, Output: 1, Requests: 1}},
		shards:  []db.UsageSessionShardRow{{MachineID: "m1", Ts: base, Model: "m", Agent: "claude", Dir: "~/work/a", SessionID: "s1", Input: 1, Output: 1, Requests: 1}},
		agents:  []db.TodoAgentRow{{TodoID: "amb", MachineID: "m1", SessionID: "s1", LinkedAt: link}},
		todos:   []db.TodoRow{{ID: "amb", CreatedAt: link, DoneAt: ptrTime(base.Add(time.Hour)), DoneBy: db.DoneByReview}},
		sup:     []db.TodoSupervisionRow{{TodoID: "amb", State: "accepted", Reviews: json.RawMessage(reviews)}},
		events: []db.WorkEvent{
			{At: base.Add(5 * time.Minute), Kind: "rework_escalated", Detail: map[string]any{"todo": "amb", "round": 2, "action": "next"}},
			{At: base.Add(5 * time.Minute), Kind: "rework_escalated", Detail: map[string]any{"todo": "amb", "round": 2, "action": "next"}},
		},
		firstDispatches: map[string]time.Time{"amb": link},
	}
	d := newTaskTestDevices(st)
	ans, err := d.buildTaskOutcomes(context.Background(), usageTaskQuery{Days: 7}, from, to, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	for _, tw := range append(ans.Tasks, ans.OpenTasks...) {
		if string(tw.TodoID) != "amb" {
			continue
		}
		o := tw.Outcome
		if o.Upgrades != 2 {
			t.Fatalf("total hand-offs=%d want 2", o.Upgrades)
		}
		if o.UpgradeConcluded != 0 || o.UpgradeFirstPassed != 0 {
			t.Fatalf("ambiguous pairing must be unknown: %+v", o)
		}
		if o.UpgradeUnresolved != 2 {
			t.Fatalf("both should count as unresolved/ambiguous: %+v", o)
		}
	}
}

// TestTaskOutcomesCrossWindowFirstDispatch guards the boundary the review
// found: a first dispatch before the window must remain the duration start;
// loading routes with at>=from would wrongly use the in-window second dispatch
// and shorten duration when the window shrinks.
func TestTaskOutcomesCrossWindowFirstDispatch(t *testing.T) {
	firstDispatch := time.Date(2026, 12, 15, 20, 0, 0, 0, time.UTC)
	secondDispatch := time.Date(2026, 12, 16, 8, 0, 0, 0, time.UTC)
	delivered := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	from := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	minute := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)

	st := &fakeTaskStore{
		enabled: true,
		buckets: []db.UsageBucketRow{{MachineID: "m1", Ts: minute, Step: 60, Model: "m", Agent: "claude", Dir: "~/work/cw",
			Input: 10, Output: 5, Requests: 1}},
		shards: []db.UsageSessionShardRow{{MachineID: "m1", Ts: minute, Model: "m", Agent: "claude", Dir: "~/work/cw", SessionID: "s1",
			Input: 10, Output: 5, Requests: 1}},
		agents: []db.TodoAgentRow{{TodoID: "cw", MachineID: "m1", SessionID: "s1", LinkedAt: firstDispatch}},
		todos:  []db.TodoRow{{ID: "cw", CreatedAt: firstDispatch, DoneAt: &delivered, DoneBy: db.DoneByReview}},
		sup: []db.TodoSupervisionRow{{TodoID: "cw", State: "accepted",
			Reviews: json.RawMessage(`[{"at":"2026-12-16T10:00:00Z","verdict":"accepted"}]`)}},
		firstDispatches: map[string]time.Time{"cw": firstDispatch},
	}
	d := newTaskTestDevices(st)
	ans, err := d.buildTaskOutcomes(context.Background(), usageTaskQuery{Days: 7}, from, to, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	var tw *devicewire.UsageTask
	for i := range ans.Tasks {
		if string(ans.Tasks[i].TodoID) == "cw" {
			tw = &ans.Tasks[i]
		}
	}
	if tw == nil {
		t.Fatalf("cw missing: %+v", ans.OpenTasks)
	}
	// True duration first dispatch→delivery = 14h = 50400s, not
	// second-dispatch→delivery 2h = 7200s.
	if tw.DurationSeconds == nil || *tw.DurationSeconds != 50400 {
		t.Fatalf("cross-window duration=%v want 50400 (first dispatch, not %s)", tw.DurationSeconds, secondDispatch)
	}
	if tw.DispatchedAt != "2026-12-15T20:00:00Z" {
		t.Fatalf("dispatched_at=%q want first dispatch", tw.DispatchedAt)
	}
}
