package readmodel

import (
	"time"

	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/revision"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// ViewsSeen holds the views of p, worked out from to-dos read while gen pushes had gone out, against what the apps were
// told, and says whether one reads differently: the caller tells them again. ids are the to-dos p was worked out for, whose
// next_change_at replace those kept (one p no longer has is dropped). A write can precede its settled push, so the
// commit checks both versions under the owner's view and publication locks.
func (r *Reader) ViewsSeen(timers revision.Host, gen, writes uint64, p TodoProjection, ids map[string]bool) bool {
	listed, next := classify(p, ids == nil)
	return r.views.CommitPartial(timers, r.writes, gen, writes, listed, next, ids, taskview.SkippedHistorical(p.Facts, p.Historical), p.Err != nil, p.TaskListErr != nil, r.book.WindowEnabled())
}

// ListSeen is ViewsSeen of every to-do: the next_change_at of p replace all those kept. moves is the view book's count
// of run changes before anything was read for p, which settles those.
func (r *Reader) ListSeen(timers revision.Host, gen, writes, moves uint64, p TodoProjection) bool {
	listed, next := classify(p, true)
	return r.views.CommitSeenAt(timers, r.writes, gen, writes, moves, listed, next, nil, p.Err != nil, p.TaskListErr != nil, r.book.WindowEnabled())
}

// classify works out what each to-do of p is filed under. It computes the expensive task fingerprints, so it runs
// before the publication locks are taken.
func classify(p TodoProjection, whole bool) (map[string]revision.ListedClass, map[string]time.Time) {
	return taskview.ClassifyViews(p.Facts, p.Views, whole, func(i int) (assistantwire.TaskSummary, bool, time.Time, *[32]byte) {
		if i >= len(p.Tasks) {
			return assistantwire.TaskSummary{}, false, time.Time{}, nil
		}
		t := &p.Tasks[i]
		// A source check can lapse without changing the to-do's phase or section.
		return t.Summary, t.Listed || t.Own, t.NextChangeAt, &t.Fingerprint
	}, p.Historical, func(c projection.Class, fp [32]byte, at time.Time) revision.ListedClass {
		return revision.NewListedClass(c, fp, at)
	})
}
