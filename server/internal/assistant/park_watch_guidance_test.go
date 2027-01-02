//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/parkwatch/testdata/parkwatchtest"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
)

func TestParkWaitReadingExternalEventsOnlyRemind(t *testing.T) {
	v := &todobook.Supervision{}
	parkwatchtest.CheckReminderOnly(t, v.NextParkReading, &v.Reviews, newTestService(t, newFakeHub()).parkedEntry, func(p todobook.Parked, r *todobook.ParkWaitReading) (todobook.TaskReview, int) {
		return todobook.TaskReview{Verdict: todobook.ReviewParked, Reason: p.Reason, Evidence: p.Evidence, WaitReading: r}, r.Count
	})
}

func TestParkWatchAdviceOnlyForUnwatchedExternalWait(t *testing.T) {
	s, _, todo := newSupervisedService(t)
	answer, err := reviewErr(s, todo.ID, parkEvidenceArgs("external_event"))
	current := todoNow(s, todo.ID)
	parkwatchtest.CheckAdvice(t, parkedAnswerForPolicy, answer, err, current.DoneAt == nil && current.Supervision.Parking() != nil)
}
