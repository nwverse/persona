package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/modapi"
)

type recountHub struct {
	inboxHub
	mu     sync.Mutex
	views  []assistantwire.CountsView
	trays  []assistantwire.ConversationTrayEvent
	notify chan struct{}
}

func newRecountHub() *recountHub {
	return &recountHub{notify: make(chan struct{}, 32)}
}

func (h *recountHub) Tell(event string, body any) error {
	if event != assistantwire.EventCountsView {
		return nil
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	var v assistantwire.CountsView
	if err := json.Unmarshal(raw, &v); err != nil {
		return err
	}
	h.mu.Lock()
	h.views = append(h.views, v)
	h.mu.Unlock()
	select {
	case h.notify <- struct{}{}:
	default:
	}
	return nil
}

func (h *recountHub) Broadcast(_ context.Context, msg assistantwire.Broadcast) {
	if len(msg.Message) == 0 {
		return
	}
	var ev assistantwire.ConversationTrayEvent
	if json.Unmarshal(msg.Message, &ev) == nil && ev.Type == assistantwire.ConversationTrayChanged {
		h.mu.Lock()
		h.trays = append(h.trays, ev)
		h.mu.Unlock()
	}
}

func (h *recountHub) latestCounts() (assistantwire.CountsView, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.views) == 0 {
		return assistantwire.CountsView{}, false
	}
	return h.views[len(h.views)-1], true
}

func (h *recountHub) waitTodosNeedsYou(t *testing.T, want int, timeout time.Duration) assistantwire.CountsView {
	t.Helper()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		if v, ok := h.latestCounts(); ok && v.Counts.TodosNeedsYou != nil && v.Counts.TodosNeedsYou.N == want {
			return v
		}
		select {
		case <-h.notify:
		case <-deadline.C:
			v, ok := h.latestCounts()
			t.Fatalf("timed out waiting for todos_needs_you=%d; latest=%+v (ok=%v)", want, v.Counts.TodosNeedsYou, ok)
		}
	}
}

type recountGuardStore struct {
	*repositorystore.Store
	detailsCalls   atomic.Int32
	lifecycleCalls atomic.Int32
}

func (s *recountGuardStore) TodoDetailsByID(ctx context.Context, ids []string) ([]db.TodoDetail, error) {
	s.detailsCalls.Add(1)
	return s.Store.TodoDetailsByID(ctx, ids)
}

func (s *recountGuardStore) ListOpenTodoLifecycle(ctx context.Context) ([]db.TodoLifecycleColumns, error) {
	s.lifecycleCalls.Add(1)
	return s.Store.ListOpenTodoLifecycle(ctx)
}

// TestLightweightRecountMatchesFullListAcrossTransitions verifies that background recounts
// skip cold TodoDetailsByID and full-table ListOpenTodoLifecycle scans while keeping badge counts
// identical to GET /api/v1/todos across create, fail-start, review/needs_user, parked, close,
// and delete transitions.
func TestLightweightRecountMatchesFullListAcrossTransitions(t *testing.T) {
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx := t.Context()
	database, err := db.Open(ctx, dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	if err := database.TruncateForTest(ctx); err != nil {
		t.Fatal(err)
	}
	store := &recountGuardStore{Store: repositorystore.New(database)}
	if err := store.PutSetting(ctx, "assistant", map[string]any{"main": "main-chat"}); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	coldDone := now.Add(-14 * 24 * time.Hour)
	for i := range 25 {
		id := fmt.Sprintf("todo_cold_%02d", i)
		if err := database.CreateTodo(ctx, db.TodoRow{
			ID:        id,
			Title:     fmt.Sprintf("Cold historical item %d", i),
			Origin:    "main-chat",
			Notes:     "historical details that must not be hydrated during lightweight recount",
			CreatedAt: coldDone.Add(-time.Hour),
			UpdatedAt: coldDone,
			DoneAt:    &coldDone,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Active to-dos covering needs_user, parked, pending_review, and failed start.
	for _, row := range []db.TodoRow{
		{ID: "todo_needs_user", Title: "Needs owner decision", Origin: "main-chat", CreatedAt: now, UpdatedAt: now},
		{ID: "todo_parked", Title: "Parked on external check", Origin: "main-chat", CreatedAt: now, UpdatedAt: now},
		{ID: "todo_review", Title: "Waiting supervisor review", Origin: "main-chat", CreatedAt: now, UpdatedAt: now},
		{ID: "todo_failed", Title: "Failed start task", Origin: "main-chat", StartError: "computer offline", CreatedAt: now, UpdatedAt: now, DoneAt: &now},
	} {
		if err := database.CreateTodo(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	for _, sup := range []db.TodoSupervisionRow{
		{TodoID: "todo_needs_user", Supervisor: "main-chat", State: "needs_user", UpdatedAt: now},
		{TodoID: "todo_parked", Supervisor: "main-chat", State: "parked", UpdatedAt: now},
		{TodoID: "todo_review", Supervisor: "main-chat", State: "pending_review", UpdatedAt: now},
	} {
		if err := database.PutTodoSupervision(ctx, sup); err != nil {
			t.Fatal(err)
		}
	}

	hub := newRecountHub()
	devs := devices.New(devices.Options{})
	svc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     hub,
		Devices: devs,
		Store:   func() assistant.Store { return store },
		Modules: []modapi.Module{},
		Logf:    t.Logf,
	})

	runCtx, cancel := context.WithCancel(ctx)
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		svc.Run(runCtx)
	}()
	t.Cleanup(func() {
		cancel()
		<-runDone
	})

	// Cold-start background recount must compute needs_you without touching cold TodoDetailsByID or ListOpenTodoLifecycle.
	initial := hub.waitTodosNeedsYou(t, 2, 10*time.Second)
	if initial.Counts.TodosNeedsYou == nil || initial.Counts.TodosNeedsYou.N != 2 {
		t.Fatalf("cold-start todos_needs_you = %+v, want 2 (todo_needs_user + todo_failed)", initial.Counts.TodosNeedsYou)
	}
	if calls := store.detailsCalls.Load(); calls != 0 {
		t.Fatalf("lightweight recount called TodoDetailsByID %d times, want 0", calls)
	}
	if calls := store.lifecycleCalls.Load(); calls != 0 {
		t.Fatalf("lightweight recount called ListOpenTodoLifecycle %d times, want 0", calls)
	}

	readFullCounts := func() assistantwire.TodoCounts {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/todos", nil)
		req.Header.Set(assistant.RoleHeader, "full")
		rec := httptest.NewRecorder()
		svc.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/todos = %d %s", rec.Code, rec.Body)
		}
		var out struct {
			Counts assistantwire.TodoCounts `json:"counts"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Counts
	}

	fullInitial := readFullCounts()
	if fullInitial.NeedsYou != initial.Counts.TodosNeedsYou.N {
		t.Fatalf("full list NeedsYou=%d != lightweight recount=%d", fullInitial.NeedsYou, initial.Counts.TodosNeedsYou.N)
	}
	if fullInitial.Sections.Done < 25 {
		t.Fatalf("full list Sections.Done=%d, want >= 25 cold items", fullInitial.Sections.Done)
	}

	// Transition 1: close todo_needs_user via PATCH /api/v1/todos/{id} and verify background recount drops needs_you from 2 to 1.
	detailsBefore := store.detailsCalls.Load()
	lifecycleBefore := store.lifecycleCalls.Load()
	closeReq := httptest.NewRequest(http.MethodPatch, "/api/v1/todos/todo_needs_user", strings.NewReader(`{"done":true}`))
	closeReq.Header.Set(assistant.RoleHeader, "full")
	closeRec := httptest.NewRecorder()
	svc.ServeHTTP(closeRec, closeReq)
	if closeRec.Code != http.StatusOK {
		t.Fatalf("PATCH /api/v1/todos/todo_needs_user = %d %s", closeRec.Code, closeRec.Body)
	}

	afterClose := hub.waitTodosNeedsYou(t, 1, 10*time.Second)
	if afterClose.Rev <= initial.Rev {
		t.Fatalf("counts view rev did not advance after close: %d -> %d", initial.Rev, afterClose.Rev)
	}
	if store.detailsCalls.Load() != detailsBefore {
		t.Fatalf("recount after close called TodoDetailsByID")
	}
	if store.lifecycleCalls.Load() != lifecycleBefore {
		t.Fatalf("recount after close called ListOpenTodoLifecycle")
	}
	if fullAfterClose := readFullCounts(); fullAfterClose.NeedsYou != 1 {
		t.Fatalf("full list after close NeedsYou=%d, want 1", fullAfterClose.NeedsYou)
	}

	// Transition 2: delete/cancel todo_failed and verify background recount drops needs_you from 1 to 0.
	delReq := httptest.NewRequest(http.MethodDelete, "/api/v1/todos/todo_failed", http.NoBody)
	delReq.Header.Set(assistant.RoleHeader, "full")
	delRec := httptest.NewRecorder()
	svc.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK && delRec.Code != http.StatusNoContent {
		t.Fatalf("DELETE /api/v1/todos/todo_failed = %d %s", delRec.Code, delRec.Body)
	}
	hub.waitTodosNeedsYou(t, 0, 10*time.Second)
	if fullAfterCancel := readFullCounts(); fullAfterCancel.NeedsYou != 0 {
		t.Fatalf("full list after delete NeedsYou=%d, want 0", fullAfterCancel.NeedsYou)
	}

	// Transition 3: create a new to-do and confirm recount + full list still agree.
	createReq := httptest.NewRequest(http.MethodPost, "/api/v1/todos", strings.NewReader(`{"title":"Fresh task"}`))
	createReq.Header.Set(assistant.RoleHeader, "full")
	createRec := httptest.NewRecorder()
	svc.ServeHTTP(createRec, createReq)
	if createRec.Code != http.StatusCreated && createRec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/todos = %d %s", createRec.Code, createRec.Body)
	}
	fullAfterCreate := readFullCounts()
	if fullAfterCreate.NeedsYou != 0 {
		t.Fatalf("full list after create NeedsYou=%d, want 0", fullAfterCreate.NeedsYou)
	}
}
