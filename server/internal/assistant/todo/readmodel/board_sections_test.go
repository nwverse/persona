package readmodel

import (
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistant/todo/statestore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestTodosV2RepoGatePromotesBoundOpenPRToWaitingNotDraftOrRef(t *testing.T) {
	base := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	list := []ListedTodo{
		{
			Todo: todobook.Todo{ID: "open_pr_repo", Title: "Bound open PR", CreatedAt: base},
			RepoGate: &assistantwire.RepoGate{
				State: assistantwire.TodoRepoGateStateBlockedConflict, TargetCount: 1, BlockingRepo: "org/app",
				BlockingPr: "https://github.com/org/app/pull/12",
				Reason:     "merge_conflicts",
			},
		},
		{
			Todo: todobook.Todo{ID: "draft_pr_repo", Title: "Bound draft PR", CreatedAt: base},
			RepoGate: &assistantwire.RepoGate{
				State: assistantwire.TodoRepoGateStateAwaitingReview, TargetCount: 1, BlockingRepo: "org/app",
				BlockingPr: "https://github.com/org/app/pull/13",
				Reason:     "draft_pr",
			},
		},
		{
			Todo: todobook.Todo{ID: "ref_only_repo", Title: "Reference repo", CreatedAt: base},
			RepoGate: &assistantwire.RepoGate{
				State: assistantwire.TodoRepoGateStateReferenceOnly, ReferenceCount: 1, Reason: "reference_only",
			},
		},
		{
			Todo:     todobook.Todo{ID: "bound_placeholder", Title: "Future phase", CreatedAt: base},
			RepoGate: &assistantwire.RepoGate{State: assistantwire.TodoRepoGateStateMissingPr, TargetCount: 1, Reason: "missing_pr"},
		},
	}
	facts := make([]projection.Facts, len(list))
	for i, row := range list {
		facts[i] = Facts(row, nil, nil)
	}
	views, waits := projection.ViewsAndWaits(facts, base)

	if views[0].Section != assistantwire.TodoListSectionWaiting || views[0].Reason != assistantwire.TodoReasonPrOpen {
		t.Fatalf("open_pr_repo view = %+v, want waiting/pr_open", views[0])
	}
	if waits[0] == nil || waits[0].Kind != assistantwire.TodoWaitKindPrMerge ||
		!reflect.DeepEqual(waits[0].PrBlockers, []assistantwire.TodoWaitPRBlocker{assistantwire.TodoWaitPRBlockerConflicts}) {
		t.Fatalf("open_pr_repo wait = %+v, want pr_merge with conflicts", waits[0])
	}
	if views[1].Section != assistantwire.TodoListSectionTodo || waits[1] != nil {
		t.Fatalf("draft_pr_repo unexpectedly promoted: view=%+v wait=%+v", views[1], waits[1])
	}
	if views[2].Section != assistantwire.TodoListSectionTodo || waits[2] != nil {
		t.Fatalf("ref_only_repo unexpectedly promoted: view=%+v wait=%+v", views[2], waits[2])
	}
	if views[3].Section != assistantwire.TodoListSectionTodo || waits[3] != nil {
		t.Fatalf("bound placeholder unexpectedly promoted: view=%+v wait=%+v", views[3], waits[3])
	}

	// Fallback classifyBoardSection (View == nil) orders open-PR repo_gate items ahead of unstarted items.
	secOpen, subOpen := list[0].BoardSection()
	secDraft, subDraft := list[1].BoardSection()
	if secOpen != assistantwire.TodoBoardSectionKeyWaiting || subOpen != 0 {
		t.Fatalf("open_pr_repo.BoardSection() = (%q, %d), want (%q, 0)", secOpen, subOpen, assistantwire.TodoBoardSectionKeyWaiting)
	}
	if secDraft != assistantwire.TodoBoardSectionKeyTodo || subDraft != 0 {
		t.Fatalf("draft_pr_repo.BoardSection() = (%q, %d), want (%q, 0)", secDraft, subDraft, assistantwire.TodoBoardSectionKeyTodo)
	}
}

// An accepted delivery the owner has not opened is finished work (#20161): the board files it under Done, so the
// Needs you group holds exactly what its count says, and a decision that does wait on the owner stays there.
func TestTodosV2BoardFilesUnseenDeliveriesUnderDone(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	recent, old, askedAt := now.Add(-time.Hour), now.Add(-48*time.Hour), now.Add(-time.Minute)
	canWait := false
	display := func(id string, row db.TodoStateRow) *assistantwire.TodoDisplayState {
		t.Helper()
		d, err := statestore.ReadDisplay(row, id, now)
		if err != nil {
			t.Fatal(err)
		}
		return &d
	}
	accepted := &projection.Supervision{Supervisor: "conv_main", State: todobook.ReviewAccepted}
	facts := []projection.Facts{
		{ID: "todo_recent", CreatedAt: recent, UpdatedAt: recent, DoneAt: &recent, DoneBy: db.DoneByReview,
			Supervision: accepted, Canonical: display("todo_recent", db.TodoStateRow{Legacy: db.TodoStateLegacy{DoneAt: &recent, DoneBy: db.DoneByReview}})},
		{ID: "todo_old", CreatedAt: old, UpdatedAt: old, DoneAt: &old, DoneBy: db.DoneByReview,
			Supervision: accepted, Canonical: display("todo_old", db.TodoStateRow{Legacy: db.TodoStateLegacy{DoneAt: &old, DoneBy: db.DoneByReview}})},
		{ID: "todo_decision", CreatedAt: old, UpdatedAt: askedAt,
			Supervision: &projection.Supervision{State: todobook.ReviewNeedsUser},
			Ask:         &projection.Ask{AskedAt: askedAt, Outcome: acceptance.OutcomeDecide, Question: "Which date works?", Verdict: "Confirm the workshop date"},
			Canonical: display("todo_decision", db.TodoStateRow{State: db.TodoStateRecord{Lifecycle: "open", ExecutionState: "waiting_owner",
				AskID: projection.DecisionAskID(askedAt), CanWait: &canWait}})},
	}
	for _, f := range facts[:2] {
		if f.Canonical.Lifecycle != "delivered" {
			t.Fatalf("%s: lifecycle = %q, want delivered (accepted, never seen)", f.ID, f.Canonical.Lifecycle)
		}
	}
	items := make([]ListedTodo, len(facts))
	views := make([]assistantwire.TodoSummary, len(facts))
	projection.VisitRows(facts, now, func(i int, v assistantwire.TodoSummary, _ *assistantwire.TodoWait, section string, _ assistantwire.TodoBlockerID) {
		views[i] = v
		items[i] = ListedTodo{Todo: todobook.Todo{ID: facts[i].ID, CreatedAt: facts[i].CreatedAt}, View: &views[i], StateSection: section}
	})
	if views[0].Section != assistantwire.TodoListSectionJustFinished || views[1].Section != assistantwire.TodoListSectionDone {
		t.Fatalf("deliveries = %+v / %+v, want just_finished in the first day, then done", views[0], views[1])
	}
	board := boardOf(items, nil, true, projection.Counts(facts, views))
	needsYou, done := requireBoardStatusGroup(t, board, assistantwire.TodoBoardSectionKeyNeedsYou), requireBoardStatusGroup(t, board, assistantwire.TodoBoardSectionKeyDone)
	if needsYou.TotalCount != 1 || len(needsYou.Entries) != 1 || needsYou.Entries[0].TodoID != "todo_decision" || board.Counts.NeedsYou != 1 {
		t.Fatalf("needs_you group = %+v with count %d, want only todo_decision in both", needsYou, board.Counts.NeedsYou)
	}
	if done.TotalCount != 2 || board.Counts.Done != 2 {
		t.Fatalf("done group = %+v with count %d, want both deliveries", done, board.Counts.Done)
	}
}

func TestTodoProjectionGateAndBlockersGolden(t *testing.T) {
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	const url = "https://github.com/example/app/pull/42"
	gate := &assistantwire.RepoGate{State: assistantwire.TodoRepoGateStateBlockedCi, TargetCount: 1, BlockingRepo: "example/app", BlockingPr: url}
	blocker := assistantwire.TodoActiveBlocker{TargetRef: "todo_base", TargetTitle: "Prerequisite", TargetStatus: assistantwire.TodoBlockerTargetStatusOpen}
	rows := []ListedTodo{
		{Todo: todobook.Todo{ID: "todo_b", CreatedAt: now}, RepoGate: gate, ActiveBlockers: []assistantwire.TodoActiveBlocker{blocker}},
		{Todo: todobook.Todo{ID: "todo_a", CreatedAt: now}, ActiveBlockers: []assistantwire.TodoActiveBlocker{blocker}},
		{Todo: todobook.Todo{ID: "todo_closed", CreatedAt: now, DoneAt: &now}, ActiveBlockers: []assistantwire.TodoActiveBlocker{blocker}},
	}
	facts := make([]projection.Facts, len(rows))
	for index, row := range rows {
		facts[index] = Facts(row, nil, time.UTC)
		Prefs{}.Apply(&facts[index])
	}
	views, waits := projection.ViewsAndWaits(facts, now)
	wantGate := &assistantwire.TodoWait{Kind: assistantwire.TodoWaitKindPrMerge, WaitingOn: "PR #42", URL: url,
		PrBlockers: []assistantwire.TodoWaitPRBlocker{assistantwire.TodoWaitPRBlockerChecksFailing}}
	if views[0].Reason != assistantwire.TodoReasonPrOpen || !reflect.DeepEqual(waits[0], wantGate) {
		t.Fatalf("gate did not lead the idle row: %+v, %+v", views[0], waits[0])
	}
	wantShared := []assistantwire.TodoSharedBlocker{{Key: "todo:todo_base", Kind: assistantwire.TodoSharedBlockerKindTodo,
		Label: "Prerequisite", TargetTodoID: "todo_base", TargetStatus: assistantwire.TodoBlockerTargetStatusOpen,
		TodoIds: []wireids.TodoID{"todo_a", "todo_b"}, Count: 2}}
	if got := projection.SharedBlockers(facts, views); !reflect.DeepEqual(got, wantShared) {
		t.Fatalf("shared blockers = %+v, want %+v", got, wantShared)
	}
}

func TestTodosV2ChildSummaryExcludesSomedayAndDeferredAttention(t *testing.T) {
	items := []ListedTodo{
		{Todo: todobook.Todo{ID: "parent"}},
		{Todo: todobook.Todo{ID: "immediate", PartOf: "parent"}},
		{Todo: todobook.Todo{ID: "quiet", PartOf: "parent", Quiet: true}},
		{Todo: todobook.Todo{ID: "deferred", PartOf: "parent"}},
		{Todo: todobook.Todo{ID: "someday", PartOf: "parent"}},
		{Todo: todobook.Todo{ID: "closed", PartOf: "parent"}},
	}
	views := []assistantwire.TodoSummary{
		{Phase: assistantwire.TodoPhaseNeedsYou, Section: assistantwire.TodoListSectionNeedsYou},
		{Phase: assistantwire.TodoPhaseNeedsYou, Section: assistantwire.TodoListSectionNeedsYou},
		{Phase: assistantwire.TodoPhaseNeedsYou, Section: assistantwire.TodoListSectionNeedsYou},
		{Phase: assistantwire.TodoPhaseNeedsYou, Section: assistantwire.TodoListSectionCanWait, CanWait: true},
		{Phase: assistantwire.TodoPhaseSomeday, Section: assistantwire.TodoListSectionSomeday},
		{Phase: assistantwire.TodoPhaseDone, Section: assistantwire.TodoListSectionJustFinished},
	}
	sumChildren(items, views)
	want := assistantwire.TodoChildSummary{Total: 5, Open: 3, NeedsYou: 1, Done: 1}
	if got := items[0].ChildSummary; got == nil || *got != want {
		t.Fatalf("child_summary = %+v, want %+v", got, want)
	}
}

func requireBoardStatusGroup(t *testing.T, board *assistantwire.TodoBoardProjection, key assistantwire.TodoBoardSectionKey) assistantwire.TodoBoardStatusGroup {
	t.Helper()
	for _, group := range board.StatusGroups {
		if group.Key == key {
			return group
		}
	}
	t.Fatalf("board is missing %s", key)
	return assistantwire.TodoBoardStatusGroup{}
}
