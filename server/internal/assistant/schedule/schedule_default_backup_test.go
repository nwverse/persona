package schedule

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func defaultRouteTask() Task {
	return Task{ID: "fu_default", Title: "Status", Prompt: "Check status", Repeat: RepeatOnce, At: time.Now().UTC(), Enabled: true}
}

func setScheduleChain(t *testing.T, c *Component, primary string, hidden ...string) {
	t.Helper()
	rec := models.ModelRecord{Binding: assistantwire.ModelBinding{Provider: models.LauncherProvider(primary)}, Fallbacks: &[]assistantwire.PurposeFallbackBinding{
		{Provider: "launcher.sched-cli", Model: "sched-model", Effort: "low"},
	}}
	if err := c.host.Store().PutSetting(t.Context(), models.ModelRecordKey(models.PurposeScheduleDefault), rec); err != nil {
		t.Fatal(err)
	}
	if err := c.host.Store().PutSetting(t.Context(), models.LaunchersHiddenKey, hidden); err != nil {
		t.Fatal(err)
	}
}

func checkDefaultStart(t *testing.T, c *Component, h *scheduledDefaultsRoutingHost, task Task, want, model, effort string) {
	t.Helper()
	res := c.runTaskOnce(task, task.At, task.At, false, false, 0, &scheduledDispatchTracker{ctx: t.Context()})
	if res.err != nil || !res.handled {
		t.Fatalf("dispatch: %v, handled=%t", res.err, res.handled)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.started) != 1 || h.started[0].Launcher != want || h.started[0].Model != model || h.started[0].Effort != effort {
		t.Fatalf("starts = %+v, want %s/%s/%s", h.started, want, model, effort)
	}
}

func TestScheduleHiddenDefault(t *testing.T) {
	for _, name := range []string{"opencode", "kiro"} {
		t.Run(name, func(t *testing.T) {
			c, f, h := scheduledDefaultsDispatchFixture(t)
			f.launcherList = []proto.Launcher{{Name: name, Source: name, Agent: name, Assistant: true}}
			task := defaultRouteTask()
			setTasks(c, task)
			setModel(t, c, models.PurposeScheduleDefault, assistantwire.ModelBinding{Provider: models.LauncherProvider(name)})
			if err := c.host.Store().PutSetting(t.Context(), models.LaunchersHiddenKey, []string{name}); err != nil {
				t.Fatal(err)
			}
			checkDefaultStart(t, c, h, task, name, "", "")
		})
	}
}

func TestScheduleDefaultBackup(t *testing.T) {
	c, _, h := scheduledDefaultsDispatchFixture(t)
	task := defaultRouteTask()
	setTasks(c, task)
	setScheduleChain(t, c, "missing")
	if ex, err := c.TaskExecution(t.Context(), task, false); err != nil || ex.Launcher != "sched-cli" || ex.Model != "sched-model" || ex.Effort != "low" {
		t.Errorf("view = %+v, %v", ex, err)
	}
	if target, err := c.taskInputExecution(t.Context(), task, nil); err != nil || target.Launcher != "sched-cli" {
		t.Fatalf("input: %+v, %v", target, err)
	}
	next := task
	if _, err := c.prepareTaskExecutionEdit(t.Context(), task, &next, map[string]json.RawMessage{"execution_machine_id": json.RawMessage(`"server"`)}); err != nil {
		t.Fatalf("edit: %v", err)
	}
	checkDefaultStart(t, c, h, task, "sched-cli", "sched-model", "low")
}

func TestScheduleHiddenEdit(t *testing.T) {
	c, _, _ := scheduledDefaultsDispatchFixture(t)
	task := defaultRouteTask()
	setTasks(c, task)
	setScheduleChain(t, c, "main-cli", "main-cli", "sched-cli")
	edit := func(raw string) error {
		var patch map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &patch); err != nil {
			t.Fatal(err)
		}
		next := task
		_, err := c.prepareTaskExecutionEdit(t.Context(), task, &next, patch)
		return err
	}
	if err := edit(`{"execution_machine_id":"server"}`); err != nil {
		t.Fatal(err)
	}
	if err := edit(`{"launcher":"sched-cli","model_revision":0}`); err == nil {
		t.Fatal("selected a different hidden launcher")
	}
	launcher := "sched-cli"
	if err := c.SetTaskModel(t.Context(), task.ID, &launcher, nil, nil); err == nil {
		t.Fatal("tool selected a different hidden launcher")
	}
	setModel(t, c, "task."+task.ID, assistantwire.ModelBinding{Provider: "launcher.sched-cli"})
	if err := edit(`{"launcher":"sched-cli","execution_machine_id":"server"}`); err != nil {
		t.Fatal(err)
	}
}

func TestScheduleDefaultOnTargetMachine(t *testing.T) {
	c, f, _ := scheduledDefaultsDispatchFixture(t)
	f.setSessions("remote")
	f.zshrc = map[string][]proto.Launcher{"remote": {{Name: "sched-cli", Source: "zshrc", Agent: "codex"}}}
	task := defaultRouteTask()
	setTasks(c, task)
	setScheduleChain(t, c, "workout-cli")
	for machine, want := range map[string]string{"server": "launcher.workout-cli", "remote": "launcher.sched-cli"} {
		if got, err := c.TaskBinding(t.Context(), task, machine); err != nil || got.Provider != want {
			t.Fatalf("%s: %+v, %v", machine, got, err)
		}
	}
	setScheduleChain(t, c, "missing", "sched-cli")
	if got, err := c.TaskBinding(t.Context(), task, "server"); err != nil || got.Provider != "launcher.missing" {
		t.Fatalf("hidden backup: %+v, %v", got, err)
	}
	if got, err := c.TaskBinding(models.WithUnhidden(t.Context(), "sched-cli"), task, "server"); err != nil || got.Provider != "launcher.sched-cli" {
		t.Fatalf("allowed backup: %+v, %v", got, err)
	}
}

func TestScheduleDefaultProbe(t *testing.T) {
	c, f, _ := scheduledDefaultsDispatchFixture(t)
	task := defaultRouteTask()
	task.Cwd = "/workspace"
	setTasks(c, task)
	setScheduleChain(t, c, "workout-cli")
	book := c.host.Models().PurposeHealthState()
	now := task.At
	book.Now = func() time.Time { return now }
	key := models.PurposeHealthKey{Purpose: models.PurposeScheduleDefault, Provider: "launcher.workout-cli"}
	book.RecordObservedFailure(key, assistantwire.PurposeFailureUpstream, "API Error: 503 no_account", "failure", now, nil)
	if got, err := c.TaskBinding(t.Context(), task, "server"); err != nil || got.Provider != "launcher.sched-cli" {
		t.Fatalf("cooldown: %+v, %v", got, err)
	}
	now = now.Add(time.Minute)
	probing := func() bool {
		book.Mu.Lock()
		defer book.Mu.Unlock()
		return book.Entries[key].Probing
	}
	if ex, err := c.TaskExecution(t.Context(), task, false); err != nil || ex.Launcher != "workout-cli" || probing() {
		t.Fatalf("view: %+v, %v, probing=%t", ex, err, probing())
	}
	var claimed bool
	f.answerNode(assistantwire.DeviceAssistantDirectory, func(string, json.RawMessage) (any, error) {
		claimed = probing()
		return nil, errors.New("directory unavailable")
	})
	res := c.runTaskOnce(task, task.At, task.At, false, false, 0, &scheduledDispatchTracker{ctx: t.Context()})
	if res.err == nil || !claimed || probing() {
		t.Fatalf("aborted launch: err=%v, claimed=%t, still probing=%t", res.err, claimed, probing())
	}
}

func TestScheduleBindingSelection(t *testing.T) {
	c, _, _ := scheduledDefaultsDispatchFixture(t)
	rapid.Check(t, func(rt *rapid.T) {
		task := defaultRouteTask()
		primary := rapid.SampledFrom([]string{"workout-cli", "missing"}).Draw(rt, "primary")
		var hidden []string
		if rapid.Bool().Draw(rt, "hidden") {
			hidden = []string{primary}
		}
		setScheduleChain(t, c, primary, hidden...)
		pin := rapid.SampledFrom([]assistantwire.ModelBinding{{}, {Provider: "launcher.explicit"}, {Model: "pinned"}, {Effort: "high"}}).Draw(rt, "override")
		if rapid.Bool().Draw(rt, "tier") {
			task.Tier = "fast"
		}
		setTasks(c, task)
		setModel(t, c, "task."+task.ID, pin)
		want := assistantwire.ModelBinding{Provider: models.LauncherProvider(primary), Model: pin.Model, Effort: pin.Effort}
		switch {
		case task.Tier != "":
			want = assistantwire.ModelBinding{Provider: "launcher.sched-cli", Model: "tier-model", Effort: "low"}
		case pin.Provider != "":
			want = pin
		case pin == (assistantwire.ModelBinding{}) && primary == "missing":
			want = assistantwire.ModelBinding{Provider: "launcher.sched-cli", Model: "sched-model", Effort: "low"}
		}
		view, err := c.TaskBinding(t.Context(), task, "server")
		if err != nil || view != want {
			rt.Fatalf("view = %+v, %v, want %+v", view, err, want)
		}
		_, run, err := c.taskRunSnapshot(t.Context(), task, nil)
		if err != nil || run.effective != want {
			rt.Fatalf("run = %+v, %v, want %+v", run.effective, err, want)
		}
	})
}
