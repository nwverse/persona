package book

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/directionidle"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
)

func TestStalledSelfCheckRefTimePrecedence(t *testing.T) {
	created := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	updated := created.Add(time.Hour)
	supervisionAt := created.Add(2 * time.Hour)
	b := New(Config{})
	b.rows = map[string]*Todo{
		"supervision-time": {
			ID: "supervision-time", CreatedAt: created, UpdatedAt: updated,
			Supervision: &Supervision{State: ReviewPending, UpdatedAt: supervisionAt},
		},
		"row-time": {
			ID: "row-time", CreatedAt: created, UpdatedAt: updated,
			Supervision: &Supervision{State: ReviewNeedsUser},
		},
		"created-time": {
			ID: "created-time", CreatedAt: created,
			Supervision: &Supervision{State: ReviewParked},
		},
		"not-stalled": {
			ID: "not-stalled", CreatedAt: created, UpdatedAt: updated,
			Supervision: &Supervision{State: ReviewAccepted},
		},
	}

	rows, count := b.StalledRows()
	if count != 3 || len(rows) != 3 {
		t.Fatalf("StalledRows count=%d len=%d, want 3", count, len(rows))
	}
	got := map[string]time.Time{}
	for _, row := range rows {
		got[row.ID] = row.Since
	}
	if !got["supervision-time"].Equal(supervisionAt) {
		t.Fatalf("supervision time = %v, want %v", got["supervision-time"], supervisionAt)
	}
	if !got["row-time"].Equal(updated) {
		t.Fatalf("row time = %v, want %v", got["row-time"], updated)
	}
	if !got["created-time"].Equal(created) {
		t.Fatalf("created time = %v, want %v", got["created-time"], created)
	}
}

func TestTurnSupervisedReadsBindingAndClosedScanTogether(t *testing.T) {
	start := time.Date(2026, 5, 4, 9, 0, 0, 0, time.UTC)
	key := [2]string{"box", "s1"}
	b := New(Config{})
	b.activeBySession = map[[2]string]string{key: "open"}
	b.rows = map[string]*Todo{
		"open": {
			ID: "open", Supervision: &Supervision{Supervisor: "lead"},
			Agents: []TodoAgent{{MachineID: "box", SessionID: "s1"}},
		},
		"closed": {
			ID: "closed", Origin: "conversation-1", DoneAt: minutes(5), Supervision: &Supervision{Supervisor: "lead"},
			Agents: []TodoAgent{{MachineID: "box", SessionID: "s1"}},
		},
	}

	if !b.TurnSupervised(key, start) {
		t.Fatal("open binding was not read")
	}
	b.activeBySession = map[[2]string]string{}
	if !b.TurnSupervised(key, start) {
		t.Fatal("closed scan did not find work that closed after the turn started")
	}
	latest, ok := b.ClosedAgentTask("box", "s1")
	if !ok || latest.ID != "closed" {
		t.Fatalf("ClosedAgentTask = %+v ok=%v", latest, ok)
	}
}

func TestAGYReadReflectsClaimAfterListing(t *testing.T) {
	at := sessionsAt
	worker := [2]string{"box", "s1"}
	rows := map[string]*Todo{
		"target": {
			ID: "target", Agents: []TodoAgent{{MachineID: "box", SessionID: "s1", Cwd: "/work/app", LinkedAt: at}},
		},
		"other": {
			ID: "other", Agents: []TodoAgent{{MachineID: "box", SessionID: "s2", Cwd: "/work/app", LinkedAt: at}},
		},
	}
	b := New(Config{})
	b.rows = rows

	cwd, linked, held := b.PaneClaims("target", worker, at)
	if !linked || cwd != "/work/app" {
		t.Fatalf("claim after listing: linked=%v cwd=%q", linked, cwd)
	}
	if len(held) != 1 || held[0] != (SessionRef{MachineID: "box", SessionID: "s2"}) {
		t.Fatalf("held sessions = %+v, want box/s2", held)
	}
}

func TestLeaderReportGateSkipsCopyWhenUnchanged(t *testing.T) {
	at := time.Date(2026, 5, 4, 9, 0, 0, 0, time.UTC)
	b := New(Config{})
	b.rows = map[string]*Todo{
		"task": {
			ID: "task", CreatedAt: at,
			Supervision: &Supervision{
				Supervisor: "lead", State: ReviewAccepted,
				Reviews: []TaskReview{{Verdict: ReviewAccepted, At: at}},
			},
		},
	}
	b.touched()
	leads := []string{"lead"}

	tasks, gen, skipped := b.LeaderTasks(leads, false, time.Time{}, false, 0)
	if skipped || len(tasks) != 1 || gen == 0 {
		t.Fatalf("first read tasks=%d gen=%d skipped=%v", len(tasks), gen, skipped)
	}
	var gate directionidle.ReportGate
	gate.Mark(gen, leads)

	tasks, gen, skipped = b.LeaderTasks(leads, false, time.Time{}, true, gen)
	if !skipped || len(tasks) != 0 {
		t.Fatalf("unchanged generation copied tasks: tasks=%d skipped=%v gen=%d", len(tasks), skipped, gen)
	}

	b.SetOrigin("task", "another-conversation")
	_, gen, skipped = b.LeaderTasks(leads, false, time.Time{}, true, gen)
	if skipped {
		t.Fatal("changed generation was skipped")
	}
}

func TestSetOriginAdvancesGenerationEvenWhenRowMissing(t *testing.T) {
	b := New(Config{})
	b.touched()
	before := b.Generation()
	b.SetOrigin("missing", "conversation")
	if after := b.Generation(); after != before+1 {
		t.Fatalf("generation = %d after missing row, want %d", after, before+1)
	}

	b.rows = map[string]*Todo{"present": {ID: "present"}}
	before = b.Generation()
	b.SetOrigin("present", "new-origin")
	if after := b.Generation(); after != before+1 {
		t.Fatalf("generation = %d after existing row, want %d", after, before+1)
	}
	if got, _ := b.Resident("present"); got.Origin != "new-origin" {
		t.Fatalf("origin = %q", got.Origin)
	}
}

func TestSetProgressLineConditional(t *testing.T) {
	at := time.Date(2026, 5, 4, 9, 0, 0, 0, time.UTC)
	b := New(Config{})
	b.rows = map[string]*Todo{
		"task": {ID: "task", Supervision: &Supervision{Progress: &TaskProgress{Line: "old", At: at}}},
	}
	if !b.SetProgressLine("task", at, "new") {
		t.Fatal("matching progress report was not updated")
	}
	got, _ := b.Resident("task")
	if got.Supervision.Progress.Line != "new" {
		t.Fatalf("line = %q", got.Supervision.Progress.Line)
	}
	if b.SetProgressLine("task", at.Add(time.Minute), "stale") {
		t.Fatal("older/newer report timestamp was accepted")
	}
	got, _ = b.Resident("task")
	if got.Supervision.Progress.Line != "new" {
		t.Fatalf("stale update changed line to %q", got.Supervision.Progress.Line)
	}
	if b.SetProgressLine("missing", at, "x") {
		t.Fatal("missing row progress update succeeded")
	}
}

func TestApplyStageAdvancesGenerationEvenWhenRowMissing(t *testing.T) {
	b := New(Config{})
	b.touched()
	before := b.Generation()
	b.SetStage("missing", stages.TodoStage{Stage: "develop", PR: "https://github.com/example/app/pull/12"})
	if after := b.Generation(); after != before+1 {
		t.Fatalf("generation = %d after missing stage row, want %d", after, before+1)
	}

	b.rows = map[string]*Todo{"task": {ID: "task"}}
	before = b.Generation()
	b.SetStage("task", stages.TodoStage{Stage: "merge", PR: "https://github.com/example/app/pull/12"})
	if after := b.Generation(); after != before+1 {
		t.Fatalf("generation = %d after stage apply, want %d", after, before+1)
	}
	got, _ := b.Resident("task")
	if got.Stage != "merge" || got.PRURL != "https://github.com/example/app/pull/12" {
		t.Fatalf("stage not applied: %+v", got)
	}
}

func TestSetPRFacts(t *testing.T) {
	b := New(Config{})
	b.rows = map[string]*Todo{"task": {ID: "task"}}
	st := stages.TodoStage{
		PR:  "https://github.com/example/app/pull/12",
		PRs: []string{"https://github.com/example/app/pull/10"},
		EarlierPRStatus: map[string]stages.TodoPRStatus{
			"https://github.com/example/app/pull/10": {URL: "https://github.com/example/app/pull/10", State: "open"},
		},
	}
	b.SetFollowedPRs("task", st)
	got, _ := b.Resident("task")
	if len(got.PRs) != 1 || got.PRs[0] != st.PRs[0] {
		t.Fatalf("PRs = %+v", got.PRs)
	}
	if len(got.OtherPRs) != 1 || got.OtherPRs[0].URL != st.PRs[0] || got.OtherPRs[0].State != "open" {
		t.Fatalf("OtherPRs = %+v", got.OtherPRs)
	}
}

func TestSupervisionStatusIsLoadedAndSupervised(t *testing.T) {
	key := [2]string{"box", "s1"}
	b := New(Config{})
	b.rows = map[string]*Todo{"open": {ID: "open", Supervision: &Supervision{Supervisor: "lead"}}}
	b.activeBySession = map[[2]string]string{key: "open"}

	if supervised, loaded := b.SupervisionStatus(key); supervised || loaded {
		t.Fatalf("unloaded book status = (%v,%v), want (false,false)", supervised, loaded)
	}
	b.loaded = true
	if supervised, loaded := b.SupervisionStatus(key); !supervised || !loaded {
		t.Fatalf("loaded open supervised status = (%v,%v)", supervised, loaded)
	}

	b.rows["open"].DoneAt = minutes(1)
	if supervised, loaded := b.SupervisionStatus(key); supervised || !loaded {
		t.Fatalf("closed status = (%v,%v), want (false,true)", supervised, loaded)
	}

	if supervised, loaded := b.SupervisionStatus([2]string{"box", "other"}); supervised || !loaded {
		t.Fatalf("unknown session status = (%v,%v), want (false,true)", supervised, loaded)
	}
}
