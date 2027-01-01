package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/causaltrace"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/telemetry"
)

type early304RecountHub struct {
	cardsNode
	mu          sync.Mutex
	countsViews []w.CountsView
	countsCh    chan struct{}
	todosPushes atomic.Int64
}

func newEarly304RecountHub() *early304RecountHub {
	return &early304RecountHub{countsCh: make(chan struct{}, 32)}
}

func (h *early304RecountHub) Tell(event string, body any) error {
	if event != w.EventCountsView {
		return nil
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	var v w.CountsView
	if err := json.Unmarshal(raw, &v); err != nil {
		return err
	}
	h.mu.Lock()
	h.countsViews = append(h.countsViews, v)
	h.mu.Unlock()
	select {
	case h.countsCh <- struct{}{}:
	default:
	}
	return nil
}

func (h *early304RecountHub) Broadcast(_ context.Context, msg w.Broadcast) {
	if len(msg.Message) == 0 {
		return
	}
	var ev struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(msg.Message, &ev) == nil && ev.Type == "todos" {
		h.todosPushes.Add(1)
	}
}

func (h *early304RecountHub) waitTodosCounted(t *testing.T, timeout time.Duration) w.CountsView {
	t.Helper()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		h.mu.Lock()
		for i := len(h.countsViews) - 1; i >= 0; i-- {
			v := h.countsViews[i]
			if v.Counts.TodosNeedsYou != nil {
				h.mu.Unlock()
				return v
			}
		}
		h.mu.Unlock()
		select {
		case <-h.countsCh:
		case <-timer.C:
			t.Fatal("timed out waiting for background recount counts.view")
		}
	}
}

func assertTaskListEarly304FastPath(t *testing.T, svc http.Handler, etag string) {
	t.Helper()
	ring := causaltrace.NewRing(64)
	reqCtx, endReq := causaltrace.StartSpan(t.Context(), ring, causaltrace.ProcessManager, "assistant", "bus", "http.request", "", "lin_early304_recheck")
	tc, _ := causaltrace.FromContext(reqCtx)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/tasks", nil).WithContext(reqCtx)
	req.Header.Set(w.RoleHeader, "full")
	req.Header.Set("If-None-Match", etag)
	res := httptest.NewRecorder()
	svc.ServeHTTP(res, req)
	endReq(nil, "")
	if res.Code != http.StatusNotModified || res.Header().Get("ETag") != etag {
		t.Fatalf("conditional GET /api/v1/tasks = %d etag=%q, want 304 %q", res.Code, res.Header().Get("ETag"), etag)
	}
	spans, _ := ring.Query(tc.TraceID(), 64)
	var lookups, builds, encodes int
	for _, sp := range spans {
		if sp.Component() != telemetry.ListTasks {
			continue
		}
		switch sp.Method() {
		case "list.lookup":
			lookups++
		case telemetry.PhaseBuild:
			builds++
		case telemetry.PhaseEncode:
			encodes++
		}
	}
	if lookups != 1 || builds != 0 || encodes != 0 {
		t.Fatalf("conditional GET /api/v1/tasks did not take early-304 fast path: lookup=%d build=%d encode=%d (want 1/0/0)", lookups, builds, encodes)
	}
}

func newEarly304RecheckEnv(t *testing.T, withColdChild, withLinkedAgent bool) (*assistant.Service, *early304RecountHub, *scale2400Store, *scale2400Devices) {
	t.Helper()
	ctx := t.Context()
	now := time.Now().UTC()
	st := newScale2400Store(2, 4, now)
	if !withLinkedAgent {
		st.agents = nil
		st.stages = map[string]json.RawMessage{}
	}
	if withColdChild {
		child := st.todos["todo_closed_0000"]
		child.PartOf = "todo_open_0000"
		st.todos["todo_closed_0000"] = child
	}
	_ = st.PutSetting(ctx, "assistant", map[string]any{"main": "conv_main"})
	_ = st.PutSetting(ctx, db.ModulesSettingKey, assistant.ModuleSwitch{Enabled: []string{w.TaskWorkspaceModule}})

	devs := newScale2400Devices(now)
	if withLinkedAgent {
		devs.setSessions("mac", []proto.Session{{
			SessionID:  "run_linked",
			Title:      "Linked worker",
			State:      proto.StateWorking,
			Status:     proto.StatusWorking,
			StateSince: now.Add(-time.Minute),
			UpdatedAt:  now,
			Activity:   "running tests",
		}})
	}
	hub := newEarly304RecountHub()
	svc := newService(assistant.Options{
		Hub:        hub,
		Store:      func() assistant.Store { return st },
		Devices:    devs,
		ModulesOff: assistant.ReadModuleSwitch(ctx, st, func(string, ...any) {}),
		Logf:       func(string, ...any) {},
	})
	t.Cleanup(svc.Close)
	return svc, hub, st, devs
}

// Once a full GET /api/v1/tasks warms v.listed (including an open parent's cold-evicted done child),
// background lightweight recount must not alter v.listed, trigger a todos push loop, or bust early 304.
func TestTaskListEarly304StableAcrossBackgroundRecountWithColdChild(t *testing.T) {
	svc, hub, _, _ := newEarly304RecheckEnv(t, true, false)

	cold := doScaleReq(svc, "/api/v1/tasks", "")
	if cold.Code != http.StatusOK {
		t.Fatalf("cold GET /api/v1/tasks = %d %s", cold.Code, cold.Body)
	}
	etag := cold.Header().Get("ETag")
	rev := cold.Header().Get(w.TaskRevisionHeader)
	if etag == "" || rev == "" {
		t.Fatalf("cold list missing validators: etag=%q rev=%q", etag, rev)
	}
	pushesBefore := hub.todosPushes.Load()

	runCtx, cancel := context.WithCancel(t.Context())
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		svc.Run(runCtx)
	}()
	t.Cleanup(func() {
		cancel()
		<-runDone
	})
	svc.FleetUp(runCtx)

	hub.waitTodosCounted(t, 10*time.Second)

	if got := hub.todosPushes.Load() - pushesBefore; got != 0 {
		t.Fatalf("background recount emitted %d todos pushes after warmed full read, want 0", got)
	}
	if got := doScaleReq(svc, "/api/v1/tasks/revision", "").Header().Get("ETag"); got != rev {
		t.Fatalf("task revision drifted after background recount: got %q, want %q", got, rev)
	}
	assertTaskListEarly304FastPath(t, svc, etag)
}

// On cold start before any GET /api/v1/tasks or /api/v1/todos read, background recount seeds startup
// tracking without triggering a Differ push or polluting v.listed; subsequent list reads still hit early 304.
func TestTaskListEarly304ColdStartRecountDoesNotTriggerPush(t *testing.T) {
	svc, hub, _, _ := newEarly304RecheckEnv(t, true, false)

	runCtx, cancel := context.WithCancel(t.Context())
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		svc.Run(runCtx)
	}()
	t.Cleanup(func() {
		cancel()
		<-runDone
	})
	svc.FleetUp(runCtx)

	hub.waitTodosCounted(t, 10*time.Second)
	if got := hub.todosPushes.Load(); got != 0 {
		t.Fatalf("cold-start recount triggered %d todos pushes, want 0", got)
	}

	cold := doScaleReq(svc, "/api/v1/tasks", "")
	if cold.Code != http.StatusOK {
		t.Fatalf("cold GET /api/v1/tasks = %d %s", cold.Code, cold.Body)
	}
	etag := cold.Header().Get("ETag")
	if etag == "" {
		t.Fatal("cold list missing ETag")
	}
	assertTaskListEarly304FastPath(t, svc, etag)
}

// A partial recheck via ViewRecheckBatch / ViewSettle against an open task with cold historical rows
// must keep GET /api/v1/tasks/revision and the early-304 fast path stable.
func TestTaskListEarly304StableAcrossPartialRecheckWithColdRows(t *testing.T) {
	svc, _, _, devs := newEarly304RecheckEnv(t, false, true)
	sessions, _ := devs.Sessions("mac")
	svc.SessionsChanged(t.Context(), w.DeviceSessions{MachineID: "mac", Sessions: sessions})
	svc.ViewSettle()

	cold := doScaleReq(svc, "/api/v1/tasks", "")
	if cold.Code != http.StatusOK {
		t.Fatalf("cold GET /api/v1/tasks = %d %s", cold.Code, cold.Body)
	}
	etag := cold.Header().Get("ETag")
	rev := cold.Header().Get(w.TaskRevisionHeader)
	if etag == "" || rev == "" {
		t.Fatalf("cold list missing validators: etag=%q rev=%q", etag, rev)
	}

	// Run a detached partial recheck batch for the machine hosting the linked task.
	svc.ViewRecheckBatch(map[string]bool{"mac": true}, 0, 0)
	if got := doScaleReq(svc, "/api/v1/tasks/revision", "").Header().Get("ETag"); got != rev {
		t.Fatalf("task revision flipped after ViewRecheckBatch: got %q, want %q", got, rev)
	}
	assertTaskListEarly304FastPath(t, svc, etag)
}
