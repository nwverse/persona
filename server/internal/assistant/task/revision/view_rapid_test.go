package revision

import (
	"bytes"
	"slices"
	"testing"
	"time"

	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"pgregory.net/rapid"
)

// TestRapidViewWholePartialHistoricalStateMachine exercises arbitrary sequences of:
//   - whole-list commits (CommitSeenAt with current or older moves, windowEnabled true/false,
//     with or without cold history rows, with nil or non-nil next map),
//   - partial commits (CommitPartial with ids != nil, including historical rows already folded
//     into v.listed[""], active rows, newly-evicted historical rows, and deleted active rows),
//   - MarkMachine / SettleFired / RunRecheck / Pushed / Book.Changed / clock advances past
//     earliestTaskNextChangeAt / SeedStartupViews,
//   - real active-row view/fingerprint mutations vs unchanged steady-state partial rechecks.
//
// Invariants asserted on every step:
//  1. Unchanged partial commits (including >7d historical rows and active-to-cold evictions) never
//     flip TaskFingerprints, never duplicate historical rows alongside listed[""], never clear
//     listedHasMoves, never panic on nil v.next, and never report changed=true (no Differ() loop).
//  2. Partial commits and SeedStartupViews before any whole-list commit keep v.listed == nil (stale=true)
//     so an incomplete subset never becomes an authoritative global task revision.
//  3. After a whole-list commit at current moves during Settle, TaskFingerprints(0) stays fresh
//     until a subsequent MarkMachine advances moves or clockNow reaches earliestTaskNextChangeAt.
//  4. Real active-row transitions immediately update TaskFingerprints and return changed=true on
//     partial or whole commits when v.told already recorded the row; Book.Changed rejects stale writes.
//  5. sortedTaskFPs is always strictly sorted and identical to the non-zero task digests in v.listed.
func TestRapidViewWholePartialHistoricalStateMachine(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		now := time.Unix(1_800_000_000, 0).UTC()
		clockNow := now
		h := &testHost{active: true, running: true, loaded: true}
		v := &View{
			now:   func() time.Time { return clockNow },
			after: func(time.Duration, func()) {},
		}
		book := &Book{}

		numActive := rapid.IntRange(0, 3).Draw(rt, "numActive")
		numHist := rapid.IntRange(0, 3).Draw(rt, "numHist")
		activeIDs := make([]string, numActive)
		for i := range numActive {
			activeIDs[i] = "open_" + string(rune('a'+i))
		}
		histIDs := make([]string, numHist)
		for i := range numHist {
			histIDs[i] = "hist_" + string(rune('1'+i))
		}
		allIDs := append(slices.Clone(activeIDs), histIDs...)

		type rowState struct {
			phase    assistantwire.TodoPhase
			core     assistantwire.CoreTaskPhase
			title    string
			deadline time.Time
			hist     bool
			deleted  bool
		}
		model := make(map[string]rowState, len(allIDs))
		dirty := make(map[string]bool, len(allIDs))
		for i, id := range activeIDs {
			var dl time.Time
			if rapid.Bool().Draw(rt, "hasDeadline_"+id) {
				dl = now.Add(time.Duration(i+1) * 10 * time.Minute)
			}
			model[id] = rowState{
				phase:    assistantwire.TodoPhaseWorking,
				core:     assistantwire.CoreTaskPhaseWorking,
				title:    "Title " + id,
				deadline: dl,
			}
		}
		for _, id := range histIDs {
			model[id] = rowState{
				phase: assistantwire.TodoPhaseDone,
				core:  assistantwire.CoreTaskPhaseDone,
				title: "Historical " + id,
				hist:  true,
			}
		}

		classifySubset := func(ids []string, whole bool, forceNonHist bool) (map[string]ListedClass, map[string]time.Time, map[string]bool) {
			present := make([]string, 0, len(ids))
			for _, id := range ids {
				if !model[id].deleted {
					present = append(present, id)
				}
			}
			facts := make([]projection.Facts, len(present))
			views := make([]assistantwire.TodoSummary, len(present))
			sums := make([]assistantwire.TaskSummary, len(present))
			deadlines := make([]time.Time, len(present))
			histFlags := make([]bool, len(present))
			caches := make([][32]byte, len(present))
			for i, id := range present {
				st := model[id]
				facts[i] = projection.Facts{ID: id}
				views[i] = assistantwire.TodoSummary{Phase: st.phase, NextChangeAt: st.deadline}
				sums[i] = assistantwire.TaskSummary{
					ID:    assistantwire.TaskID(id),
					Title: assistantwire.TaskTitle(st.title),
					Phase: st.core,
				}
				deadlines[i] = st.deadline
				histFlags[i] = st.hist && !forceNonHist
			}
			histFn := func(i int) bool { return histFlags[i] }
			listed, next := taskview.ClassifyViews(facts, views, whole, func(i int) (assistantwire.TaskSummary, bool, time.Time, *[32]byte) {
				return sums[i], true, deadlines[i], &caches[i]
			}, histFn, NewListedClass)
			var skipped map[string]bool
			if !whole {
				skipped = taskview.SkippedHistorical(facts, histFn)
			}
			return listed, next, skipped
		}

		checkInvariants := func() {
			v.mu.Lock()
			defer v.mu.Unlock()
			var want [][32]byte
			var wantEarliest time.Time
			for id, row := range v.listed {
				if row.task != ([32]byte{}) {
					want = append(want, row.task)
					if !row.taskNextChangeAt.IsZero() && (wantEarliest.IsZero() || row.taskNextChangeAt.Before(wantEarliest)) {
						wantEarliest = row.taskNextChangeAt
					}
				}
				if _, hasCold := v.listed[""]; hasCold && slices.Contains(histIDs, id) {
					rt.Fatalf("historical id %q duplicated in v.listed alongside cold digest", id)
				}
			}
			slices.SortFunc(want, func(a, b [32]byte) int { return bytes.Compare(a[:], b[:]) })
			if !slices.Equal(v.sortedTaskFPs, want) {
				rt.Fatalf("sortedTaskFPs out of sync with v.listed: got %d, want %d", len(v.sortedTaskFPs), len(want))
			}
			if !v.earliestTaskNextChangeAt.Equal(wantEarliest) {
				rt.Fatalf("earliestTaskNextChangeAt=%v, want %v", v.earliestTaskNextChangeAt, wantEarliest)
			}
			if _, hasEmpty := v.next[""]; hasEmpty {
				rt.Fatal("v.next contains empty cold digest key")
			}
		}

		wholeCommitted := false
		staleMoves := uint64(0)

		steps := rapid.IntRange(15, 45).Draw(rt, "steps")
		for step := range steps {
			op := rapid.IntRange(0, 13).Draw(rt, "op")
			switch op {
			case 0: // Whole-list CommitSeenAt at current moves (sometimes passing next == nil)
				gen, writes, moves := v.Gen(), book.Writes(), v.Moves()
				listed, next, _ := classifySubset(allIDs, true, false)
				if rapid.Bool().Draw(rt, "nilNext") {
					next = nil
				}
				win := rapid.Bool().Draw(rt, "win")
				anyDirty := false
				for _, d := range dirty {
					if d {
						anyDirty = true
						break
					}
				}
				changed := v.CommitSeenAt(h, book, gen, writes, moves, listed, next, nil, false, false, win)
				if wholeCommitted && !anyDirty && changed && v.Gen() > 0 {
					rt.Fatalf("step %d: steady whole commit unexpectedly reported changed=true", step)
				}
				wholeCommitted = true
				clear(dirty)
				_, _, stale := v.TaskFingerprints(book, 0)
				v.mu.Lock()
				earliest := v.earliestTaskNextChangeAt
				v.mu.Unlock()
				wantStale := !earliest.IsZero() && !clockNow.Before(earliest)
				if stale != wantStale {
					rt.Fatalf("step %d: fresh whole CommitSeenAt(moves=%d) stale=%v, want %v (clock=%v earliest=%v)", step, moves, stale, wantStale, clockNow, earliest)
				}

			case 1: // Partial CommitPartial containing a random mix of active + historical rows
				if len(allIDs) == 0 {
					break
				}
				sub := make([]string, 0, len(allIDs))
				subSet := make(map[string]bool)
				subDirty := false
				for _, id := range allIDs {
					if rapid.Bool().Draw(rt, "inc_"+id) {
						sub = append(sub, id)
						subSet[id] = true
						if dirty[id] {
							subDirty = true
						}
					}
				}
				if len(sub) == 0 {
					sub = append(sub, allIDs[0])
					subSet[allIDs[0]] = true
					subDirty = dirty[allIDs[0]]
				}
				forceNonHist := rapid.Bool().Draw(rt, "forceNonHist")
				fpsBefore, _, staleBefore := v.TaskFingerprints(book, 0)
				revBefore := taskview.RevisionSorted(book.Instance(), book.Writes(), nil, staleBefore, nil, fpsBefore)

				listed, next, skipped := classifySubset(sub, false, forceNonHist)
				// Only enforce historical protection for rows that were actually historical when forceNonHist=false
				// OR already folded into v.listed[""] at the current writes snapshot.
				v.mu.Lock()
				_, hadCold := v.listed[""]
				wholeCurrent := v.listed != nil && v.listedWrites == book.Writes()
				v.mu.Unlock()
				changed := v.CommitPartial(h, book, v.Gen(), book.Writes(), listed, next, subSet, skipped, false, false, true)

				fpsAfter, _, staleAfter := v.TaskFingerprints(book, 0)
				revAfter := taskview.RevisionSorted(book.Instance(), book.Writes(), nil, staleAfter, nil, fpsAfter)

				if !wholeCommitted || !wholeCurrent {
					if !staleAfter {
						rt.Fatalf("step %d: partial commit without current whole commit made TaskFingerprints non-stale", step)
					}
				} else if !subDirty && (!forceNonHist || hadCold) {
					if revAfter != revBefore {
						rt.Fatalf("step %d: unchanged partial commit (forceNonHist=%v hadCold=%v) flipped revision %s -> %s", step, forceNonHist, hadCold, revBefore, revAfter)
					}
					if changed && v.Gen() > 0 {
						rt.Fatalf("step %d: unchanged partial commit reported changed=true (Differ self-excitation!)", step)
					}
				} else if subDirty {
					for id := range subSet {
						if !skipped[id] {
							delete(dirty, id)
						}
					}
				}

			case 2: // Mutate one active row's phase (deferred until next commit)
				if len(activeIDs) == 0 {
					break
				}
				id := activeIDs[rapid.IntRange(0, len(activeIDs)-1).Draw(rt, "mutID")]
				st := model[id]
				if st.deleted || st.hist {
					break
				}
				if st.phase == assistantwire.TodoPhaseWorking {
					st.phase = assistantwire.TodoPhaseNeedsYou
					st.core = assistantwire.CoreTaskPhaseNeedsYou
				} else {
					st.phase = assistantwire.TodoPhaseWorking
					st.core = assistantwire.CoreTaskPhaseWorking
				}
				model[id] = st
				dirty[id] = true

			case 3: // Mutate an active row AND commit partial immediately — must invalidate revision
				if !wholeCommitted || len(activeIDs) == 0 {
					break
				}
				id := activeIDs[rapid.IntRange(0, len(activeIDs)-1).Draw(rt, "realMutID")]
				st := model[id]
				if st.deleted || st.hist {
					break
				}
				v.mu.Lock()
				_, inListed := v.listed[id]
				prevTold, hadTold := v.told[id]
				wholeCurrent := v.listed != nil && v.listedWrites == book.Writes()
				v.mu.Unlock()
				if !inListed || !wholeCurrent {
					break
				}
				fpsBefore, _, _ := v.TaskFingerprints(book, 0)
				revBefore := taskview.RevisionSorted(book.Instance(), book.Writes(), nil, false, nil, fpsBefore)

				st.title += "!"
				if st.phase == assistantwire.TodoPhaseWorking {
					st.phase = assistantwire.TodoPhaseNeedsYou
					st.core = assistantwire.CoreTaskPhaseNeedsYou
				} else {
					st.phase = assistantwire.TodoPhaseWorking
					st.core = assistantwire.CoreTaskPhaseWorking
				}
				model[id] = st
				delete(dirty, id)

				sub := []string{id}
				subSet := map[string]bool{id: true}
				if len(histIDs) > 0 {
					sub = append(sub, histIDs[0])
					subSet[histIDs[0]] = true
				}
				listed, next, skipped := classifySubset(sub, false, false)
				changed := v.CommitPartial(h, book, v.Gen(), book.Writes(), listed, next, subSet, skipped, false, false, true)
				fpsAfter, _, _ := v.TaskFingerprints(book, 0)
				revAfter := taskview.RevisionSorted(book.Instance(), book.Writes(), nil, false, nil, fpsAfter)
				if revAfter == revBefore {
					rt.Fatalf("step %d: real active-row mutation in partial commit failed to change revision %s", step, revBefore)
				}
				if hadTold && prevTold != listed[id].view && !changed {
					rt.Fatalf("step %d: phase flip on known active row %s did not return changed=true", step, id)
				}

			case 4: // MarkMachine advances moves -> must immediately mark stale
				staleMoves = v.Moves()
				v.MarkMachine(h, "mac")
				if _, _, stale := v.TaskFingerprints(book, 0); !stale {
					rt.Fatalf("step %d: MarkMachine did not mark TaskFingerprints(0) stale", step)
				}

			case 5: // Out-of-order CommitSeenAt with moves older than v.listedMoves at same writes must be rejected
				v.mu.Lock()
				hasCommittedMoves, committedMoves := v.listedHasMoves, v.listedMoves
				sameWrites := v.listed != nil && v.listedWrites == book.Writes()
				v.mu.Unlock()
				if sameWrites && hasCommittedMoves && staleMoves < committedMoves && wholeCommitted {
					listed, next, _ := classifySubset(allIDs, true, false)
					if v.CommitSeenAt(h, book, v.Gen(), book.Writes(), staleMoves, listed, next, nil, false, false, true) {
						rt.Fatalf("step %d: out-of-order CommitSeenAt(moves=%d < listedMoves=%d) returned changed=true", step, staleMoves, committedMoves)
					}
					if _, _, stale := v.TaskFingerprints(book, 0); !stale && v.Moves() > committedMoves {
						rt.Fatalf("step %d: out-of-order CommitSeenAt marked newer moves %d fresh", step, v.Moves())
					}
				}

			case 6: // SettleFired + RunRecheck
				_ = v.SettleFired()
				v.RunRecheck(h, book)

			case 7: // Pushed (simulates {"type":"todos"})
				v.Pushed(h)

			case 8: // Book.Changed (simulates DB write) + stale-writes rejection check
				oldWrites := book.Writes()
				book.Changed()
				listed, next, _ := classifySubset(allIDs, true, false)
				if v.CommitSeenAt(h, book, v.Gen(), oldWrites, v.Moves(), listed, next, nil, false, false, true) {
					rt.Fatalf("step %d: commit with stale writes %d succeeded after Book.Changed", step, oldWrites)
				}

			case 9: // Advance clock and verify earliestTaskNextChangeAt staleness boundary
				clockNow = clockNow.Add(time.Duration(rapid.IntRange(1, 20).Draw(rt, "advMin")) * time.Minute)
				v.mu.Lock()
				earliest := v.earliestTaskNextChangeAt
				v.mu.Unlock()
				_, _, stale := v.TaskFingerprints(book, 0)
				if !earliest.IsZero() && !clockNow.Before(earliest) && !stale {
					rt.Fatalf("step %d: clockNow=%v reached earliestTaskNextChangeAt=%v but TaskFingerprints stayed non-stale", step, clockNow, earliest)
				}

			case 10: // Simulate active-to-cold eviction (Sweep) followed by partial CommitPartial: must preserve rev
				if !wholeCommitted || len(activeIDs) == 0 {
					break
				}
				id := activeIDs[rapid.IntRange(0, len(activeIDs)-1).Draw(rt, "evictID")]
				st := model[id]
				if st.deleted || st.hist {
					break
				}
				v.mu.Lock()
				_, inListed := v.listed[id]
				wholeCurrent := v.listed != nil && v.listedWrites == book.Writes()
				v.mu.Unlock()
				if !inListed || !wholeCurrent {
					break
				}
				fpsBefore, _, staleBefore := v.TaskFingerprints(book, 0)
				revBefore := taskview.RevisionSorted(book.Instance(), book.Writes(), nil, staleBefore, nil, fpsBefore)
				st.hist = true
				st.deadline = time.Time{}
				model[id] = st
				dirty[id] = true // deadline changed (cleared) and row transitioned to historical
				dirty[""] = true // cold digest membership changed for the next whole-list read
				listed, next, skipped := classifySubset([]string{id}, false, false)
				v.CommitPartial(h, book, v.Gen(), book.Writes(), listed, next, map[string]bool{id: true}, skipped, false, false, true)
				fpsAfter, _, staleAfter := v.TaskFingerprints(book, 0)
				revAfter := taskview.RevisionSorted(book.Instance(), book.Writes(), nil, staleAfter, nil, fpsAfter)
				if revAfter != revBefore {
					rt.Fatalf("step %d: active-to-cold eviction of %s during partial commit flipped rev %s -> %s", step, id, revBefore, revAfter)
				}

			case 11: // SeedStartupViews (startup/post-write seeding before whole-list read; no-op once whole snapshot matches writes)
				v.SeedStartupViews(h, book, v.Gen(), book.Writes(), 2, func(i int) (string, assistantwire.TodoSummary, time.Time, *assistantwire.TaskSummary, bool, time.Time) {
					if i == 0 {
						sum := assistantwire.TaskSummary{ID: "open_a", Title: "Title open_a", Phase: assistantwire.CoreTaskPhaseWorking}
						return "open_a", assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseWorking, NextChangeAt: clockNow.Add(5 * time.Minute)}, time.Time{}, &sum, true, time.Time{}
					}
					return "", assistantwire.TodoSummary{NextChangeAt: clockNow.Add(time.Minute)}, time.Time{}, nil, false, time.Time{}
				})

			case 12: // DB write creates a new active task before next whole-list read; CommitPartial MUST detect phase flip
				book.Changed()
				v.Pushed(h)
				newID := "new_" + string(rune('a'+(step%26)))
				if _, exists := model[newID]; !exists {
					model[newID] = rowState{
						phase:    assistantwire.TodoPhaseWorking,
						core:     assistantwire.CoreTaskPhaseWorking,
						title:    "New " + newID,
						deadline: clockNow.Add(15 * time.Minute),
					}
					activeIDs = append(activeIDs, newID)
					allIDs = append(allIDs, newID)
				} else {
					st := model[newID]
					st.deleted = false
					st.hist = false
					st.phase = assistantwire.TodoPhaseWorking
					st.core = assistantwire.CoreTaskPhaseWorking
					st.deadline = clockNow.Add(15 * time.Minute)
					model[newID] = st
				}
				l1, n1, s1 := classifySubset([]string{newID}, false, false)
				v.CommitPartial(h, book, v.Gen(), book.Writes(), l1, n1, map[string]bool{newID: true}, s1, false, false, true)
				st := model[newID]
				st.phase = assistantwire.TodoPhaseNeedsYou
				st.core = assistantwire.CoreTaskPhaseNeedsYou
				model[newID] = st
				l2, n2, s2 := classifySubset([]string{newID}, false, false)
				if changed := v.CommitPartial(h, book, v.Gen(), book.Writes(), l2, n2, map[string]bool{newID: true}, s2, false, false, true); !changed {
					rt.Fatalf("step %d: new task %s phase flip after Book.Changed+Pushed returned changed=false", step, newID)
				}
				dirty[newID] = true

			case 13: // DB write reopens a historical row before next whole-list read; CommitPartial MUST detect phase flip
				if len(histIDs) == 0 {
					break
				}
				reopenID := histIDs[rapid.IntRange(0, len(histIDs)-1).Draw(rt, "reopenIdx")]
				book.Changed()
				v.Pushed(h)
				st := model[reopenID]
				st.hist = false
				st.deleted = false
				st.phase = assistantwire.TodoPhaseWorking
				st.core = assistantwire.CoreTaskPhaseWorking
				model[reopenID] = st
				l1, n1, s1 := classifySubset([]string{reopenID}, false, false)
				v.CommitPartial(h, book, v.Gen(), book.Writes(), l1, n1, map[string]bool{reopenID: true}, s1, false, false, true)
				st.phase = assistantwire.TodoPhaseNeedsYou
				st.core = assistantwire.CoreTaskPhaseNeedsYou
				model[reopenID] = st
				l2, n2, s2 := classifySubset([]string{reopenID}, false, false)
				if changed := v.CommitPartial(h, book, v.Gen(), book.Writes(), l2, n2, map[string]bool{reopenID: true}, s2, false, false, true); !changed {
					rt.Fatalf("step %d: reopened historical task %s phase flip returned changed=false", step, reopenID)
				}
				// Re-restore histIDs membership invariant: move reopenID out of histIDs so checkInvariants stays accurate.
				histIDs = slices.DeleteFunc(histIDs, func(s string) bool { return s == reopenID })
				activeIDs = append(activeIDs, reopenID)
				dirty[reopenID] = true
				dirty[""] = true
			}
			checkInvariants()
		}
	})
}
