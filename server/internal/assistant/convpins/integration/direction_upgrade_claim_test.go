package integration_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	g "github.com/nwverse/persona/server/internal/assistant/convtags/grouptest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type directionTreeResp struct {
	Directions []struct {
		ID        string `json:"id"`
		Secretary bool   `json:"secretary"`
		Running   bool   `json:"running"`
		Tasks     []struct {
			ID    string `json:"id"`
			State string `json:"state"`
		} `json:"tasks"`
	} `json:"directions"`
	Conversations []struct {
		ID    string `json:"id"`
		Tasks []struct {
			ID string `json:"id"`
		} `json:"tasks"`
	} `json:"conversations"`
}

func doJSON(t *testing.T, svc http.Handler, method, path, body string, wantCode int) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	if rec.Code != wantCode {
		t.Fatalf("%s %s: status=%d want=%d body=%s", method, path, rec.Code, wantCode, rec.Body.String())
	}
	return rec
}

func readTree(t *testing.T, svc http.Handler) directionTreeResp {
	t.Helper()
	rec := doJSON(t, svc, http.MethodGet, "/api/v1/assistant/directions/tree?conversation_homes=1", "", http.StatusOK)
	var out directionTreeResp
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode direction tree: %v body=%s", err, rec.Body.String())
	}
	return out
}

func todoDirInStore(t *testing.T, st *memTodoStore, id string) (string, bool) {
	t.Helper()
	row, err := st.GetTodo(t.Context(), id)
	if err != nil {
		t.Fatalf("GetTodo(%s): %v", id, err)
	}
	return row.DirectionID, row.DirectionStored
}

func workingAgent(id string) proto.Session {
	s := codingAgent(id, proto.StatusWorking)
	s.State = proto.StateWorking
	return s
}

func TestMakeDirectionClaimsExistingOpenTasksAndShowsRunningInTree(t *testing.T) {
	ctx := t.Context()
	st := newMemTodoStore()
	seedProfileRaw(t, st, "main-0001", []string{"dir-a", "dir-b"})
	now := time.Now().UTC().Truncate(time.Second)
	closedAt := now.Add(-time.Hour)
	g.Put(t, st, settings.DirectionsKey, map[string]any{
		"dir-a": map[string]any{"machine_id": "mac", "by": "user", "at": now.Add(-time.Hour), "name": "Dir A"},
		"dir-b": map[string]any{"machine_id": "mac", "by": "user", "at": now.Add(-time.Hour), "name": "Dir B"},
	})

	// Seed pre-upgrade tasks opened by ordinary conversation side-0001 (direction_id="" with direction_stored=true).
	rows := []db.TodoRow{
		{ID: "todo_side_sup", Title: "Side working task", Origin: "side-0001", DirectionID: "", DirectionStored: true, CreatedAt: now, UpdatedAt: now},
		{ID: "todo_side_child", Title: "Side child step", PartOf: "todo_side_sup", Origin: "main-0001", DirectionID: "", DirectionStored: true, CreatedAt: now, UpdatedAt: now},
		{ID: "todo_side_unsup", Title: "Side planned follow-up", Origin: "side-0001", DirectionID: "", DirectionStored: true, CreatedAt: now, UpdatedAt: now},
		{ID: "todo_side_leader", Title: "Side task leader", Origin: "side-0001", DirectionID: "", DirectionStored: true, CreatedAt: now, UpdatedAt: now},
		{ID: "todo_side_worker", Title: "Side worker under leader", Origin: "side-0001", DirectionID: "", DirectionStored: true, CreatedAt: now, UpdatedAt: now},
		{ID: "todo_other_dir", Title: "Explicit other direction", Origin: "side-0001", DirectionID: "dir-b", DirectionStored: true, CreatedAt: now, UpdatedAt: now},
		{ID: "todo_main_sup", Title: "Main supervised from side", Origin: "side-0001", DirectionID: "", DirectionStored: true, CreatedAt: now, UpdatedAt: now},
		{ID: "todo_closed", Title: "Closed side task", Origin: "side-0001", DirectionID: "", DirectionStored: true, DoneAt: &closedAt, CreatedAt: closedAt, UpdatedAt: closedAt},
	}
	for _, row := range rows {
		if err := st.CreateTodo(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	for _, sup := range []db.TodoSupervisionRow{
		{TodoID: "todo_side_sup", Supervisor: "side-0001", SupervisorSource: "plan", State: "working", UpdatedAt: now},
		{TodoID: "todo_side_leader", Supervisor: "side-0001", SupervisorSource: "plan", State: "working", UpdatedAt: now},
		{TodoID: "todo_side_worker", Supervisor: "mac/tldr-0001", SupervisorSource: "plan", State: "working", UpdatedAt: now},
		{TodoID: "todo_main_sup", Supervisor: "main-0001", SupervisorSource: "explicit", State: "working", UpdatedAt: now},
	} {
		if err := st.PutTodoSupervision(ctx, sup); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.LinkTodoAgentWithSource(ctx, "todo_side_sup", "mac", "sidew-001", "Side worker", "/repo", "claude", "", "", "", now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.LinkTodoAgentWithSource(ctx, "todo_side_leader", "mac", "tldr-0001", "Leader", "/repo", "claude", "", "leader", "", now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.LinkTodoAgentWithSource(ctx, "todo_side_worker", "mac", "twrk-0001", "Worker", "/repo", "claude", "", "worker", "todo_side_leader", now); err != nil {
		t.Fatal(err)
	}

	svc, _ := newHandoffService(t, st,
		idleAssistant("main-0001"), idleAssistant("dir-a"), idleAssistant("dir-b"), idleAssistant("side-0001"),
		workingAgent("sidew-001"), workingAgent("tldr-0001"), workingAgent("twrk-0001"),
	)

	// Promote side-0001 to a direction through the real HTTP endpoint.
	doJSON(t, svc, http.MethodPost, "/api/v1/assistant/directions/side-0001/make", `{"title":"Side Direction"}`, http.StatusOK)

	for _, id := range []string{"todo_side_sup", "todo_side_child", "todo_side_unsup", "todo_side_leader", "todo_side_worker"} {
		dir, stored := todoDirInStore(t, st, id)
		if dir != "side-0001" || !stored {
			t.Fatalf("%s direction = (%q, stored=%v), want (side-0001, true)", id, dir, stored)
		}
	}
	if dir, _ := todoDirInStore(t, st, "todo_other_dir"); dir != "dir-b" {
		t.Fatalf("other-direction task changed: %q", dir)
	}
	if dir, _ := todoDirInStore(t, st, "todo_main_sup"); dir != "" {
		t.Fatalf("main-supervised task should not be claimed: %q", dir)
	}
	if dir, _ := todoDirInStore(t, st, "todo_closed"); dir != "" {
		t.Fatalf("closed task should not be claimed: %q", dir)
	}

	tree := readTree(t, svc)
	var sideRunning bool
	var sideIDs, secIDs []string
	foundSide := false
	for _, d := range tree.Directions {
		if d.ID == "side-0001" {
			foundSide = true
			sideRunning = d.Running
			for _, tk := range d.Tasks {
				sideIDs = append(sideIDs, tk.ID)
			}
		}
		if d.Secretary {
			for _, tk := range d.Tasks {
				secIDs = append(secIDs, tk.ID)
			}
		}
	}
	if !foundSide || !sideRunning {
		t.Fatalf("side-0001 node found=%v running=%v tasks=%v", foundSide, sideRunning, sideIDs)
	}
	for _, want := range []string{"todo_side_sup", "todo_side_child", "todo_side_unsup", "todo_side_leader"} {
		if !slices.Contains(sideIDs, want) {
			t.Fatalf("side-0001 tree tasks = %v, missing %s", sideIDs, want)
		}
	}
	if !slices.Contains(secIDs, "todo_main_sup") {
		t.Fatalf("main-supervised task missing from secretary: %v", secIDs)
	}
	if slices.Contains(secIDs, "todo_side_sup") {
		t.Fatalf("claimed task leaked into secretary: %v", secIDs)
	}

	// Explicit manual clear after promotion stays cleared even when /make is invoked again on the active direction.
	doJSON(t, svc, http.MethodPatch, "/api/v1/todos/todo_side_sup", `{"direction_id":""}`, http.StatusOK)
	doJSON(t, svc, http.MethodPost, "/api/v1/assistant/directions/side-0001/make", `{"title":"Side Direction"}`, http.StatusOK)
	if dir, _ := todoDirInStore(t, st, "todo_side_sup"); dir != "" {
		t.Fatalf("explicitly cleared direction_id was overwritten by idempotent /make: %q", dir)
	}
}

func TestReopenEndedDirectionDoesNotReclaimHandedBackOrClearedTasks(t *testing.T) {
	ctx := t.Context()
	st := newMemTodoStore()
	seedProfileRaw(t, st, "main-0001", []string{"dir-a", "dir-b"})
	now := time.Now().UTC().Truncate(time.Second)
	beforeEnd := now.Add(-10 * time.Minute)
	g.Put(t, st, settings.DirectionsKey, map[string]any{
		"dir-a": map[string]any{"machine_id": "mac", "by": "user", "at": beforeEnd.Add(-time.Hour), "name": "Dir A"},
		"dir-b": map[string]any{"machine_id": "mac", "by": "user", "at": beforeEnd.Add(-time.Hour), "name": "Dir B"},
	})
	for _, row := range []db.TodoRow{
		{ID: "todo_sup_before", Title: "Supervised before end", Origin: "dir-a", DirectionID: "dir-a", DirectionStored: true, CreatedAt: beforeEnd, UpdatedAt: beforeEnd},
		{ID: "todo_unsup_before", Title: "Unsupervised before end", Origin: "dir-a", DirectionID: "dir-a", DirectionStored: true, CreatedAt: beforeEnd, UpdatedAt: beforeEnd},
	} {
		if err := st.CreateTodo(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.PutTodoSupervision(ctx, db.TodoSupervisionRow{
		TodoID: "todo_sup_before", Supervisor: "dir-a", SupervisorSource: "plan", State: "working", UpdatedAt: beforeEnd,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.LinkTodoAgentWithSource(ctx, "todo_sup_before", "mac", "agent-a", "Worker", "/repo", "claude", "", "", "", beforeEnd); err != nil {
		t.Fatal(err)
	}

	svc, _ := newHandoffService(t, st,
		idleAssistant("main-0001"), idleAssistant("dir-a"), idleAssistant("dir-b"),
		workingAgent("agent-a"),
	)

	// End dir-a: supervised task transfers to main, unsupervised task loses its direction_id label.
	doJSON(t, svc, http.MethodPost, "/api/v1/assistant/directions/dir-a/end", "", http.StatusOK)

	if dir, _ := todoDirInStore(t, st, "todo_sup_before"); dir != "" {
		t.Fatalf("ended supervised task kept direction_id %q", dir)
	}
	st.tmu.Lock()
	supAfterEnd := st.sups["todo_sup_before"].Supervisor
	st.tmu.Unlock()
	if supAfterEnd != "main-0001" {
		t.Fatalf("ended supervised task supervisor = %q, want main-0001", supAfterEnd)
	}
	if dir, _ := todoDirInStore(t, st, "todo_unsup_before"); dir != "" {
		t.Fatalf("ended unsupervised task kept direction_id %q", dir)
	}

	// Seed a new task opened in dir-a after it became an ordinary conversation (CreatedAt > EndedAt).
	var dirs map[string]map[string]any
	if _, err := st.Setting(ctx, settings.DirectionsKey, &dirs); err != nil {
		t.Fatal(err)
	}
	afterEndAt := now.Add(2 * time.Second)
	if rec := dirs["dir-a"]; rec != nil {
		rec["ended_at"] = now
		g.Put(t, st, settings.DirectionsKey, dirs)
	}
	const afterEndID = "todo_unsup_after_end"
	if err := st.CreateTodo(ctx, db.TodoRow{
		ID: afterEndID, Title: "Unsupervised after end", Origin: "dir-a",
		DirectionID: "", DirectionStored: true, CreatedAt: afterEndAt, UpdatedAt: afterEndAt,
	}); err != nil {
		t.Fatal(err)
	}
	// Restart service so both directions and todos load the post-end state cleanly before reopening.
	svc2, _ := newHandoffService(t, st,
		idleAssistant("main-0001"), idleAssistant("dir-a"), idleAssistant("dir-b"),
		workingAgent("agent-a"),
	)
	doJSON(t, svc2, http.MethodPost, "/api/v1/assistant/directions/dir-a/make", `{"title":"Reopened"}`, http.StatusOK)

	if dir, _ := todoDirInStore(t, st, "todo_sup_before"); dir != "" {
		t.Fatalf("reopening reclaimed handed-back supervised task: dir=%q", dir)
	}
	st.tmu.Lock()
	supAfterReopen := st.sups["todo_sup_before"].Supervisor
	st.tmu.Unlock()
	if supAfterReopen != "main-0001" {
		t.Fatalf("reopening stole supervisor from main: %q", supAfterReopen)
	}
	if dir, _ := todoDirInStore(t, st, "todo_unsup_before"); dir != "" {
		t.Fatalf("reopening reclaimed pre-end cleared unsupervised task: dir=%q", dir)
	}
	if dir, _ := todoDirInStore(t, st, afterEndID); dir != "dir-a" {
		t.Fatalf("reopening did not claim new post-end task: dir=%q", dir)
	}
}

func TestBackfillPromotedDirectionTodosOnLoadReconcilesStrandedButPreservesExplicitClear(t *testing.T) {
	ctx := t.Context()
	st := newMemTodoStore()
	now := time.Now().UTC().Truncate(time.Second)
	promotedAt := now.Add(-10 * time.Minute)
	beforePromo := promotedAt.Add(-20 * time.Minute)
	afterPromo := promotedAt.Add(5 * time.Minute)

	seedProfileRaw(t, st, "main-0001", []string{"dir-a"})
	g.Put(t, st, settings.DirectionsKey, map[string]any{
		"dir-a": map[string]any{"machine_id": "mac", "by": "user", "at": promotedAt, "name": "Stranded Direction"},
	})
	for _, row := range []db.TodoRow{
		{ID: "todo_stranded", Title: "Stranded pre-upgrade task", Origin: "dir-a", DirectionID: "", DirectionStored: true, CreatedAt: beforePromo, UpdatedAt: beforePromo},
		{ID: "todo_cleared_after", Title: "Cleared after promotion", Origin: "dir-a", DirectionID: "", DirectionStored: true, CreatedAt: beforePromo, UpdatedAt: afterPromo},
		{ID: "todo_post_promo_nodir", Title: "Directionless post-promotion", Origin: "dir-a", DirectionID: "", DirectionStored: true, CreatedAt: afterPromo, UpdatedAt: afterPromo},
	} {
		if err := st.CreateTodo(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	for _, sup := range []db.TodoSupervisionRow{
		{TodoID: "todo_stranded", Supervisor: "dir-a", SupervisorSource: "plan", State: "working", UpdatedAt: beforePromo},
		{TodoID: "todo_cleared_after", Supervisor: "dir-a", SupervisorSource: "plan", State: "working", UpdatedAt: afterPromo},
		{TodoID: "todo_post_promo_nodir", Supervisor: "dir-a", SupervisorSource: "plan", State: "working", UpdatedAt: afterPromo},
	} {
		if err := st.PutTodoSupervision(ctx, sup); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.LinkTodoAgentWithSource(ctx, "todo_stranded", "mac", "agent-stranded", "Worker", "/repo", "claude", "", "", "", beforePromo); err != nil {
		t.Fatal(err)
	}

	svc, _ := newHandoffService(t, st,
		idleAssistant("main-0001"), idleAssistant("dir-a"),
		workingAgent("agent-stranded"),
	)

	// Trigger to-do load via GET /api/v1/todos and check both persisted direction_id and effective_direction_id.
	rec := doJSON(t, svc, http.MethodGet, "/api/v1/todos", "", http.StatusOK)
	var listed struct {
		Todos []struct {
			ID                   string `json:"id"`
			EffectiveDirectionID string `json:"effective_direction_id"`
		} `json:"todos"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	eff := map[string]string{}
	for _, td := range listed.Todos {
		eff[td.ID] = td.EffectiveDirectionID
	}

	if dir, _ := todoDirInStore(t, st, "todo_stranded"); dir != "dir-a" || eff["todo_stranded"] != "dir-a" {
		t.Fatalf("stranded task = (stored=%q, effective=%q), want dir-a", dir, eff["todo_stranded"])
	}
	if dir, _ := todoDirInStore(t, st, "todo_cleared_after"); dir != "" || eff["todo_cleared_after"] != "" {
		t.Fatalf("task explicitly cleared after promotion leaked: stored=%q effective=%q", dir, eff["todo_cleared_after"])
	}
	if dir, _ := todoDirInStore(t, st, "todo_post_promo_nodir"); dir != "" || eff["todo_post_promo_nodir"] != "" {
		t.Fatalf("post-promotion directionless task leaked: stored=%q effective=%q", dir, eff["todo_post_promo_nodir"])
	}

	tree := readTree(t, svc)
	var dirATasks []string
	var dirARunning bool
	for _, d := range tree.Directions {
		if d.ID == "dir-a" {
			dirARunning = d.Running
			for _, tk := range d.Tasks {
				dirATasks = append(dirATasks, tk.ID)
			}
		}
	}
	if !dirARunning || !slices.Equal(dirATasks, []string{"todo_stranded"}) {
		t.Fatalf("dir-a tree after startup backfill: running=%v tasks=%v", dirARunning, dirATasks)
	}
}

func TestApprovedLeadersChangeClaimsExistingOpenTasks(t *testing.T) {
	ctx := t.Context()
	st := newMemTodoStore()
	seedProfileRaw(t, st, "main-0001", []string{})
	now := time.Now().UTC().Truncate(time.Second)

	if err := st.CreateTodo(ctx, db.TodoRow{
		ID: "todo_before_leaders", Title: "Side task before leadersChange", Origin: "side-0001",
		DirectionID: "", DirectionStored: true, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutTodoSupervision(ctx, db.TodoSupervisionRow{
		TodoID: "todo_before_leaders", Supervisor: "side-0001", SupervisorSource: "plan", State: "working", UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.LinkTodoAgentWithSource(ctx, "todo_before_leaders", "mac", "sidew-201", "Worker", "/repo", "claude", "", "", "", now); err != nil {
		t.Fatal(err)
	}

	host := &node{Node: g.Inventory("mac")}
	host.Rows = []proto.Session{
		idleAssistant("main-0001"), idleAssistant("side-0001"),
		workingAgent("sidew-201"),
	}
	svc := assistant.New(assistant.Options{
		Store:   func() assistant.Store { return st },
		Hub:     host,
		Devices: host.Fleet(),
		Modules: []modapi.Module{},
	})

	raw, _ := json.Marshal(map[string]any{"action": "set", "key": "assistant.leaders", "value": []string{"side-0001"}})
	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- svc.Tool(ctx, assistant.ToolCall{
			MachineID: "mac", SessionID: "main-0001", Name: "persona_settings", Arguments: raw,
		})
	}()

	var card proto.Interaction
	select {
	case card = <-host.Cards:
	case res := <-done:
		t.Fatalf("persona_settings returned without approval card: %+v", res)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for assistant.leaders approval card")
	}
	allow := true
	answer, _ := json.Marshal(proto.Resolution{Allow: &allow})
	if _, err := svc.Action(ctx, assistant.Action{Op: "answer", InteractionID: card.ID, Answer: answer}); err != nil {
		t.Fatal(err)
	}
	res := <-done
	if res.IsError {
		t.Fatalf("persona_settings set leaders failed: %+v", res)
	}

	if dir, _ := todoDirInStore(t, st, "todo_before_leaders"); dir != "side-0001" {
		t.Fatalf("leadersChange did not claim task: direction_id=%q", dir)
	}
	tree := readTree(t, svc)
	var sideTasks []string
	var sideRunning bool
	for _, d := range tree.Directions {
		if d.ID == "side-0001" {
			sideRunning = d.Running
			for _, tk := range d.Tasks {
				sideTasks = append(sideTasks, tk.ID)
			}
		}
	}
	if !sideRunning || !slices.Contains(sideTasks, "todo_before_leaders") {
		t.Fatalf("direction tree after leadersChange: running=%v tasks=%v", sideRunning, sideTasks)
	}
}
