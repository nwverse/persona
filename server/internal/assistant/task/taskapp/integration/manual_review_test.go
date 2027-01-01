package integration_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/manualreview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

type reviewSlotStore struct{ *waitUntilIntegrationStore }

func (s *reviewSlotStore) LinkTodoReviewer(_ context.Context, id, mid, sid, title, cwd, agent, via string, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.agents = append(s.agents, db.TodoAgentRow{TodoID: id, MachineID: mid, SessionID: sid, Source: "review", Via: via, LinkedAt: at, ReleasedAt: &at, Cwd: cwd, Title: title, Agent: agent})
	return nil
}

type reviewSlotHub struct {
	*waitUntilIntegrationHub
	stops int
}

func (h *reviewSlotHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	switch p.Method {
	case "session.stop", "session.close":
		h.mu.Lock()
		h.stops++
		h.mu.Unlock()
	case assistantwire.DeviceSessionStart:
		var params map[string]any
		if err := json.Unmarshal(p.Params, &params); err != nil {
			return nil, err
		}
		h.mu.Lock()
		h.starts = append(h.starts, params)
		h.mu.Unlock()
		return json.RawMessage(`{"session":{"session_id":"review01","machine_id":"box","agent":"claude","status":"working","cwd":"/code/app"}}`), nil
	}
	return h.waitUntilIntegrationHub.DeviceCall(ctx, p)
}

type reviewSlotDevices struct {
	*waitUntilDevices
	reviewer *reviewSlotHub
}

func (d *reviewSlotDevices) Canonical(id string) string {
	if id == "box-alias" {
		return "box"
	}
	return id
}

func (d *reviewSlotDevices) CallNode(ctx context.Context, mid, method string, params json.RawMessage) (json.RawMessage, error) {
	return d.reviewer.DeviceCall(ctx, assistant.DeviceCall{Device: mid, Method: method, Params: params})
}

func TestManualReviewOriginalTask(t *testing.T) {
	for _, parked := range []bool{false, true} {
		t.Run(map[bool]string{false: "active", true: "parked"}[parked], func(t *testing.T) {
			initial, base, store, id := setupWaitUntilEnv(t)
			initial.Close()
			st := &reviewSlotStore{store}
			if parked {
				st.mu.Lock()
				row := st.sups[id]
				row.State = book.ReviewParked
				row.Reviews, _ = json.Marshal([]book.TaskReview{{Verdict: book.ReviewParked, At: time.Now().UTC(), Until: time.Now().Add(time.Hour)}})
				st.sups[id] = row
				st.mu.Unlock()
			}
			if err := st.PutSetting(t.Context(), manualreview.Key, "enforce"); err != nil {
				t.Fatal(err)
			}
			h := &reviewSlotHub{waitUntilIntegrationHub: base}
			h.devices[1].ClaudeVersion = "2.1.0"
			s := newService(assistant.Options{Hub: h, Devices: &reviewSlotDevices{newWaitUntilDevices(base), h}, Store: func() assistant.Store { return st }, Logf: t.Logf})
			defer s.Close()
			task := map[string]any{"task_type": "review", "machine": "box", "workspace": "none", "cwd": "/code/app", "title": "Independent review", "prompt": "Inspect the change", "done_when": []string{"Check shutdown safety"}, "role": "worker", "why": "Local checkout", "permission": "bypassPermissions", "capability": "full"}
			plan := map[string]any{"tasks": []any{task}}
			if text, err := runToolJSON(t, s, "lead0001", "task_plan", plan); err == nil || !strings.Contains(text, manualreview.RequiresParent) {
				t.Fatalf("parent gate: %s, %v", text, err)
			}
			task["todo_id"] = id
			task["session_id"] = "wrk00001"
			if text, err := runToolJSON(t, s, "lead0001", "task_plan", plan); err == nil || !strings.Contains(text, "fresh session") {
				t.Fatalf("session reuse: %s %v", text, err)
			}
			delete(task, "session_id")
			text, err := runToolJSON(t, s, "lead0001", "task_plan", plan)
			if err != nil || !strings.Contains(text, "Independent read-only review started") {
				t.Fatalf("start: %s, %v", text, err)
			}
			if text, err = runToolJSON(t, s, "lead0001", "task_plan", plan); err == nil || !strings.Contains(text, "REVIEW_SLOT_BUSY") {
				t.Fatalf("second review: %s %v", text, err)
			}
			h.mu.Lock()
			if h.stops != 0 || len(h.starts) != 1 {
				h.mu.Unlock()
				t.Fatal("expected a single start and no stops")
			}
			params := h.starts[0]
			h.mu.Unlock()
			if params["enforce_readonly"] != true || params["resume_session_id"] != nil || !strings.Contains(params["prompt"].(string), "Check shutdown safety") {
				t.Fatalf("launch: %+v", params)
			}
			st.mu.Lock()
			agents := append([]db.TodoAgentRow(nil), st.agents...)
			v := book.SupervisionFromRow(st.sups[id])
			st.mu.Unlock()
			if len(agents) != 2 || agents[0].ReleasedAt != nil || agents[1].ReleasedAt == nil || agents[1].Source != "review" || len(v.ReviewSlots) != 1 || agents[1].Via != book.ManualVia+v.ReviewSlots[0].ID || parked && v.State != book.ReviewParked {
				t.Fatalf("ownership: %+v %+v", agents, v)
			}
			if err = st.PutSetting(t.Context(), manualreview.Key, "off"); err != nil {
				t.Fatal(err)
			}
			res := callAgentTool(t, s, "box-alias", "review01", "report_to_supervisor", json.RawMessage(`{"kind":"done","text":"REWORK\nFix shutdown handling"}`))
			if res.IsError {
				t.Fatalf("report: %+v", res.Content)
			}
			st.mu.Lock()
			v = book.SupervisionFromRow(st.sups[id])
			st.mu.Unlock()
			if len(v.ReviewSlots) != 1 || v.ReviewSlots[0].Verdict != "rework" {
				t.Fatalf("report: %+v %+v", res.Content, v.ReviewSlots)
			}
			text, err = runToolJSON(t, s, "lead0001", "task_review", map[string]any{"todo_id": id, "verdict": "rework", "note": "Fix shutdown handling"})
			if err != nil {
				t.Fatalf("rework: %s, %v", text, err)
			}
			h.mu.Lock()
			defer h.mu.Unlock()
			if len(h.sends) < 2 || h.sends[len(h.sends)-1]["session_id"] != "wrk00001" || len(h.starts) != 1 || h.stops != 0 {
				t.Fatalf("expected author rework: %+v", h.sends)
			}
		})
	}
}

func TestManualReviewShadowReceiptAndEnforcement(t *testing.T) {
	s, _, st, id := setupWaitUntilEnv(t)
	defer s.Close()
	task := map[string]any{"task_type": "review", "machine": "box", "workspace": "none", "cwd": "/code/app", "title": "Check shutdown", "prompt": "Inspect the change", "done_when": []string{"Shutdown checked"}, "role": "worker", "why": "Local checkout", "owner_step": "irreversible", "readonly": true}
	plan := map[string]any{"tasks": []any{task}}
	if err := st.PutSetting(t.Context(), manualreview.Key, "shadow"); err != nil {
		t.Fatal(err)
	}
	text, err := runToolJSON(t, s, "lead0001", "task_plan", plan)
	if err != nil || !strings.Contains(text, manualreview.RequiresParent) || !strings.Contains(text, "shadow") {
		t.Fatalf("shadow: %s, %v", text, err)
	}
	if err = st.PutSetting(t.Context(), manualreview.Key, "enforce"); err != nil {
		t.Fatal(err)
	}
	task["distinct_from"] = []map[string]string{{"todo_id": id, "reason": "Independent review"}}
	for _, tc := range []struct{ kind, scope, code string }{
		{"review", "", manualreview.RequiresParent},
		{"review", manualreview.External, manualreview.RequiresParent},
		{"research", "", manualreview.Disguised},
	} {
		task["task_type"], task["review_scope"], task["goal"] = tc.kind, tc.scope, "Independent code review"
		text, err = runToolJSON(t, s, "lead0001", "task_plan", plan)
		if err == nil || !strings.Contains(text, tc.code) {
			t.Fatalf("%s: %s %v", tc.kind, text, err)
		}
	}
}

// The parent check sees effective read-only intent even when the caller leaves
// the boolean false. Exercise both the warning receipt and the hard refusal.
func TestManualReviewImplicitReadonly(t *testing.T) {
	for _, tc := range []struct{ field, value string }{
		{"permission", "plan"}, {"capability", "readonly"}, {"tier", "guarded"},
	} {
		t.Run(tc.field, func(t *testing.T) {
			initial, hub, store, id := setupWaitUntilEnv(t)
			initial.Close()
			hub.devices[1].ClaudeVersion = "2.1.0"
			st := &reviewSlotStore{store}
			s := newService(assistant.Options{Hub: hub, Devices: newWaitUntilDevices(hub), Store: func() assistant.Store { return st }, Logf: t.Logf})
			defer s.Close()
			if tc.field == "tier" {
				profiles := models.ModelProfiles{Revision: 1, Profiles: []models.ModelProfile{{ID: "test", Name: "Test", Tiers: map[string]models.ModelTier{
					"guarded": {Launcher: "claude", Readonly: true},
				}}}}
				if err := st.PutSetting(t.Context(), models.ModelProfilesKey, profiles); err != nil {
					t.Fatal(err)
				}
				if err := st.PutSetting(t.Context(), models.ModelProfileStateKey, models.ModelProfileState{Active: "test"}); err != nil {
					t.Fatal(err)
				}
			}
			task := map[string]any{"task_type": "research", "machine": "box", "workspace": "none", "cwd": "/code/app", "title": "Independent code review", "prompt": "Inspect the change on " + id, "done_when": []string{"Shutdown checked"}, "role": "worker", "why": "Local checkout", "owner_step": "irreversible", "readonly": false, tc.field: tc.value}
			plan := map[string]any{"tasks": []any{task}}
			for _, mode := range []string{"enforce", "shadow"} {
				if err := st.PutSetting(t.Context(), manualreview.Key, mode); err != nil {
					t.Fatal(err)
				}
				text, err := runToolJSON(t, s, "lead0001", "task_plan", plan)
				if (err != nil) != (mode == "enforce") || !strings.Contains(text, manualreview.Disguised) || !strings.Contains(text, id) || !strings.Contains(text, mode) {
					t.Fatalf("%s: %q, %v", mode, text, err)
				}
			}
		})
	}
}

// The parent check hides IDs unless the history store can verify visibility.
func (s *reviewSlotStore) FeedConversations(_ context.Context, refs, kinds []string) (map[string][]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string][]string{}
	for _, item := range s.feed {
		if slices.Contains(refs, item.Ref) && slices.Contains(kinds, item.Kind) && item.Conversation != "" {
			out[item.Ref] = append(out[item.Ref], item.Conversation)
		}
	}
	return out, nil
}

// Both supervisor conversations belong to the default, visible space.
func (*reviewSlotStore) ConversationSpaces(_ context.Context, ids []string) (map[string]string, error) {
	spaces := make(map[string]string)
	for _, id := range ids {
		if id == "lead0001" || id == "main0001" {
			spaces[id] = ""
		}
	}
	return spaces, nil
}
