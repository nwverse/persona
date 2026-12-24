//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// directionClaimMemStore is an in-memory todoStore + supervisionStore so direction-upgrade and
// restart-reconciliation tests run deterministically without requiring Postgres.
type directionClaimMemStore struct {
	*heldRestartStore
	smu  sync.Mutex
	sups map[string]db.TodoSupervisionRow
}

func newDirectionClaimMemStore() *directionClaimMemStore {
	return &directionClaimMemStore{
		heldRestartStore: newHeldRestartStore(),
		sups:             map[string]db.TodoSupervisionRow{},
	}
}

func (s *directionClaimMemStore) EditTodo(_ context.Context, id string, edit db.TodoEdit, updatedAt time.Time) (*db.TodoRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.todos[id]
	if !ok {
		return nil, db.ErrTodoNotFound
	}
	edit.Apply(&r, updatedAt)
	s.todos[id] = r
	cp := r
	return &cp, nil
}

func (s *directionClaimMemStore) ListTodoSupervision(context.Context) ([]db.TodoSupervisionRow, error) {
	s.smu.Lock()
	defer s.smu.Unlock()
	out := make([]db.TodoSupervisionRow, 0, len(s.sups))
	for _, r := range s.sups {
		out = append(out, r)
	}
	return out, nil
}

func (s *directionClaimMemStore) PutTodoSupervision(_ context.Context, r db.TodoSupervisionRow) error {
	s.smu.Lock()
	s.sups[r.TodoID] = r
	s.smu.Unlock()
	if r.StateGuard.DirectionID != nil {
		s.mu.Lock()
		if t, ok := s.todos[r.TodoID]; ok {
			t.DirectionID = *r.StateGuard.DirectionID
			t.DirectionStored = true
			s.todos[r.TodoID] = t
		}
		s.mu.Unlock()
	}
	return nil
}

func (s *directionClaimMemStore) ReviewTodo(context.Context, string, string, bool, time.Time, *db.TodoSupervisionRow, *db.FeedRow, db.TodoReviewGuard, func() error) (*db.TodoRow, bool, error) {
	return nil, false, nil
}

func (s *directionClaimMemStore) LinkTodoReviewer(context.Context, string, string, string, string, string, string, string, time.Time) error {
	return nil
}

func newDirectionClaimEnv(t *testing.T) (*Service, *fakeHub, *directionClaimMemStore) {
	t.Helper()
	st := newDirectionClaimMemStore()
	s, f := newQuietServiceOn(t, st)
	f.known["conv1"], f.known["lead0001"], f.known["lead0002"], f.known["side0001"] = true, true, true, true
	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "lead0001", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "lead0002", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "side0001", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
	)
	setSettings(t, s, func(v *Settings) { v.Leaders = []string{"lead0001", "lead0002"} })
	return s, f, st
}

func TestMakeDirectionClaimsExistingOpenTasksAndShowsRunningInTree(t *testing.T) {
	ctx := t.Context()
	s, f, _ := newDirectionClaimEnv(t)
	f.setSessions("box",
		proto.Session{MachineID: "box", SessionID: "sidew001", Status: proto.StatusWorking, State: proto.StateWorking, Agent: "claude"},
		proto.Session{MachineID: "box", SessionID: "tldr0001", Status: proto.StatusWorking, State: proto.StateWorking, Agent: "claude"},
		proto.Session{MachineID: "box", SessionID: "twrk0001", Status: proto.StatusWorking, State: proto.StateWorking, Agent: "claude"},
	)

	// 1. Ordinary conversation side0001 dispatches a supervised task before becoming a direction.
	sideTask := mustTodoFrom(t, s, "Side working task", "side0001")
	if !sideTask.directionStored || sideTask.DirectionID != "" {
		t.Fatalf("pre-upgrade side task direction = (%q, stored=%v), want (\"\", true)", sideTask.DirectionID, sideTask.directionStored)
	}
	if err := s.superviseTodo(ctx, sideTask.ID, "side0001", []string{"done"}, 10, "plan"); err != nil {
		t.Fatal(err)
	}
	if err := s.LinkTodoAgent(ctx, sideTask.ID, "box", "sidew001", "Side worker", "/repo", "claude"); err != nil {
		t.Fatal(err)
	}

	// 2. Unassigned part_of child under sideTask should be claimed along with its parent.
	childRow := s.newTaskTodoRow(ctx, "todo_side_child", "Side child step", "", "conv1", "", "", "", "", "")
	childRow.PartOf = sideTask.ID
	sideChild, err := s.insertTodo(ctx, childRow)
	if err != nil {
		t.Fatal(err)
	}

	// 3. Unsupervised task opened in side0001 should also be claimed.
	sideUnsup := mustTodoFrom(t, s, "Side planned follow-up", "side0001")

	// 4. Task-leader + worker pair supervised by side0001 should both be claimed.
	leaderTask := mustTodoFrom(t, s, "Side task leader", "side0001")
	if err := s.superviseTodo(ctx, leaderTask.ID, "side0001", []string{"done"}, 10, "plan"); err != nil {
		t.Fatal(err)
	}
	if err := s.linkTodoAgentMembership(ctx, leaderTask.ID, "box", "tldr0001", "Leader", "/repo", "claude", "", sourceLeader, "", todoAgentLinkMode{}); err != nil {
		t.Fatal(err)
	}
	workerTask := mustTodoFrom(t, s, "Side worker under leader", "side0001")
	if err := s.superviseTodo(ctx, workerTask.ID, leaderRef("box", "tldr0001"), []string{"done"}, 10, "plan"); err != nil {
		t.Fatal(err)
	}
	if err := s.linkTodoAgentMembership(ctx, workerTask.ID, "box", "twrk0001", "Worker", "/repo", "claude", "", sourceWorker, leaderTask.ID, todoAgentLinkMode{}); err != nil {
		t.Fatal(err)
	}

	// 5. Tasks that must NOT be claimed:
	//    - explicitly assigned to another direction
	//    - supervised by main even though originated in side0001
	//    - closed task originated in side0001
	otherDirTask := mustTodoFrom(t, s, "Explicit other direction", "side0001")
	mustEditDir(t, s, otherDirTask.ID, "lead0002")
	mainSupTask := mustTodoFrom(t, s, "Main supervised from side", "side0001")
	if err := s.superviseTodo(ctx, mainSupTask.ID, "conv1", []string{"done"}, 10, "explicit"); err != nil {
		t.Fatal(err)
	}
	closedTask := mustTodoFrom(t, s, "Closed side task", "side0001")
	if _, err := s.editTodo(ctx, closedTask.ID, todoDoneEdit(true)); err != nil {
		t.Fatal(err)
	}

	// Upgrade side0001 to a direction via makeDirection.
	if _, err := s.makeDirection(ctx, "side0001", "", "", "Side Direction"); err != nil {
		t.Fatalf("makeDirection: %v", err)
	}

	for _, id := range []string{sideTask.ID, sideChild.ID, sideUnsup.ID, leaderTask.ID, workerTask.ID} {
		if got := todoNow(s, id); got.DirectionID != "side0001" || !got.directionStored {
			t.Fatalf("expected %s (%q) claimed by side0001, got (%q, stored=%v)", id, got.Title, got.DirectionID, got.directionStored)
		}
	}
	if got := todoNow(s, otherDirTask.ID); got.DirectionID != "lead0002" {
		t.Fatalf("other-direction task changed: %q", got.DirectionID)
	}
	if got := todoNow(s, mainSupTask.ID); got.DirectionID != "" {
		t.Fatalf("main-supervised task should not be claimed: %q", got.DirectionID)
	}
	if got := todoNow(s, closedTask.ID); got.DirectionID != "" {
		t.Fatalf("closed task should not be claimed: %q", got.DirectionID)
	}

	// Verify GET /api/v1/assistant/directions/tree?conversation_homes=1 places claimed tasks under side0001 with Running=true.
	w := serve(s, http.MethodGet, "/api/v1/assistant/directions/tree?conversation_homes=1", "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET direction tree: %d %s", w.Code, w.Body)
	}
	var tree directionTree
	if err := json.Unmarshal(w.Body.Bytes(), &tree); err != nil {
		t.Fatalf("decode direction tree: %v", err)
	}
	var sideNode, secNode *treeDirection
	for i := range tree.Directions {
		d := &tree.Directions[i]
		if d.ID == "side0001" {
			sideNode = d
		}
		if d.Secretary {
			secNode = d
		}
	}
	if sideNode == nil {
		t.Fatalf("side0001 missing from direction tree: %+v", tree.Directions)
	}
	if !sideNode.Running {
		t.Fatalf("side0001 direction node Running = false, want true: %+v", sideNode)
	}
	sideTaskIDs := taskIDs(*sideNode)
	for _, wantID := range []string{sideTask.ID, sideChild.ID, sideUnsup.ID, leaderTask.ID} {
		if !slices.Contains(sideTaskIDs, wantID) {
			t.Fatalf("side0001 tree tasks = %v, missing %s", sideTaskIDs, wantID)
		}
	}
	if secNode == nil {
		t.Fatalf("secretary missing from direction tree")
	}
	secTaskIDs := taskIDs(*secNode)
	if !slices.Contains(secTaskIDs, mainSupTask.ID) {
		t.Fatalf("main-supervised task should stay in secretary, got %v", secTaskIDs)
	}
	if slices.Contains(secTaskIDs, sideTask.ID) {
		t.Fatalf("claimed sideTask leaked into secretary: %v", secTaskIDs)
	}

	// Verify explicit manual clear after promotion stays cleared even if makeDirection is called again on the active direction.
	none := ""
	if _, err := s.editTodo(ctx, sideTask.ID, db.TodoEdit{DirectionID: &none}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.makeDirection(ctx, "side0001", "", "", "Side Direction"); err != nil {
		t.Fatal(err)
	}
	if got := todoNow(s, sideTask.ID); got.DirectionID != "" {
		t.Fatalf("explicitly cleared direction_id was overwritten by idempotent makeDirection: %q", got.DirectionID)
	}
}

func TestReopenEndedDirectionDoesNotReclaimHandedBackOrClearedTasks(t *testing.T) {
	ctx := t.Context()
	s, f, _ := newDirectionClaimEnv(t)
	f.setSessions("box",
		proto.Session{MachineID: "box", SessionID: "leadw001", Status: proto.StatusWorking, State: proto.StateWorking, Agent: "claude"},
	)

	// Supervised task and unsupervised task created while lead0001 is a direction.
	supTask := onBoxTask(t, s, "leadw001", "lead0001", false, "Checks pass")
	unsupBeforeEnd := mustTodoFrom(t, s, "Unsupervised before end", "lead0001")
	if unsupBeforeEnd.DirectionID != "lead0001" {
		t.Fatalf("initial unsup direction = %q, want lead0001", unsupBeforeEnd.DirectionID)
	}

	// End lead0001: supTask hands back to main (conv1), unsupBeforeEnd loses its direction label.
	ended, err := s.endDirection(ctx, "lead0001")
	if err != nil || !ended {
		t.Fatalf("endDirection: %v %v", ended, err)
	}
	if got := todoNow(s, supTask.ID); got.Supervision == nil || got.Supervision.Supervisor != "conv1" || got.DirectionID != "" {
		t.Fatalf("ended supervised task = (%q, %+v)", got.DirectionID, got.Supervision)
	}
	if got := todoNow(s, unsupBeforeEnd.ID); got.DirectionID != "" {
		t.Fatalf("ended unsupervised task kept direction %q", got.DirectionID)
	}

	// Ensure EndedAt strictly follows unsupBeforeEnd.CreatedAt and strictly precedes unsupAfterEnd.CreatedAt.
	s.directions.mu.Lock()
	if d := s.directions.m["lead0001"]; d != nil && d.EndedAt != nil {
		endStamp := unsupBeforeEnd.CreatedAt.Add(time.Second)
		d.EndedAt = &endStamp
		s.saveDirectionsLocked(ctx)
	}
	s.directions.mu.Unlock()
	unsupAfterRow := s.newTaskTodoRow(ctx, "todo_unsup_after_end", "Unsupervised after end", "", "lead0001", "", "", "", "", "")
	unsupAfterRow.CreatedAt = unsupBeforeEnd.CreatedAt.Add(2 * time.Second)
	unsupAfterRow.UpdatedAt = unsupAfterRow.CreatedAt
	unsupAfterEnd, err := s.insertTodo(ctx, unsupAfterRow)
	if err != nil {
		t.Fatal(err)
	}
	if unsupAfterEnd.DirectionID != "" {
		t.Fatalf("post-end ordinary chat task unexpectedly got direction %q", unsupAfterEnd.DirectionID)
	}

	// Reopen lead0001 as a direction.
	if _, err := s.makeDirection(ctx, "lead0001", "", "", "Reopened"); err != nil {
		t.Fatalf("reopen makeDirection: %v", err)
	}

	// Handed-back supervised task and pre-end cleared unsupervised task must NOT be reclaimed.
	if got := todoNow(s, supTask.ID); got.Supervision.Supervisor != "conv1" || got.DirectionID != "" {
		t.Fatalf("reopening reclaimed handed-back task: dir=%q sup=%+v", got.DirectionID, got.Supervision)
	}
	if got := todoNow(s, unsupBeforeEnd.ID); got.DirectionID != "" {
		t.Fatalf("reopening reclaimed pre-end unsupervised task: dir=%q", got.DirectionID)
	}
	// New task opened after end while chat was ordinary SHOULD be claimed.
	if got := todoNow(s, unsupAfterEnd.ID); got.DirectionID != "lead0001" {
		t.Fatalf("reopening did not claim new post-end task: dir=%q", got.DirectionID)
	}
}

func TestBackfillPromotedDirectionTodosOnLoadReconcilesStrandedButPreservesExplicitClear(t *testing.T) {
	ctx := t.Context()
	st := newDirectionClaimMemStore()
	now := time.Now().UTC().Truncate(time.Second)
	promotedAt := now.Add(-10 * time.Minute)
	beforePromo := promotedAt.Add(-20 * time.Minute)
	afterPromo := promotedAt.Add(5 * time.Minute)

	if err := st.PutSetting(ctx, settingsKey, Settings{
		MachineID: "server",
		Main:      "conv1",
		Leaders:   []string{"lead1"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, directionsKey, map[string]*direction{
		"lead1": {MachineID: "server", By: directionByUser, At: promotedAt, Name: "Stranded Direction"},
	}); err != nil {
		t.Fatal(err)
	}
	// 1. Stranded task: created before promotion with direction_id="" and direction_stored=true, still supervised by lead1.
	if err := st.CreateTodo(ctx, db.TodoRow{
		ID: "todo_stranded", Title: "Stranded pre-upgrade task", Origin: "lead1",
		DirectionID: "", DirectionStored: true, CreatedAt: beforePromo, UpdatedAt: beforePromo,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutTodoSupervision(ctx, db.TodoSupervisionRow{
		TodoID: "todo_stranded", Supervisor: "lead1", SupervisorSource: "plan", State: "working", UpdatedAt: beforePromo,
	}); err != nil {
		t.Fatal(err)
	}
	// 2. Explicitly cleared after promotion: CreatedAt < promotedAt, but UpdatedAt > promotedAt (e.g. PATCH direction_id="").
	if err := st.CreateTodo(ctx, db.TodoRow{
		ID: "todo_cleared_after", Title: "Cleared after promotion", Origin: "lead1",
		DirectionID: "", DirectionStored: true, CreatedAt: beforePromo, UpdatedAt: afterPromo,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutTodoSupervision(ctx, db.TodoSupervisionRow{
		TodoID: "todo_cleared_after", Supervisor: "lead1", SupervisorSource: "plan", State: "working", UpdatedAt: afterPromo,
	}); err != nil {
		t.Fatal(err)
	}
	// 3. Created after promotion with explicit empty direction_id (e.g. directionless task).
	if err := st.CreateTodo(ctx, db.TodoRow{
		ID: "todo_post_promo_nodir", Title: "Directionless post-promotion", Origin: "lead1",
		DirectionID: "", DirectionStored: true, CreatedAt: afterPromo, UpdatedAt: afterPromo,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutTodoSupervision(ctx, db.TodoSupervisionRow{
		TodoID: "todo_post_promo_nodir", Supervisor: "lead1", SupervisorSource: "plan", State: "working", UpdatedAt: afterPromo,
	}); err != nil {
		t.Fatal(err)
	}

	f := newFakeHub()
	f.known["conv1"], f.known["lead1"] = true, true
	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true},
		proto.Session{SessionID: "lead1", MachineID: "server", Assistant: true},
	)
	s := newRestartedService(t, Options{Hub: f, Store: func() Store { return st }, Logf: t.Logf})
	if err := s.ensureTodosLoaded(ctx); err != nil {
		t.Fatal(err)
	}

	if got := todoNow(s, "todo_stranded"); got.DirectionID != "lead1" {
		t.Fatalf("stranded pre-promotion task not reconciled: direction_id=%q", got.DirectionID)
	}
	if got := todoNow(s, "todo_cleared_after"); got.DirectionID != "" {
		t.Fatalf("task explicitly cleared after promotion was overwritten: direction_id=%q", got.DirectionID)
	}
	if got := todoNow(s, "todo_post_promo_nodir"); got.DirectionID != "" {
		t.Fatalf("post-promotion directionless task was overwritten: direction_id=%q", got.DirectionID)
	}

	// Verify GET /api/v1/todos board projection and effective_direction_id agree with the direction tree.
	listResp := doTodoHTTP(s, http.MethodGet, "/api/v1/todos", "")
	if listResp.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos: %d %s", listResp.Code, listResp.Body.String())
	}
	var listed todosList
	if err := json.Unmarshal(listResp.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	effByID := map[string]string{}
	for _, row := range listed.Todos {
		effByID[row.ID] = row.EffectiveDirectionID
	}
	if effByID["todo_stranded"] != "lead1" {
		t.Fatalf("board effective_direction_id[todo_stranded] = %q, want lead1", effByID["todo_stranded"])
	}
	if effByID["todo_cleared_after"] != "" || effByID["todo_post_promo_nodir"] != "" {
		t.Fatalf("cleared/post-promo effective directions leaked: %+v", effByID)
	}
}

func TestApprovedLeadersChangeClaimsExistingOpenTasks(t *testing.T) {
	ctx := t.Context()
	st := newDirectionClaimMemStore()
	s, f := newQuietServiceOn(t, st)
	f.known["conv1"], f.known["side1"] = true, true
	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "side1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
	)
	f.setSessions("box",
		proto.Session{MachineID: "box", SessionID: "sidew101", Status: proto.StatusWorking, State: proto.StateWorking, Agent: "claude"},
	)

	sideTask := mustTodoFrom(t, s, "Side task before leadersChange", "side1")
	if err := s.superviseTodo(ctx, sideTask.ID, "side1", []string{"done"}, 10, "plan"); err != nil {
		t.Fatal(err)
	}
	if err := s.LinkTodoAgent(ctx, sideTask.ID, "box", "sidew101", "Worker", "/repo", "claude"); err != nil {
		t.Fatal(err)
	}
	if sideTask.DirectionID != "" {
		t.Fatalf("pre-upgrade direction_id = %q, want empty", sideTask.DirectionID)
	}

	raw, _ := json.Marshal(map[string]any{"action": "set", "key": "assistant.leaders", "value": []string{"side1"}})
	out := make(chan string, 1)
	go func() {
		r := s.Tool(ctx, ToolCall{Name: "persona_settings", Arguments: raw, MachineID: "server", SessionID: "conv1"})
		out <- r.Content[0].Text
	}()
	q, ok := awaitCard(s)
	if !ok {
		t.Fatal("no approval card")
	}
	allow := true
	answer, _ := json.Marshal(proto.Resolution{Allow: &allow})
	if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: q.ID, Answer: answer}); err != nil {
		t.Fatal(err)
	}
	<-out

	if !s.isLeader(ctx, "side1") {
		t.Fatal("side1 was not added to leaders")
	}
	if got := todoNow(s, sideTask.ID); got.DirectionID != "side1" {
		t.Fatalf("leadersChange did not claim sideTask: direction_id=%q", got.DirectionID)
	}
	tr := s.directionTree(ctx, time.Now())
	var sideNode *treeDirection
	for i := range tr.Directions {
		if tr.Directions[i].ID == "side1" {
			sideNode = &tr.Directions[i]
		}
	}
	if sideNode == nil || !sideNode.Running || !slices.Contains(taskIDs(*sideNode), sideTask.ID) {
		t.Fatalf("direction tree after leadersChange = %+v", sideNode)
	}
}
