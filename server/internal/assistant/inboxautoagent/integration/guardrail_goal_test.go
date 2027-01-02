package integration_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The real auto-start path passes WrapPrompt(text) to agent_start. The created to-do title, notes and brief goal
// must come from the task instruction, not the English guardrail wrapper.
func TestServiceAutoStartKeepsGuardrailOutOfTaskTitleAndGoal(t *testing.T) {
	st := newAutoAgentMemStore()
	seedHandledItem(t, st, "lark:f1:100", nil)
	hub := newAutoAgentHub(assistantwire.InboxConfig{
		Agent: assistantwire.InboxAgentConfig{
			Enabled:               true,
			AutoStartAgent:        true,
			AutoStartDelayMinutes: intPtr(0),
		},
	})
	s := newTestService(t, st, hub)
	const taskPrompt = "Query Q4 revenue metrics and produce a local markdown summary table"
	res := callInboxSuggest(t, s, st, "lark:f1:100", map[string]any{
		"kind":    "agent",
		"text":    taskPrompt,
		"summary": "Bob asked for Q4 metrics",
	})
	if res.IsError {
		t.Fatalf("inbox_suggest error: %+v", res)
	}
	started := waitForChan(t, hub.startDone, "auto-start session.start")
	prompt, _ := started["prompt"].(string)
	if !strings.Contains(prompt, inboxautoagent.WrapPrompt(taskPrompt)) {
		t.Fatalf("launched prompt missing the guardrail wrapper:\n%s", prompt)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil)
	req.Header.Set(assistant.RoleHeader, "full")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos = %d: %s", rec.Code, rec.Body)
	}
	var list struct {
		Todos []struct {
			ID    string `json:"id"`
			Title string `json:"title"`
			Notes string `json:"notes"`
			Brief *struct {
				Goal string `json:"goal"`
			} `json:"brief"`
		} `json:"todos"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode todos: %v", err)
	}
	for _, todo := range list.Todos {
		if todo.Notes != taskPrompt {
			continue
		}
		if inboxautoagent.GuardrailDerived(todo.Title) || !strings.HasPrefix(todo.Title, "Query Q4 revenue") {
			t.Fatalf("auto-started to-do title = %q, want the task instruction", todo.Title)
		}
		if todo.Brief == nil || todo.Brief.Goal != todo.Title || inboxautoagent.GuardrailDerived(todo.Brief.Goal) {
			t.Fatalf("auto-started brief goal = %+v, want clean title %q", todo.Brief, todo.Title)
		}
		return
	}
	t.Fatalf("no to-do with the stripped task prompt was created: %s", rec.Body)
}
