package integration_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type blockedTodoRow struct {
	ID  string `json:"id"`
	Ask *struct {
		Delivery string `json:"delivery"`
		Chosen   string `json:"chosen"`
	} `json:"ask"`
	View *struct {
		Section string `json:"section"`
		Asks    []struct {
			ID       string `json:"id"`
			Delivery string `json:"delivery"`
		} `json:"asks"`
	} `json:"view"`
}

func fetchBlockedTodoRow(t *testing.T, svc *assistant.Service, todoID string) blockedTodoRow {
	t.Helper()
	code, body := resumeHTTPJSON(t, svc, http.MethodGet, "/api/v1/todos", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos: %d %s", code, body)
	}
	var list struct {
		Todos []blockedTodoRow `json:"todos"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatalf("decode todos: %v", err)
	}
	for _, row := range list.Todos {
		if row.ID == todoID {
			return row
		}
	}
	t.Fatalf("todo %s not found in %s", todoID, body)
	return blockedTodoRow{}
}

func fetchBlockedJourney(t *testing.T, svc *assistant.Service, todoID string) assistantwire.TodoJourney {
	t.Helper()
	code, body := resumeHTTPJSON(t, svc, http.MethodGet, "/api/v1/todos/"+todoID+"/journey", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /journey: %d %s", code, body)
	}
	var out assistantwire.TodoJourney
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode journey: %v", err)
	}
	return out
}

func setupBlockedDecisionEnv(t *testing.T) replyImageEnv {
	t.Helper()
	env := setupDecisionReplyImageEnv(t)
	env.hub.mu.Lock()
	env.hub.refuseSend = &rpc.Error{Code: "dialog_open", Message: "a dialog is open"}
	env.hub.mu.Unlock()
	code, body := resumeHTTPJSON(t, env.svc, http.MethodPost,
		"/api/v1/todos/"+env.todoID+"/asks/"+url.PathEscape(env.askID)+"/answer",
		map[string]any{"option": "Compact"})
	if code != http.StatusLocked {
		t.Fatalf("initial blocked answer = %d %s, want 423", code, body)
	}
	row := fetchBlockedTodoRow(t, env.svc, env.todoID)
	if row.Ask == nil || row.Ask.Delivery != "blocked" || row.View == nil || row.View.Section != string(assistantwire.TodoListSectionNeedsYou) {
		t.Fatalf("expected blocked ask in needs_you, got %+v", row)
	}
	env.hub.mu.Lock()
	env.hub.sends = nil
	env.hub.starts = nil
	env.hub.mu.Unlock()
	return env
}

func TestBlockedDecisionClearedOnContinuationSession(t *testing.T) {
	t.Run("ClearedOnReleaseThenContinuation", func(t *testing.T) {
		env := setupBlockedDecisionEnv(t)
		env.hub.mu.Lock()
		env.hub.refuseSend = nil
		env.hub.mu.Unlock()

		// Supervisor releases old session A and links a new continuation session B.
		if code, body := resumeHTTPJSON(t, env.svc, http.MethodDelete, "/api/v1/todos/"+env.todoID+"/agents/box/"+env.session, nil); code != http.StatusOK {
			t.Fatalf("release A: %d %s", code, body)
		}
		const sidB = "wrk00002"
		env.hub.setSessions("box",
			proto.Session{SessionID: env.session, MachineID: "box", Agent: "claude", Launcher: "claude", Cwd: "/code/app", Status: proto.StatusDone, UpdatedAt: time.Now().UTC()},
			proto.Session{SessionID: sidB, MachineID: "box", Agent: "claude", Launcher: "claude", Cwd: "/code/app", Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: time.Now().UTC(), Capabilities: &proto.SessionCapabilities{Send: true}},
		)
		if code, body := resumeHTTPJSON(t, env.svc, http.MethodPut, "/api/v1/todos/"+env.todoID+"/agents/box/"+sidB, nil); code != http.StatusOK {
			t.Fatalf("link B: %d %s", code, body)
		}

		// 1. Needs you and Story no longer surface the old blocked card.
		row := fetchBlockedTodoRow(t, env.svc, env.todoID)
		if row.Ask != nil || (row.View != nil && row.View.Section == string(assistantwire.TodoListSectionNeedsYou)) {
			t.Fatalf("stale blocked ask remained on board: %+v", row)
		}
		j := fetchBlockedJourney(t, env.svc, env.todoID)
		if j.Story != nil && (j.Story.PendingDecision != nil || j.Story.NextAction.Action == assistantwire.TodoJourneyActionAnswerDecision) {
			t.Fatalf("stale blocked decision remained in story: %+v", j.Story)
		}

		// 2. Resend, accept, decline, and later all return 409 ask_stale with refreshed todo and 0 RPCs.
		for _, req := range []struct {
			name, path string
			body       map[string]any
		}{
			{"resend_answer", "/api/v1/todos/" + env.todoID + "/asks/" + url.PathEscape(env.askID) + "/answer", map[string]any{"option": "Compact"}},
			{"decline_answer", "/api/v1/todos/" + env.todoID + "/asks/" + url.PathEscape(env.askID) + "/answer", map[string]any{"outcome": "decline"}},
			{"later_answer", "/api/v1/todos/" + env.todoID + "/asks/" + url.PathEscape(env.askID) + "/answer", map[string]any{"outcome": "later"}},
			{"accept_resend", "/api/v1/todos/" + env.todoID + "/accept", map[string]any{"option": "Compact", "asked_at": env.askedAt}},
		} {
			code, resp := resumeHTTPJSON(t, env.svc, http.MethodPost, req.path, req.body)
			var parsed struct {
				Code      string          `json:"code"`
				Delivered string          `json:"delivered"`
				Todo      *blockedTodoRow `json:"todo"`
			}
			if err := json.Unmarshal(resp, &parsed); err != nil || code != http.StatusConflict || parsed.Code != "ask_stale" || parsed.Delivered != "none" || parsed.Todo == nil || parsed.Todo.Ask != nil {
				t.Fatalf("%s: status=%d body=%s, want 409 ask_stale with refreshed todo without ask", req.name, code, resp)
			}
		}
		env.hub.mu.Lock()
		sends, starts := len(env.hub.sends), len(env.hub.starts)
		env.hub.mu.Unlock()
		if sends != 0 || starts != 0 {
			t.Fatalf("unexpected RPCs after continuation takeover: sends=%d starts=%d", sends, starts)
		}

		// 3. Persisted acceptance keeps owner attribution (Superseded remains false).
		rawAcc, ok := env.store.Raw("assistant.acceptance")
		if !ok {
			t.Fatal("missing assistant.acceptance")
		}
		var saved map[string]struct {
			Chosen     string    `json:"chosen"`
			AcceptedAt time.Time `json:"accepted_at"`
			Superseded bool      `json:"superseded"`
		}
		if err := json.Unmarshal(rawAcc, &saved); err != nil {
			t.Fatal(err)
		}
		if s := saved[env.todoID]; s.Chosen != "Compact" || s.AcceptedAt.IsZero() || s.Superseded {
			t.Fatalf("owner attribution altered: %+v", s)
		}
	})

	t.Run("ClearedOnContinuationThenRelease", func(t *testing.T) {
		env := setupBlockedDecisionEnv(t)
		const sidB = "wrk00002"
		env.hub.setSessions("box",
			proto.Session{SessionID: env.session, MachineID: "box", Agent: "claude", Launcher: "claude", Cwd: "/code/app", Status: proto.StatusIdle, UpdatedAt: time.Now().UTC(), Capabilities: &proto.SessionCapabilities{Send: true}},
			proto.Session{SessionID: sidB, MachineID: "box", Agent: "claude", Launcher: "claude", Cwd: "/code/app", Status: proto.StatusWorking, UpdatedAt: time.Now().UTC(), Capabilities: &proto.SessionCapabilities{Send: true}},
		)
		// Linking B while A is still active must NOT prematurely clear the blocked card.
		if code, body := resumeHTTPJSON(t, env.svc, http.MethodPut, "/api/v1/todos/"+env.todoID+"/agents/box/"+sidB, nil); code != http.StatusOK {
			t.Fatalf("link B: %d %s", code, body)
		}
		if row := fetchBlockedTodoRow(t, env.svc, env.todoID); row.Ask == nil || row.Ask.Delivery != "blocked" {
			t.Fatalf("blocked card cleared while target A was still active: %+v", row)
		}
		// Once A is released, the blocked card clears immediately.
		if code, body := resumeHTTPJSON(t, env.svc, http.MethodDelete, "/api/v1/todos/"+env.todoID+"/agents/box/"+env.session, nil); code != http.StatusOK {
			t.Fatalf("release A: %d %s", code, body)
		}
		if row := fetchBlockedTodoRow(t, env.svc, env.todoID); row.Ask != nil || (row.View != nil && row.View.Section == string(assistantwire.TodoListSectionNeedsYou)) {
			t.Fatalf("blocked card still stuck after A released with active continuation B: %+v", row)
		}
	})

	t.Run("ReleasedTargetWithoutContinuationGuardsResend", func(t *testing.T) {
		env := setupBlockedDecisionEnv(t)
		env.hub.mu.Lock()
		env.hub.refuseSend = nil
		env.hub.mu.Unlock()
		// Release A with no continuation session B yet.
		if code, body := resumeHTTPJSON(t, env.svc, http.MethodDelete, "/api/v1/todos/"+env.todoID+"/agents/box/"+env.session, nil); code != http.StatusOK {
			t.Fatalf("release A: %d %s", code, body)
		}
		code, resp := resumeHTTPJSON(t, env.svc, http.MethodPost,
			"/api/v1/todos/"+env.todoID+"/asks/"+url.PathEscape(env.askID)+"/answer",
			map[string]any{"option": "Compact"})
		if code == http.StatusOK {
			t.Fatalf("resend against released session succeeded unexpectedly: %d %s", code, resp)
		}
		env.hub.mu.Lock()
		sends, starts := len(env.hub.sends), len(env.hub.starts)
		env.hub.mu.Unlock()
		if sends != 0 || starts != 0 {
			t.Fatalf("resend targeted released session A: sends=%d starts=%d", sends, starts)
		}
	})

	t.Run("SupervisorReleaseOnlyAndFailedContinuation", func(t *testing.T) {
		env := setupBlockedDecisionEnv(t)
		env.hub.mu.Lock()
		env.hub.refuseSend = nil
		env.hub.mu.Unlock()

		// Simulate pure supervisor release (released_at set, dismissed_at nil) and restart service to reload from store.
		relAt := time.Now().UTC().Add(time.Second)
		env.store.mu.Lock()
		for i := range env.store.agents {
			if env.store.agents[i].TodoID == env.todoID && env.store.agents[i].SessionID == env.session && env.store.agents[i].ReleasedAt == nil {
				env.store.agents[i].ReleasedAt = &relAt
			}
		}
		env.store.mu.Unlock()
		reloaded := newService(assistant.Options{Hub: env.hub, Store: func() assistant.Store { return env.store }, Logf: t.Logf})
		t.Cleanup(reloaded.Close)

		// Resend against supervisor-released session returns 502 accept_not_taken (not stale 423) with 0 sends/wakes.
		code, resp := resumeHTTPJSON(t, reloaded, http.MethodPost,
			"/api/v1/todos/"+env.todoID+"/asks/"+url.PathEscape(env.askID)+"/answer",
			map[string]any{"option": "Compact"})
		if code != http.StatusBadGateway {
			t.Fatalf("resend after supervisor release = %d %s, want 502", code, resp)
		}
		// Linking a failed continuation (start_error != "") must not clear the blocked card.
		if _, err := env.store.LinkTodoAgentWithSource(t.Context(), env.todoID, "box", "wrk_failed", "Failed worker", "/code/app", "claude", "spawn failed", "plan", "", time.Now().UTC().Add(2*time.Second)); err != nil {
			t.Fatalf("LinkTodoAgentWithSource(failed): %v", err)
		}
		reloaded2 := newService(assistant.Options{Hub: env.hub, Store: func() assistant.Store { return env.store }, Logf: t.Logf})
		t.Cleanup(reloaded2.Close)
		if row := fetchBlockedTodoRow(t, reloaded2, env.todoID); row.Ask == nil || row.Ask.Delivery != "blocked" {
			t.Fatalf("failed-start continuation cleared blocked ask prematurely: %+v", row)
		}
		// Once a healthy continuation B links, board clears and conversation route returns 409 without RPCs.
		if _, err := env.store.LinkTodoAgentWithSource(t.Context(), env.todoID, "box", "wrk00002", "Continuation", "/code/app", "claude", "", "plan", "", time.Now().UTC().Add(3*time.Second)); err != nil {
			t.Fatalf("LinkTodoAgentWithSource(B): %v", err)
		}
		reloaded3 := newService(assistant.Options{Hub: env.hub, Store: func() assistant.Store { return env.store }, Logf: t.Logf})
		t.Cleanup(reloaded3.Close)
		if row := fetchBlockedTodoRow(t, reloaded3, env.todoID); row.Ask != nil {
			t.Fatalf("blocked ask remained after supervisor release + continuation B: %+v", row)
		}
		routeCode, routeBody := resumeHTTPJSON(t, reloaded3, http.MethodPost, "/api/v1/assistant/conversations/main0001/route",
			map[string]any{"todo_id": env.todoID, "text": "Compact", "asked_at": env.askedAt})
		if routeCode != http.StatusConflict {
			t.Fatalf("conversation route after continuation = %d %s, want 409", routeCode, routeBody)
		}
		env.hub.mu.Lock()
		sends, starts := len(env.hub.sends), len(env.hub.starts)
		env.hub.mu.Unlock()
		if sends != 0 || starts != 0 {
			t.Fatalf("unexpected RPCs: sends=%d starts=%d", sends, starts)
		}
	})

	t.Run("LegitimateRetrySucceedsWhileTargetActive", func(t *testing.T) {
		env := setupBlockedDecisionEnv(t)
		env.hub.mu.Lock()
		env.hub.refuseSend = nil
		env.hub.mu.Unlock()
		code, resp := resumeHTTPJSON(t, env.svc, http.MethodPost,
			"/api/v1/todos/"+env.todoID+"/asks/"+url.PathEscape(env.askID)+"/answer",
			map[string]any{"option": "Compact"})
		if code != http.StatusOK {
			t.Fatalf("legitimate resend failed: %d %s", code, resp)
		}
		env.hub.mu.Lock()
		sends := len(env.hub.sends)
		env.hub.mu.Unlock()
		if sends != 1 {
			t.Fatalf("expected 1 send to active session A, got %d", sends)
		}
		if row := fetchBlockedTodoRow(t, env.svc, env.todoID); row.Ask != nil {
			t.Fatalf("blocked ask remained after successful retry: %+v", row)
		}
	})
}
