package integration_test

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/settings/timezone"
)

func stateStorageFixture(t *testing.T) (*assistant.Service, *schedFakeHub, *scheduleWriteStore) {
	t.Helper()
	st := &scheduleWriteStore{Store: new(platformtest.MemStore)}
	at := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	tasks := []schedule.Task{
		{ID: "once", Title: "Once", Prompt: "Example", Repeat: schedule.RepeatOnce, At: at, Enabled: true,
			RunMachineID: "server", RunSessionID: "kept", RunLauncher: "claude"},
		{ID: "daily", Title: "Daily", Prompt: "Example", Repeat: schedule.RepeatDaily, Time: "09:00", Enabled: true,
			Weekdays: []int{1, 3}, Launcher: "claude", PermissionMode: "default", LastStatus: schedule.RunOK, LastSessionID: "previous"},
		{ID: "interval", Title: "Interval", Prompt: "Example", Repeat: schedule.RepeatInterval, At: at, EveryMinutes: 30, Enabled: true},
	}
	if err := st.PutSetting(t.Context(), schedule.TasksKey, tasks); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(t.Context(), schedule.RunsKey, []schedule.ScheduleRun{{ID: "existing", RefID: "daily", SessionID: "previous", Status: schedule.RunOK}}); err != nil {
		t.Fatal(err)
	}
	f := readySchedHub()
	f.known["kept"] = true
	s := newSchedServiceOn(t, f, st)
	s.ScheduleComponent().LoadSchedule(t.Context())
	return s, f, st
}

func assertStateScheduleStored(t *testing.T, s *assistant.Service, st assistant.Store) {
	t.Helper()
	live, _ := scheduleState(s)
	var stored []schedule.Task
	if _, err := st.Setting(t.Context(), schedule.TasksKey, &stored); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(live, stored) {
		t.Fatalf("live tasks differ from storage:\nlive: %+v\nstored: %+v", live, stored)
	}
	restarted := newSchedServiceOn(t, newSchedFakeHub(), st)
	reloaded, _ := scheduleState(restarted)
	if !reflect.DeepEqual(live, reloaded) {
		t.Fatalf("tasks changed after restart:\nlive: %+v\nreloaded: %+v", live, reloaded)
	}
}

func TestTaskStateSurvivesRestartAndSkippedRun(t *testing.T) {
	s, _, store := stateStorageFixture(t)
	body := `{"title":"Daily","prompt":"Example","repeat":"daily","time":"09:00","enabled":true,"fresh_each_run":true,"state_text":"last issue #12"}`
	if response := schedAPIRequest(s, "PUT", "tasks/daily", body); response.Code != 200 {
		t.Fatalf("saving note: %d %s", response.Code, response.Body)
	}
	s.ScheduleComponent().RecordRun(schedule.ScheduleRun{RefID: "daily", Status: schedule.RunSkipped})
	s.ScheduleComponent().RecordRun(schedule.ScheduleRun{RefID: "daily", Status: schedule.RunFailed, SessionID: "failed"})
	assertStateScheduleStored(t, s, store)
	restarted := newSchedServiceOn(t, newSchedFakeHub(), store)
	task, ok := taskByID(restarted, "daily")
	if !ok || !task.FreshEachRun || task.StateNote == nil || task.StateNote.Text != "last issue #12" || task.StateNote.Revision != 1 {
		t.Fatalf("reloaded state: %+v", task)
	}
}

func TestTaskStateRecurringFollowupLeavesMainChat(t *testing.T) {
	node := readySchedHub()
	node.settings = &assistant.Settings{Main: "main", Zone: timezone.Named("UTC")}
	s := newSchedStorelessService(t, node)
	before := len(s.ScheduleComponent().TasksView(t.Context(), nil))
	attestScheduleOwner(t, s, node, "server", "main")
	if _, err := s.ScheduleComponent().ToolScheduleFollowup(t.Context(), "server", "main", json.RawMessage(
		`{"title":"Public issue patrol","prompt":"Report only changes","every":"30m","user_requested":true}`,
	)); err != nil {
		t.Fatal(err)
	}
	tasks := s.ScheduleComponent().TasksView(t.Context(), nil)
	if len(tasks) != before+1 {
		t.Fatalf("expected one new task, got %d", len(tasks)-before)
	}
	for _, task := range tasks {
		if task.Title != "Public issue patrol" {
			continue
		}
		if task.SessionID != "" || task.FreshEachRun {
			t.Fatalf("expected the task's own reusable chat: %+v", task)
		}
		first, err := runNow(t, s, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		second, err := runNow(t, s, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if first.SessionID == "" || first.SessionID == "main" || second.SessionID != first.SessionID {
			t.Fatalf("recurring runs should share a task chat: first %q, second %q", first.SessionID, second.SessionID)
		}
		return
	}
	t.Fatal("the patrol was not saved")
}
