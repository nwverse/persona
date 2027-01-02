//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance/acceptancetest"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
)

func TestTaskReviewOfAlreadyClosedTaskSurvivesRestart(t *testing.T) {
	for _, verdict := range []string{todobook.ReviewAccepted, todobook.ReviewCancelled} {
		t.Run(verdict, func(t *testing.T) {
			database := todoTestDB(t)
			s, f, todo := newSupervisedServiceOn(t, database)
			w := request(s, http.MethodPatch, "/api/v1/todos/"+todo.ID, `{"done":true}`)
			if w.Code != http.StatusOK {
				t.Fatalf("closing from the app: %d %s", w.Code, w.Body)
			}
			before := todoNow(s, todo.ID)
			closed, err := database.GetTodo(t.Context(), todo.ID)
			if err != nil || closed.DoneAt == nil {
				t.Fatalf("the app did not persist the closure: %+v %v", closed, err)
			}
			const note = "Reviewed after the owner closed the task"
			checks := completeReviewChecks(before)
			reviewTask(t, s, todo.ID, map[string]any{"verdict": verdict, "note": note, "checks": checks})

			restarted := New(Options{Hub: f, Store: func() Store { return database }, Logf: t.Logf})
			if err := restarted.ensureTodosLoaded(t.Context()); err != nil {
				t.Fatal(err)
			}
			stored := todoNow(restarted, todo.ID)
			if stored.DoneAt == nil || !stored.DoneAt.Equal(*closed.DoneAt) || stored.DoneBy != closed.DoneBy {
				t.Fatalf("the review changed the existing closure: before %v/%q, after %v/%q",
					closed.DoneAt, closed.DoneBy, stored.DoneAt, stored.DoneBy)
			}
			ledger := stored.Supervision
			if ledger == nil || ledger.State != verdict || len(ledger.Reviews) != len(before.Supervision.Reviews)+1 {
				t.Fatalf("the review ledger did not survive restart: %+v", ledger)
			}
			last := ledger.Reviews[len(ledger.Reviews)-1]
			if last.Verdict != verdict || last.Note != note || !reflect.DeepEqual(last.Checks, checks) {
				t.Fatalf("the stored review did not match its verdict, note and checks: %+v", last)
			}
		})
	}
}

func TestTaskReviewLateOwnerActivityCommitsNothing(t *testing.T) {
	for _, reviewer := range []string{"conversation", "leader", "no ledger"} {
		for _, verdict := range []string{todobook.ReviewAccepted, todobook.ReviewCancelled} {
			for _, activity := range []string{"message", "view"} {
				for _, boundary := range []string{"ledger", "closure"} {
					if reviewer == "no ledger" && boundary == "ledger" {
						continue
					}
					if reviewer != "leader" && activity == "view" {
						// The supervising conversation can close the task with a page open, even without a ledger.
						continue
					}
					t.Run(strings.Join([]string{reviewer, verdict, activity, boundary}, "/"), func(t *testing.T) {
						ctx := context.Background()
						database := todoTestDB(t)
						st := &reviewActivityStore{DB: database}
						store := overrideDB(database, st)
						var s *Service
						var todo todobook.Todo
						var lead todobook.TodoAgent
						switch reviewer {
						case "conversation":
							s, _, todo = newSupervisedServiceOn(t, store)
						case "leader":
							svc, f := newQuietServiceOn(t, store)
							s = svc
							leader := startTaskLeader(t, s, f)
							lead = leader.Agents[0]
							todo = planWorker(t, s, f, nil)
						case "no ledger":
							svc, f := newTaskServiceOn(t, store)
							s = svc
							todo = startedTask(t, s, f)
							if todo.Supervision != nil {
								t.Fatal("the fixture unexpectedly has a supervision ledger")
							}
							setSettings(t, s, func(v *Settings) { v.Main = "conv1" }) // main can review legacy tasks
						}
						if _, err := s.ensureTaskBrief(ctx, todo); err != nil {
							t.Fatal(err)
						}
						acceptancetest.PutAll(s.accept, map[string]*acceptance.Ask{todo.ID: {
							Conclusion: true, Outcome: acceptance.OutcomeDecide, AskedAt: time.Now().UTC(), Recommend: "Wait for approval",
						}})
						agent := todo.Agents[0]
						args := map[string]any{"todo_id": todo.ID, "verdict": verdict}
						if todo.Supervision != nil {
							checks := []todobook.ReviewCheck{}
							for _, criterion := range todo.Supervision.DoneWhen {
								checks = append(checks, todobook.ReviewCheck{Criterion: criterion, Met: true, Evidence: "Verified"})
							}
							args["checks"] = checks
						}
						raw, _ := json.Marshal(args)
						before := todoNow(s, todo.ID)
						feedBefore := feedKinds(s, todo.Origin)
						decisionBefore := askOf(s, todo.ID)
						briefBefore, _ := s.tbriefs.OfTodo(s, todo.ID)

						gate := newCommitGate(t)
						if boundary == "ledger" {
							st.beforeLedger = gate.enter
							// A closing review commits its ledger through ReviewTodo, so either real write is the boundary.
							st.beforeCommit = gate.enter
						} else {
							st.beforeCommit = gate.enter
						}
						done := make(chan struct{})
						var reviewErr error
						go func() {
							if reviewer == "leader" {
								_, reviewErr = s.leaderReview(ctx, lead, raw)
							} else {
								_, reviewErr = s.toolTaskReview(ctx, "conv1", raw)
							}
							close(done)
						}()
						defer func() {
							gate.unlock()
							select {
							case <-done:
							case <-time.After(5 * time.Second):
								t.Error("review did not finish after releasing its write boundary")
							}
						}()
						gate.waitEntered(t)
						if activity == "view" {
							setTaskViewer(t, s, agent.MachineID, agent.SessionID, true)
						} else {
							s.UserSpoke(ctx, SessionRef{MachineID: agent.MachineID, SessionID: agent.SessionID})
							// A message can update decision bookkeeping in its own right; the refused review must leave that alone.
							decisionBefore = askOf(s, todo.ID)
						}
						gate.unlock()
						select {
						case <-done:
						case <-time.After(5 * time.Second):
							t.Fatal("review did not return")
						}
						if reviewErr == nil || !strings.Contains(reviewErr.Error(), "cannot be closed") {
							t.Errorf("late activity did not refuse the review: %v", reviewErr)
						}
						after := todoNow(s, todo.ID)
						if after.DoneAt != nil || !reflect.DeepEqual(after.Supervision, before.Supervision) {
							t.Errorf("refused review changed task state: before=%+v after=%+v", before.Supervision, after.Supervision)
						}
						if got := feedKinds(s, todo.Origin); got != feedBefore {
							t.Errorf("refused review added a feed entry: before=%q after=%q", feedBefore, got)
						}
						briefAfter, _ := s.tbriefs.OfTodo(s, todo.ID)
						if !reflect.DeepEqual(briefAfter.Result, briefBefore.Result) {
							t.Errorf("refused review committed a brief result: %+v", briefAfter.Result)
						}
						if got := askOf(s, todo.ID); !reflect.DeepEqual(got, decisionBefore) {
							t.Errorf("refused review changed the pending decision: before=%+v after=%+v", decisionBefore, got)
						}
					})
				}
			}
		}
	}
}

func TestTaskReviewAllowsViewerDuringDatabaseWrite(t *testing.T) {
	for _, verdict := range []string{todobook.ReviewAccepted, todobook.ReviewCancelled} {
		t.Run(verdict, func(t *testing.T) {
			ctx := context.Background()
			st := &reviewActivityStore{DB: todoTestDB(t)}
			s, _, todo := newSupervisedServiceOn(t, overrideDB(st.DB, st))
			agent := todo.Agents[0]
			reachedCommit := false
			st.beforeCommit = func() {
				reachedCommit = true
				setTaskViewer(t, s, agent.MachineID, agent.SessionID, true)
			}
			_, err := runJSON(t, s, "conv1", "task_review", map[string]any{
				"todo_id": todo.ID, "verdict": verdict, "checks": completeReviewChecks(todo),
			})
			if err != nil || !reachedCommit {
				t.Fatalf("review did not finish with a viewer at the commit guard: %v", err)
			}
			after := todoNow(s, todo.ID)
			if after.DoneAt == nil || after.Supervision.State != verdict {
				t.Fatalf("review did not close the task: %+v", after)
			}
			stored, err := st.DB.GetTodo(ctx, todo.ID)
			if err != nil || stored.DoneAt == nil {
				t.Fatalf("review did not persist the closure: %+v %v", stored, err)
			}
			rows, err := st.DB.ListTodoSupervision(ctx)
			if err != nil || len(rows) != 1 || rows[0].State != verdict {
				t.Fatalf("review did not persist the verdict: %+v %v", rows, err)
			}
		})
	}
}
