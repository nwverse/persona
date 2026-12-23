package traytell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func fullTrayTodoSample(at time.Time) assistantwire.TrayTodo {
	return assistantwire.TrayTodo{
		ID:                   "todo_1",
		Title:                "Ship fix",
		Kind:                 "task",
		ItemType:             "task",
		Audience:             "developer",
		Origin:               "main",
		PlanID:               "plan_1",
		PartOf:               "todo_parent",
		After:                []string{"todo_dep"},
		CreatedAt:            at,
		UpdatedAt:            at.Add(time.Minute),
		DoneAt:               at.Add(2 * time.Minute),
		DoneBy:               "user",
		CancelledAt:          at.Add(3 * time.Minute),
		ReopenedAt:           at.Add(4 * time.Minute),
		SeenAt:               at.Add(5 * time.Minute),
		RestoredAt:           at.Add(6 * time.Minute),
		SomedayUntil:         at.Add(7 * time.Minute),
		DueAt:                at.Add(8 * time.Minute),
		DueDate:              "2026-12-23",
		StartError:           "offline",
		Quiet:                true,
		PRURL:                "https://example.com/o/r/pull/1",
		PrerequisiteBlockers: []string{"todo_dep"},
		ActiveBlockers: []assistantwire.TodoActiveBlocker{{
			ID:        "blk_1",
			Kind:      assistantwire.TodoActiveBlockerKindManualWait,
			TargetRef: "ci",
			State:     assistantwire.TodoBlockerStateActive,
		}},
		Agents: []assistantwire.TrayAgent{{
			MachineID:   "m1",
			SessionID:   "s1",
			ReleasedAt:  at.Add(9 * time.Minute),
			DismissedAt: at.Add(10 * time.Minute),
			StartError:  "err",
		}},
		Supervision: &assistantwire.TraySupervision{
			Supervisor: "main",
			State:      "parked",
			Parked: &assistantwire.TrayParked{
				Evidence: &assistantwire.TrayParkEvidence{Kind: "card", InteractionID: "ix_1"},
			},
			Reviews:   []assistantwire.TrayReview{{At: at.Add(11 * time.Minute), Verdict: "pass"}},
			Progress:  &assistantwire.TrayProgress{At: at.Add(12 * time.Minute)},
			UpdatedAt: at.Add(13 * time.Minute),
		},
		Ask: &assistantwire.TrayAsk{
			Verdict:     "ask",
			AskedAt:     at.Add(14 * time.Minute),
			Outcome:     "decide",
			ForBriefing: true,
			Questions: []proto.Question{{
				Question:    "Pick one?",
				Header:      "Choice",
				MultiSelect: false,
				Options:     []proto.QuestionOption{{Label: "A", Description: "Option A"}},
			}},
		},
		DecisionReview: &assistantwire.TrayDecisionReview{
			DismissalID: "d_1",
			ReviewAt:    at.Add(15 * time.Minute),
		},
		DecisionLater: &assistantwire.TodoDecisionLater{
			RoundAt:    at.Add(16 * time.Minute),
			LaterUntil: at.Add(17 * time.Minute),
			Receipt:    "r_1",
		},
		Delivery: &assistantwire.TrayDelivery{
			State:   "held",
			Unblock: "user",
			At:      at.Add(18 * time.Minute),
		},
		ResultReport: &assistantwire.TrayResultReport{State: "pending"},
		Wait: &assistantwire.TodoWait{
			Kind:       assistantwire.TodoWaitKindPersonReply,
			WaitingOn:  "reviewer",
			Reason:     "waiting on review",
			Until:      at.Add(19 * time.Minute),
			Since:      at.Add(18 * time.Minute),
			Contact:    &assistantwire.TodoWaitContact{Channel: "chat", Sender: "bot", SentAt: at.Add(18 * time.Minute), Request: "please check"},
			PrBlockers: []assistantwire.TodoWaitPRBlocker{assistantwire.TodoWaitPRBlockerReviewRequired},
			Watch: &assistantwire.TodoWaitWatch{
				ParkAt:    at.Add(20 * time.Minute),
				Machine:   "box",
				Command:   "check",
				IntervalS: 60,
				TimeoutS:  30,
				Trigger:   assistantwire.TodoWaitWatchTriggerExitCode,
				Risk:      assistantwire.TodoWaitWatchRiskLow,
			},
		},
		PrimaryWait: &assistantwire.TodoPrimaryWait{
			TodoWait: assistantwire.TodoWait{
				Kind:   assistantwire.TodoWaitKindPrMerge,
				Reason: "review",
				Until:  at.Add(22 * time.Minute),
			},
			TargetKind: assistantwire.TodoWaitTargetKindPullRequest,
			RepoID:     "repo_1",
			PrNumber:   42,
			BlockerID:  "blk_1",
		},
		Check: &assistantwire.TrayCheck{Verdict: "done"},
		RepoGate: &assistantwire.RepoGate{
			State:        assistantwire.TodoRepoGateStateReady,
			TargetCount:  2,
			ReadyCount:   1,
			BlockingRepo: "repo_1",
			Reason:       "waiting",
		},
		PRStatus: &assistantwire.TrayPR{
			URL:       "https://example.com/o/r/pull/1",
			State:     "open",
			Draft:     true,
			CheckedAt: at.Add(23 * time.Minute),
		},
		OtherPRs: []assistantwire.TrayPR{{
			URL:       "https://example.com/o/r/pull/2",
			State:     "merged",
			Draft:     false,
			CheckedAt: at.Add(24 * time.Minute),
		}},
		Brief:        &assistantwire.TrayBrief{Goal: "Ship it"},
		Responsible:  &assistantwire.TrayResponsible{Kind: "agent", Name: "Worker"},
		ChildSummary: &assistantwire.TrayChildSummary{Working: 2},
		View: &assistantwire.TodoSummary{
			Phase:        assistantwire.TodoPhaseWorking,
			Section:      assistantwire.TodoListSectionWorking,
			Reason:       assistantwire.TodoReasonOwnerDecides,
			Line:         &assistantwire.TodoLine{Key: "working", Args: map[string]string{"k": "v"}},
			Since:        at.Add(24 * time.Minute),
			NextChangeAt: at.Add(25 * time.Minute),
			Rank:         3,
			Seen:         true,
			CanWait:      false,
			Asks: []assistantwire.OwnerAsk{{
				ID:   "ask_1",
				Kind: "decide",
				Home: "todo",
				Text: "Choose",
				Options: []assistantwire.OwnerAskOption{{
					Label: "Yes",
					ExecutionPermission: &assistantwire.TodoExecutionPermission{
						Mode:         "auto",
						Source:       "policy",
						AllowedModes: []string{"auto"},
					},
				}},
			}},
			Steps: &assistantwire.TodoStepCount{Done: 1, Total: 3},
		},
	}
}

func TestTrayTodosEqualCoversAllFieldsAndZeroAllocs(t *testing.T) {
	at := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	base := fullTrayTodoSample(at)
	copyA := []assistantwire.TrayTodo{base}
	copyB := []assistantwire.TrayTodo{fullTrayTodoSample(at)}
	if !trayTodosEqual(copyA, copyB) {
		t.Fatal("identical deep TrayTodo samples reported unequal")
	}

	// Verify PrerequisiteBlockers nil vs non-nil empty slice distinction is preserved.
	nilPrereq := fullTrayTodoSample(at)
	nilPrereq.PrerequisiteBlockers = nil
	emptyPrereq := fullTrayTodoSample(at)
	emptyPrereq.PrerequisiteBlockers = []string{}
	if trayTodosEqual([]assistantwire.TrayTodo{nilPrereq}, []assistantwire.TrayTodo{emptyPrereq}) {
		t.Fatal("nil vs empty PrerequisiteBlockers must not compare equal")
	}

	// Verify every top-level mutation triggers inequality.
	mutations := []struct {
		name   string
		mutate func(*assistantwire.TrayTodo)
	}{
		{"ID", func(x *assistantwire.TrayTodo) { x.ID = "other" }},
		{"Title", func(x *assistantwire.TrayTodo) { x.Title = "other" }},
		{"Kind", func(x *assistantwire.TrayTodo) { x.Kind = "concern" }},
		{"ItemType", func(x *assistantwire.TrayTodo) { x.ItemType = "personal" }},
		{"Audience", func(x *assistantwire.TrayTodo) { x.Audience = "human" }},
		{"Origin", func(x *assistantwire.TrayTodo) { x.Origin = "chat2" }},
		{"PlanID", func(x *assistantwire.TrayTodo) { x.PlanID = "plan_2" }},
		{"PartOf", func(x *assistantwire.TrayTodo) { x.PartOf = "p2" }},
		{"After", func(x *assistantwire.TrayTodo) { x.After = []string{"other"} }},
		{"UpdatedAt", func(x *assistantwire.TrayTodo) { x.UpdatedAt = x.UpdatedAt.Add(time.Second) }},
		{"DoneAt", func(x *assistantwire.TrayTodo) { x.DoneAt = time.Time{} }},
		{"Quiet", func(x *assistantwire.TrayTodo) { x.Quiet = false }},
		{"AgentSession", func(x *assistantwire.TrayTodo) { x.Agents[0].SessionID = "s2" }},
		{"SupervisionState", func(x *assistantwire.TrayTodo) { x.Supervision.State = "accepted" }},
		{"SupervisionParkIx", func(x *assistantwire.TrayTodo) { x.Supervision.Parked.Evidence.InteractionID = "ix_2" }},
		{"AskQuestionOption", func(x *assistantwire.TrayTodo) { x.Ask.Questions[0].Options[0].Label = "B" }},
		{"DecisionReview", func(x *assistantwire.TrayTodo) { x.DecisionReview.DismissalID = "d_2" }},
		{"DecisionLater", func(x *assistantwire.TrayTodo) { x.DecisionLater.Receipt = "r_2" }},
		{"DeliveryUnblock", func(x *assistantwire.TrayTodo) { x.Delivery.Unblock = "supervisor" }},
		{"ResultReport", func(x *assistantwire.TrayTodo) { x.ResultReport.State = "delivered" }},
		{"WaitWatch", func(x *assistantwire.TrayTodo) { x.Wait.Watch.Stopped = true }},
		{"PrimaryWait", func(x *assistantwire.TrayTodo) { x.PrimaryWait.PrNumber = 99 }},
		{"Check", func(x *assistantwire.TrayTodo) { x.Check.Verdict = "changes" }},
		{"RepoGateBlocking", func(x *assistantwire.TrayTodo) { x.RepoGate.BlockingRepo = "repo_2" }},
		{"PRStatus", func(x *assistantwire.TrayTodo) { x.PRStatus.Draft = false }},
		{"OtherPRs", func(x *assistantwire.TrayTodo) { x.OtherPRs[0].State = "closed" }},
		{"Brief", func(x *assistantwire.TrayTodo) { x.Brief.Goal = "Other" }},
		{"Responsible", func(x *assistantwire.TrayTodo) { x.Responsible.Name = "Other" }},
		{"ChildSummary", func(x *assistantwire.TrayTodo) { x.ChildSummary.Working = 3 }},
		{"ViewLineArgs", func(x *assistantwire.TrayTodo) { x.View.Line.Args["k"] = "v2" }},
		{"ViewOwnerAsk", func(x *assistantwire.TrayTodo) { x.View.Asks[0].Options[0].Label = "No" }},
		{"ViewExecPerm", func(x *assistantwire.TrayTodo) { x.View.Asks[0].Options[0].ExecutionPermission.Mode = "manual" }},
	}
	for _, tc := range mutations {
		mod := fullTrayTodoSample(at)
		tc.mutate(&mod)
		if trayTodosEqual(copyA, []assistantwire.TrayTodo{mod}) {
			t.Fatalf("mutation %s was not detected by trayTodosEqual", tc.name)
		}
	}

	// Verify structural equality has zero allocations.
	allocs := testing.AllocsPerRun(200, func() {
		if !trayTodosEqual(copyA, copyB) {
			t.Fatal("unexpected inequality")
		}
	})
	if allocs != 0 {
		t.Fatalf("trayTodosEqual allocated %.1f allocs/run, want 0", allocs)
	}
}

func TestSelectLiveIDsClosureAndColdDoneCount(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	oldDone := now.Add(-72 * time.Hour)
	recentDone := now.Add(-12 * time.Hour)
	type row struct {
		id     string
		closed bool
		doneAt *time.Time
		origin string
		agents bool
		partOf string
		after  []string
	}
	rows := []row{
		{id: "open", closed: false, origin: "main", partOf: "old_parent", after: []string{"old_prereq"}},
		{id: "old_parent", closed: true, doneAt: &oldDone, origin: "main"},
		{id: "old_prereq", closed: true, doneAt: &oldDone, origin: "main"},
		{id: "old_child_of_open", closed: true, doneAt: &oldDone, origin: "main", partOf: "open"},
		{id: "recent_closed", closed: true, doneAt: &recentDone, origin: "main"},
		{id: "manual_old_with_agent", closed: true, doneAt: &oldDone, origin: "", agents: true},
		{id: "failed_start_closed", closed: false, doneAt: &oldDone, origin: "main"},
		{id: "cold_1", closed: true, doneAt: &oldDone, origin: "main"},
		{id: "cold_2", closed: true, doneAt: &oldDone, origin: "chat_2"},
	}
	live, coldDone := SelectLiveIDs(len(rows), now, func(yield func(string, bool, *time.Time, string, bool, string, []string)) {
		for _, r := range rows {
			yield(r.id, r.closed, r.doneAt, r.origin, r.agents, r.partOf, r.after)
		}
	})
	if coldDone != 2 {
		t.Fatalf("coldDone = %d, want 2", coldDone)
	}
	for _, wantLive := range []string{"open", "old_parent", "old_prereq", "old_child_of_open", "recent_closed", "manual_old_with_agent", "failed_start_closed"} {
		if !live[wantLive] {
			t.Fatalf("expected %s in live set", wantLive)
		}
	}
	for _, wantCold := range []string{"cold_1", "cold_2"} {
		if live[wantCold] {
			t.Fatalf("expected %s excluded from live set", wantCold)
		}
	}
}

func TestFromProjectionPrunesInertColdRowsAndPreservesLiveClosure(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	oldDone := now.Add(-100 * time.Hour)
	recentDone := now.Add(-2 * time.Hour)
	blk1 := assistantwire.TodoActiveBlocker{ID: "b1", Kind: assistantwire.TodoActiveBlockerKindManualWait, TargetRef: "r1", State: assistantwire.TodoBlockerStateActive}
	facts := []projection.Facts{
		{ID: "open_1", Title: "Open", Origin: "main", CreatedAt: oldDone, UpdatedAt: now, ActiveBlockers: []assistantwire.TodoActiveBlocker{blk1}},
		{ID: "recent_1", Title: "Recent", Origin: "main", CreatedAt: oldDone, UpdatedAt: recentDone, DoneAt: &recentDone, ActiveBlockers: []assistantwire.TodoActiveBlocker{blk1}},
		{ID: "cold_1", Title: "Cold", Origin: "main", CreatedAt: oldDone, UpdatedAt: oldDone, DoneAt: &oldDone},
	}
	views := []assistantwire.TodoSummary{
		{Phase: assistantwire.TodoPhaseWorking},
		{Phase: assistantwire.TodoPhaseDone},
		{Phase: assistantwire.TodoPhaseDone},
	}
	got := FromProjection(facts, views, nil, nil, now, func(i int, dst *assistantwire.TrayTodo) {
		ApplyWireDetails(dst, "task", "developer", []string{}, nil, nil, &assistantwire.TodoChildSummary{Working: i})
	})
	if len(got) != 2 {
		t.Fatalf("len(got) = %d, want 2 (cold_1 pruned)", len(got))
	}
	if got[0].ID != "open_1" || !slices.Equal(got[0].ActiveBlockers, []assistantwire.TodoActiveBlocker{blk1}) || got[0].PrerequisiteBlockers == nil {
		t.Fatalf("open_1 converted unexpectedly: %+v", got[0])
	}
	if got[1].ID != "recent_1" || len(got[1].ActiveBlockers) != 0 {
		t.Fatalf("recent_1 should clear ActiveBlockers when TodoPhaseDone: %+v", got[1])
	}
}

func TestPlanMapCachesUnchangedRowsAndHandlesErrors(t *testing.T) {
	at := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	st := &planStore{rows: map[string]db.TaskPlanRow{
		"p1": {ID: "p1", Conversation: "c1", State: "started", Tasks: json.RawMessage(`[{"todo_id":"t1"}]`), CreatedAt: at, UpdatedAt: at},
		"p2": {ID: "p2", Conversation: "c2", State: "open", Tasks: json.RawMessage(`[{"todo_id":"t2","error":"offline"}]`), CreatedAt: at, UpdatedAt: at},
	}}
	var tl Teller
	ids := []string{"p1", "p2", "missing"}
	m1 := PlanMap(context.Background(), &tl, ids, st.load)
	if len(m1) != 2 || m1["p1"].State != "started" || len(m1["p1"].Tasks) != 1 || m1["p2"].Tasks[0].Error != "offline" {
		t.Fatalf("first PlanMap = %+v", m1)
	}
	// Second read with identical DB rows reuses cached plan entries.
	m2 := PlanMap(context.Background(), &tl, ids, st.load)
	if !reflect.DeepEqual(m1, m2) {
		t.Fatalf("second PlanMap mismatch: %+v vs %+v", m2, m1)
	}
	// Mutating a row invalidates only that entry.
	row := st.rows["p1"]
	row.State = "dismissed"
	st.rows["p1"] = row
	m3 := PlanMap(context.Background(), &tl, ids, st.load)
	if m3["p1"].State != "dismissed" || m3["p2"].State != "open" {
		t.Fatalf("updated PlanMap = %+v", m3)
	}
	// Store failure returns nil cleanly.
	st.fail = errors.New("db down")
	if mErr := PlanMap(context.Background(), &tl, ids, st.load); mErr != nil {
		t.Fatalf("failed PlanMap = %+v, want nil", mErr)
	}
}

func TestCachedRowsBoundsAndReleasesBuilder(t *testing.T) {
	var calls atomic.Int64
	owner := &struct{}{}
	read := CachedRows(owner, 42, func() []assistantwire.TrayTodo {
		calls.Add(1)
		return []assistantwire.TrayTodo{{ID: "t1", Title: "one"}}
	})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			got := read()
			if len(got) != 1 || got[0].ID != "t1" {
				t.Errorf("unexpected rows %+v", got)
			}
		})
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("builder called %d times, want 1", calls.Load())
	}
	// Oversized snapshot bypasses global owner cache so live heap stays bounded.
	oversizedOwner := new(int)
	big := make([]assistantwire.TrayTodo, maxCachedRows+1)
	bigRead := CachedRows(oversizedOwner, 1, func() []assistantwire.TrayTodo { return big })
	if got := bigRead(); len(got) != len(big) {
		t.Fatalf("oversized read len = %d, want %d", len(got), len(big))
	}
	rowsCache.Lock()
	_, cached := rowsCache.owners[oversizedOwner]
	rowsCache.Unlock()
	if cached {
		t.Fatal("oversized row snapshot should not be retained in rowsCache")
	}
}

func TestCountsTrackerConcurrentAcceptAndRecount(t *testing.T) {
	var tr CountsTracker
	if !tr.Kept().IsNone() {
		t.Fatal("zero CountsTracker should have no kept counts")
	}
	c1 := assistantwire.TodoCounts{NeedsYou: 2}
	if !tr.Accept(2, c1, func() []assistantwire.TrayTodo { return []assistantwire.TrayTodo{} }) {
		t.Fatal("Accept(gen=2) should advance")
	}
	// Older generation is rejected.
	if !tr.Stale(1) || tr.Accept(1, assistantwire.TodoCounts{NeedsYou: 99}, nil) {
		t.Fatal("Accept(gen=1) should be rejected as stale")
	}
	var gotNeedsYou int
	var hasKept bool
	tr.Kept().Match(func(c assistantwire.TodoCounts) {
		gotNeedsYou, hasKept = c.NeedsYou, true
	}, func() {})
	if !hasKept || gotNeedsYou != 2 {
		t.Fatalf("Kept = %d (%v), want NeedsYou=2", gotNeedsYou, hasKept)
	}
	// MarkFailing logs once until next Accept resets it.
	if !tr.MarkFailing() || tr.MarkFailing() {
		t.Fatal("MarkFailing should return true only on the first consecutive failure")
	}
	if !tr.Accept(3, assistantwire.TodoCounts{NeedsYou: 3}, nil) || !tr.MarkFailing() {
		t.Fatal("Accept should reset failing state")
	}

	// Concurrent snapshot/accept/recount stress under -race.
	var gen atomic.Uint64
	gen.Store(3)
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			for step := range 50 {
				g := gen.Add(1)
				tr.Accept(g, assistantwire.TodoCounts{NeedsYou: i + step}, func() []assistantwire.TrayTodo { return nil })
				_, _ = tr.Snapshot()
				_ = tr.Kept()
			}
		})
	}
	wg.Wait()
}

func TestRoundNewListNoJSONRoundTripAllocationRegression(t *testing.T) {
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	makeRows := func(round int) ([]assistantwire.TrayTodo, map[string]assistantwire.TrayPlan) {
		rows, plans := benchList(5000, round)
		// Pin row 0 as the sole active running task in its own conversation so title changes always emit an event.
		rows[0].Origin = "conv-probe"
		rows[0].PlanID = ""
		rows[0].Supervision = nil
		rows[0].Check = nil
		rows[0].CreatedAt = now
		rows[0].UpdatedAt = now
		return rows, plans
	}
	rows, plans := makeRows(0)
	sessions := []*proto.Session{{
		MachineID: "box",
		SessionID: "s000000",
		State:     "working",
		Status:    "working",
		UpdatedAt: now,
	}}
	in := assistantwire.TrayInput{Main: "chat_0", Now: now}
	var tl Teller
	gen := uint64(1)
	load := func([]string) map[string]assistantwire.TrayPlan { return plans }
	tl.Round(gen, func() []assistantwire.TrayTodo { return rows }, load, in, sessions, time.UTC)

	// Unchanged generation bump with 5000 rows should keep allocations low (no full JSON marshal/unmarshal).
	allocs := testing.AllocsPerRun(10, func() {
		gen++
		tl.Round(gen, func() []assistantwire.TrayTodo { return rows }, load, in, sessions, time.UTC)
	})
	if allocs > 5000 {
		t.Fatalf("unchanged 5000-row generation bump allocated %.0f allocs/run (expected << 5000 without JSON round-trip)", allocs)
	}
	// Verify wire events remain identical when a live row transitions Running -> Finished -> Running.
	rowsDone, _ := makeRows(0)
	rowsDone[0].DoneAt = now
	gen++
	ev1 := tl.Round(gen, func() []assistantwire.TrayTodo { return rowsDone }, load, in, sessions, time.UTC)
	var probeEv1 *assistantwire.ConversationTrayEvent
	for i := range ev1 {
		if ev1[i].Conversation == "conv-probe" {
			probeEv1 = &ev1[i]
		}
	}
	if probeEv1 == nil || probeEv1.Tray.Entries.Finished == nil || probeEv1.Tray.Entries.Finished.N != 1 {
		t.Fatalf("expected conv-probe tray event when row finished, got %+v", ev1)
	}
	gen++
	ev2 := tl.Round(gen, func() []assistantwire.TrayTodo { return rows }, load, in, sessions, time.UTC)
	var probeEv2 *assistantwire.ConversationTrayEvent
	for i := range ev2 {
		if ev2[i].Conversation == "conv-probe" {
			probeEv2 = &ev2[i]
		}
	}
	if probeEv2 == nil || probeEv2.Tray.Entries.Running == nil || probeEv2.Tray.Entries.Running.N != 1 {
		t.Fatalf("expected conv-probe tray event when row reopened, got %+v", ev2)
	}
	if fmt.Sprintf("%d", probeEv2.Tray.Rev) != fmt.Sprintf("%d", probeEv1.Tray.Rev+1) {
		t.Fatalf("rev did not increment across finish and reopen: %d -> %d", probeEv1.Tray.Rev, probeEv2.Tray.Rev)
	}
}
