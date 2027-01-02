package integration_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

// parentCloseoutCaptureHub wraps readonlyFollowupHub to capture wakes delivered via session.send / session.send_once.
type parentCloseoutCaptureHub struct {
	*readonlyFollowupHub
	mu     sync.Mutex
	notify chan struct{}
	sends  []struct {
		session string
		text    string
	}
}

func (h *parentCloseoutCaptureHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == "session.send" || p.Method == "session.send_once" || p.Method == "assistant.send" {
		var body struct {
			SessionID string `json:"session_id"`
			Text      string `json:"text"`
		}
		if json.Unmarshal(p.Params, &body) == nil && body.Text != "" {
			h.mu.Lock()
			h.sends = append(h.sends, struct {
				session string
				text    string
			}{session: body.SessionID, text: body.Text})
			h.mu.Unlock()
			select {
			case h.notify <- struct{}{}:
			default:
			}
		}
		return json.RawMessage(`{"ok":true}`), nil
	}
	return h.readonlyFollowupHub.DeviceCall(ctx, p)
}

func (h *parentCloseoutCaptureHub) sentTexts(session string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, s := range h.sends {
		if s.session == session {
			out = append(out, s.text)
		}
	}
	return out
}

type childAcceptOutboxStore struct {
	*dispositionTestStore
	outboxMu sync.Mutex
	outbox   map[string]json.RawMessage
}

func (s *childAcceptOutboxStore) Setting(ctx context.Context, key string, dst any) (bool, error) {
	s.outboxMu.Lock()
	raw, ok := s.outbox[key]
	s.outboxMu.Unlock()
	if ok {
		return true, json.Unmarshal(raw, dst)
	}
	return s.dispositionTestStore.Setting(ctx, key, dst)
}

func (s *childAcceptOutboxStore) SettingsPrefix(_ context.Context, prefix string) (map[string]json.RawMessage, error) {
	s.outboxMu.Lock()
	defer s.outboxMu.Unlock()
	out := make(map[string]json.RawMessage)
	for k, v := range s.outbox {
		if strings.HasPrefix(k, prefix) {
			out[k] = append(json.RawMessage(nil), v...)
		}
	}
	return out, nil
}

func (s *childAcceptOutboxStore) UpdateSetting(_ context.Context, key string, fn func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	s.outboxMu.Lock()
	defer s.outboxMu.Unlock()
	cur := append(json.RawMessage(nil), s.outbox[key]...)
	next, err := fn(cur)
	if err != nil {
		return nil, err
	}
	if s.outbox == nil {
		s.outbox = map[string]json.RawMessage{}
	}
	s.outbox[key] = append(json.RawMessage(nil), next...)
	return append(json.RawMessage(nil), next...), nil
}

func newChildAcceptFixture(t *testing.T) (*dispositionFixture, *parentCloseoutCaptureHub) {
	t.Helper()
	t.Cleanup(assistant.SetSuperviseTimings(time.Millisecond, time.Millisecond, time.Millisecond))
	baseStore := newDispositionTestStore()
	store := &childAcceptOutboxStore{dispositionTestStore: baseStore}
	baseHub := &readonlyFollowupHub{
		cleanupTestHub: &cleanupTestHub{workspaceStartHub: newWorkspaceStartHub("/example/home", "/code/app")},
		items:          map[string][]proto.Item{},
	}
	baseHub.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant"},
	)
	hub := &parentCloseoutCaptureHub{readonlyFollowupHub: baseHub, notify: make(chan struct{}, 8)}
	if err := store.PutSetting(t.Context(), "assistant", map[string]any{
		"machine_id":   "server",
		"main":         "conv1",
		"tasks_kernel": true,
	}); err != nil {
		t.Fatal(err)
	}
	s := newService(assistant.Options{
		Hub:     hub,
		Devices: &legacyFindingsDevices{Devices: devices.New(devices.Options{}), hub: baseHub},
		Store:   func() assistant.Store { return store },
		Logf:    t.Logf,
	})
	return &dispositionFixture{t: t, s: s, store: baseStore, hub: baseHub}, hub
}

func waitForParentCloseoutWake(t *testing.T, hub *parentCloseoutCaptureHub, session string, wantSubstrings ...string) string {
	t.Helper()
	timer := time.NewTimer(4 * time.Second)
	defer timer.Stop()
	for {
		for _, text := range hub.sentTexts(session) {
			if !strings.Contains(text, "signal="+supervisequeue.SigParentCloseout) {
				continue
			}
			matched := true
			for _, want := range wantSubstrings {
				if !strings.Contains(text, want) {
					matched = false
					break
				}
			}
			if matched {
				return text
			}
		}
		select {
		case <-hub.notify:
		case <-timer.C:
			t.Fatalf("timed out waiting for parent_closeout wake on %s containing %v; got %q", session, wantSubstrings, hub.sentTexts(session))
			return ""
		}
	}
}

// TestChildAcceptWithoutFollowUpReevaluatesOpenParent verifies that accepting children while
// the parent stays open succeeds without continuation_required, keeps remaining parent work visible,
// and re-evaluates the parent via evaluateParentCloseoutForChild after the last child closes.
func TestChildAcceptWithoutFollowUpReevaluatesOpenParent(t *testing.T) {
	fx, capture := newChildAcceptFixture(t)
	now := time.Now().UTC().Truncate(time.Second)

	fx.seedTodo(db.TodoRow{
		ID:        "todo_root",
		Title:     "Ship release milestone",
		Notes:     "Remaining parent work: publish release notes and run final verification.",
		Origin:    "conv1",
		CreatedAt: now.Add(-time.Hour),
		UpdatedAt: now.Add(-time.Hour),
	}, &db.TodoSupervisionRow{
		TodoID:     "todo_root",
		Supervisor: "conv1",
		State:      "pending_review",
		Reviews:    json.RawMessage(`[]`),
		UpdatedAt:  now.Add(-time.Hour),
	})
	for _, id := range []string{"todo_child_1", "todo_child_2"} {
		fx.seedTodo(db.TodoRow{
			ID:        id,
			Title:     "Step " + id,
			PartOf:    "todo_root",
			Origin:    "conv1",
			CreatedAt: now.Add(-30 * time.Minute),
			UpdatedAt: now.Add(-30 * time.Minute),
		}, &db.TodoSupervisionRow{
			TodoID:     id,
			Supervisor: "conv1",
			State:      "pending_review",
			Reviews:    json.RawMessage(`[]`),
			UpdatedAt:  now.Add(-30 * time.Minute),
		})
	}

	// Accept the first child without any follow-up fields while parent and sibling remain open.
	res1 := fx.tool("conv1", "task_review", map[string]any{
		"todo_id": "todo_child_1",
		"verdict": "accepted",
		"note":    "First step verified.",
	})
	if res1.IsError {
		t.Fatalf("first child accept without follow-up refused: %s", toolResultText(res1))
	}
	if row, err := fx.store.GetTodo(t.Context(), "todo_child_1"); err != nil || row == nil || row.DoneAt == nil {
		t.Fatalf("first child was not closed: %+v err=%v", row, err)
	}
	if root, err := fx.store.GetTodo(t.Context(), "todo_root"); err != nil || root == nil || root.DoneAt != nil {
		t.Fatalf("parent should remain open after first child: %+v err=%v", root, err)
	}
	for _, text := range capture.sentTexts("conv1") {
		if strings.Contains(text, "signal="+supervisequeue.SigParentCloseout) {
			t.Fatalf("premature parent_closeout wake while second child is still open: %s", text)
		}
	}

	// Accept the LAST child without any follow-up fields while the parent is still open.
	res2 := fx.tool("conv1", "task_review", map[string]any{
		"todo_id": "todo_child_2",
		"verdict": "accepted",
		"note":    "Second step verified.",
	})
	if res2.IsError {
		t.Fatalf("last child accept without follow-up refused: %s", toolResultText(res2))
	}
	if row, err := fx.store.GetTodo(t.Context(), "todo_child_2"); err != nil || row == nil || row.DoneAt == nil {
		t.Fatalf("second child was not closed: %+v err=%v", row, err)
	}
	// Parent stays open with its remaining work visible, and parent closeout re-evaluation wakes main.
	root, err := fx.store.GetTodo(t.Context(), "todo_root")
	if err != nil || root == nil || root.DoneAt != nil {
		t.Fatalf("parent should stay open for supervisor closeout: %+v err=%v", root, err)
	}
	if !strings.Contains(root.Notes, "Remaining parent work") {
		t.Fatalf("parent remaining work notes lost: %q", root.Notes)
	}
	waitForParentCloseoutWake(t, capture, "conv1",
		"todo_root", "Step todo_child_1", "Step todo_child_2", "Remaining parent work")
}

// TestOptionalFollowUpCombinationsAcceptWithoutRefusal verifies that legacy and incomplete
// deferred_scope / follow_up_todo_id / follow_up_mode combinations never refuse acceptance,
// record valid fields, clear invalid modes, and add factual receipt notes when incomplete.
func TestOptionalFollowUpCombinationsAcceptWithoutRefusal(t *testing.T) {
	for _, policy := range []string{"guided", "autonomous"} {
		t.Run(policy, func(t *testing.T) {
			cases := []struct {
				name             string
				verdict          string
				args             map[string]any
				wantScope        string
				wantFollowUpID   string
				wantMode         string
				wantReceiptSub   string
				absentReceiptSub string
			}{
				{
					name:           "deferred_scope_alone",
					verdict:        "accepted",
					args:           map[string]any{"deferred_scope": "Run release benchmarks later"},
					wantScope:      "Run release benchmarks later",
					wantReceiptSub: "without a linked follow_up_todo_id",
				},
				{
					name:             "follow_up_pointing_to_parent",
					verdict:          "accepted",
					args:             map[string]any{"deferred_scope": "Finish parent rollout", "follow_up_todo_id": "todo_parent"},
					wantScope:        "Finish parent rollout",
					wantFollowUpID:   "todo_parent",
					absentReceiptSub: "not linked",
				},
				{
					name:             "follow_up_id_alone_without_deferred_scope",
					verdict:          "accepted",
					args:             map[string]any{"follow_up_todo_id": "todo_sibling"},
					wantFollowUpID:   "todo_sibling",
					absentReceiptSub: "Note:",
				},
				{
					name:           "scheduled_mode_without_due_time_reminds_instead_of_refusing",
					verdict:        "accepted",
					args:           map[string]any{"deferred_scope": "Follow up next week", "follow_up_todo_id": "todo_sibling", "follow_up_mode": taskapp.FollowUpModeScheduled},
					wantScope:      "Follow up next week",
					wantFollowUpID: "todo_sibling",
					wantMode:       taskapp.FollowUpModeScheduled,
					wantReceiptSub: "no reminder/due time or active wait yet",
				},
				{
					name:           "decide_mode_without_follow_up_id",
					verdict:        "accepted",
					args:           map[string]any{"follow_up_mode": taskapp.FollowUpModeDecide},
					wantReceiptSub: "follow_up_mode decide was not recorded without a follow_up_todo_id",
				},
				{
					name:           "decide_mode_without_a_decision_is_not_recorded",
					verdict:        "accepted",
					args:           map[string]any{"deferred_scope": "Ask about the rollout", "follow_up_todo_id": "todo_sibling", "follow_up_mode": taskapp.FollowUpModeDecide},
					wantScope:      "Ask about the rollout",
					wantFollowUpID: "todo_sibling",
					wantReceiptSub: "follow_up_mode decide was not recorded",
				},
				{
					name:           "missing_follow_up_id_reminds",
					verdict:        "accepted",
					args:           map[string]any{"deferred_scope": "Track later", "follow_up_todo_id": "todo_does_not_exist"},
					wantScope:      "Track later",
					wantFollowUpID: "todo_does_not_exist",
					wantReceiptSub: `follow_up_todo_id "todo_does_not_exist" was not found`,
				},
				{
					name:           "unlinked_follow_up_reminds",
					verdict:        "accepted",
					args:           map[string]any{"deferred_scope": "Track elsewhere", "follow_up_todo_id": "todo_unlinked"},
					wantScope:      "Track elsewhere",
					wantFollowUpID: "todo_unlinked",
					wantReceiptSub: `follow_up_todo_id "todo_unlinked" is not linked`,
				},
				{
					name:           "closed_follow_up_reminds",
					verdict:        "accepted",
					args:           map[string]any{"deferred_scope": "Already done", "follow_up_todo_id": "todo_closed_sibling"},
					wantScope:      "Already done",
					wantFollowUpID: "todo_closed_sibling",
					wantReceiptSub: `follow_up_todo_id "todo_closed_sibling" is already closed`,
				},
				{
					name:           "unknown_follow_up_mode_cleared_and_noted",
					verdict:        "accepted",
					args:           map[string]any{"deferred_scope": "Track later", "follow_up_todo_id": "todo_sibling", "follow_up_mode": "later"},
					wantScope:      "Track later",
					wantFollowUpID: "todo_sibling",
					wantMode:       "",
					wantReceiptSub: `unrecognized follow_up_mode "later" was ignored`,
				},
				{
					name:           "non_accepted_verdict_ignores_follow_up_fields",
					verdict:        "cancelled",
					args:           map[string]any{"deferred_scope": "Not needed", "follow_up_todo_id": "todo_sibling", "follow_up_mode": taskapp.FollowUpModeScheduled},
					wantReceiptSub: "apply to accepted reviews only and were ignored",
				},
			}

			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					fx := newDispositionFixture(t)
					fx.setPolicy(policy)
					now := time.Now().UTC().Truncate(time.Second)
					fx.seedTodo(db.TodoRow{ID: "todo_parent", Title: "Parent", Origin: "conv1"}, nil)
					fx.seedTodo(db.TodoRow{ID: "todo_step", Title: "Step", PartOf: "todo_parent", Origin: "conv1"}, &db.TodoSupervisionRow{
						TodoID: "todo_step", Supervisor: "conv1", State: "pending_review", Reviews: json.RawMessage(`[]`),
					})
					fx.seedTodo(db.TodoRow{ID: "todo_sibling", Title: "Sibling", PartOf: "todo_parent", Origin: "conv1"}, nil)
					fx.seedTodo(db.TodoRow{ID: "todo_unlinked", Title: "Unlinked", Origin: "conv1"}, nil)
					fx.seedTodo(db.TodoRow{ID: "todo_closed_sibling", Title: "Closed sibling", PartOf: "todo_parent", Origin: "conv1", DoneAt: &now, DoneBy: db.DoneByReview}, nil)

					payload := map[string]any{
						"todo_id": "todo_step",
						"verdict": tc.verdict,
						"note":    "Reviewed step.",
					}
					for k, v := range tc.args {
						payload[k] = v
					}
					res := fx.tool("conv1", "task_review", payload)
					if res.IsError {
						t.Fatalf("expected non-refusal, got error: %s", toolResultText(res))
					}
					text := toolResultText(res)
					if tc.wantReceiptSub != "" && !strings.Contains(text, tc.wantReceiptSub) {
						t.Fatalf("receipt missing %q:\n%s", tc.wantReceiptSub, text)
					}
					if tc.absentReceiptSub != "" && strings.Contains(text, tc.absentReceiptSub) {
						t.Fatalf("receipt unexpectedly contained %q:\n%s", tc.absentReceiptSub, text)
					}
					if row, err := fx.store.GetTodo(t.Context(), "todo_step"); err != nil || row == nil || row.DoneAt == nil {
						t.Fatalf("step was not closed: %+v err=%v", row, err)
					}
					fx.store.mu.Lock()
					sup := fx.store.sups["todo_step"]
					fx.store.mu.Unlock()
					var reviews []struct {
						DeferredScope  string `json:"deferred_scope"`
						FollowUpTodoID string `json:"follow_up_todo_id"`
						FollowUpMode   string `json:"follow_up_mode"`
					}
					if err := json.Unmarshal(sup.Reviews, &reviews); err != nil || len(reviews) == 0 {
						t.Fatalf("saved reviews decode error=%v reviews=%s", err, string(sup.Reviews))
					}
					last := reviews[len(reviews)-1]
					if last.DeferredScope != tc.wantScope || last.FollowUpTodoID != tc.wantFollowUpID || last.FollowUpMode != tc.wantMode {
						t.Fatalf("persisted follow-up = %+v, want (%q, %q, %q)", last, tc.wantScope, tc.wantFollowUpID, tc.wantMode)
					}
				})
			}
		})
	}
}

// TestLeaderChildAcceptAndOptionalFollowUp verifies that task leaders can accept child workers
// without continuation_required while the parent stays open, pass optional follow-up fields
// (complete or incomplete) without refusal, and trigger parent closeout re-evaluation.
func TestLeaderChildAcceptAndOptionalFollowUp(t *testing.T) {
	fx, capture := newChildAcceptFixture(t)
	now := time.Now().UTC().Truncate(time.Second)

	fx.hub.setSessions("box",
		proto.Session{SessionID: "lead_sess", MachineID: "box", Status: proto.StatusIdle, Cwd: "/code/app"},
		proto.Session{SessionID: "w1_sess", MachineID: "box", Status: proto.StatusDone, Cwd: "/code/app"},
		proto.Session{SessionID: "w2_sess", MachineID: "box", Status: proto.StatusDone, Cwd: "/code/app"},
		proto.Session{SessionID: "w3_sess", MachineID: "box", Status: proto.StatusDone, Cwd: "/code/app"},
	)
	fx.seedTodo(db.TodoRow{
		ID:        "todo_leader",
		Title:     "Coordinate rollout",
		Origin:    "conv1",
		CreatedAt: now.Add(-2 * time.Hour),
		UpdatedAt: now.Add(-2 * time.Hour),
	}, &db.TodoSupervisionRow{
		TodoID:           "todo_leader",
		Supervisor:       "conv1",
		SupervisorSource: "manual",
		Reviews:          json.RawMessage(`[]`),
		UpdatedAt:        now.Add(-2 * time.Hour),
	})
	fx.seedTodo(db.TodoRow{
		ID:        "todo_matter_root",
		Title:     "Leader milestone parent",
		Notes:     "Remaining milestone review after workers finish.",
		Origin:    "conv1",
		CreatedAt: now.Add(-2 * time.Hour),
		UpdatedAt: now.Add(-2 * time.Hour),
	}, &db.TodoSupervisionRow{
		TodoID:     "todo_matter_root",
		Supervisor: "conv1",
		State:      "pending_review",
		Reviews:    json.RawMessage(`[]`),
		UpdatedAt:  now.Add(-2 * time.Hour),
	})
	for _, w := range []struct{ id, title, partOf string }{
		{"todo_w1", "Worker step 1", "todo_matter_root"},
		{"todo_w2", "Worker step 2", "todo_matter_root"},
		{"todo_w3", "Standalone worker", ""},
	} {
		fx.seedTodo(db.TodoRow{
			ID:        w.id,
			Title:     w.title,
			PartOf:    w.partOf,
			Origin:    "box/lead_sess",
			CreatedAt: now.Add(-time.Hour),
			UpdatedAt: now.Add(-time.Hour),
		}, &db.TodoSupervisionRow{
			TodoID:           w.id,
			Supervisor:       "box/lead_sess",
			SupervisorSource: "manual",
			State:            "pending_review",
			Reviews:          json.RawMessage(`[]`),
			UpdatedAt:        now.Add(-30 * time.Minute),
		})
	}
	fx.store.mu.Lock()
	fx.store.agents = append(fx.store.agents,
		db.TodoAgentRow{TodoID: "todo_leader", MachineID: "box", SessionID: "lead_sess", Source: "leader", LinkedAt: now.Add(-2 * time.Hour)},
		db.TodoAgentRow{TodoID: "todo_w1", MachineID: "box", SessionID: "w1_sess", Source: "worker", Via: "todo_leader", LinkedAt: now.Add(-30 * time.Minute)},
		db.TodoAgentRow{TodoID: "todo_w2", MachineID: "box", SessionID: "w2_sess", Source: "worker", Via: "todo_leader", LinkedAt: now.Add(-30 * time.Minute)},
		db.TodoAgentRow{TodoID: "todo_w3", MachineID: "box", SessionID: "w3_sess", Source: "worker", Via: "todo_leader", LinkedAt: now.Add(-30 * time.Minute)},
	)
	fx.store.mu.Unlock()

	// 1. Leader accepts first child worker with no follow-up while parent is open.
	res1 := callAgentTool(t, fx.s, "box", "lead_sess", "task_review", json.RawMessage(
		`{"todo_id":"todo_w1","verdict":"accepted","note":"Worker 1 done"}`))
	if res1.IsError {
		t.Fatalf("leader first child accept refused: %s", toolResultText(res1))
	}

	// 2. Leader accepts last child worker pointing follow_up_todo_id at the parent with scheduled mode (no due time).
	res2 := callAgentTool(t, fx.s, "box", "lead_sess", "task_review", json.RawMessage(
		`{"todo_id":"todo_w2","verdict":"accepted","note":"Worker 2 done","deferred_scope":"Verify milestone","follow_up_todo_id":"todo_matter_root","follow_up_mode":"scheduled"}`))
	if res2.IsError {
		t.Fatalf("leader last child accept with parent follow-up refused: %s", toolResultText(res2))
	}
	text2 := toolResultText(res2)
	if !strings.Contains(text2, "no reminder/due time or active wait yet") || strings.Contains(text2, "not linked") {
		t.Fatalf("unexpected leader receipt for parent scheduled follow-up: %s", text2)
	}
	fx.store.mu.Lock()
	sup2 := fx.store.sups["todo_w2"]
	fx.store.mu.Unlock()
	var reviews2 []struct {
		DeferredScope  string `json:"deferred_scope"`
		FollowUpTodoID string `json:"follow_up_todo_id"`
		FollowUpMode   string `json:"follow_up_mode"`
	}
	if err := json.Unmarshal(sup2.Reviews, &reviews2); err != nil || len(reviews2) == 0 {
		t.Fatalf("leader reviews2 decode error=%v raw=%s", err, string(sup2.Reviews))
	}
	if last := reviews2[len(reviews2)-1]; last.DeferredScope != "Verify milestone" || last.FollowUpTodoID != "todo_matter_root" || last.FollowUpMode != taskapp.FollowUpModeScheduled {
		t.Fatalf("leader follow-up fields not persisted: %+v", last)
	}
	// Parent closeout re-evaluation fires for todo_matter_root after both leader children close.
	waitForParentCloseoutWake(t, capture, "conv1",
		"todo_matter_root", "Worker step 1", "Worker step 2", "Remaining milestone review")

	// 3. Leader accepts with missing follow-up ID and invalid mode -> succeeds with receipt notes, invalid mode cleared.
	res3 := callAgentTool(t, fx.s, "box", "lead_sess", "task_review", json.RawMessage(
		`{"todo_id":"todo_w3","verdict":"accepted","note":"Worker 3 done","follow_up_todo_id":"todo_missing","follow_up_mode":"bogus"}`))
	if res3.IsError {
		t.Fatalf("leader accept with missing follow-up/invalid mode refused: %s", toolResultText(res3))
	}
	text3 := toolResultText(res3)
	if !strings.Contains(text3, `unrecognized follow_up_mode "bogus" was ignored`) || !strings.Contains(text3, `follow_up_todo_id "todo_missing" was not found`) {
		t.Fatalf("leader receipt missing reminders: %s", text3)
	}
	fx.store.mu.Lock()
	sup3 := fx.store.sups["todo_w3"]
	fx.store.mu.Unlock()
	var reviews3 []struct {
		FollowUpTodoID string `json:"follow_up_todo_id"`
		FollowUpMode   string `json:"follow_up_mode"`
	}
	if err := json.Unmarshal(sup3.Reviews, &reviews3); err != nil || len(reviews3) == 0 {
		t.Fatalf("leader reviews3 decode error=%v raw=%s", err, string(sup3.Reviews))
	}
	if last := reviews3[len(reviews3)-1]; last.FollowUpTodoID != "todo_missing" || last.FollowUpMode != "" {
		t.Fatalf("leader invalid follow_up_mode was not cleared: %+v", last)
	}
}
