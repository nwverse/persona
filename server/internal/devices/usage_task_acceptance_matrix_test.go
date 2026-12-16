package devices

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
)

// TestTaskOutcomesAcceptanceMatrix pins the supervisor's acceptance matrix in
// one synthetic, privacy-free fixture: parent/child family counting without
// double counting, cross-model rows, AGY missing-evidence gap, durable
// rework/retry/upgrade/handoff counters, and exact reconciliation. Magpie
// mirror dedup is pinned in usageattrib.TestDeduplicateMirrorAndHighestObservation.
func TestTaskOutcomesAcceptanceMatrix(t *testing.T) {
	base := time.Date(2026, 12, 16, 2, 0, 0, 0, time.UTC)
	from := base.Add(-time.Hour)
	to := base.Add(3 * time.Hour)
	link := base.Add(-30 * time.Minute)
	release := base.Add(90 * time.Minute)

	shard := func(minute time.Time, machine, session, agent, model, dir string, in, cr int64, req int) (db.UsageBucketRow, db.UsageSessionShardRow) {
		b := db.UsageBucketRow{MachineID: machine, Ts: minute, Step: 60, Model: model, Agent: agent, Dir: dir,
			Input: in, CacheRead: cr, Output: 10, Requests: req}
		s := db.UsageSessionShardRow{MachineID: machine, Ts: minute, Model: model, Agent: agent, Dir: dir, SessionID: session,
			Input: in, CacheRead: cr, Output: 10, Requests: req}
		return b, s
	}

	// Parent p1 and child c1 each own a distinct session; the child is a piece
	// of the parent. Both are deterministically attributed via whole-minute
	// shards, and family tokens must sum direct tokens without duplicating.
	pb, ps := shard(base, "m1", "sp", "claude", "model-parent", "~/work/p", 100, 0, 1)
	cb, cs := shard(base.Add(time.Minute), "m1", "sc", "claude", "model-child", "~/work/c", 50, 0, 1)
	// Cross-model task t2: two minutes, two reported models, same session.
	t2aB, t2aS := shard(base.Add(2*time.Minute), "m1", "st2", "codex", "model-a", "~/work/t2", 200, 10, 2)
	t2bB, t2bS := shard(base.Add(3*time.Minute), "m1", "st2", "codex", "model-b", "~/work/t2", 300, 20, 3)
	// AGY task t3: attributed session shard but native AGY has no served receipt.
	agyB, agyS := shard(base.Add(4*time.Minute), "m1", "sagy", "agy", "agy-reported", "~/work/agy", 40, 0, 1)
	// Missing-evidence remainder: a conserved shard with empty session identity
	// on a machine/time with exactly one active binding. Machine-time uniqueness
	// is never enough to attribute (no request/session identity), so it lands
	// in missing_evidence rather than on the task.
	unB := db.UsageBucketRow{MachineID: "m2", Ts: base.Add(5 * time.Minute), Step: 60, Model: "mystery", Agent: "claude", Dir: "~/work/x",
		Input: 70, Output: 5, Requests: 1}
	unS := db.UsageSessionShardRow{MachineID: "m2", Ts: base.Add(5 * time.Minute), Model: "mystery", Agent: "claude", Dir: "~/work/x",
		Input: 70, Output: 5, Requests: 1}

	st := &fakeTaskStore{
		enabled: true,
		buckets: []db.UsageBucketRow{pb, cb, t2aB, t2bB, agyB, unB},
		shards:  []db.UsageSessionShardRow{ps, cs, t2aS, t2bS, agyS, unS},
		agents: []db.TodoAgentRow{
			{TodoID: "p1", MachineID: "m1", SessionID: "sp", LinkedAt: link, ReleasedAt: &release},
			{TodoID: "c1", MachineID: "m1", SessionID: "sc", LinkedAt: link, ReleasedAt: &release},
			{TodoID: "t2", MachineID: "m1", SessionID: "st2", LinkedAt: link, ReleasedAt: &release},
			{TodoID: "t3", MachineID: "m1", SessionID: "sagy", LinkedAt: link, ReleasedAt: &release},
			// One binding on m2: the session-less shard has exactly one
			// machine-time candidate but still no request/session identity.
			{TodoID: "t4", MachineID: "m2", SessionID: "s2", LinkedAt: link, ReleasedAt: &release},
		},
		todos: []db.TodoRow{
			{ID: "p1", Title: "parent", CreatedAt: link, DoneAt: &release},
			{ID: "c1", Title: "child", PartOf: "p1", CreatedAt: link, DoneAt: &release},
			{ID: "t2", Title: "cross model", CreatedAt: link, DoneAt: &release},
			{ID: "t3", Title: "agy", CreatedAt: link, DoneAt: &release},
		},
		sup: []db.TodoSupervisionRow{{
			TodoID: "t2", State: "accepted",
			Reviews: json.RawMessage(`[{"at":"2026-12-16T03:00:00Z","verdict":"rework","quality_defect":true},{"at":"2026-12-16T03:20:00Z","verdict":"accepted"}]`),
		}},
		events: []db.WorkEvent{
			{At: base.Add(20 * time.Minute), Kind: "todo_reopened", Detail: map[string]any{"todo": "t2"}},
			{At: base.Add(25 * time.Minute), Kind: "rework_escalated", Detail: map[string]any{"todo": "t2"}},
			{At: base.Add(30 * time.Minute), Kind: "handoff_taken", Detail: map[string]any{"todo": "t2"}},
			{At: base.Add(35 * time.Minute), Kind: "task_reviewed", Detail: map[string]any{"todo": "t2", "verdict": "accepted"}},
		},
	}
	d := newTaskTestDevices(st)
	ans, err := d.buildTaskOutcomes(context.Background(), usageTaskQuery{Days: 7}, from, to, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]devicewire.UsageTask{}
	for _, tw := range ans.Tasks {
		byID[string(tw.TodoID)] = tw
	}

	// Reconciliation closes for every token kind with zero diff.
	if !ans.Reconciliation.Reconciled {
		t.Fatalf("reconciliation not closed: %+v", ans.Reconciliation.ByTokenType)
	}
	for _, p := range ans.Reconciliation.ByTokenType {
		if p.Diff != 0 || p.SourceTotal != p.Attributed+p.Unattributed {
			t.Fatalf("token type %s not closed: %+v", p.TokenType, p)
		}
	}
	// The empty-session remainder lands in missing_evidence exactly once.
	var foundMissing bool
	for _, r := range ans.Reconciliation.UnattributedReasons {
		if r.Reason == "missing_evidence" && r.Requests == 1 && r.Tokens.Input == 70 {
			foundMissing = true
		}
	}
	if !foundMissing {
		t.Fatalf("expected one missing_evidence remainder (70 in), got %+v", ans.Reconciliation.UnattributedReasons)
	}

	parent, ok := byID["p1"]
	if !ok {
		t.Fatalf("parent p1 missing: %+v", ans.Tasks)
	}
	child, ok := byID["c1"]
	if !ok {
		t.Fatalf("child c1 missing")
	}
	// Direct tokens are never duplicated into family: parent 100, child 50,
	// parent family = 150 while child family = 50.
	if parent.Tokens.Input != 100 || child.Tokens.Input != 50 {
		t.Fatalf("direct tokens wrong: parent=%d child=%d", parent.Tokens.Input, child.Tokens.Input)
	}
	if parent.FamilyTokens.Input != 150 {
		t.Fatalf("parent family in=%d want 150 (no double count)", parent.FamilyTokens.Input)
	}
	if child.FamilyTokens.Input != 50 {
		t.Fatalf("child family in=%d want 50", child.FamilyTokens.Input)
	}
	if len(parent.ChildTodoIDs) != 1 || string(parent.ChildTodoIDs[0]) != "c1" {
		t.Fatalf("parent child ids=%+v", parent.ChildTodoIDs)
	}
	if child.ParentTodoID == nil || *child.ParentTodoID != "p1" {
		t.Fatalf("child parent=%v want p1", child.ParentTodoID)
	}

	// Cross-model: two model rows with distinct reported names, both served
	// null; outcome counters from ledger + events.
	t2 := byID["t2"]
	if len(t2.Models) != 2 {
		t.Fatalf("t2 model rows=%d want 2: %+v", len(t2.Models), t2.Models)
	}
	names := map[string]bool{}
	for _, m := range t2.Models {
		if m.ServedModel != nil || m.ServedEffort != nil || m.Evidence != "none" {
			t.Fatalf("cross-model row must have null served: %+v", m)
		}
		names[m.ReportedModel] = true
	}
	if !names["model-a"] || !names["model-b"] {
		t.Fatalf("cross-model reported names=%v", names)
	}
	o := t2.Outcome
	if o.QualityReworks != 1 || o.FirstPass || o.AcceptanceCount != 1 {
		t.Fatalf("t2 acceptance/rework wrong: %+v", o)
	}
	if o.Retries != 1 || o.Upgrades != 1 || o.Handoffs != 1 {
		t.Fatalf("t2 event counters wrong: retries=%d upgrades=%d handoffs=%d", o.Retries, o.Upgrades, o.Handoffs)
	}
	if o.UpgradeResolved == nil || !*o.UpgradeResolved {
		t.Fatalf("t2 upgrade resolution must be true: %+v", o.UpgradeResolved)
	}

	// AGY: attributed tokens present, served fields null, coverage exposes the
	// native AGY known gap and 100% served_model missing rate over this fixture.
	agy := byID["t3"]
	if agy.Tokens.Input != 40 || len(agy.Models) != 1 || agy.Models[0].ServedModel != nil {
		t.Fatalf("agy task wrong: %+v", agy)
	}
	cov, err := d.buildCoverageGaps(context.Background(), usageTaskQuery{Days: 7}, from, to, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	var agyGap bool
	for _, g := range cov.Gaps {
		if g.Source == "native_agy" && g.Status == "known_missing" {
			agyGap = true
		}
	}
	if !agyGap {
		t.Fatalf("native AGY gap missing: %+v", cov.Gaps)
	}
	for _, r := range cov.FieldMissingRates {
		if r.Field == "served_model" && (r.Rate == nil || *r.Rate != 1) {
			t.Fatalf("served_model missing rate=%+v want 1", r)
		}
	}

	// All four attributed tasks share created=link (base-30m) → done=release
	// (base+90m) = 120 minutes, so nearest-rank P50/P95 are both 7200 seconds;
	// the wait-excluded active-time field stays null until sourced.
	if ans.Rates.DurationSampleCount != 4 {
		t.Fatalf("duration sample count=%d want 4", ans.Rates.DurationSampleCount)
	}
	if ans.Rates.DurationP50Seconds == nil || *ans.Rates.DurationP50Seconds != 7200 ||
		ans.Rates.DurationP95Seconds == nil || *ans.Rates.DurationP95Seconds != 7200 {
		t.Fatalf("duration percentiles wrong: %+v", ans.Rates)
	}
	for _, tw := range ans.Tasks {
		if tw.ActiveDurationSec != nil {
			t.Fatalf("active duration must be null without wait-excluded evidence: %+v", tw.ActiveDurationSec)
		}
	}

	// task_id is the list-level equivalent of the detail route: only that task
	// is projected, while reconciliation stays the whole window universe.
	one, err := d.buildTaskOutcomes(context.Background(), usageTaskQuery{Days: 7, TaskID: "t2"}, from, to, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if len(one.Tasks) != 1 || string(one.Tasks[0].TodoID) != "t2" {
		t.Fatalf("task_id filter tasks=%+v", one.Tasks)
	}
	if !one.Reconciliation.Reconciled {
		t.Fatal("reconciliation must still cover the full source universe")
	}
}
