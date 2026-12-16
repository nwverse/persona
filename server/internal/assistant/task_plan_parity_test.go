//go:build !assistant_shard || assistant_task

package assistant

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/dispatchcontrol"
	"github.com/nwverse/persona/server/internal/assistant/dispatchcontrol/plancheck"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
)

func TestTaskPlanSchemaStructAndDocParity(t *testing.T) {
	plancheck.Check(t, prompts.Tool("task_plan").InputSchema, reflect.TypeFor[planTaskIn](), reflect.TypeFor[TaskDistinctFrom](), machineFixed, machineFlexible, ownerStepMoney, ownerStepOutward, ownerStepIrreversible,
		func(v string) bool { return (&PlanTask{MachinePolicy: v}).normalizeMachinePolicy() == nil },
		func(v string) bool { return (&PlanTask{Role: v}).checkRole(false) == nil }, validOwnerStep, func(v string) bool { _, err := todoAudience(v); return err == nil })
}
func TestDispatchPlanTypeRoundTrip(t *testing.T) {
	var schema struct {
		Properties map[string]struct {
			Items struct{ Properties map[string]json.RawMessage }
		}
	}
	if err := json.Unmarshal(prompts.Tool("task_plan").InputSchema, &schema); err != nil || schema.Properties["tasks"].Items.Properties["task_type"] == nil {
		t.Fatalf("schema: %v", err)
	}
	for _, tc := range []struct{ input, want string }{
		{`{"title":"complex plan","tier":"core","task_type":"research"}`, "research"},
		{`{"title":"research","tier":"core","task_type":"complex_plan"}`, "complex_plan"},
		{`{"tier":"core"}`, "unknown"},
		{`{"tier":"core","task_type":"bogus"}`, "unknown"},
	} {
		var in planTaskIn
		if err := json.Unmarshal([]byte(tc.input), &in); err != nil {
			t.Fatal(err)
		}
		in.PlanTask.TodoID = "t"
		p := planFromRow(db.TaskPlanRow{ID: "p", State: planStarted, Tasks: marshalPlanTasks([]PlanTask{in.PlanTask})})
		task := p.Tasks[0]
		task.planID = p.ID
		if got := dispatchKind(p, &task); got != tc.want || task.Tier != "core" {
			t.Fatalf("%s: %s", tc.input, got)
		}
		task.TaskType = "visual"
		if dispatchKind(p, &task) != "unknown" {
			t.Fatal("accepted a stale stage")
		}
	}
}

func TestDispatchOutcomesSwitchIndependent(t *testing.T) {
	s := newTestService(t, newFakeHub().withMachine())
	setSettings(t, s, func(v *Settings) { v.Main = "main-1"; v.MachineID = "server" })
	put := func(body string) map[string]any {
		rec := putAssistantSettingsReq(s, body, true)
		var result map[string]any
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &result) != nil {
			t.Fatalf("status %d: %.200s", rec.Code, rec.Body.String())
		}
		return result
	}
	for _, v := range []struct {
		body string
		want bool
	}{{"{}", false}, {`{"usage_task_outcomes":true}`, true}, {"{}", true}, {`{"usage_task_outcomes":false}`, false}} {
		if got := put(v.body)["usage_task_outcomes"]; got != v.want {
			t.Fatalf("usage flag %v want %v", got, v.want)
		}
	}
	if _, err := s.setDispatchMode(t.Context(), json.RawMessage(`{"mode":"live","projects":["p"],"provider":"dispatch-policy"}`)); err == nil {
		t.Fatal("production accepted live")
	}
}

type dispatchReportStore struct{ *memStore }

func (s dispatchReportStore) ReadTodoRun(context.Context, string) (db.TodoRun, error) {
	return db.TodoRun{RunEpoch: 1}, nil
}
func (s dispatchReportStore) SettingWithRevision(ctx context.Context, k string, v any) (int64, bool, error) {
	ok, err := s.Setting(ctx, k, v)
	return 0, ok, err
}
func (s dispatchReportStore) CompareSettingRevision(ctx context.Context, k string, rev int64, v any) (int64, bool, error) {
	if !strings.HasPrefix(k, "assistant.dispatch_sample.") {
		return 0, false, nil
	}
	if ok, err := s.Setting(ctx, k, new(json.RawMessage)); ok || err != nil {
		return 1, false, err
	}
	return 1, true, s.PutSetting(ctx, k, v)
}
func TestDispatchRealSupervisionReports(t *testing.T) {
	s, _, todo := newSupervisedService(t)
	st := dispatchReportStore{memStoreOf(map[string][]byte{"assistant.dispatch_mode": []byte(`{"mode":"shadow","provider":"dispatch-policy"}`)})}
	s.setStore(func() Store { return st })
	a := todo.Agents[0]
	start := time.Now().UTC()
	for i := 0; i < 3; i++ {
		current, _ := s.todoNow(todo.ID)
		if _, err := s.reportNow(t.Context(), current, a.MachineID, a.SessionID, upReportProgress, "same private finding", nil, 1, 3, start.Add(time.Duration(i)*time.Second), true); err != nil {
			t.Fatal(err)
		}
	}
	result, err := dispatchcontrol.Samples(t.Context(), st)
	if err != nil || !strings.Contains(result, `"stall_samples":1`) || strings.Contains(result, "private") {
		t.Fatal(result, err)
	}
	current, _ := s.todoNow(todo.ID)
	if current.Supervision.Round != 0 || len(current.Agents) != 1 || current.Agents[0].SessionID != a.SessionID || current.WaitState != nil {
		t.Fatal("observation changed execution")
	}
}
