//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/prompts"
)

func TestScheduleRuntimeWriteFailureRetainsOutcomes(t *testing.T) {
	for _, key := range []string{schedule.TasksKey, schedule.RunsKey} {
		t.Run(key, func(t *testing.T) {
			s, _, st := scheduleStorageFixture(t)
			now := time.Now().UTC()
			st.failWrites(key)
			s.schedule().AdoptConversation("daily", "server", "new-session", "claude")
			r := schedule.ScheduleRun{RefID: "daily", Kind: "routine", SessionID: "new-session", Status: schedule.RunOK, At: now, Of: now}
			r.ID = s.schedule().RecordRun(r)
			if r.ID == "" {
				t.Fatal("an executed run lost its ID, so its watcher cannot update it")
			}
			s.schedule().UpdateRun(r, schedule.RunFailed, "Example runtime failure")
			task, _ := taskByID(s, "daily")
			_, runs := scheduleState(s)
			if task.LastStatus != schedule.RunFailed || task.RunSessionID != "new-session" || runs[len(runs)-1].Status != schedule.RunFailed {
				t.Fatalf("runtime result or ownership rolled back: %+v, %+v", task, runs)
			}
			// A rejected user mutation must preserve even runtime state not yet saved, including history.
			st.failWrites(schedule.TasksKey)
			if ok, err := s.schedule().DeleteTask(t.Context(), "daily"); ok || !errors.Is(err, schedule.ErrScheduleSave) {
				t.Fatalf("delete: %v, %v", ok, err)
			}
			if task, _ := taskByID(s, "daily"); task.LastStatus != schedule.RunFailed || task.RunSessionID != "new-session" {
				t.Fatalf("rejected edit erased a real result: %+v", task)
			}
			st.failWrites("")
			s.schedule().UpdateRun(r, schedule.RunFailed, "Example runtime failure")
			assertScheduleStored(t, s, st)
			restarted := newServiceOn(t, newFakeHub(), st)
			_, reloaded := scheduleState(restarted)
			if len(reloaded) != 2 || reloaded[0].ID != "existing" || reloaded[1].ID != r.ID || reloaded[1].Status != schedule.RunFailed {
				t.Fatalf("runtime history did not recover: %+v", reloaded)
			}
		})
	}
}

func TestScheduleLateOutcomesPreserveOwnership(t *testing.T) {
	s, _, st := scheduleStorageFixture(t)
	now := time.Now().UTC()
	s.schedule().SchedState().Mu.Lock()
	i := s.schedule().SchedState().IndexLocked("daily")
	s.schedule().SchedState().Tasks[i].LastRun = now
	s.schedule().SchedState().Tasks[i].RunSessionID = "current"
	err := s.schedule().SaveLocked(s.schedule().SchedState(), s.schedule().SchedState().Tasks)
	s.schedule().SchedState().Mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	st.failWrites(schedule.TasksKey)
	r := schedule.ScheduleRun{RefID: "daily", SessionID: "old", Status: schedule.RunFailed, Of: now.Add(-time.Hour)}
	r.ID = s.schedule().RecordRun(r)
	s.schedule().UpdateRun(r, schedule.RunFailed, "Old run failed")
	cur, _ := taskByID(s, "daily")
	if cur.LastStatus != schedule.RunOK || cur.LastSessionID != "previous" || cur.RunSessionID != "current" {
		t.Fatalf("an old result took ownership of the current task: %+v", cur)
	}
	st.failWrites("")
	if _, err := s.schedule().DeleteTask(t.Context(), "daily"); err != nil {
		t.Fatal(err)
	}
	s.schedule().AdoptConversation("daily", "server", "late", "claude")
	s.schedule().UpdateRun(r, schedule.RunFailed, "Old run failed")
	if _, ok := taskByID(s, "daily"); ok {
		t.Fatal("a late result or adoption resurrected a deleted task")
	}
	assertScheduleStored(t, s, st)
	restarted := newServiceOn(t, newFakeHub(), st)
	_, runs := scheduleState(restarted)
	if len(runs) != 2 || runs[1].ID != r.ID || runs[1].Error != "Old run failed" {
		t.Fatalf("deletion erased a real run's history: %+v", runs)
	}
}

func TestScheduleDefaultUpgradeWriteFailure(t *testing.T) {
	st := &scheduleWriteStore{Store: &memStore{}}
	old := schedule.Task{ID: "morning", Title: "Morning", Repeat: schedule.RepeatDaily, Time: "09:00", Prompt: prompts.FormerMorningRoutines()[0],
		RunMachineID: "server", RunSessionID: "kept", LastSessionID: "previous", LastStatus: schedule.RunOK}
	if err := st.PutSetting(t.Context(), schedule.TasksKey, []schedule.Task{old}); err != nil {
		t.Fatal(err)
	}
	st.failWrites(schedule.TasksKey)
	s := newServiceOn(t, newFakeHub(), st)
	if got, ok := taskByID(s, "morning"); !ok || !reflect.DeepEqual(got, old) {
		t.Fatalf("failed default upgrade changed the task: %+v", got)
	}
	assertScheduleStored(t, s, st)
	st.failWrites("")
	restarted := newServiceOn(t, newFakeHub(), st)
	got, ok := taskByID(restarted, "morning")
	if !ok || got.Prompt != prompts.RenderMorningRoutine() || !got.Facts || got.RunSessionID != old.RunSessionID || got.LastStatus != old.LastStatus {
		t.Fatalf("default upgrade did not recover or changed ownership: %+v", got)
	}
	assertScheduleStored(t, restarted, st)
}
