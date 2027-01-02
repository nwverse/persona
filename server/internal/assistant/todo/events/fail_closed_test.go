package events

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

type deletedStoreRecorder struct {
	*platformtest.MemStore
	mu      sync.Mutex
	toldIDs []string
	err     error
}

func (s *deletedStoreRecorder) TellDeletedTodos(_ context.Context, ids []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	s.toldIDs = append(s.toldIDs, ids...)
	return nil
}

func (s *deletedStoreRecorder) told() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.toldIDs)
}

func TestNilCollaboratorsFailClosed(t *testing.T) {
	ctx := context.Background()
	sampleTodo := &todobook.Todo{ID: "todo_hidden", Title: "secret"}
	sampleDecision := decisionRow("todo_hidden")

	t.Run("nil_outbox", func(t *testing.T) {
		var o *Outbox
		o.BindBook(nil)
		o.BindStore(nil)
		o.MarksBaseline(map[string]todobook.TodoMark{})
		o.ArmRecoveredChanged()
		o.Gone(sampleTodo)
		o.GonePersist(sampleTodo)
		o.ChangedSoon()
		o.ChangedFlush()
		o.Decision(sampleDecision)
		o.Queue(assistantwire.EventTodoDecision, assistantwire.TodoDecisionEvent{ID: "todo_hidden"})
		o.RecoverNotices(ctx)
		if o.HasChangedHeld(ctx) {
			t.Fatal("nil outbox reported held changed")
		}
		if err := o.Drain(ctx); err != nil {
			t.Fatalf("nil outbox Drain = %v", err)
		}
		fired := make(chan struct{})
		o.Later(time.Millisecond, func() { close(fired) })
		select {
		case <-fired:
		case <-time.After(2 * time.Second):
			t.Fatal("nil outbox Later did not fire fallback timer")
		}
		if got := o.decisionVerdict(decisionNotice("todo_hidden")); got != verdictUntold {
			t.Fatalf("nil outbox decisionVerdict = %v, want untold", got)
		}
	})

	t.Run("nil_host", func(t *testing.T) {
		b := newTestBook(t)
		addBookTodo(t, b, "todo_hidden", "secret")
		var published int
		o := New(b, &memSettings{}, nil,
			nil,
			WithPublisher(func() Publisher {
				return publisherFunc(func(string, any) error {
					published++
					return nil
				})
			}),
			WithAfter(func(time.Duration, func()) {
				t.Error("nil host must not arm timers")
			}),
		)
		o.MarksBaseline(b.TodoMarks())
		addBookTodo(t, b, "todo_hidden", "updated")
		o.ChangedSoon()
		o.ChangedFlush()
		o.Gone(sampleTodo)
		o.GonePersist(sampleTodo)
		o.ArmRecoveredChanged()
		o.Decision(sampleDecision)
		o.Queue(assistantwire.EventTodoDecision, assistantwire.TodoDecisionEvent{ID: "todo_hidden"})
		o.Queue(assistantwire.EventLeaderReport, assistantwire.LeaderReportEvent{Todo: "todo_hidden"})
		o.RecoverNotices(ctx)
		if o.HasChangedHeld(ctx) {
			t.Fatal("nil host reported held changed")
		}
		if err := o.Drain(ctx); err != nil {
			t.Fatalf("nil host Drain = %v", err)
		}
		if published != 0 {
			t.Fatalf("nil host published %d events, want 0", published)
		}
		if got := o.decisionVerdict(decisionNotice("todo_hidden")); got != verdictUntold {
			t.Fatalf("nil host decisionVerdict = %v, want untold", got)
		}
	})

	t.Run("omitted_options_and_nil_publisher", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			opts []Option
		}{
			{name: "omitted_options"},
			{name: "nil_option_and_nil_publisher_fn", opts: []Option{nil, WithPublisher(nil), WithAfter(nil)}},
			{name: "publisher_fn_returns_nil", opts: []Option{WithPublisher(func() Publisher { return nil }), WithAfter(nil)}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				b := newTestBook(t)
				addBookTodo(t, b, "todo_hidden", "secret")
				st := &memSettings{}
				rawNotice, err := json.Marshal([]savedNotice{{
					Event:  assistantwire.EventTodoDecision,
					Params: json.RawMessage(`{"id":"todo_hidden"}`),
				}})
				if err != nil {
					t.Fatal(err)
				}
				st.values = map[string]json.RawMessage{NoticesHeldKey: rawNotice}

				h := &testHost{
					FakeBase: platformtest.NewBase(t),
					hidden:   map[string]bool{"todo_hidden": true},
				}
				o := New(b, st, h, tc.opts...)
				o.MarksBaseline(b.TodoMarks())
				o.mu.Lock()
				hasMarks := o.marks != nil
				o.mu.Unlock()
				if hasMarks {
					t.Fatal("MarksBaseline populated marks while publisher is absent")
				}

				addBookTodo(t, b, "todo_hidden", "secret-2")
				o.ChangedSoon()
				o.ChangedFlush()
				o.Decision(sampleDecision)
				o.Queue(assistantwire.EventTodoDecision, assistantwire.TodoDecisionEvent{ID: "todo_hidden"})
				o.Queue(assistantwire.EventTodoChanged, assistantwire.TodoChangedEvent{ID: "todo_hidden", Title: "secret", What: assistantwire.TodoUpdated})
				o.Gone(sampleTodo)
				o.GonePersist(sampleTodo)
				o.ArmRecoveredChanged()
				o.RecoverNotices(ctx)
				if err := o.Drain(ctx); err != nil {
					t.Fatalf("Drain = %v", err)
				}
				if got := h.events(); len(got) != 0 {
					t.Fatalf("events leaked without publisher: %+v", got)
				}
				if got := h.judgements(); got != 0 {
					t.Fatalf("Visibility judged %d times without publisher, want 0", got)
				}
				if err := o.publish(assistantwire.EventTodoChanged, assistantwire.TodoChangedEvent{ID: "todo_hidden"}); err != nil {
					t.Fatalf("publish without publisher = %v, want nil", err)
				}

				fired := make(chan struct{})
				o.Later(time.Millisecond, func() { close(fired) })
				select {
				case <-fired:
				case <-time.After(2 * time.Second):
					t.Fatal("nil After did not fall back to time.AfterFunc")
				}
			})
		}
	})

	t.Run("nil_book_and_nil_store_with_active_publisher", func(t *testing.T) {
		h := &testHost{
			FakeBase:   platformtest.NewBase(t),
			hidden:     map[string]bool{"todo_hidden": true},
			leaderHide: true,
		}
		h.FakeBase.SetStore(nil)
		o := New(nil, nil, h,
			WithPublisher(func() Publisher { return h }),
			WithAfter(nil),
		)
		o.MarksBaseline(map[string]todobook.TodoMark{"todo_hidden": todobook.MarkOf(sampleTodo)})
		o.ChangedFlush()
		o.Decision(sampleDecision)
		o.Queue(assistantwire.EventTodoDecision, assistantwire.TodoDecisionEvent{ID: "todo_hidden"})
		o.Queue(assistantwire.EventLeaderReport, assistantwire.LeaderReportEvent{Todo: "todo_hidden"})
		o.Gone(sampleTodo)
		o.GonePersist(sampleTodo)
		o.RecoverNotices(ctx)
		if err := o.Drain(ctx); err != nil {
			t.Fatalf("Drain = %v", err)
		}
		if got := h.events(); len(got) != 0 {
			t.Fatalf("hidden or nil-book events leaked: %+v", got)
		}
	})
}

func TestFlushCallsBookTellDeletedWithDynamicHostStore(t *testing.T) {
	ctx := context.Background()
	b := newTestBook(t)
	addBookTodo(t, b, "todo_shown", "shown")
	addBookTodo(t, b, "todo_hidden", "hidden")

	base := platformtest.NewBase(t)
	h := &testHost{
		FakeBase: base,
		hidden:   map[string]bool{"todo_hidden": true},
	}
	o := newTestOutbox(b, nil, h)
	o.MarksBaseline(b.TodoMarks())

	// Replace the host's store after New to confirm Outbox uses the dynamic Host.Store() just like root TellDeleted did.
	rec := &deletedStoreRecorder{MemStore: &platformtest.MemStore{}}
	var st platform.Store = rec
	base.SetStore(st)

	removeRow := func(id string) {
		t.Helper()
		if _, err := b.Remove(ctx, todobook.NewRemoveRequest(
			todobook.WithRemoveRequestID(id),
			todobook.WithRemoveRequestCurrent(func(string) (todobook.Todo, bool) { return todobook.Todo{}, false }),
		)); err != nil {
			t.Fatal(err)
		}
	}
	removeRow("todo_shown")
	removeRow("todo_hidden")
	o.ChangedFlush()
	drain(t, o)

	if got := rec.told(); !slices.Equal(got, []string{"todo_shown"}) {
		t.Fatalf("TellDeletedTodos ids = %v, want [todo_shown]", got)
	}
	if b.DeletedUntold("todo_shown") {
		t.Fatal("todo_shown remained untold in book after TellDeleted succeeded")
	}
	if !b.DeletedUntold("todo_hidden") {
		t.Fatal("todo_hidden lost its untold marker despite being hidden")
	}
	events := h.events()
	if len(events) != 1 {
		t.Fatalf("published %d events, want 1: %+v", len(events), events)
	}
	ev, ok := events[0].raw.(assistantwire.TodoChangedEvent)
	if !ok || ev.ID != wireids.TodoID("todo_shown") || ev.What != assistantwire.TodoDeleted {
		t.Fatalf("deleted event = %+v", events[0])
	}

	// Store write failure is logged through platform.Base.Logf and leaves the untold marker intact.
	addBookTodo(t, b, "todo_err", "err")
	o.MarksBaseline(b.TodoMarks())
	rec.err = errors.New("db write failed")
	removeRow("todo_err")
	o.ChangedFlush()
	drain(t, o)
	if !b.DeletedUntold("todo_err") {
		t.Fatal("todo_err lost its untold marker after TellDeleted store error")
	}
	if !slices.ContainsFunc(base.Logs(), func(line string) bool {
		return line == "todos: what names 1 deleted todos stays untold: db write failed"
	}) {
		t.Fatalf("expected TellDeleted error log, got %v", base.Logs())
	}
}

type publisherFunc func(event string, params any) error

func (f publisherFunc) TodoEvent(event string, params any) error { return f(event, params) }
