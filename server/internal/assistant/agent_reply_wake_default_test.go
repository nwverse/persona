//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
)

// wakeDefaultEnv is a running Agent on box with an open task supervised by conv1.
func wakeDefaultEnv(t *testing.T, setting string) (*Service, *fakeHub, proto.Session) {
	t.Helper()
	s, f := newQuietService(t)
	s.stopSuperviseTimers()
	if setting != "" {
		setSettings(t, s, func(v *Settings) { v.AgentReplyWakeDefault = setting })
	}
	row := boxAgent("wake-agent-1")
	f.setSessions("box", row)
	onBoxTask(t, s, row.SessionID, "conv1", false, "report back")
	return s, f, row
}

func settleWakeAgent(t *testing.T, f *fakeHub, row proto.Session, at time.Time) {
	t.Helper()
	done := row
	done.Status = proto.StatusDone
	done.State = proto.StateIdle
	done.Rev = row.Rev + 1
	done.UpdatedAt = at.Add(time.Second)
	f.setSessions("box", done)
}

func wakeBatchPolicy(s *Service, self, session string) string {
	s.tasks.agentSendWaits.mu.Lock()
	defer s.tasks.agentSendWaits.mu.Unlock()
	for key, batch := range s.tasks.agentSendWaits.batches {
		if key.Supervisor == self {
			for ref := range batch.targets {
				if ref.SessionID == session {
					return key.ReplyWake.String()
				}
			}
		}
	}
	return ""
}

func TestAgentReplyWakeDefaultAppliesToSupervisedTask(t *testing.T) {
	for _, tc := range []struct {
		setting string
		want    string
		pending bool
	}{
		{"", "immediate", true},
		{"immediate", "immediate", true},
		{"deferred", "deferred", true}, // a held signal is queued with a future NotBefore
		{"none", "none", false},
	} {
		t.Run(tc.setting, func(t *testing.T) {
			s, f, row := wakeDefaultEnv(t, tc.setting)
			at := time.Now()
			out, err := runJSON(t, s, "conv1", "agent_send", map[string]any{
				"machine": "box", "session_id": row.SessionID, "text": "Check status",
			})
			if err != nil {
				t.Fatalf("send failed: %v", err)
			}
			if !strings.HasPrefix(out, "Sent to "+row.SessionID) {
				t.Fatalf("receipt = %q", out)
			}
			if got := wakeBatchPolicy(s, "conv1", row.SessionID); got != tc.want {
				t.Fatalf("batch policy = %q, want %q", got, tc.want)
			}
			settleWakeAgent(t, f, row, at)
			s.noteAgentSendReplyObserved("box", row, at.Add(2*time.Second))
			wakes := pendingAgentSendWakes(s)
			switch tc.setting {
			case "deferred":
				if len(wakes) != 1 || wakes[0].NotBefore.Before(time.Now()) {
					t.Fatalf("deferred wake = %+v, want one future-dated hold", wakes)
				}
			case "none":
				if len(wakes) != 0 {
					t.Fatalf("pending wakes = %+v, want none", wakes)
				}
			default:
				if len(wakes) != 1 || !wakes[0].NotBefore.IsZero() {
					t.Fatalf("immediate wakes = %+v, want one due now", wakes)
				}
			}
		})
	}
}

func TestAgentReplyWakeDefaultWithoutSupervisedTaskStaysImmediate(t *testing.T) {
	s, f := newQuietService(t)
	s.stopSuperviseTimers()
	setSettings(t, s, func(v *Settings) { v.AgentReplyWakeDefault = "none" })
	row := boxAgent("manual-agent")
	f.setSessions("box", row) // no onBoxTask: manually opened Agent, no supervised to-do
	at := time.Now()
	if _, err := runJSON(t, s, "conv1", "agent_send", map[string]any{
		"machine": "box", "session_id": row.SessionID, "text": "Hello",
	}); err != nil {
		t.Fatal(err)
	}
	if got := wakeBatchPolicy(s, "conv1", row.SessionID); got != "immediate" {
		t.Fatalf("batch policy = %q, want immediate without a supervised task", got)
	}
	settleWakeAgent(t, f, row, at)
	s.noteAgentSendReplyObserved("box", row, at.Add(2*time.Second))
	if wakes := pendingAgentSendWakes(s); len(wakes) != 1 {
		t.Fatalf("wakes = %+v, want immediate fallback", wakes)
	}
}

func TestAgentReplyWakeDefaultExplicitValueWins(t *testing.T) {
	t.Run("explicit none over default immediate", func(t *testing.T) {
		s, f, row := wakeDefaultEnv(t, "immediate")
		at := time.Now()
		if _, err := runJSON(t, s, "conv1", "agent_send", map[string]any{
			"machine": "box", "session_id": row.SessionID, "text": "Go",
			"reply_wake": map[string]any{"mode": "none"},
		}); err != nil {
			t.Fatal(err)
		}
		if got := wakeBatchPolicy(s, "conv1", row.SessionID); got != "none" {
			t.Fatalf("policy = %q, want explicit none", got)
		}
		settleWakeAgent(t, f, row, at)
		s.noteAgentSendReplyObserved("box", row, at.Add(2*time.Second))
		if wakes := pendingAgentSendWakes(s); len(wakes) != 0 {
			t.Fatalf("explicit none woke: %+v", wakes)
		}
	})
	t.Run("explicit immediate over default none", func(t *testing.T) {
		s, f, row := wakeDefaultEnv(t, "none")
		at := time.Now()
		if _, err := runJSON(t, s, "conv1", "agent_send", map[string]any{
			"machine": "box", "session_id": row.SessionID, "text": "Go",
			"reply_wake": map[string]any{"mode": "immediate"},
		}); err != nil {
			t.Fatal(err)
		}
		if got := wakeBatchPolicy(s, "conv1", row.SessionID); got != "immediate" {
			t.Fatalf("policy = %q, want explicit immediate", got)
		}
		settleWakeAgent(t, f, row, at)
		s.noteAgentSendReplyObserved("box", row, at.Add(2*time.Second))
		if wakes := pendingAgentSendWakes(s); len(wakes) != 1 {
			t.Fatalf("explicit immediate did not wake: %+v", wakes)
		}
	})
}

func TestAgentReplyWakeDefaultReceiptExplainsWake(t *testing.T) {
	for _, tc := range []struct {
		setting string
		want    string
	}{
		{"deferred", "held for the fixed merge window"},
		{"none", "will not wake you"},
	} {
		t.Run(tc.setting, func(t *testing.T) {
			s, _, row := wakeDefaultEnv(t, tc.setting)
			out, err := runJSON(t, s, "conv1", "agent_send", map[string]any{
				"machine": "box", "session_id": row.SessionID, "text": "Go",
			})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out, tc.want) {
				t.Fatalf("receipt %q missing %q", out, tc.want)
			}
			if !strings.Contains(out, "agent_send_advanced") {
				t.Fatalf("receipt does not name the advanced send: %q", out)
			}
		})
	}
	t.Run("immediate stays silent", func(t *testing.T) {
		s, _, row := wakeDefaultEnv(t, "immediate")
		out, err := runJSON(t, s, "conv1", "agent_send", map[string]any{
			"machine": "box", "session_id": row.SessionID, "text": "Go",
		})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out, "reply") && strings.Contains(out, "wake") {
			t.Fatalf("immediate receipt grew a wake note: %q", out)
		}
	})
}

func TestAgentReplyWakeDefaultSettingToolAndHTTP(t *testing.T) {
	s := newTestService(t, newFakeHub().withMachine())
	ctx := context.Background()
	get := func() string {
		r := s.Tool(ctx, ToolCall{Name: "persona_settings", MachineID: "server", SessionID: "conv1",
			Arguments: json.RawMessage(`{"action":"get","key":"assistant.agent_reply_wake_default"}`)})
		if r.IsError || len(r.Content) != 1 {
			t.Fatalf("get failed: %+v", r)
		}
		return r.Content[0].Text
	}
	if got := get(); got != "immediate" {
		t.Fatalf("default get = %q, want immediate", got)
	}
	for _, bad := range []string{`"bogus"`, `123`} {
		r := s.Tool(ctx, ToolCall{Name: "persona_settings", MachineID: "server", SessionID: "conv1",
			Arguments: json.RawMessage(`{"action":"set","key":"assistant.agent_reply_wake_default","value":` + bad + `}`)})
		if !r.IsError || !strings.Contains(r.Content[0].Text, "immediate, deferred or none") {
			t.Fatalf("invalid %s accepted: %+v", bad, r)
		}
	}
	// The settings page writes through PUT /api/v1/assistant and reads the effective value back.
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/assistant",
		strings.NewReader(`{"agent_reply_wake_default":"deferred"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT = %d: %s", rec.Code, rec.Body.String())
	}
	var view map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view["agent_reply_wake_default"] != "deferred" {
		t.Fatalf("view = %v", view["agent_reply_wake_default"])
	}
	if got := get(); got != "deferred" {
		t.Fatalf("get after PUT = %q, want deferred", got)
	}
	// Restoring the default writes immediate explicitly (the UI's Restore default).
	rec2 := httptest.NewRecorder()
	s.ServeHTTP(rec2, httptest.NewRequest(http.MethodPut, "/api/v1/assistant",
		strings.NewReader(`{"agent_reply_wake_default":"immediate"}`)))
	if rec2.Code != http.StatusOK {
		t.Fatalf("restore PUT = %d: %s", rec2.Code, rec2.Body.String())
	}
	if got := get(); got != "immediate" {
		t.Fatalf("get after restore = %q", got)
	}
}

func TestAgentReplyWakeDefaultHandoffStaysImmediate(t *testing.T) {
	s, f, origin, _, receiving := handoffTestTodos(t, nil)
	s.stopSuperviseTimers()
	setSettings(t, s, func(v *Settings) { v.AgentReplyWakeDefault = "none" })
	receipt, err := sendHandoffTest(t, s, f, "conv1", origin.ID, receiving.ID, strings.Repeat("a", 40))
	if err != nil || receipt["todo_id"] != origin.ID {
		t.Fatalf("handoff failed under default none: %+v %v", receipt, err)
	}
	s.noteAgentSendReplyObserved("box", proto.Session{SessionID: "receiver", Status: proto.StatusDone}, time.Now())
	if wakes := pendingAgentSendWakes(s); len(wakes) != 0 {
		t.Fatalf("handoff left an ordinary reply wake: %+v", wakes)
	}
}

func TestAgentReplyWakeDefaultChangeDoesNotRetroactivelyMoveWaits(t *testing.T) {
	s, f, row := wakeDefaultEnv(t, "deferred")
	at := time.Now()
	if _, err := runJSON(t, s, "conv1", "agent_send", map[string]any{
		"machine": "box", "session_id": row.SessionID, "text": "Go",
	}); err != nil {
		t.Fatal(err)
	}
	setSettings(t, s, func(v *Settings) { v.AgentReplyWakeDefault = "none" })
	settleWakeAgent(t, f, row, at)
	s.noteAgentSendReplyObserved("box", row, at.Add(2*time.Second))
	wakes := pendingAgentSendWakes(s)
	if len(wakes) != 1 || wakes[0].AgentSendReplyWake.String() != "deferred" || !wakes[0].NotBefore.After(time.Now()) {
		t.Fatalf("existing wait changed after setting edit: %+v", wakes)
	}
}

func TestAgentReplyWakeDefaultAdvancedToolSharesPolicy(t *testing.T) {
	s, f, row := wakeDefaultEnv(t, "none")
	at := time.Now()
	// The advanced surface is adapted to the same agent_send handler before execution.
	// The compact surface adapts agent_send_advanced to the same handler before execution.
	name, args, err := toolfold.AdaptSOTACallWithRoles("agent_send_advanced",
		json.RawMessage(`{"machine":"box","session_id":"`+row.SessionID+`","text":"Go"}`), false)
	if err != nil || name != "agent_send" {
		t.Fatalf("advanced adaptation = %q, %v", name, err)
	}
	out, err := s.runTool(context.Background(), "server", "conv1", name, args)
	if err != nil || !strings.HasPrefix(out, "Sent to "+row.SessionID) {
		t.Fatalf("advanced send failed: %q %v", out, err)
	}
	if got := wakeBatchPolicy(s, "conv1", row.SessionID); got != "none" {
		t.Fatalf("advanced batch policy = %q, want none", got)
	}
	settleWakeAgent(t, f, row, at)
	s.noteAgentSendReplyObserved("box", row, at.Add(2*time.Second))
	if wakes := pendingAgentSendWakes(s); len(wakes) != 0 {
		t.Fatalf("advanced default none woke: %+v", wakes)
	}
}
