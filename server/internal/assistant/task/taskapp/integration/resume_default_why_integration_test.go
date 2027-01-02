package integration_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/proto"
)

// resumeIntegService seeds the main conversation on the isolated manager DB and returns the service plus its resume hub.
func resumeIntegService(t *testing.T) (*assistant.Service, *resumeFakeHub) {
	t.Helper()
	pg := openIsolatedManagerDB(t)
	if err := pg.PutSetting(t.Context(), "assistant", map[string]any{
		"machine_id":    "server",
		"main":          "conv1",
		"done_delay_ms": 1,
	}); err != nil {
		t.Fatal(err)
	}
	hub := newResumeFakeHub()
	hub.setSessions("server", proto.Session{
		SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle,
		Cwd: "/home/u/.persona/assistant",
	})
	svc := newService(assistant.Options{
		Hub:   hub,
		Store: func() assistant.Store { return pg },
		Logf:  func(string, ...any) {},
	})
	t.Cleanup(func() { svc.Close() })
	return svc, hub
}

// resumeIntegStoppedAgent copies the exact stopped session row the root stoppedBoxAgent helper lists after #4754.
func resumeIntegStoppedAgent(sid string) proto.Session {
	return proto.Session{
		SessionID: sid, MachineID: "box", Cwd: "/code/" + sid, Agent: "claude", Title: sid,
		Status:         proto.StatusOffline,
		State:          "",
		UpdatedAt:      time.Now(),
		Capabilities:   &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopIdle},
		ReadOnlyReason: "stopped",
	}
}

func resumeIntegIdleAgent(sid string) proto.Session {
	return proto.Session{
		SessionID: sid, MachineID: "box", Cwd: "/code/" + sid, Agent: "claude", Title: sid,
		Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: time.Now(),
	}
}

func resumeIntegTodoID(t *testing.T, s *assistant.Service) string {
	t.Helper()
	code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos = %d: %s", code, body)
	}
	var resp struct {
		Todos []struct {
			ID string `json:"id"`
		} `json:"todos"`
	}
	if err := json.Unmarshal(body, &resp); err != nil || len(resp.Todos) != 1 {
		t.Fatalf("expected one todo, got %d (%s)", len(resp.Todos), body)
	}
	return resp.Todos[0].ID
}

type resumeIntegRoutedEntry struct {
	ID   string
	From string
	Text string
}

// resumeIntegRouted reads the conv1 feed and returns the routed lines for todoID in feed order, as root routedTexts did.
func resumeIntegRouted(t *testing.T, s *assistant.Service, conv, todoID string) []resumeIntegRoutedEntry {
	t.Helper()
	code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/assistant/conversations/"+conv+"/feed", nil)
	if code != http.StatusOK {
		t.Fatalf("GET feed = %d: %s", code, body)
	}
	var resp struct {
		Items []struct {
			ID   string          `json:"id"`
			Kind string          `json:"kind"`
			Ref  string          `json:"ref"`
			Body json.RawMessage `json:"body"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode feed: %v (%s)", err, body)
	}
	var out []resumeIntegRoutedEntry
	for _, it := range resp.Items {
		if it.Kind != "routed" || it.Ref != todoID {
			continue
		}
		var b struct {
			From string `json:"from"`
			Text string `json:"text"`
		}
		_ = json.Unmarshal(it.Body, &b)
		out = append(out, resumeIntegRoutedEntry{ID: it.ID, From: b.From, Text: b.Text})
	}
	return out
}

// A resume without resume_why fills a neutral reason and proceeds instead of refusing.
func TestResumeIntegWithoutReasonFillsOne(t *testing.T) {
	s, hub := resumeIntegService(t)
	const sid = "free0001"
	// Adopt the agent's own task while it is listed idle, the exported equivalent of onBoxTask; then mark it stopped.
	hub.setSessions("box", resumeIntegIdleAgent(sid))
	if _, err := runToolJSON(t, s, "conv1", "agent_send", map[string]any{
		"machine": "box", "session_id": sid, "text": "the fix is merged",
		"task": map[string]any{"title": "Task of " + sid, "done_when": []string{"the fix is merged"}},
	}); err != nil {
		t.Fatalf("adopt task: %v", err)
	}
	todoID := resumeIntegTodoID(t, s)

	hub.setSessions("box", resumeIntegStoppedAgent(sid))
	before := map[string]bool{}
	for _, it := range resumeIntegRouted(t, s, "conv1", todoID) {
		before[it.ID] = true
	}

	res, err := runToolJSON(t, s, "conv1", "agent_send", map[string]any{
		"machine": "box", "session_id": sid, "text": "go on", "resume": true,
	})
	if err != nil {
		t.Fatalf("resume with auto-filled reason: %v", err)
	}
	if hub.startCount() != 1 || !strings.Contains(res, sid) {
		t.Fatalf("start/resume calls: %d starts, receipt %q", hub.startCount(), res)
	}
	if start := hub.lastStart(); start["resume_session_id"] != sid {
		t.Fatalf("unexpected resume start params: %+v", start)
	}

	var added []resumeIntegRoutedEntry
	for _, it := range resumeIntegRouted(t, s, "conv1", todoID) {
		if !before[it.ID] {
			added = append(added, it)
		}
	}
	if len(added) != 2 {
		t.Fatalf("want two new routed lines, got %d: %+v", len(added), added)
	}
	if added[0].From != "assistant" || added[0].Text != "go on" {
		t.Fatalf("resume message was not routed first: %+v", added[0])
	}
	if !strings.Contains(added[1].Text, taskapp.DefaultResumeWhy) {
		t.Fatalf("the filled reason was not recorded: %+v", added[1])
	}
}
