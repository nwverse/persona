package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type pushCountingHub struct {
	*recountHub
	todosPushes atomic.Int32
	pushCh      chan struct{}
}

func (h *pushCountingHub) Broadcast(ctx context.Context, msg w.Broadcast) {
	var ev w.ChangedEvent
	if json.Unmarshal(msg.Message, &ev) == nil && ev.Type == w.TodosChanged {
		h.todosPushes.Add(1)
		select {
		case h.pushCh <- struct{}{}:
		default:
		}
	}
	h.recountHub.Broadcast(ctx, msg)
}

// TestTasksEarly304StableAcrossPartialRecountAndHistoricalChildren verifies the full production
// scenario with open parents linked to >7d closed children (both cold-evicted and resident):
//  1. Zero DB writes produce zero self-exciting {"type":"todos"} pushes after startup settles,
//     even after background countTodosLight actually runs (confirmed via CountsView publication).
//  2. Both /api/v1/tasks/revision and /api/v1/tasks stay on the early 304 fast path (0 heavy DB
//     queries) across background countTodosLight and partial ViewRecheckBatch passes.
//  3. A real active-run transition still immediately invalidates 304 to 200.
func TestTasksEarly304StableAcrossPartialRecountAndHistoricalChildren(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	st := newScale2400Store(10, 200, now)
	oldDone := now.Add(-15 * 24 * time.Hour)

	st.mu.Lock()
	// Cold historical child linked to open parent (outside residentIDs, folded into v.listed[""]).
	coldChild := st.todos["todo_closed_0000"]
	coldChild.PartOf = "todo_open_0000"
	coldChild.DoneAt = &oldDone
	coldChild.UpdatedAt = oldDone
	st.todos["todo_closed_0000"] = coldChild

	// Resident >7d closed child linked to open parent (inside residentIDs, pulled into SelectLiveIDs).
	resChildID := "todo_res_old_child"
	st.todos[resChildID] = db.TodoRow{
		ID:            resChildID,
		Title:         "Resident old closed child",
		Origin:        "conv_main",
		PartOf:        "todo_open_0000",
		CreatedAt:     oldDone.Add(-time.Hour),
		UpdatedAt:     oldDone,
		DoneAt:        &oldDone,
		StateRevision: 2,
		Terminal: &db.TodoTerminalHeader{
			Lifecycle:      "closed",
			CloseReason:    "user_done",
			ExecutionState: "idle",
		},
	}
	st.allIDs = append(st.allIDs, resChildID)
	st.residentIDs = append(st.residentIDs, resChildID)
	slices.Sort(st.residentIDs)
	st.states[resChildID] = db.TodoStateRow{
		State: db.TodoStateRecord{Lifecycle: "closed", CloseReason: "user_done", ExecutionState: "idle"},
	}
	st.stateVer[resChildID] = "2"
	st.mu.Unlock()

	var cfg assistant.Settings
	cfg.Main = "conv_main"
	_ = st.PutSetting(ctx, "assistant", cfg)

	devs := newScale2400Devices(now)
	working := []proto.Session{{
		SessionID:  "run_linked",
		Title:      "Linked worker",
		State:      proto.StateWorking,
		Status:     proto.StatusWorking,
		StateSince: now.Add(-time.Minute),
		UpdatedAt:  now,
		Activity:   "running tests",
	}}
	devs.setSessions("mac", working)

	hub := &pushCountingHub{recountHub: newRecountHub(), pushCh: make(chan struct{}, 32)}
	svc := newService(assistant.Options{
		ID:      "assistant",
		Hub:     hub,
		Store:   func() assistant.Store { return st },
		Devices: devs,
		Logf:    func(string, ...any) {},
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
		svc.Close()
	})
	svc.FleetUp(runCtx)

	res := doScaleReq(svc, "/api/v1/tasks", "")
	etag := res.Header().Get("ETag")
	rev := res.Header().Get(w.TaskRevisionHeader)
	if res.Code != http.StatusOK || etag == "" || rev == "" {
		t.Fatalf("initial GET /api/v1/tasks failed: code=%d etag=%q rev=%q", res.Code, etag, rev)
	}

	// Wait for the initial background countTodosLight publication (CountsView todos_needs_you = 0).
	hub.waitTodosNeedsYou(t, 0, 3*time.Second)
	res = doScaleReq(svc, "/api/v1/tasks", "")
	etag = res.Header().Get("ETag")
	rev = res.Header().Get(w.TaskRevisionHeader)
	if res.Code != http.StatusOK || etag == "" || rev == "" {
		t.Fatalf("post-startup GET /api/v1/tasks failed: code=%d etag=%q rev=%q", res.Code, etag, rev)
	}
	// If startup read was at gen=0 (Differ armed), wait for that one-time startup push and re-read once.
	settleTimer := time.NewTimer(1300 * time.Millisecond)
	select {
	case <-hub.pushCh:
		settleTimer.Stop()
		res = doScaleReq(svc, "/api/v1/tasks", "")
		etag = res.Header().Get("ETag")
		rev = res.Header().Get(w.TaskRevisionHeader)
	case <-settleTimer.C:
	}
	// Drain any buffered push notifications already delivered before measuring steady state.
	for {
		select {
		case <-hub.pushCh:
		default:
			goto drained
		}
	}
drained:
	pushesBefore := hub.todosPushes.Load()
	// Wait past todosCountSettle + revision.Settle (2.5s) to prove countTodosLight does not self-excite.
	quietWindow := time.NewTimer(2500 * time.Millisecond)
	defer quietWindow.Stop()
	select {
	case <-hub.pushCh:
		t.Fatalf("self-exciting push loop with zero DB writes: pushes grew %d -> %d", pushesBefore, hub.todosPushes.Load())
	case <-quietWindow.C:
	}
	if pushesAfter := hub.todosPushes.Load(); pushesAfter != pushesBefore {
		t.Fatalf("self-exciting push loop with zero DB writes: pushes grew %d -> %d", pushesBefore, pushesAfter)
	}

	// Verify /api/v1/tasks/revision and /api/v1/tasks both hit early 304 with 0 heavy queries.
	if revRes := doScaleReq(svc, "/api/v1/tasks/revision", rev); revRes.Code != http.StatusNotModified {
		t.Fatalf("/api/v1/tasks/revision flipped after recount: code=%d rev=%q (was %q)", revRes.Code, revRes.Header().Get(w.TaskRevisionHeader), rev)
	}
	st.resetCounts()
	if listRes := doScaleReq(svc, "/api/v1/tasks", etag); listRes.Code != http.StatusNotModified || st.totalHeavyQueries() != 0 {
		t.Fatalf("early 304 missed after recount: code=%d heavy_q=%d (want 304, 0 heavy_q)", listRes.Code, st.totalHeavyQueries())
	}

	// Also exercise a partial ViewRecheckBatch directly with unchanged sessions (including the
	// resident >7d closed child todo_res_old_child pulled in by AroundIDs) and verify the task
	// revision and early 304 remain completely stable.
	svc.SessionsChanged(ctx, w.DeviceSessions{MachineID: "mac", Sessions: working})
	svc.ViewSettle()
	if revRes := doScaleReq(svc, "/api/v1/tasks/revision", rev); revRes.Code != http.StatusNotModified {
		t.Fatalf("/api/v1/tasks/revision flipped after ViewRecheckBatch: code=%d rev=%q (was %q)", revRes.Code, revRes.Header().Get(w.TaskRevisionHeader), rev)
	}
	st.resetCounts()
	if listRes := doScaleReq(svc, "/api/v1/tasks", etag); listRes.Code != http.StatusNotModified || st.totalHeavyQueries() != 0 {
		t.Fatalf("early 304 missed after ViewRecheckBatch: code=%d heavy_q=%d (want 304, 0 heavy_q)", listRes.Code, st.totalHeavyQueries())
	}

	// Verify a real active-run transition still immediately invalidates 304 to 200.
	asking := []proto.Session{{
		SessionID:           "run_linked",
		Title:               "Linked worker",
		State:               proto.StateNeedsYou,
		Status:              proto.StatusBlocked,
		PendingInteractions: 1,
		Asks:                "Need approval",
		StateSince:          now.Add(time.Second),
		UpdatedAt:           now.Add(time.Second),
	}}
	devs.setSessions("mac", asking)
	svc.SessionsChanged(ctx, w.DeviceSessions{MachineID: "mac", Sessions: asking})

	fresh := doScaleReq(svc, "/api/v1/tasks", etag)
	if fresh.Code != http.StatusOK {
		t.Fatalf("real run transition returned %d, want 200", fresh.Code)
	}
	if newETag := fresh.Header().Get("ETag"); newETag == "" || newETag == etag {
		t.Fatalf("ETag did not advance after real run transition: %q -> %q", etag, newETag)
	}
}
