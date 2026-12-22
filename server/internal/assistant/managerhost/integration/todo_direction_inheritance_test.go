package integration_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/managerhost"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/modapi"
)

func TestTodoDirectionInheritanceFromSupervisionChainPostgres(t *testing.T) {
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip(dbtest.Env + " is required for the Postgres direction inheritance integration test")
	}
	ctx := t.Context()
	st, err := db.Open(ctx, dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.TruncateForTest(ctx); err != nil {
		t.Fatal(err)
	}

	const dirLead = "lead-dir-1"
	now := time.Now().UTC().Truncate(time.Second)
	if err := st.PutSetting(ctx, "assistant", map[string]any{
		"main":    "main-chat",
		"leaders": []string{dirLead},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, "assistant.directions", map[string]any{
		dirLead: map[string]any{"name": "Platform Direction"},
	}); err != nil {
		t.Fatal(err)
	}

	hub := conversationHub{assistant.NewBusHub(assistant.BusOptions{})}
	_, fleet := managerhost.New(devices.Options{Store: st}, func(err error) { t.Errorf("host: %v", err) })
	// Configure the DB todo state machine before seeding supervision rows; svc reloads lazily on first HTTP call.
	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Devices: fleet,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
	})

	// Seed a legacy parent todo supervised by the direction leader without stored direction_id.
	if err := st.CreateTodo(ctx, db.TodoRow{
		ID: "todo_parent_sup", Title: "Supervised parent", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutTodoSupervision(ctx, db.TodoSupervisionRow{
		TodoID: "todo_parent_sup", Supervisor: dirLead, State: "active", UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	// Seed a task-leader todo supervised by dirLead, linked to box/leader-sess-1 with source "leader",
	// and a worker todo supervised by box/leader-sess-1 without stored direction_id.
	if err := st.CreateTodo(ctx, db.TodoRow{
		ID: "todo_task_leader", Title: "Task leader", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutTodoSupervision(ctx, db.TodoSupervisionRow{
		TodoID: "todo_task_leader", Supervisor: dirLead, State: "active", UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.LinkTodoAgentWithSource(ctx, "todo_task_leader", "box", "leader-sess-1", "Leader", "/repo/app", "claude", "", "leader", "", now); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateTodo(ctx, db.TodoRow{
		ID: "todo_worker_parent", Title: "Worker parent", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutTodoSupervision(ctx, db.TodoSupervisionRow{
		TodoID: "todo_worker_parent", Supervisor: "box/leader-sess-1", State: "active", UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	postTodo := func(body string) string {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/todos", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		svc.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK && rec.Code != http.StatusCreated {
			t.Fatalf("POST /api/v1/todos (%s): status=%d body=%s", body, rec.Code, rec.Body.String())
		}
		var resp struct {
			ID   string `json:"id"`
			Todo struct {
				ID string `json:"id"`
			} `json:"todo"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode response: %v body=%s", err, rec.Body.String())
		}
		if resp.ID != "" {
			return resp.ID
		}
		return resp.Todo.ID
	}
	createToolTodo := func(caller, argsJSON, title string) *db.TodoRow {
		t.Helper()
		res := svc.Tool(ctx, assistant.ToolCall{
			MachineID: "server",
			SessionID: caller,
			Name:      "todo_create",
			Arguments: json.RawMessage(argsJSON),
		})
		if res.IsError {
			t.Fatalf("todo_create(%s): error %+v", argsJSON, res.Content)
		}
		rows, err := st.ListTodos(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for i := range rows {
			if rows[i].Title == title {
				return &rows[i]
			}
		}
		t.Fatalf("created todo %q not found in store", title)
		return nil
	}

	// Child under a directly supervised parent inherits the supervisor's direction.
	childRow := createToolTodo("main-chat", `{"title":"Child of supervised parent","part_of":"todo_parent_sup"}`, "Child of supervised parent")
	if !childRow.DirectionStored || childRow.DirectionID != dirLead {
		t.Fatalf("child direction = (%q, stored=%v), want (%q, true)", childRow.DirectionID, childRow.DirectionStored, dirLead)
	}

	// Child under a task-leader-supervised worker parent inherits the unique direction above the task leader.
	nestedRow := createToolTodo("main-chat", `{"title":"Child of task-leader worker","part_of":"todo_worker_parent"}`, "Child of task-leader worker")
	if !nestedRow.DirectionStored || nestedRow.DirectionID != dirLead {
		t.Fatalf("nested child direction = (%q, stored=%v), want (%q, true)", nestedRow.DirectionID, nestedRow.DirectionStored, dirLead)
	}

	// Explicit manual creation without a direction or parent remains unassigned.
	manualID := postTodo(`{"title":"Manual standalone item"}`)
	manualRow, err := st.GetTodo(ctx, manualID)
	if err != nil {
		t.Fatal(err)
	}
	if !manualRow.DirectionStored || manualRow.DirectionID != "" {
		t.Fatalf("manual todo direction = (%q, stored=%v), want (\"\", true)", manualRow.DirectionID, manualRow.DirectionStored)
	}
}
