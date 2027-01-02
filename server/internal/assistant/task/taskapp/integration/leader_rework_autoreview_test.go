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

func TestLeaderManualReworkConfirmsOldAutoReviewRound(t *testing.T) {
	for _, tc := range []struct {
		name, state, outcome, errText, findings string
	}{
		{name: "blocking review", state: "blocking", outcome: "blocking", findings: "P1 auth token refresh race in auth.go"},
		{name: "failed review", state: "failed", outcome: "timed_out", errText: "review timeout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newDispositionFixture(t)
			fx.s = assistant.New(assistant.Options{
				Hub:     fx.hub,
				Devices: &legacyFindingsDevices{Devices: devices.New(devices.Options{}), hub: fx.hub},
				Store:   func() assistant.Store { return fx.store },
				Logf:    func(string, ...any) {},
			})
			now := time.Now().UTC().Truncate(time.Second)
			fx.hub.setSessions("box",
				proto.Session{SessionID: "lead_sess", MachineID: "box", Status: proto.StatusIdle, Cwd: "/code/app"},
				proto.Session{SessionID: "worker_sess", MachineID: "box", Status: proto.StatusIdle, Cwd: "/code/app"},
			)
			arRaw, err := json.Marshal(map[string]any{
				"id": "rv_leader", "state": tc.state, "work": now.Add(-10 * time.Minute).Format(time.RFC3339Nano), "round": 0,
				"machine_id": "box", "cwd": "/code/app", "launcher": "codex", "model": "gpt-5",
				"started_at": now.Add(-9 * time.Minute), "outcome": tc.outcome, "error": tc.errText,
				"findings": tc.findings, "worker_session_id": "worker_sess",
			})
			if err != nil {
				t.Fatal(err)
			}
			fx.seedTodo(db.TodoRow{ID: "todo_leader", Title: "Coordinate rollout", Origin: "conv1", CreatedAt: now.Add(-2 * time.Hour), UpdatedAt: now.Add(-2 * time.Hour)},
				&db.TodoSupervisionRow{TodoID: "todo_leader", Supervisor: "conv1", SupervisorSource: "manual", Reviews: json.RawMessage(`[]`), UpdatedAt: now.Add(-2 * time.Hour)})
			fx.seedTodo(db.TodoRow{ID: "todo_worker", Title: "Ship code fix", Notes: "Ship code fix", Origin: "box/lead_sess", CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour)},
				&db.TodoSupervisionRow{TodoID: "todo_worker", Supervisor: "box/lead_sess", SupervisorSource: "manual", State: "pending_review", DoneWhen: []string{"Ship code fix"}, Reviews: json.RawMessage(`[]`), AutoReview: arRaw, UpdatedAt: now.Add(-30 * time.Minute)})
			fx.store.mu.Lock()
			fx.store.agents = append(fx.store.agents,
				db.TodoAgentRow{TodoID: "todo_leader", MachineID: "box", SessionID: "lead_sess", Source: "leader", LinkedAt: now.Add(-2 * time.Hour)},
				db.TodoAgentRow{TodoID: "todo_worker", MachineID: "box", SessionID: "worker_sess", Source: "worker", Via: "todo_leader", LinkedAt: now.Add(-30 * time.Minute)},
			)
			fx.store.mu.Unlock()

			res := callAgentTool(t, fx.s, "box", "lead_sess", "task_review", json.RawMessage(
				`{"todo_id":"todo_worker","verdict":"rework","note":"Fix the review findings","checks":[{"criterion":"Ship code fix","met":true,"evidence":"Tests pass"}]}`))
			if res.IsError {
				t.Fatalf("leader manual rework refused: %+v", res)
			}
			persisted := func() map[string]any {
				fx.store.mu.Lock()
				defer fx.store.mu.Unlock()
				sup, ok := fx.store.sups["todo_worker"]
				if !ok || len(sup.AutoReview) == 0 {
					return nil
				}
				var doc map[string]any
				_ = json.Unmarshal(sup.AutoReview, &doc)
				return doc
			}
			waitUntil(t, "leader manual rework dispatch receipt", func() bool {
				doc := persisted()
				fx.store.mu.Lock()
				sup := fx.store.sups["todo_worker"]
				fx.store.mu.Unlock()
				return doc != nil && doc["rework_dispatched_at"] != nil && doc["rework_target_session"] == "worker_sess" && sup.State == "rework" && sup.Round == 1
			})
			fx.s.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: "worker_sess"})
			waitUntil(t, "leader manual rework worker turn confirmation", func() bool {
				doc := persisted()
				return doc != nil && doc["rework_started_at"] != nil
			})
			res = callAgentTool(t, fx.s, "box", "lead_sess", "task_review", json.RawMessage(
				`{"todo_id":"todo_worker","verdict":"accepted","note":"Verified after rework","checks":[{"criterion":"Ship code fix","met":true,"evidence":"Tests pass"}]}`))
			if text := toolResultText(res); res.IsError && (strings.Contains(text, "independent auto-review is blocking") || strings.Contains(text, "independent auto-review is failed")) {
				t.Fatalf("confirmed leader manual rework round did not supersede old auto-review: %s", text)
			}
		})
	}
}

// A leader passes a blocking auto-review with a follow-up on the same terms as any supervisor: linked, open and carrying
// the findings.
func TestLeaderAcceptsPastAutoReviewOnlyWithALinkedFollowUp(t *testing.T) {
	const finding = "P1 auth token refresh race in auth.go"
	for name, tc := range map[string]struct {
		partOf, notes string
		passes        bool
	}{
		"linked":           {partOf: "todo_worker", notes: finding, passes: true},
		"unlinked":         {notes: finding},
		"without findings": {partOf: "todo_worker", notes: "Documentation polish"},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newDispositionFixture(t)
			fx.s = assistant.New(assistant.Options{
				Hub:     fx.hub,
				Devices: &legacyFindingsDevices{Devices: devices.New(devices.Options{}), hub: fx.hub},
				Store:   func() assistant.Store { return fx.store },
				Logf:    func(string, ...any) {},
			})
			now := time.Now().UTC().Truncate(time.Second)
			fx.hub.setSessions("box",
				proto.Session{SessionID: "lead_sess", MachineID: "box", Status: proto.StatusIdle, Cwd: "/code/app"},
				proto.Session{SessionID: "worker_sess", MachineID: "box", Status: proto.StatusDone, Cwd: "/code/app"},
			)
			review, err := json.Marshal(map[string]any{
				"id": "rv_leader", "state": "blocking", "work": now.Add(-10 * time.Minute).Format(time.RFC3339Nano), "round": 0,
				"machine_id": "box", "cwd": "/code/app", "launcher": "codex", "model": "gpt-5",
				"started_at": now.Add(-9 * time.Minute), "outcome": "blocking", "findings": finding, "worker_session_id": "worker_sess",
			})
			if err != nil {
				t.Fatal(err)
			}
			fx.seedTodo(db.TodoRow{ID: "todo_leader", Title: "Coordinate rollout", Origin: "conv1", CreatedAt: now.Add(-2 * time.Hour), UpdatedAt: now.Add(-2 * time.Hour)},
				&db.TodoSupervisionRow{TodoID: "todo_leader", Supervisor: "conv1", SupervisorSource: "manual", Reviews: json.RawMessage(`[]`), UpdatedAt: now.Add(-2 * time.Hour)})
			fx.seedTodo(db.TodoRow{ID: "todo_worker", Title: "Ship code fix", Origin: "box/lead_sess", CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour)},
				&db.TodoSupervisionRow{TodoID: "todo_worker", Supervisor: "box/lead_sess", SupervisorSource: "manual", State: "pending_review", DoneWhen: []string{"Ship code fix"}, Reviews: json.RawMessage(`[]`), AutoReview: review, UpdatedAt: now.Add(-30 * time.Minute)})
			fx.seedTodo(db.TodoRow{ID: "todo_carrier", Title: "Next fix", Notes: tc.notes, PartOf: tc.partOf, Origin: "box/lead_sess", CreatedAt: now, UpdatedAt: now}, nil)
			fx.store.mu.Lock()
			fx.store.agents = append(fx.store.agents,
				db.TodoAgentRow{TodoID: "todo_leader", MachineID: "box", SessionID: "lead_sess", Source: "leader", LinkedAt: now.Add(-2 * time.Hour)},
				db.TodoAgentRow{TodoID: "todo_worker", MachineID: "box", SessionID: "worker_sess", Source: "worker", Via: "todo_leader", LinkedAt: now.Add(-30 * time.Minute)},
			)
			fx.store.mu.Unlock()
			args, _ := json.Marshal(map[string]any{
				"todo_id": "todo_worker", "verdict": "accepted", "note": "Verified; the race goes to the next fix",
				"deferred_scope": finding, "follow_up_todo_id": "todo_carrier",
				"checks": []map[string]any{{"criterion": "Ship code fix", "met": true, "evidence": "Tests pass"}},
			})
			res := callAgentTool(t, fx.s, "box", "lead_sess", "task_review", args)
			row, err := fx.store.GetTodo(t.Context(), "todo_worker")
			if err != nil || row == nil || res.IsError == tc.passes || (row.DoneAt != nil) != tc.passes {
				t.Fatalf("want passes=%v, got isErr=%v row=%+v err=%v: %s", tc.passes, res.IsError, row, err, toolResultText(res))
			}
			if !tc.passes && !strings.Contains(toolResultText(res), "independent auto-review") {
				t.Fatalf("refused for another reason: %s", toolResultText(res))
			}
		})
	}
}
