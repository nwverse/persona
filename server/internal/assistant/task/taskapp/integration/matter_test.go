package integration_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func matterReview(t *testing.T, svc *assistant.Service, args string, want string) string {
	t.Helper()
	res := svc.Tool(t.Context(), assistant.ToolCall{Name: "task_review", MachineID: "dev-box", SessionID: "owner", Arguments: json.RawMessage(args)})
	if res.IsError != (want != "") || len(res.Content) == 0 || !strings.Contains(res.Content[0].Text, want) {
		t.Fatalf("%s: %+v", args, res)
	}
	return res.Content[0].Text
}

func matterSiblings(t *testing.T, inert bool) (*assistant.Service, *db.DB) {
	t.Helper()
	database, store := openTerminalTestDB(t)
	ctx, now := t.Context(), time.Now().UTC()
	mustSeedSetting(t, store.PutSetting(ctx, "assistant", map[string]any{"machine_id": "dev-box", "main": "owner", "tasks_kernel": true}))
	for _, id := range []string{"root", "first", "second"} {
		row := db.TodoRow{ID: id, Title: id, Origin: "owner", ItemType: db.ItemTypeTask, CreatedAt: now, UpdatedAt: now}
		if id != "root" {
			row.PartOf = "root"
		}
		mustSeedSetting(t, database.CreateTodo(ctx, row))
		if inert && id == "second" {
			continue
		}
		mustSeedSetting(t, database.PutTodoSupervision(ctx, db.TodoSupervisionRow{TodoID: id, Supervisor: "owner", State: "pending_review", UpdatedAt: now}))
	}
	svc := newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }})
	return svc, database
}

func TestMatterLastStepAndSibling(t *testing.T) {
	svc, database := matterSiblings(t, false)
	ctx := t.Context()
	matterReview(t, svc, `{"todo_id":"first","verdict":"accepted","note":"Reviewed the first step","deferred_scope":"Verify the release","follow_up_todo_id":"second"}`, "")
	matterReview(t, svc, `{"todo_id":"second","verdict":"accepted","note":"Reviewed the second step"}`, "")
	for _, id := range []string{"first", "second", "root"} {
		row, err := database.GetTodo(ctx, id)
		if err != nil || (row.DoneAt != nil) != (id != "root") {
			t.Fatalf("after review %s: %+v %v", id, row, err)
		}
	}
}

func TestMatterInertSiblingAcceptsWithoutFollowUp(t *testing.T) {
	svc, database := matterSiblings(t, true)
	matterReview(t, svc, `{"todo_id":"first","verdict":"accepted","note":"Checked delivery"}`, "")
	row, err := database.GetTodo(t.Context(), "first")
	if err != nil || row.DoneAt == nil {
		t.Fatalf("first was not closed: %+v %v", row, err)
	}
	root, err := database.GetTodo(t.Context(), "root")
	if err != nil || root.DoneAt != nil {
		t.Fatalf("root should remain open: %+v %v", root, err)
	}
}

func TestMatterEmptyLedgerAcceptsWithoutFollowUp(t *testing.T) {
	svc, database := matterSiblings(t, true)
	mustSeedSetting(t, database.PutTodoSupervision(t.Context(), db.TodoSupervisionRow{TodoID: "second", Supervisor: "owner", UpdatedAt: time.Now().UTC()}))
	matterReview(t, svc, `{"todo_id":"first","verdict":"accepted","note":"Checked delivery"}`, "")
	row, err := database.GetTodo(t.Context(), "first")
	if err != nil || row.DoneAt == nil {
		t.Fatalf("first was not closed: %+v %v", row, err)
	}
}

func TestMatterLastStepOwnerVerification(t *testing.T) {
	svc, database := matterSiblings(t, false)
	matterReview(t, svc, `{"todo_id":"first","verdict":"accepted","note":"First step complete"}`, "")
	matterReview(t, svc, `{"todo_id":"second","verdict":"accepted","note":"Ready for owner verification","user_check":true}`, "")
	ctx := t.Context()
	for _, id := range []string{"second", "root"} {
		row, err := database.GetTodo(ctx, id)
		if err != nil || row.DoneAt != nil {
			t.Fatalf("verification closed %s: %+v %v", id, row, err)
		}
	}
	rows, err := database.ListTodoSupervision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.TodoID == "second" && r.State == "user_check" {
			return
		}
	}
	t.Fatal("no pending owner verification")
}

func TestMatterAcceptChildrenThenCloseRoot(t *testing.T) {
	svc, database := matterSiblings(t, false)
	matterReview(t, svc, `{"todo_id":"first","verdict":"accepted","note":"First step complete"}`, "")
	matterReview(t, svc, `{"todo_id":"second","verdict":"accepted","note":"Second step complete"}`, "")
	if root, err := database.GetTodo(t.Context(), "root"); err != nil || root.DoneAt != nil {
		t.Fatalf("root closed prematurely: %+v %v", root, err)
	}
	matterReview(t, svc, `{"todo_id":"root","verdict":"accepted","note":"All root criteria verified"}`, "")
	for _, id := range []string{"root", "first", "second"} {
		row, err := database.GetTodo(t.Context(), id)
		if err != nil || row.DoneAt == nil || row.DoneBy != db.DoneByReview {
			t.Fatalf("unfinished %s: %+v %v", id, row, err)
		}
	}
}

func TestMatterConcurrentLastSteps(t *testing.T) {
	svc, database := matterSiblings(t, false)
	ctx := t.Context()
	start := make(chan struct{})
	replies := make(chan proto.ToolResult, 2)
	for _, step := range []string{"first", "second"} {
		go func() {
			<-start
			replies <- svc.Tool(ctx, assistant.ToolCall{Name: "task_review", MachineID: "dev-box", SessionID: "owner", Arguments: json.RawMessage(`{"todo_id":"` + step + `","verdict":"accepted","note":"Checked delivery"}`)})
		}()
	}
	close(start)
	for range 2 {
		res := <-replies
		if res.IsError {
			t.Fatalf("unexpected refusal: %+v", res)
		}
	}
	var open int
	err := database.QueryRow(ctx, "SELECT count(*) FROM todos WHERE part_of='root' AND done_at IS NULL").Scan(&open)
	if err != nil || open != 0 {
		t.Fatalf("open=%d err=%v", open, err)
	}
	if root, err := database.GetTodo(ctx, "root"); err != nil || root.DoneAt != nil {
		t.Fatalf("root closed prematurely: %+v %v", root, err)
	}
}

func TestMatterDateDecision(t *testing.T) {
	database, store := openTerminalTestDB(t)
	ctx, now := t.Context(), time.Now().UTC()
	mustSeedSetting(t, store.PutSetting(ctx, "assistant", map[string]any{"machine_id": "dev-box", "main": "owner", "tasks_kernel": true}))
	mustSeedSetting(t, database.CreateTodo(ctx, db.TodoRow{ID: "release", Title: "Release", Origin: "owner", ItemType: db.ItemTypeTask, CreatedAt: now, UpdatedAt: now}))
	mustSeedSetting(t, database.PutTodoSupervision(ctx, db.TodoSupervisionRow{TodoID: "release", Supervisor: "owner", UpdatedAt: now}))
	until := now.Add(45 * 24 * time.Hour).Format(time.RFC3339)
	for _, source := range []string{db.DecisionManual, db.DecisionAgent} {
		if ok, err := database.InsertTodoDecision(ctx, db.TodoDecisionRow{ID: source, TodoID: "release", Source: source, Question: "When should the release resume?", Choice: until, CreatedAt: now}); err != nil || !ok {
			t.Fatal(err)
		}
	}
	svc := newService(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }})
	park := func(source string) string {
		return `{"todo_id":"release","verdict":"parked","waiting_on":"date","reason":"Wait for the chosen date","until":"` + until + `","evidence":{"kind":"date","next_actor":"external","target":"` + source + `","wake":"The chosen date arrives"}}`
	}
	for _, fields := range []string{
		`"waiting_on":"external_event","until":"30d"`,
		`"waiting_on":"date","until":"45d"`,
		`"waiting_on":"date","until":"` + until + `","evidence":{"kind":"date","next_actor":"external","wake":"Release date"}`,
		`"waiting_on":"date","until":"` + until + `"`,
	} {
		result := matterReview(t, svc, `{"todo_id":"release","verdict":"parked","reason":"Wait for the chosen date",`+fields+`}`, "park_deadline_exceeded")
		if !json.Valid([]byte(result)) || !strings.Contains(result, `"status":422`) {
			t.Fatal(result)
		}
	}
	matterReview(t, svc, park(db.DecisionAgent), "park_deadline_exceeded")
	matterReview(t, svc, park(db.DecisionManual), "")
	ledger, err := database.ListTodoSupervision(ctx)
	if err != nil || len(ledger) != 1 || ledger[0].State != "parked" {
		t.Fatalf("ledger: %+v %v", ledger, err)
	}
}
