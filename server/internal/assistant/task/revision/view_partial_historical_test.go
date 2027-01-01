package revision

import (
	"testing"
	"time"

	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// TestPartialCommitWithHistoricalAndEdgeCases verifies:
//  1. SeedStartupViews seeds v.told and v.next clocks on cold restart (and after DB writes when no
//     whole-list read has happened yet) so ViewWake / CommitPartial detects deadline expiry and fires
//     a push, while keeping TaskFingerprints stale until a whole-list commit arrives.
//  2. A partial commit containing historical rows already folded into v.listed[""] never duplicates
//     them alongside v.listed[""] or flips the task revision.
//  3. A whole commit with next == nil followed by a partial commit with a non-empty next clock
//     never panics on nil map assignment and records the new clock.
//  4. An active-to-cold eviction between whole-list reads (reported via skippedHistorical) does not
//     drop the row from v.listed or mutate the task revision while still clearing its stale clock.
//  5. After a DB write (Book.Changed + Pushed) invalidates v.listedWrites, a newly created or
//     reopened active task (absent from stale v.listed despite hasColdDigest) still records v.told
//     and v.next clocks and triggers changed=true on subsequent phase transitions.
func TestPartialCommitWithHistoricalAndEdgeCases(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	v, h := newTestView(now)
	h.running = true
	book := &Book{}

	facts := []projection.Facts{
		{ID: "open_parent"},
		{ID: "hist_child_1"},
		{ID: "hist_child_2"},
	}
	views := []assistantwire.TodoSummary{
		{Phase: assistantwire.TodoPhaseWorking, Section: assistantwire.TodoListSectionWorking},
		{Phase: assistantwire.TodoPhaseDone, Section: assistantwire.TodoListSectionDone},
		{Phase: assistantwire.TodoPhaseDone, Section: assistantwire.TodoListSectionDone},
	}
	summaries := []assistantwire.TaskSummary{
		{ID: "open_parent", Title: "Open parent", Phase: assistantwire.CoreTaskPhaseWorking},
		{ID: "hist_child_1", Title: "Historical child 1", Phase: assistantwire.CoreTaskPhaseDone},
		{ID: "hist_child_2", Title: "Historical child 2", Phase: assistantwire.CoreTaskPhaseDone},
	}
	isHist := func(i int) bool { return i > 0 }

	classify := func(f []projection.Facts, vw []assistantwire.TodoSummary, sum []assistantwire.TaskSummary, whole bool, hist func(int) bool) (map[string]ListedClass, map[string]time.Time) {
		caches := make([][32]byte, len(f))
		return taskview.ClassifyViews(f, vw, whole, func(i int) (assistantwire.TaskSummary, bool, time.Time, *[32]byte) {
			return sum[i], true, time.Time{}, &caches[i]
		}, hist, NewListedClass)
	}

	// 1. Cold restart with zero connected clients: write advances gen=1, countTodosLight calls
	//    SeedStartupViews -> clock advances past Someday expiry -> ViewWake / CommitPartial MUST
	//    return changed=true so todosPushSoon() refreshes badge counts.
	book.Changed()
	v.Pushed(h)
	wakeDeadline := now.Add(15 * time.Minute)
	somedayView := assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseSomeday, Section: assistantwire.TodoListSectionSomeday, NextChangeAt: wakeDeadline}
	v.SeedStartupViews(h, book, v.Gen(), book.Writes(), 1, func(int) (string, assistantwire.TodoSummary, time.Time, *assistantwire.TaskSummary, bool, time.Time) {
		return "open_parent", somedayView, time.Time{}, &summaries[0], true, time.Time{}
	})
	// Stale gen/writes SeedStartupViews must be ignored.
	v.SeedStartupViews(h, book, v.Gen(), book.Writes()-1, 1, func(int) (string, assistantwire.TodoSummary, time.Time, *assistantwire.TaskSummary, bool, time.Time) {
		return "open_parent", assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseDone, NextChangeAt: now.Add(time.Second)}, time.Time{}, &summaries[0], true, time.Time{}
	})
	if _, _, stale := v.TaskFingerprints(book, 0); !stale {
		t.Fatal("SeedStartupViews must not mark TaskFingerprints non-stale before a whole-list commit")
	}
	v.mu.Lock()
	gotWake := v.wakeAt
	v.mu.Unlock()
	if !gotWake.Equal(wakeDeadline) {
		t.Fatalf("SeedStartupViews wakeAt = %v, want %v", gotWake, wakeDeadline)
	}
	// Simulate ViewWake after deadline expiry: open_parent transitions Someday -> NeedsYou.
	expiredViews := []assistantwire.TodoSummary{{Phase: assistantwire.TodoPhaseNeedsYou, Section: assistantwire.TodoListSectionNeedsYou}}
	expiredSums := []assistantwire.TaskSummary{{ID: "open_parent", Title: "Open parent", Phase: assistantwire.CoreTaskPhaseNeedsYou}}
	listedExp, nextExp := classify(facts[:1], expiredViews, expiredSums, false, func(int) bool { return false })
	if changed := v.CommitPartial(h, book, v.Gen(), book.Writes(), listedExp, nextExp, map[string]bool{"open_parent": true}, nil, false, false, true); !changed {
		t.Fatal("cold-restart deadline expiry after SeedStartupViews returned changed=false; push would be dropped")
	}

	// Simulate push gen=2, then full readTaskList commit with next == nil.
	v.Pushed(h)
	listedWhole, _ := classify(facts, views, summaries, true, isHist)
	if changed := v.CommitSeenAt(h, book, v.Gen(), book.Writes(), v.Moves(), listedWhole, nil, nil, false, false, true); changed {
		t.Fatal("first whole commit after push unexpectedly changed=true")
	}
	fpsWhole, _, staleWhole := v.TaskFingerprints(book, 0)
	if staleWhole {
		t.Fatal("whole commit unexpectedly stale")
	}
	revWhole := taskview.RevisionSorted(book.Instance(), book.Writes(), nil, staleWhole, nil, fpsWhole)

	// 2. Partial commit containing open_parent + hist_child_1 with a new next_change_at clock
	//    (must NOT panic even though whole commit passed next == nil, and must NOT flip revWhole).
	subFacts := facts[:2]
	subViews := []assistantwire.TodoSummary{
		{Phase: assistantwire.TodoPhaseWorking, Section: assistantwire.TodoListSectionWorking, NextChangeAt: now.Add(30 * time.Minute)},
		views[1],
	}
	subSums := summaries[:2]
	subIDs := map[string]bool{"open_parent": true, "hist_child_1": true}
	subHist := func(i int) bool { return i == 1 }
	listedPartial, nextPartial := classify(subFacts, subViews, subSums, false, subHist)
	skipped := taskview.SkippedHistorical(subFacts, subHist)
	if changed := v.CommitPartial(h, book, v.Gen(), book.Writes(), listedPartial, nextPartial, subIDs, skipped, false, false, true); changed {
		t.Fatal("unchanged partial commit unexpectedly reported changed=true")
	}
	fpsPartial, _, stalePartial := v.TaskFingerprints(book, 0)
	revPartial := taskview.RevisionSorted(book.Instance(), book.Writes(), nil, stalePartial, nil, fpsPartial)
	if revPartial != revWhole {
		t.Fatalf("partial commit flipped task revision from %s (len=%d) to %s (len=%d)", revWhole, len(fpsWhole), revPartial, len(fpsPartial))
	}
	v.mu.Lock()
	gotNext := v.next["open_parent"]
	v.mu.Unlock()
	if !gotNext.Equal(now.Add(30 * time.Minute)) {
		t.Fatalf("partial commit after whole(next=nil) lost clock: got %v", gotNext)
	}

	// 3. Active-to-cold eviction between whole reads: open_parent becomes historical during a partial recheck.
	//    CommitPartial must NOT drop open_parent from v.listed (preserving revWhole) while clearing v.next["open_parent"].
	evictedHist := func(i int) bool { return true }
	listedEvicted, nextEvicted := classify(subFacts[:1], views[:1], summaries[:1], false, evictedHist)
	skippedEvicted := taskview.SkippedHistorical(subFacts[:1], evictedHist)
	v.CommitPartial(h, book, v.Gen(), book.Writes(), listedEvicted, nextEvicted, map[string]bool{"open_parent": true}, skippedEvicted, false, false, true)
	fpsAfterEvict, _, _ := v.TaskFingerprints(book, 0)
	revAfterEvict := taskview.RevisionSorted(book.Instance(), book.Writes(), nil, false, nil, fpsAfterEvict)
	if revAfterEvict != revWhole {
		t.Fatalf("active-to-cold eviction in partial commit dropped row and flipped revision %s -> %s", revWhole, revAfterEvict)
	}
	v.mu.Lock()
	_, clockStillSet := v.next["open_parent"]
	v.mu.Unlock()
	if clockStillSet {
		t.Fatal("evicted historical row retained stale clock in v.next")
	}

	// 4. SeedStartupViews after whole-list snapshot at current writes must be a no-op.
	v.SeedStartupViews(h, book, v.Gen(), book.Writes(), 1, func(int) (string, assistantwire.TodoSummary, time.Time, *assistantwire.TaskSummary, bool, time.Time) {
		return "open_parent", assistantwire.TodoSummary{NextChangeAt: now.Add(time.Minute)}, time.Time{}, &summaries[0], true, time.Time{}
	})
	v.mu.Lock()
	_, seededAfterWhole := v.next["open_parent"]
	v.mu.Unlock()
	if seededAfterWhole {
		t.Fatal("SeedStartupViews mutated v.next after a whole-list snapshot already existed at current writes")
	}

	// 5. DB write creates a new active task (or reopens hist_child_1) while v.listed still holds
	//    the prior writes snapshot with v.listed[""]. TaskFingerprints must report stale=true, and
	//    CommitPartial for the new/reopened task must record v.told + v.next and detect phase flips.
	book.Changed()
	v.Pushed(h)
	if _, _, staleAfterWrite := v.TaskFingerprints(book, 0); !staleAfterWrite {
		t.Fatal("TaskFingerprints must report stale=true after Book.Changed until next whole-list commit")
	}
	newFacts := []projection.Facts{{ID: "new_task"}}
	newWorkingViews := []assistantwire.TodoSummary{{Phase: assistantwire.TodoPhaseWorking, Section: assistantwire.TodoListSectionWorking, NextChangeAt: now.Add(20 * time.Minute)}}
	newWorkingSums := []assistantwire.TaskSummary{{ID: "new_task", Title: "Brand new task", Phase: assistantwire.CoreTaskPhaseWorking}}
	lNew1, nNew1 := classify(newFacts, newWorkingViews, newWorkingSums, false, func(int) bool { return false })
	v.CommitPartial(h, book, v.Gen(), book.Writes(), lNew1, nNew1, map[string]bool{"new_task": true}, nil, false, false, true)
	v.mu.Lock()
	newClock := v.next["new_task"]
	v.mu.Unlock()
	if !newClock.Equal(now.Add(20 * time.Minute)) {
		t.Fatalf("new task after DB write did not arm v.next: got %v", newClock)
	}
	newAskingViews := []assistantwire.TodoSummary{{Phase: assistantwire.TodoPhaseNeedsYou, Section: assistantwire.TodoListSectionNeedsYou}}
	newAskingSums := []assistantwire.TaskSummary{{ID: "new_task", Title: "Brand new task", Phase: assistantwire.CoreTaskPhaseNeedsYou}}
	lNew2, nNew2 := classify(newFacts, newAskingViews, newAskingSums, false, func(int) bool { return false })
	if changed := v.CommitPartial(h, book, v.Gen(), book.Writes(), lNew2, nNew2, map[string]bool{"new_task": true}, nil, false, false, true); !changed {
		t.Fatal("new task phase flip (Working -> NeedsYou) after DB write with cold digest returned changed=false; push dropped")
	}
}
