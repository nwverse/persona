package revision

import (
	"testing"
	"time"

	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// BenchmarkTasksRevisionInterleavedPartialCommit benchmarks steady-state TaskFingerprints +
// RevisionSorted interleaved with partial CommitSeen calls carrying >7d historical rows
// (as produced by ViewRecheckBatch / countTodosLight on open parents with old closed children).
// Before the fix, every partial commit expanded the historical row into v.listed[id] alongside
// v.listed[""], flipping the revision on 100% of iterations (rev_flips/op = 1.0) and forcing a
// full whole-list rebuild; after the fix, rev_flips/op = 0 and early 304 checks stay at µs scale.
func BenchmarkTasksRevisionInterleavedPartialCommit(b *testing.B) {
	now := time.Unix(1_800_000_000, 0).UTC()
	v, h := newTestView(now)
	h.running = true
	book := &Book{}

	const (
		openN = 104
		coldN = 2308
	)
	facts := make([]projection.Facts, 0, openN+coldN)
	views := make([]assistantwire.TodoSummary, 0, openN+coldN)
	sums := make([]assistantwire.TaskSummary, 0, openN+coldN)
	histFlags := make([]bool, 0, openN+coldN)

	for i := range openN {
		id := "open_" + string(rune('a'+(i%26))) + "_" + time.Duration(i).String()
		facts = append(facts, projection.Facts{ID: id})
		views = append(views, assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseWorking, Section: assistantwire.TodoListSectionWorking})
		sums = append(sums, assistantwire.TaskSummary{ID: assistantwire.TaskID(id), Title: "Open task", Phase: assistantwire.CoreTaskPhaseWorking})
		histFlags = append(histFlags, false)
	}
	for i := range coldN {
		id := "cold_" + string(rune('a'+(i%26))) + "_" + time.Duration(i).String()
		facts = append(facts, projection.Facts{ID: id})
		views = append(views, assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseDone, Section: assistantwire.TodoListSectionDone})
		sums = append(sums, assistantwire.TaskSummary{ID: assistantwire.TaskID(id), Title: "Cold historical task", Phase: assistantwire.CoreTaskPhaseDone})
		histFlags = append(histFlags, true)
	}

	classify := func(f []projection.Facts, vw []assistantwire.TodoSummary, sum []assistantwire.TaskSummary, whole bool, hf []bool) (map[string]ListedClass, map[string]time.Time) {
		caches := make([][32]byte, len(f))
		return taskview.ClassifyViews(f, vw, whole, func(i int) (assistantwire.TaskSummary, bool, time.Time, *[32]byte) {
			return sum[i], true, time.Time{}, &caches[i]
		}, func(i int) bool { return hf[i] }, NewListedClass)
	}

	v.Pushed(h)
	listedWhole, nextWhole := classify(facts, views, sums, true, histFlags)
	v.CommitSeenAt(h, book, v.Gen(), book.Writes(), v.Moves(), listedWhole, nextWhole, nil, false, false, true)

	fpsBase, writesBase, staleBase := v.TaskFingerprints(book, 0)
	baseRev := taskview.RevisionSorted(book.Instance(), writesBase, nil, staleBase, nil, fpsBase)

	// Partial subset: 1 open parent + 4 historical (>7d closed) children, matching production SelectLiveIDs.
	subIdx := []int{0, openN, openN + 1, openN + 2, openN + 3}
	subFacts := make([]projection.Facts, len(subIdx))
	subViews := make([]assistantwire.TodoSummary, len(subIdx))
	subSums := make([]assistantwire.TaskSummary, len(subIdx))
	subHist := make([]bool, len(subIdx))
	subIDs := make(map[string]bool, len(subIdx))
	for i, idx := range subIdx {
		subFacts[i] = facts[idx]
		subViews[i] = views[idx]
		subSums[i] = sums[idx]
		subHist[i] = histFlags[idx]
		subIDs[facts[idx].ID] = true
	}

	var flips, fullRebuilds int64
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		histFn := func(i int) bool { return subHist[i] }
		listedPartial, nextPartial := classify(subFacts, subViews, subSums, false, subHist)
		skipped := taskview.SkippedHistorical(subFacts, histFn)
		v.CommitPartial(h, book, v.Gen(), book.Writes(), listedPartial, nextPartial, subIDs, skipped, false, false, true)

		fps, writes, stale := v.TaskFingerprints(book, 0)
		rev := taskview.RevisionSorted(book.Instance(), writes, nil, stale, nil, fps)
		if rev != baseRev {
			flips++
			// Mirror production: revision mismatch forces a full 2,412-row rebuild + CommitSeenAt.
			lw, nw := classify(facts, views, sums, true, histFlags)
			v.CommitSeenAt(h, book, v.Gen(), book.Writes(), v.Moves(), lw, nw, nil, false, false, true)
			fullRebuilds++
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(flips)/float64(b.N), "rev_flips/op")
	b.ReportMetric(float64(fullRebuilds)/float64(b.N), "full_rebuilds/op")
}
