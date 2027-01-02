//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"reflect"
	"testing"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
)

func TestLeaderlessCancellationLateOwnerActivityCommitsNothing(t *testing.T) {
	for _, boundary := range []string{"ledger", "closure"} {
		t.Run(boundary, func(t *testing.T) {
			ctx := context.Background()
			database := todoTestDB(t)
			st := &reviewActivityStore{DB: database}
			s, f := newQuietServiceOn(t, overrideDB(database, st))
			s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
			leader := startTaskLeader(t, s, f)
			worker := planWorker(t, s, f, nil)
			setSettings(t, s, func(v *Settings) { v.Main = "" })
			seedCur24, seedOK24 := s.book().Resident(leader.ID)
			if !seedOK24 {
				t.Fatalf("todo %s missing", leader.ID)
			}
			ledger24 := todobook.Supervision{}
			if seedCur24.Supervision != nil {
				ledger24 = *seedCur24.Supervision
			}

			ledger24.Supervisor = ""
			if _, _, seedErr := seedSupervisionValue(ctx, s, leader.ID, ledger24); seedErr != nil {
				t.Fatal(seedErr)
			}
			if ok, err := s.autoDoneTodo(ctx, leader.ID, "Finished", time.Now().Add(-time.Minute)); err != nil || !ok {
				t.Fatalf("closing the leader: %v %v", ok, err)
			}
			before := todoNow(s, worker.ID)
			beforeRows, err := database.ListTodoSupervision(ctx)
			if err != nil {
				t.Fatal(err)
			}
			gate := newCommitGate(t)
			st.beforeCommit = gate.enter
			st.beforeLedger = gate.enter
			done := make(chan struct{})
			var cur todobook.Todo
			var cancelled bool
			t.Cleanup(func() {
				gate.unlock()
				select {
				case <-done:
				case <-time.After(5 * time.Second):
					t.Error("rehome did not finish after releasing its write boundary")
				}
			})
			go func() {
				cur, cancelled = s.rehomeWorker(ctx, worker)
				close(done)
			}()
			gate.waitEntered(t)
			agent := worker.Agents[0]
			setTaskViewer(t, s, agent.MachineID, agent.SessionID, true)
			gate.unlock()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("leaderless cancellation did not finish")
			}
			after := todoNow(s, worker.ID)
			if cancelled || cur.DoneAt != nil || after.DoneAt != nil ||
				!reflect.DeepEqual(after.Supervision, before.Supervision) {
				t.Fatalf("a refused cancellation changed its ledger or reported success: cancelled=%v before=%+v after=%+v",
					cancelled, before.Supervision, after.Supervision)
			}
			afterRows, err := database.ListTodoSupervision(ctx)
			if err != nil || !reflect.DeepEqual(afterRows, beforeRows) {
				t.Fatalf("a refused cancellation persisted a ledger change: %+v %v", afterRows, err)
			}
			setTaskViewer(t, s, agent.MachineID, agent.SessionID, false)
			old := time.Now().Add(-time.Hour)
			s.taskActivity.mu.Lock()
			s.taskActivity.times[archiveread.RuntimeListID(agent.MachineID, agent.SessionID)] = old
			s.taskActivity.mu.Unlock()
			if cur, cancelled := s.rehomeWorker(ctx, after); !cancelled || cur.DoneAt == nil || !cur.Cancelled() {
				t.Fatalf("the cancellation could not retry after inactivity: %+v %v", cur, cancelled)
			}
		})
	}
}
