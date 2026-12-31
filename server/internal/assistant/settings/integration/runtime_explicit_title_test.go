package integration_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// TestRuntimeSessionStartExplicitTitleAndPlaceholder verifies through the public assistant service that:
//  1. task_plan forwards the explicit task title on session.start with title_placeholder=false;
//  2. agent_start without a to-do marks title_placeholder=true so runtimes generate their own title;
//  3. agent_start targeting an existing to-do forwards the to-do's explicit title with title_placeholder=false;
//  4. when the node returns a SourceRuntime session (such as T3 Code), detached tab naming is skipped and
//     the runtime-reported title is not masked by InitialTitle.
func TestRuntimeSessionStartExplicitTitleAndPlaceholder(t *testing.T) {
	ctx := t.Context()
	st := &standingHoldMemStore{fleetTestStore: newFleetTestStore()}
	if err := st.PutSetting(ctx, "assistant", map[string]any{
		"main":       "main-1",
		"machine_id": "server",
		"timezone":   "UTC",
	}); err != nil {
		t.Fatal(err)
	}
	seedGuidedOwner(t, st, "main-1")

	baseHub := newGuidedPgHub()
	baseHub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
		return proto.RepositoryIdentity{
			Version: 1, PathResolved: true, IsRepo: true,
			Cwd: cwd, Root: cwd, CommonDir: cwd + "/.git",
		}, nil
	}
	baseHub.workspaceResFn = func(machine, p string) (proto.Workspace, error) {
		return proto.Workspace{ID: p, Cwd: p, Available: true}, nil
	}

	var mu sync.Mutex
	var startParams []map[string]any
	baseHub.onSessionStart = func(machine string, raw json.RawMessage) (json.RawMessage, error, bool) {
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		mu.Lock()
		startParams = append(startParams, m)
		seq := len(startParams)
		mu.Unlock()
		title, _ := m["title"].(string)
		if ph, _ := m["title_placeholder"].(bool); ph || title == "" {
			title = "T3 Generated Title"
		}
		sess := proto.Session{
			SessionID:        "t3code-thr-" + string(rune('0'+seq)),
			MachineID:        machine,
			Agent:            "claude",
			Launcher:         "claude",
			Cwd:              "/code/app",
			SourceKind:       proto.SourceRuntime,
			SourceInstanceID: "t3code",
			Title:            title,
			Status:           proto.StatusWorking,
		}
		res, _ := json.Marshal(map[string]any{"session": sess})
		return res, nil, true
	}

	hub := &standingHoldBroadcastHub{guidedPgHub: baseHub}
	s := newStandingHoldMemService(t, st, hub)
	t.Cleanup(s.Close)

	// 1. task_plan dispatches with the explicit task title and no title_placeholder.
	const wantPlanTitle = "修复 T3 Code 任务标题同步"
	planRes, planText := callTaskPlan(t, s, "main-1", map[string]any{
		"title":    wantPlanTitle,
		"prompt":   "Fix the mismatch between Persona and T3 Code titles",
		"machine":  "box",
		"cwd":      "/code/app",
		"readonly": true,
		"goal":     "Inspect runtime title forwarding",
	})
	if planRes.IsError {
		t.Fatalf("task_plan error: %s", planText)
	}
	plans, err := st.TaskPlans(ctx, "main-1")
	if err != nil || len(plans) != 1 {
		t.Fatalf("expected 1 plan, err=%v plans=%+v", err, plans)
	}
	if plans[0].State == "open" {
		if w := startPlanHTTP(t, s, plans[0].ID); w.Code != http.StatusOK {
			t.Fatalf("start plan = %d %s", w.Code, w.Body)
		}
	}
	if !pollGuidedUntil(5*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(startParams) >= 1
	}) {
		t.Fatal("timed out waiting for planned task session.start")
	}

	mu.Lock()
	first := startParams[0]
	mu.Unlock()
	if first["title"] != wantPlanTitle || first["tab_name"] != "persona" {
		t.Fatalf("task_plan start params = %v, want title=%q tab_name=persona", first, wantPlanTitle)
	}
	if first["title_placeholder"] != false {
		t.Fatalf("task_plan title_placeholder = %v, want false: %v", first["title_placeholder"], first)
	}

	// 2. Unlinked agent_start marks title_placeholder=true.
	callTool := func(name string, args map[string]any) (proto.ToolResult, string) {
		t.Helper()
		argBytes, _ := json.Marshal(args)
		raw, _ := json.Marshal(map[string]any{
			"session_id": "main-1",
			"name":       name,
			"args":       json.RawMessage(argBytes),
			"assistant":  true,
		})
		out, handled, err := s.NodeRequest(ctx, "server", "mcp.call", raw)
		if err != nil || !handled {
			t.Fatalf("NodeRequest(%s): handled=%v err=%v", name, handled, err)
		}
		res, ok := out.(proto.ToolResult)
		if !ok {
			t.Fatalf("NodeRequest(%s) returned %T", name, out)
		}
		var sb strings.Builder
		for _, c := range res.Content {
			sb.WriteString(c.Text)
		}
		return res, sb.String()
	}

	res, text := callTool("agent_start", map[string]any{
		"machine": "box",
		"cwd":     "/code/app",
		"prompt":  "Inspect the login timeout",
	})
	if res.IsError || strings.Contains(text, "no agent was started") {
		t.Fatalf("unlinked agent_start failed: %s", text)
	}

	// 3. Linked agent_start (targeting an existing to-do owned by this conversation) forwards the explicit to-do title
	// without title_placeholder.
	wList := httptest.NewRecorder()
	s.ServeHTTP(wList, httptest.NewRequest(http.MethodGet, "/api/v1/todos?all=1", nil))
	if wList.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos = %d %s", wList.Code, wList.Body)
	}
	var listed struct {
		Todos []struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		} `json:"todos"`
	}
	if err := json.Unmarshal(wList.Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode todos: %v (%s)", err, wList.Body)
	}
	var todoID string
	for _, td := range listed.Todos {
		if td.Title == wantPlanTitle {
			todoID = td.ID
			break
		}
	}
	if todoID == "" {
		t.Fatalf("planned todo %q not found in %s", wantPlanTitle, wList.Body)
	}
	res, text = callTool("todo_update", map[string]any{
		"id":    todoID,
		"title": "登录超时排查",
	})
	if res.IsError {
		t.Fatalf("todo_update failed: %s", text)
	}

	res, text = callTool("agent_start", map[string]any{
		"machine": "box",
		"cwd":     "/code/app",
		"todo_id": todoID,
		"prompt":  "Inspect the login timeout",
	})
	if res.IsError || strings.Contains(text, "no agent was started") {
		t.Fatalf("linked agent_start failed: %s", text)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(startParams) != 3 {
		t.Fatalf("got %d starts, want 3: %v", len(startParams), startParams)
	}
	if startParams[1]["title_placeholder"] != true {
		t.Fatalf("unlinked agent_start = %v, want title_placeholder=true", startParams[1])
	}
	if startParams[2]["title"] != "登录超时排查" || startParams[2]["title_placeholder"] != false {
		t.Fatalf("linked agent_start = %v, want explicit todo title with title_placeholder=false", startParams[2])
	}
	// Verify InitialTitle ledger was not polluted for runtime sessions.
	var ledger map[string]any
	ok, err := st.Setting(ctx, "agent.naming.v1", &ledger)
	if err != nil {
		t.Fatal(err)
	}
	if ok && len(ledger) != 0 {
		t.Fatalf("runtime sessions wrote unexpected naming ledger entries: %v", ledger)
	}
}
