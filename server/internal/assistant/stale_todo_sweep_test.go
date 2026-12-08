//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
)

func installStaleTestTodo(s *Service, task Todo) {
	s.todos.mu.Lock()
	defer s.todos.mu.Unlock()
	if s.todos.todos == nil {
		s.todos.todos = map[string]*Todo{}
	}
	s.todos.todos[task.ID] = &task
	s.todos.loaded = true
}

func queuedStaleSignal(t *testing.T, s *Service, id string) superviseSignal {
	t.Helper()
	s.supervise.mu.Lock()
	defer s.supervise.mu.Unlock()
	g, ok := s.supervise.pending[id+"|"+sigStaleTodo]
	if !ok {
		t.Fatalf("no queued stale signal for %s: %+v", id, s.supervise.pending)
	}
	return g
}

func TestStaleTodoAfterSettingProfilePut(t *testing.T) {
	s := newTestService(t, newFakeHub().withMachine())
	put := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/assistant", strings.NewReader(body)))
		return rec
	}
	for _, body := range []string{`{"stale_todo_after_minutes":0}`, `{"stale_todo_after_minutes":10081}`, `{"stale_todo_after_minutes":1.5}`} {
		if rec := put(body); rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid PUT %s: %d %s", body, rec.Code, rec.Body.String())
		}
	}
	if rec := put(`{"stale_todo_after_minutes":1}`); rec.Code != http.StatusOK {
		t.Fatalf("valid PUT: %d %s", rec.Code, rec.Body.String())
	}
	if got := staleTodoAfterOf(s.settings(context.Background())); got != time.Minute {
		t.Fatalf("persisted threshold = %s, want 1m", got)
	}
}

func TestStaleTodoConfiguredThresholdCanBeShortened(t *testing.T) {
	ctx := context.Background()
	s, _ := newQuietServiceOn(t, &memStore{})
	one := 1
	setSettings(t, s, func(v *Settings) { v.StaleTodoAfterMinutes = &one })
	now := time.Now().UTC()
	task := Todo{ID: "todo_short_threshold", Title: "Short threshold", CreatedAt: now.Add(-2 * time.Minute), UpdatedAt: now.Add(-2 * time.Minute)}
	installStaleTestTodo(s, task)
	s.sweepStaleTodos(ctx, now)
	if g := queuedStaleSignal(t, s, task.ID); g.Minutes < 2 {
		t.Fatalf("stale signal minutes = %d, want at least 2", g.Minutes)
	}
}

func TestStaleTodoDedupSurvivesDigestWindowAndChangesWithPhase(t *testing.T) {
	ctx := context.Background()
	s, _ := newQuietServiceOn(t, &memStore{})
	on := true
	window := 5
	setSettings(t, s, func(v *Settings) {
		v.SupervisionDigestEnabled = &on
		v.SupervisionDedupWindowMinutes = &window
	})
	now := time.Now().UTC()
	entry := prompts.SuperviseEntry{ID: "todo_stale", Kind: sigStaleTodo}
	first := superviseSignal{Todo: "todo_stale", Kind: sigStaleTodo, Key: "phase-a"}
	out, kept, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{entry}, []superviseSignal{first}, now)
	if err != nil || len(out) != 1 {
		t.Fatalf("first stale reservation = %d, %v", len(out), err)
	}
	s.supervise.dedupMu.Lock()
	s.ackSupervisionDedupLocked(ctx, kept)
	s.supervise.dedupMu.Unlock()
	out, _, _, err = s.reserveSupervision(ctx, []prompts.SuperviseEntry{entry}, []superviseSignal{first}, now.Add(time.Hour))
	if err != nil || len(out) != 0 {
		t.Fatalf("same stagnation phase repeated after digest window: %d, %v", len(out), err)
	}
	next := first
	next.Key = "phase-b"
	out, _, _, err = s.reserveSupervision(ctx, []prompts.SuperviseEntry{entry}, []superviseSignal{next}, now.Add(2*time.Hour))
	if err != nil || len(out) != 1 {
		t.Fatalf("new phase was suppressed by old key: %d, %v", len(out), err)
	}
}

func TestStaleTodoSweepDedupRestartAndNewPhase(t *testing.T) {
	ctx := context.Background()
	st := &memStore{}
	now := time.Now().UTC()
	old := now.Add(-48 * time.Hour)
	task := Todo{ID: "todo_never_started", Title: "Never started", CreatedAt: old, UpdatedAt: old}
	s, _ := newQuietServiceOn(t, st)
	installStaleTestTodo(s, task)

	s.sweepStaleTodos(ctx, now)
	first := queuedStaleSignal(t, s, task.ID)
	s.supervise.staleTodoMu.Lock()
	s.supervise.lastStaleSweep = time.Time{}
	s.supervise.staleTodoMu.Unlock()
	s.sweepStaleTodos(ctx, now.Add(time.Minute))
	if again := queuedStaleSignal(t, s, task.ID); again.Key != first.Key {
		t.Fatalf("repeat scan changed key %q -> %q", first.Key, again.Key)
	}

	entry := prompts.SuperviseEntry{ID: task.ID, Kind: sigStaleTodo}
	out, kept, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{entry}, []superviseSignal{first}, now)
	if err != nil || len(out) != 1 || len(kept) != 1 {
		t.Fatalf("reserve stale = %d/%d, %v", len(out), len(kept), err)
	}
	s.supervise.dedupMu.Lock()
	s.ackSupervisionDedupLocked(ctx, kept)
	s.supervise.dedupMu.Unlock()

	// A replacement manager shares the durable settings and must not repeat an acknowledged phase, even after the
	// ordinary 30-minute dedup window. Production also fences concurrent writers with the manager writer lease.
	restarted, _ := newQuietServiceOn(t, st)
	installStaleTestTodo(restarted, task)
	restarted.sweepStaleTodos(ctx, now.Add(2*time.Hour))
	rescanned := queuedStaleSignal(t, restarted, task.ID)
	if rescanned.Key != first.Key {
		t.Fatalf("restart changed stagnation key %q -> %q", first.Key, rescanned.Key)
	}
	out, _, _, err = restarted.reserveSupervision(ctx, []prompts.SuperviseEntry{entry}, []superviseSignal{rescanned}, now.Add(2*time.Hour))
	if err != nil || len(out) != 0 {
		t.Fatalf("restart repeated acknowledged stale phase: %d, %v", len(out), err)
	}

	// A current owner decision makes an already queued wake moot.
	s.todos.mu.Lock()
	current := s.todos.todos[task.ID]
	current.Supervision = &Supervision{State: reviewNeedsUser, UpdatedAt: now, Reviews: []TaskReview{{At: now, Verdict: reviewNeedsUser}}}
	s.todos.mu.Unlock()
	if _, ok := s.digestEntry(ctx, first, testWeb); ok {
		t.Fatal("stale signal survived a newer needs_user review")
	}

	// The wait ends with a real edit at changedAt. Once that new phase crosses the threshold, one new key is allowed.
	changedAt := now.Add(time.Hour)
	s.todos.mu.Lock()
	current.WaitingKind = db.WaitingKindExternal
	current.Supervision = nil
	current.UpdatedAt = changedAt
	s.todos.mu.Unlock()
	s.sweepStaleTodos(ctx, changedAt.Add(25*time.Hour))
	s.supervise.mu.Lock()
	delete(s.supervise.pending, first.id())
	s.supervise.mu.Unlock()
	s.sweepStaleTodos(ctx, changedAt.Add(25*time.Hour+6*time.Minute))
	if _, ok := s.supervise.pending[first.id()]; ok {
		t.Fatal("structured wait must suppress stale sweep")
	}

	s.todos.mu.Lock()
	current.WaitingKind = ""
	s.todos.mu.Unlock()
	later := changedAt.Add(26 * time.Hour)
	s.sweepStaleTodos(ctx, later)
	second := queuedStaleSignal(t, s, task.ID)
	if second.Key == first.Key {
		t.Fatal("real state change did not start a new stagnation key")
	}
}
