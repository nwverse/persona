//go:build !assistant_shard || assistant_task

package assistant

import (
	"encoding/json"
	"testing"
	"time"

	dc "github.com/nwverse/persona/server/internal/assistant/dispatchcontrol"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
)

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

func TestDispatchExistingArchitectureRole(t *testing.T) {
	tiers := map[string]models.ModelTier{"core": {Launcher: "a", Model: "default"}}
	if dispatchRole("complex_plan", "", tiers) != "" {
		t.Fatal("created absent preset")
	}
	tiers["architecture"] = models.ModelTier{Candidates: []models.TierCandidate{{Launcher: "a", Model: "first"}, {Launcher: "b", Model: "second"}}}
	for kind, want := range map[string]string{"complex_plan": "architecture", "architecture": "architecture", "plan": "core", "research": "core", "unknown": ""} {
		if got := dispatchRole(kind, "", tiers); got != want {
			t.Errorf("%s got %q", kind, got)
		}
	}
}

func TestDispatchEvidenceBounds(t *testing.T) {
	start := time.Unix(100, 0)
	end := start.Add(time.Minute)
	a := TodoAgent{MachineID: "box", SessionID: "sid", LinkedAt: start, ReleasedAt: &end}
	want := dc.Receipt{Request: "req", Model: "model", Effort: "high"}
	for _, tc := range []struct {
		at           time.Time
		source       string
		got          dc.Receipt
		valid, known bool
	}{
		{start, "header", want, true, true}, {end, "header", want, false, false},
		{start, "usage_event", dc.Receipt{Request: "other", Model: "model"}, true, false},
		{start, "session", want, true, false}, {start, "none", dc.Receipt{}, true, false},
	} {
		row, ok := dispatchEvidence(a, "todo", "attempt", "key", tc.at, want, tc.got, tc.source)
		if ok != tc.valid || (row["served_model"] != nil) != tc.known || row["request_id"] == "req" {
			t.Fatal(row)
		}
	}
}
