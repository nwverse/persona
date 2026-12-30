package integration_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

// Two quality-attributed reworks in one acceptance cycle: the supervisor receipt
// only carries the design-review reminder on the second, and the agent receives
// the root-cause decision template. The reminder is advice, never a block.
func TestQualityReworkReminderFromTaskReview(t *testing.T) {
	s, hub, id, worker := setupSupervisedStaleEnv(t, `{"verdict":"done","reason":"done"}`)

	review := func(quality bool) string {
		t.Helper()
		args := map[string]any{"todo_id": id, "verdict": "rework", "note": "Criterion still fails."}
		if quality {
			args["rework_kind"] = "substantive_new"
			args["quality_defect"] = true
		}
		text, err := runToolOn(t, s, "server", "main0001", "task_review", args)
		if err != nil {
			t.Fatalf("rework refused: %v", err)
		}
		return text
	}

	first := review(true)
	if strings.Contains(first, "overall design") {
		t.Fatalf("first quality failure must not remind:\n%s", first)
	}

	second := review(true)
	if !strings.Contains(second, "overall design") || !strings.Contains(second, "single-point") {
		t.Fatalf("second quality failure must remind the supervisor:\n%s", second)
	}

	hub.mu.Lock()
	sends := append([]map[string]any(nil), hub.sends...)
	hub.mu.Unlock()
	if len(sends) == 0 {
		t.Fatal("no rework text was sent to the worker")
	}
	var last string
	for _, m := range sends {
		if sid, _ := m["session_id"].(string); sid == worker {
			if text, ok := m["text"].(string); ok {
				last = text
			}
		}
	}
	if last == "" {
		t.Fatalf("no send to worker %q: %+v", worker, sends)
	}
	for _, want := range []string{
		"先写依据", "单点遗漏直接修", "设计问题查同类再改", "超范围报主管",
		"每条验收标准给证据", "PR、CI、截图、线上命令和输出", "做不到说明原因、谁决定",
	} {
		if !strings.Contains(last, want) {
			t.Fatalf("agent rework template missing %q:\n%s", want, last)
		}
	}
}

// The task-leader receipt carries the same reminder: both supervision routes share
// the cycle count computed from the review ledger.
func TestQualityReworkReminderForTaskLeader(t *testing.T) {
	fx := newDispositionFixture(t)
	fx.s = assistant.New(assistant.Options{
		Hub:     fx.hub,
		Devices: &legacyFindingsDevices{Devices: devices.New(devices.Options{}), hub: fx.hub},
		Store:   func() assistant.Store { return fx.store },
		Logf:    func(string, ...any) {},
	})
	const id = "todo_worker_quality"
	now := time.Now().UTC()
	fx.seedTodo(db.TodoRow{ID: "todo_leader_quality", Title: "Coordinate", Origin: "conv1", CreatedAt: now.Add(-2 * time.Hour), UpdatedAt: now.Add(-2 * time.Hour)},
		&db.TodoSupervisionRow{TodoID: "todo_leader_quality", Supervisor: "conv1", SupervisorSource: "manual", Reviews: json.RawMessage(`[]`), UpdatedAt: now.Add(-2 * time.Hour)})
	fx.seedTodo(db.TodoRow{ID: id, Title: "Ship fix", Origin: "box/lead_sess", CreatedAt: now.Add(-time.Hour), UpdatedAt: now},
		&db.TodoSupervisionRow{TodoID: id, Supervisor: "box/lead_sess", SupervisorSource: "manual", State: "pending_review", DoneWhen: []string{"tests pass"}, Reviews: json.RawMessage(`[]`), UpdatedAt: now})
	fx.store.mu.Lock()
	fx.store.agents = append(fx.store.agents,
		db.TodoAgentRow{TodoID: "todo_leader_quality", MachineID: "box", SessionID: "lead_sess", Source: "leader", LinkedAt: now.Add(-2 * time.Hour)},
		db.TodoAgentRow{TodoID: id, MachineID: "box", SessionID: "worker_sess", Source: "worker", Via: "todo_leader_quality", LinkedAt: now.Add(-time.Hour)},
	)
	fx.store.mu.Unlock()
	fx.hub.setSessions("box",
		proto.Session{SessionID: "lead_sess", MachineID: "box", Status: proto.StatusIdle, Cwd: "/code/app"},
		proto.Session{SessionID: "worker_sess", MachineID: "box", Status: proto.StatusIdle, Cwd: "/code/app"},
	)

	review := func() string {
		t.Helper()
		res := callAgentTool(t, fx.s, "box", "lead_sess", "task_review", json.RawMessage(
			`{"todo_id":"`+id+`","verdict":"rework","rework_kind":"substantive_new","quality_defect":true,"note":"Criterion fails"}`))
		if res.IsError {
			t.Fatalf("leader rework refused: %s", toolResultText(res))
		}
		return toolResultText(res)
	}
	if first := review(); strings.Contains(first, "overall design") {
		t.Fatalf("first leader quality failure must not remind:\n%s", first)
	}
	if second := review(); !strings.Contains(second, "overall design") || !strings.Contains(second, "single-point") {
		t.Fatalf("second leader quality failure must remind:\n%s", second)
	}
}
