package integration_test

import (
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

func TestOperationReceiptTodoRecovery(t *testing.T) {
	ctx := t.Context()
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	url, cleanup, err := dbtest.Own(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	_, hub, _ := seedTrustedService(t, settings.OrchestrationAutonomous)
	start := func() (*assistant.Service, *db.DB) {
		database, err := db.Open(ctx, url, db.ManagerSet)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(database.Close)
		store := repositorystore.New(database)
		return assistant.New(assistant.Options{ID: assistantwire.AssistantID, Hub: hub,
			Devices: &autonomyTestDevices{hub: hub}, Store: func() assistant.Store { return store }}), database
	}
	service, database := start()
	if err := database.PutSetting(ctx, "assistant", map[string]any{"machine_id": "server", "main": "main-sess", "leaders": []string{"lead-sess"}}); err != nil {
		t.Fatal(err)
	}
	call := assistant.ToolCall{Name: "todo_create", MachineID: "server", SessionID: "main-sess",
		Arguments: json.RawMessage(`{"title":"Review","origin_op_id":"create","payload_sha":"one","tenant_scope":"ignored"}`)}
	var group sync.WaitGroup
	results := make(chan string, 6)
	for range cap(results) {
		group.Go(func() {
			got := service.Tool(ctx, call)
			if got.IsError {
				t.Error(toolResultText(got))
			}
			results <- toolResultText(got)
		})
	}
	group.Wait()
	close(results)
	rows, err := database.ListTodos(ctx)
	if err != nil || len(rows) != 1 {
		t.Fatalf("created %d to-dos: %v", len(rows), err)
	}
	title, done := "Reviewed", true
	if _, err := database.UpdateTodo(ctx, rows[0].ID, &title, nil, &done, time.Now()); err != nil {
		t.Fatal(err)
	}
	restarted, next := start()
	lookup, err := db.NewOperation(assistantwire.AssistantID, "", "create", "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := next.ReadOperation(ctx, lookup); err != nil {
		t.Fatal(err)
	}
	receipt := string(lookup.Receipt())
	if !strings.Contains(receipt, rows[0].ID) || !strings.Contains(receipt, `"committed"`) {
		t.Fatalf("lookup: %s", receipt)
	}
	for result := range results {
		if result != receipt {
			t.Fatalf("result %q, lookup %s", result, receipt)
		}
	}
	if replay := restarted.Tool(ctx, call); replay.IsError || toolResultText(replay) != receipt {
		t.Fatalf("replay: %s", toolResultText(replay))
	}
	call.Arguments = json.RawMessage(`{"title":"Review","origin_op_id":"create","payload_sha":"two"}`)
	if mismatch := restarted.Tool(ctx, call); !mismatch.IsError || !strings.Contains(toolResultText(mismatch), "payload_mismatch") {
		t.Fatalf("mismatch: %s", toolResultText(mismatch))
	}
	if rows, err := next.ListTodos(ctx); err != nil || len(rows) != 1 || rows[0].DoneAt == nil || rows[0].Title != title {
		t.Fatalf("replayed to-dos: %+v %v", rows, err)
	}
	call.SessionID = "lead-sess"
	call.Arguments = json.RawMessage(`{"title":"Plan","origin_op_id":"leader","expected_version":1}`)
	if conflict := restarted.Tool(ctx, call); !conflict.IsError || !strings.Contains(toolResultText(conflict), "version_conflict") {
		t.Fatalf("create with nonzero version: %s", toolResultText(conflict))
	}
	call.Arguments = json.RawMessage(`{"title":"Plan","origin_op_id":"leader","expected_version":0}`)
	created := restarted.Tool(ctx, call)
	ledgers, err := next.ListTodoSupervision(ctx)
	if created.IsError || err != nil || len(ledgers) != 1 || ledgers[0].Supervisor != call.SessionID ||
		!strings.Contains(toolResultText(created), ledgers[0].TodoID) {
		t.Fatalf("supervised creation: %s, %+v %v", toolResultText(created), ledgers, err)
	}
}
