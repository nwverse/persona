package book

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/db"
)

func TestSnapshotsCannotWriteBack(t *testing.T) {
	st := openWindowStore(t)
	ctx := context.Background()
	b := New(NewConfig(WithConfigStore(func() any { return st })))
	b.rows = map[string]*Todo{}
	b.activeBySession = map[[2]string]string{}
	if _, err := b.Create(ctx, CreateRequest{row: db.TodoRow{
		ID: "dependency", Title: "Dependency", Origin: "dependency-origin", Audience: db.AudienceAutonomous,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}}); err != nil {
		t.Fatal(err)
	}

	originalAfter := []string{"dependency"}
	originalImages := []db.TodoImage{{ID: "img_1", Mime: "image/png", Width: 10, Height: 20, Data: []byte("png")}}
	createRow := db.TodoRow{
		ID:        "snapshot-task",
		Title:     "Snapshot task",
		Notes:     "original notes",
		Origin:    "conversation-1",
		Audience:  db.AudienceAutonomous,
		After:     append([]string(nil), originalAfter...),
		Images:    append([]db.TodoImage(nil), originalImages...),
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}
	created, err := b.Create(ctx, CreateRequest{row: createRow})
	if err != nil {
		t.Fatal(err)
	}
	if created.ID != "snapshot-task" {
		t.Fatalf("created row %+v", created)
	}

	linkedAt := time.Now().UTC()
	if _, err := b.LinkAgent(ctx, AgentLinkRequest{
		todoID: "snapshot-task", machineID: "box", sessionID: "session-1",
		cwd: "/work/app", source: "chat", fixedLinkedAt: linkedAt,
	}); err != nil {
		t.Fatal(err)
	}
	updatedAt := time.Now().UTC()
	ledger := db.TodoSupervisionRow{
		TodoID:     "snapshot-task",
		Supervisor: "lead",
		State:      ReviewPending,
		DoneWhen:   []string{"test"},
		Reviews:    []byte(`[{"verdict":"rework","checks":[{"criterion":"test","met":true,"evidence":"ok"}],"note":"original"}]`),
		UpdatedAt:  updatedAt,
	}
	if err := st.PutTodoSupervision(ctx, ledger); err != nil {
		t.Fatal(err)
	}
	if !b.RefreshSupervision(ctx, "snapshot-task", st) {
		t.Fatal("supervision refresh failed")
	}
	if !b.ShowDelivery("snapshot-task", &stages.TodoDelivery{State: stages.DeliveryMerged, Gate: "merged"}) {
		t.Fatal("delivery setup failed")
	}
	if !b.ShowCheck("snapshot-task", &TodoCheck{Verdict: "done", Reason: "original"}) {
		t.Fatal("check setup failed")
	}

	b.mu.Lock()
	row := b.rows["snapshot-task"]
	row.Source = &db.TodoSource{Channel: "chat", ChatID: "chat-1", MessageID: "msg-1"}
	row.ToolEnv = map[string]string{"ENV": "original"}
	row.PRs = []string{"https://github.com/example/app/pull/11"}
	row.Spaces = []TodoSpace{{MachineID: "box", Space: "space-1"}}
	if row.Supervision != nil {
		row.Supervision.Progress = &TaskProgress{Line: "original line", At: updatedAt}
	}
	b.mu.Unlock()

	detail, ok, err := b.Detail(ctx, "snapshot-task")
	if err != nil || !ok {
		t.Fatalf("Detail ok=%v err=%v", ok, err)
	}
	listed := b.ConversationHistory(ctx, "conversation-1")
	if len(listed) != 1 {
		t.Fatalf("ConversationHistory returned %d rows", len(listed))
	}

	releaseAt := time.Now().Add(time.Hour)
	detail.Title = "mutated title"
	detail.Agents[0].MachineID = "other-machine"
	detail.Agents[0].SessionID = "other-session"
	detail.Agents[0].LinkedAt = releaseAt
	detail.Agents[0].Cwd = "/mutated"
	detail.Agents[0].Source = "mutated-source"
	detail.Agents[0].ReleasedAt = &releaseAt
	detail.After[0] = "mutated-dependency"
	detail.PRs[0] = "https://github.com/example/app/pull/99"
	detail.Spaces[0].Space = "mutated-space"
	detail.Images[0].ID = "mutated-image"
	detail.ToolEnv["ENV"] = "mutated"
	detail.Source.Channel = "mutated-channel"
	detail.Check.Verdict = "not_done"
	detail.Check.Reason = "mutated check"
	detail.Delivery.State = stages.DeliveryLive
	detail.Supervision.DoneWhen[0] = "mutated criterion"
	detail.Supervision.Reviews[0].Verdict = ReviewAccepted
	detail.Supervision.Reviews[0].Note = "mutated note"
	detail.Supervision.Reviews[0].Checks[0].Criterion = "mutated check"
	detail.Supervision.Progress.Line = "mutated progress"

	listRow := listed[0]
	listRow.Agents[0].Cwd = "/list-mutated"
	listRow.Supervision.Reviews[0].Checks[0].Evidence = "list mutation"
	listRow.Delivery.Gate = "list gate"

	reRead, ok, err := b.Detail(ctx, "snapshot-task")
	if err != nil || !ok {
		t.Fatalf("re-read Detail ok=%v err=%v", ok, err)
	}
	if reRead.Title != "Snapshot task" || reRead.Agents[0].Cwd != "/work/app" ||
		!reRead.Agents[0].LinkedAt.Equal(linkedAt) ||
		reRead.Agents[0].Source != "chat" || reRead.Agents[0].ReleasedAt != nil ||
		reRead.After[0] != "dependency" || reRead.PRs[0] != "https://github.com/example/app/pull/11" ||
		reRead.Spaces[0].Space != "space-1" || reRead.Images[0].ID != "img_1" ||
		reRead.ToolEnv["ENV"] != "original" || reRead.Source.Channel != "chat" ||
		reRead.Check.Verdict != "done" || reRead.Delivery.State != stages.DeliveryMerged ||
		reRead.Supervision.DoneWhen[0] != "test" ||
		reRead.Supervision.Reviews[0].Verdict != ReviewRework ||
		reRead.Supervision.Reviews[0].Checks[0].Criterion != "test" ||
		reRead.Supervision.Progress.Line != "original line" {
		t.Fatalf("snapshot wrote through: %+v", reRead)
	}

	storeRow, err := st.GetTodo(ctx, "snapshot-task")
	if err != nil || storeRow == nil {
		t.Fatalf("GetTodo err=%v row=%v", err, storeRow)
	}
	if len(storeRow.After) != 1 || storeRow.After[0] != "dependency" {
		t.Fatalf("underlying todo row changed: %+v", storeRow)
	}
	var imageID string
	if err := st.QueryRow(ctx, `SELECT id FROM todo_images WHERE todo_id=$1`, "snapshot-task").Scan(&imageID); err != nil || imageID != "img_1" {
		t.Fatalf("underlying image changed: id=%q err=%v", imageID, err)
	}
	ledgers, err := st.ListTodoSupervision(db.WithTodoSelection(ctx, []string{"snapshot-task"}, false))
	if err != nil || len(ledgers) != 1 {
		t.Fatalf("ListTodoSupervision err=%v ledgers=%d", err, len(ledgers))
	}
	persisted := SupervisionFromRow(ledgers[0])
	if len(persisted.Reviews) != 1 || persisted.Reviews[0].Verdict != ReviewRework ||
		len(persisted.Reviews[0].Checks) != 1 || persisted.Reviews[0].Checks[0].Criterion != "test" {
		t.Fatalf("underlying review changed: %+v", persisted.Reviews)
	}

	// Mutating the Create input after the call must not reach the stored row.
	createRow.After[0] = "input-mutated"
	createRow.Images = append(createRow.Images, db.TodoImage{ID: "input-image"})
	storeRow, err = st.GetTodo(ctx, "snapshot-task")
	if err != nil || storeRow == nil || storeRow.After[0] != "dependency" {
		t.Fatalf("Create input alias reached store: %+v err=%v", storeRow, err)
	}
	if err := st.QueryRow(ctx, `SELECT id FROM todo_images WHERE todo_id=$1`, "snapshot-task").Scan(&imageID); err != nil || imageID != "img_1" {
		t.Fatalf("Create image input alias reached store: id=%q err=%v", imageID, err)
	}

	editAfter := []string{"edited-dependency"}
	edit := db.TodoEdit{After: &editAfter}
	_, err = b.Edit(ctx, EditRequest{
		id:      "snapshot-task",
		edit:    edit,
		current: b.Resident,
		editStore: func(ctx context.Context, _ db.PersonalTodoStore, id string, edit db.TodoEdit, _ []string, at time.Time) (*db.TodoRow, error) {
			return st.EditTodo(ctx, id, edit, at)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	editAfter[0] = "edit-input-mutated"
	editAfter = append(editAfter, "second")
	storeRow, err = st.GetTodo(ctx, "snapshot-task")
	if err != nil || storeRow == nil || len(storeRow.After) != 1 || storeRow.After[0] != "edited-dependency" {
		t.Fatalf("Edit input alias reached store: %+v err=%v", storeRow, err)
	}
	resident, ok := b.Resident("snapshot-task")
	if !ok || len(resident.After) != 1 || resident.After[0] != "edited-dependency" {
		t.Fatalf("Edit input alias reached Book row: %+v", resident)
	}
}
