package book

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// The fakes of task/manualreview bring their own lock. Here the book's locks decide which of many starts gets the slot.
func TestOnlyOneReviewSlotIsReservedAtATime(t *testing.T) {
	b := New(NewConfig())
	b.rows = map[string]*Todo{"task": {ID: "task", Agents: []TodoAgent{{MachineID: "box", SessionID: "author"}}, Supervision: &Supervision{Supervisor: "lead"}}}
	write := func(w ReviewSlotWrite) (bool, error) {
		_, changed, err := b.WriteReviewSlot(t.Context(), "task", w, nil, false)
		return changed, err
	}
	now := time.Now().UTC()
	var won atomic.Int32
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			switch changed, err := write(ReserveReviewSlot(fmt.Sprint(i), now)); {
			case changed && err == nil:
				won.Add(1)
			case err == nil || !strings.Contains(err.Error(), "REVIEW_SLOT_BUSY"):
				t.Errorf("reserve %d: changed=%v err=%v", i, changed, err)
			}
		})
	}
	wg.Wait()
	row, _ := b.Now("task")
	if won.Load() != 1 || len(row.Supervision.ReviewSlots) != 1 {
		t.Fatalf("%d starts reserved, slots %+v", won.Load(), row.Supervision.ReviewSlots)
	}
	id := row.Supervision.ReviewSlots[0].ID
	if changed, err := write(BindReviewSlot(id, "box", "author")); changed || !errors.Is(err, ErrExistingReviewSession) {
		t.Fatalf("the author reviews their own work: %v %v", changed, err)
	}
	if changed, err := write(BindReviewSlot(id, "box", "reviewer")); !changed || err != nil {
		t.Fatalf("bind: %v %v", changed, err)
	}
	if changed, err := write(ReportReviewSlot(id, "box", "author", "PASS", true, now)); changed || err != nil {
		t.Fatalf("another session ended the review: %v %v", changed, err)
	}
	if changed, err := write(ReportReviewSlot(id, "box", "reviewer", "REWORK: leak", true, now)); !changed || err != nil {
		t.Fatalf("report: %v %v", changed, err)
	}
	row, _ = b.Now("task")
	if s := row.Supervision.ReviewSlots[0]; s.State != "completed" || s.Verdict != ReviewRework {
		t.Fatalf("finished slot %+v", s)
	}
	b.rows["task"].DoneAt = &now
	if changed, err := write(ReserveReviewSlot("late", now)); changed || !errors.Is(err, db.ErrTodoCompleted) {
		t.Fatalf("a finished task took a review: %v %v", changed, err)
	}
}

func TestReviewSlotWriteGivesTheWritersBack(t *testing.T) {
	b := New(NewConfig())
	b.rows = map[string]*Todo{"task": {ID: "task", Supervision: &Supervision{Supervisor: "lead"}}}
	if _, changed, err := b.WriteReviewSlot(t.Context(), "task", ReviewSlotWrite{}, nil, false); changed || err != nil {
		t.Fatalf("an empty write: %v %v", changed, err)
	}
	if changed, err := (ReviewSlotWrite{}).Apply(Todo{}, &Supervision{}); changed || err != nil {
		t.Fatalf("an empty change: %v %v", changed, err)
	}
	func() {
		defer func() { _ = recover() }()
		_, _, _ = b.WriteReviewSlot(t.Context(), "task", ReviewSlotWrite{rule: func(Todo, *Supervision) (bool, error) { panic("rule") }}, nil, false)
		t.Error("the rule did not panic")
	}()
	if !b.writing.TryLock() || !b.reviewWriting.TryLock() {
		t.Fatal("a rule that panicked kept a writer")
	}
}
