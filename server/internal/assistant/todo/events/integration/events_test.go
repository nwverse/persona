// Package integration exercises the events outbox through its public New/Decision/Flush/Recovery entry points with
// the real to-do book and a durable key/value store.
//
//persona:layer testkit
package integration_test

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/todo/events"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

type memorySettings struct {
	mu     sync.Mutex
	values map[string]json.RawMessage
	puts   chan struct{}
}

func (s *memorySettings) Setting(_ context.Context, key string, out any) (bool, error) {
	s.mu.Lock()
	raw, ok := s.values[key]
	s.mu.Unlock()
	if !ok {
		return false, nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return false, err
	}
	return true, nil
}

func (s *memorySettings) PutSetting(_ context.Context, key string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	s.mu.Lock()
	if s.values == nil {
		s.values = map[string]json.RawMessage{}
	}
	s.values[key] = raw
	s.mu.Unlock()
	if s.puts != nil {
		select {
		case s.puts <- struct{}{}:
		default:
		}
	}
	return nil
}

type testHost struct {
	*platformtest.FakeBase
	mu     sync.Mutex
	sent   []published
	untold map[string]bool
	timers []func()
}

type published struct {
	event string
	raw   json.RawMessage
}

type heldNoticeRecord struct {
	Event  string          `json:"event"`
	Params json.RawMessage `json:"params"`
}

func (h *testHost) after(_ time.Duration, f func()) {
	h.mu.Lock()
	h.timers = append(h.timers, f)
	h.mu.Unlock()
}

func (h *testHost) fireTimers() {
	h.mu.Lock()
	timers := append([]func(){}, h.timers...)
	h.timers = nil
	h.mu.Unlock()
	for _, f := range timers {
		f()
	}
}
func (h *testHost) TodoEvent(event string, params any) error {
	raw, _ := json.Marshal(params)
	h.mu.Lock()
	h.sent = append(h.sent, published{event: event, raw: raw})
	h.mu.Unlock()
	return nil
}
func (h *testHost) EnsureLoaded(context.Context) error { return nil }
func (h *testHost) Visibility(_ context.Context, ids []string, _ map[string]book.Todo) (map[string]bool, map[string]bool) {
	untold := map[string]bool{}
	for _, id := range ids {
		if h.untold[id] {
			untold[id] = true
		}
	}
	return map[string]bool{}, untold
}
func (h *testHost) LeaderVisibility(context.Context, assistantwire.LeaderReportEvent) (bool, bool) {
	return false, false
}
func (h *testHost) Redact(v any) any { return v }

func newEnv(t *testing.T, store events.Settings) (*book.Book, *events.Outbox, *testHost) {
	t.Helper()
	b := book.New(book.Config{})
	if _, err := b.LoadInventory(context.Background(), book.InventoryDeps{}); err != nil {
		t.Fatal(err)
	}
	h := &testHost{FakeBase: platformtest.NewBase(t), untold: map[string]bool{}}
	o := events.New(b, store, h,
		events.WithPublisher(func() events.Publisher { return h }),
		events.WithAfter(h.after),
	)
	return b, o, h
}

func addTodo(t *testing.T, b *book.Book, id, title string) {
	t.Helper()
	now := time.Now().UTC()
	b.AddRow(context.Background(), db.TodoRow{ID: id, Title: title, CreatedAt: now, UpdatedAt: now})
}

func waitEvents(t *testing.T, o *events.Outbox, h *testHost, count int) []published {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := o.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	got := h.snapshot()
	if len(got) != count {
		t.Fatalf("got %d events, want %d: %+v", len(got), count, got)
	}
	return got
}

func (h *testHost) snapshot() []published {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]published(nil), h.sent...)
}

func TestTodoChangedEventsStartFromTheLoadedTodos(t *testing.T) {
	b, o, h := newEnv(t, &memorySettings{})
	addTodo(t, b, "old", "old title")
	addTodo(t, b, "other", "other title")
	o.MarksBaseline(b.TodoMarks())

	o.ChangedFlush()
	if got := h.snapshot(); len(got) != 0 {
		t.Fatalf("told of todos as found: %+v", got)
	}

	addTodo(t, b, "old", "changed title")
	o.ChangedFlush()
	got := waitEvents(t, o, h, 1)
	if got[0].event != assistantwire.EventTodoChanged {
		t.Fatalf("event = %q", got[0].event)
	}
	var c assistantwire.TodoChangedEvent
	if err := json.Unmarshal(got[0].raw, &c); err != nil {
		t.Fatal(err)
	}
	if c.ID.String() != "old" || c.Title != "changed title" || c.What != assistantwire.TodoUpdated {
		t.Fatalf("changed event = %+v", c)
	}
}

func TestTodoDecisionEventsFollowEveryDecisionWritten(t *testing.T) {
	b, o, h := newEnv(t, &memorySettings{})
	now := time.Now().UTC()
	b.AddRow(context.Background(), db.TodoRow{ID: "todo_example", Title: "Decide", CreatedAt: now, UpdatedAt: now})
	thread := &db.TodoThread{Channel: "feishu", ChatID: "oc_example_1", ThreadID: "omt_example_1", Title: "Release 1.3"}
	if _, _, err := b.BindThread(context.Background(), "todo_example", thread, nil, time.Now, nil); err != nil {
		t.Fatal(err)
	}

	decisions := []db.TodoDecisionRow{
		{ID: "dec_1", TodoID: "todo_example", Question: "First?", Choice: "A", Source: "manual", CreatedAt: now},
		{ID: "dec_2", TodoID: "todo_example", Question: "Second?", Choice: "B", Source: "manual", SupersedesID: "dec_1", CreatedAt: now},
	}
	for _, row := range decisions {
		o.Decision(row)
	}
	got := waitEvents(t, o, h, 2)
	for i, want := range decisions {
		if got[i].event != assistantwire.EventTodoDecision {
			t.Fatalf("event %d = %q", i, got[i].event)
		}
		var ev assistantwire.TodoDecisionEvent
		if err := json.Unmarshal(got[i].raw, &ev); err != nil {
			t.Fatal(err)
		}
		if ev.ID.String() != "todo_example" || ev.Title != "Decide" || ev.Thread == nil || ev.Thread.ThreadID != "omt_example_1" {
			t.Fatalf("decision event %d = %+v", i, ev)
		}
		if ev.Decision.ID.String() != want.ID || ev.Decision.Question != want.Question || ev.Decision.Choice != want.Choice {
			t.Fatalf("decision %d = %+v", i, ev.Decision)
		}
		if ev.Decision.SupersedesID.String() != want.SupersedesID {
			t.Fatalf("supersedes %d = %q", i, ev.Decision.SupersedesID)
		}
	}
}

func TestHeldDecisionNoticesPersistAcrossRestart(t *testing.T) {
	st := &memorySettings{puts: make(chan struct{}, 32)}
	b, o, h := newEnv(t, st)
	h.untold["todo_example"] = true
	addTodo(t, b, "todo_example", "Decide")
	select {
	case <-st.puts:
	default:
	}
	o.Decision(db.TodoDecisionRow{ID: "dec_1", TodoID: "todo_example", Question: "First?", Choice: "A", Source: "manual", CreatedAt: time.Now()})
	select {
	case <-st.puts:
	case <-time.After(5 * time.Second):
		t.Fatal("the held notice was not persisted")
	}

	// The verdict is untold: nothing is published, but the notice is durable under the unchanged key.
	var saved []heldNoticeRecord
	ok, err := st.Setting(context.Background(), events.NoticesHeldKey, &saved)
	if err != nil || !ok || len(saved) != 1 {
		t.Fatalf("held notices = %d, ok=%v err=%v", len(saved), ok, err)
	}

	// A restart reads the same key; once the verdict is shown, recovery releases the ordered notice.
	h2 := &testHost{FakeBase: platformtest.NewBase(t)}
	o2 := events.New(b, st, h2,
		events.WithPublisher(func() events.Publisher { return h2 }),
		events.WithAfter(h2.after),
	)
	o2.RecoverNotices(context.Background())
	h2.fireTimers()
	got := waitEvents(t, o2, h2, 1)
	var ev assistantwire.TodoDecisionEvent
	if err := json.Unmarshal(got[0].raw, &ev); err != nil {
		t.Fatal(err)
	}
	if ev.Decision.ID.String() != "dec_1" {
		t.Fatalf("replayed decision = %+v", ev.Decision)
	}
	select {
	case <-st.puts:
	case <-time.After(5 * time.Second):
		t.Fatal("held notices were not cleared")
	}
	saved = nil
	ok, err = st.Setting(context.Background(), events.NoticesHeldKey, &saved)
	if err != nil {
		t.Fatal(err)
	}
	if ok && len(saved) != 0 {
		t.Fatalf("notices remained: %+v", saved)
	}
}
