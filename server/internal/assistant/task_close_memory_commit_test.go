//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
)

// memoryReviewBookBarrier holds the book's row write lock inside a real PublishRow guard. Review reads need the
// same lock for their resident snapshot, so a test can stop the review at a named read without touching book.mu.
type memoryReviewBookBarrier struct {
	entered chan struct{}
	release chan struct{}
	done    chan struct{}
	once    sync.Once
}

func holdMemoryReviewBook(s *Service, id string) *memoryReviewBookBarrier {
	b := &memoryReviewBookBarrier{entered: make(chan struct{}), release: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(b.done)
		_, _ = s.book().PublishRow(todobook.NewRowUpdateRequest(todobook.WithRowUpdateRequestID(id), todobook.WithRowUpdateRequestGuard(func(todobook.Todo) bool {
			close(b.entered)
			<-b.release
			return false // refuse before the row is applied
		})),
		)
	}()
	return b
}

func (b *memoryReviewBookBarrier) waitEntered(t *testing.T) {
	t.Helper()
	select {
	case <-b.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("book barrier did not reach its guard")
	}
}

func (b *memoryReviewBookBarrier) unblock() {
	b.once.Do(func() { close(b.release) })
}

func (b *memoryReviewBookBarrier) waitDone(t *testing.T) {
	t.Helper()
	select {
	case <-b.done:
	case <-time.After(5 * time.Second):
		t.Error("book barrier did not release")
	}
}

// The ledger that closes a to-do reaches the row itself, with the progress the row had at that moment.
func TestMemoryReviewPublishesItsLedger(t *testing.T) {
	for _, verdict := range []string{todobook.ReviewAccepted, todobook.ReviewCancelled} {
		t.Run(verdict, func(t *testing.T) {
			s, _, todo := newSupervisedService(t)
			ledger := todoNow(s, todo.ID).Supervision.Clone()
			ledger.State, ledger.Round = verdict, ledger.Round+3
			ledger.Reviews = append(ledger.Reviews, todobook.TaskReview{At: time.Now().UTC(), Verdict: verdict, Note: "Checked"})
			bookEditFull(s, todo.ID, func(row *todobook.Todo) {
				row.Supervision.Progress = &todobook.TaskProgress{Text: "Newer than the ledger"}
			})
			closed, err := s.reviewDoneTodoWithSupervision(t.Context(), todo.ID, "Checked", verdict == todobook.ReviewAccepted, ledger, true)
			if err != nil || !closed {
				t.Fatalf("closed=%v err=%v", closed, err)
			}
			got := todoNow(s, todo.ID)
			if got.DoneAt == nil || got.Supervision == nil || got.Supervision.State != verdict || got.Supervision.Round != ledger.Round ||
				len(got.Supervision.Reviews) != len(ledger.Reviews) {
				t.Fatalf("the row kept another ledger: done=%v ledger=%+v", got.DoneAt, got.Supervision)
			}
			if got.Supervision.Progress == nil || got.Supervision.Progress.Text != "Newer than the ledger" {
				t.Fatalf("the close dropped the live progress: %+v", got.Supervision.Progress)
			}
		})
	}
}

func TestMemoryReviewLateActivityLeavesClosureAndLedgerUnchanged(t *testing.T) {
	for _, verdict := range []string{todobook.ReviewAccepted, todobook.ReviewCancelled} {
		for _, activity := range []string{"message", "view"} {
			t.Run(verdict+"/"+activity, func(t *testing.T) {
				ctx := context.Background()
				s, _, todo := newSupervisedService(t)
				s.fleet.list.LoadSeen(ctx, activityHost{s})
				if err := s.loadTaskActivity(ctx); err != nil {
					t.Fatal(err)
				}
				before := todoNow(s, todo.ID)
				feed := feedKinds(s, todo.Origin)
				ledger := before.Supervision.Clone()
				ledger.State = verdict
				ledger.Round++

				// Stop the first pre-commit todo read, then the first guard's activity read, then the row read that
				// precedes the memory apply guard. Activity published in the last window is therefore seen only by
				// the final apply guard, exactly as in the original interleaving.
				first := holdMemoryReviewBook(s, todo.ID)
				first.waitEntered(t)
				second := (*memoryReviewBookBarrier)(nil)
				unlockActivity := func() {}
				done := make(chan struct{})
				var closed bool
				var reviewErr error
				go func() {
					closed, reviewErr = s.reviewDoneTodoWithSupervision(ctx, todo.ID, "Checked", verdict == todobook.ReviewAccepted, ledger, false)
					close(done)
				}()
				defer func() {
					unlockActivity()
					first.unblock()
					if second != nil {
						second.unblock()
					}
					select {
					case <-done:
					case <-time.After(5 * time.Second):
						t.Error("memory review did not finish after releasing its read barriers")
					}
					first.waitDone(t)
					if second != nil {
						second.waitDone(t)
					}
				}()
				waitAt := func(caller, method string, writeLock bool) {
					t.Helper()
					lock := "[sync.RWMutex.RLock]"
					if writeLock {
						lock = "[sync.Mutex.Lock]"
					}
					waitFor(t, "memory review at "+method, func() bool {
						for _, stack := range goroutineStacks() {
							if strings.Contains(stack, lock) && strings.Contains(stack, caller) && strings.Contains(stack, method) {
								return true
							}
						}
						return false
					})
				}
				waitAt("commitReviewedTodo", "(*Book).Now", false)
				s.taskActivity.mu.Lock()
				unlockActivity = sync.OnceFunc(s.taskActivity.mu.Unlock)
				first.unblock()
				waitAt("reviewDoneTodoLocked", "taskUserActivityAt", true)
				second = holdMemoryReviewBook(s, todo.ID)
				second.waitEntered(t)
				unlockActivity()
				waitAt("reviewDoneTodoLocked", "(*Book).Now", false)
				agent := todo.Agents[0]
				if activity == "view" {
					setTaskViewer(t, s, agent.MachineID, agent.SessionID, true)
				} else {
					s.rememberSessionActivity(ctx, agent.MachineID, agent.SessionID)
				}
				second.unblock()
				select {
				case <-done:
				case <-time.After(5 * time.Second):
					t.Fatal("memory review did not return")
				}
				var hold *taskCloseHoldError
				if closed || !errors.As(reviewErr, &hold) {
					t.Fatalf("late activity did not refuse the memory review: closed=%v err=%v", closed, reviewErr)
				}
				after := todoNow(s, todo.ID)
				if after.DoneAt != nil || !reflect.DeepEqual(after.Supervision, before.Supervision) ||
					feedKinds(s, todo.Origin) != feed || !reflect.DeepEqual(after.Agents, before.Agents) {
					t.Fatalf("refused memory review changed closure, ledger, feed or Agents: before=%+v after=%+v", before, after)
				}
			})
		}
	}
}
