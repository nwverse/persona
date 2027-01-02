package events

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

type testHost struct {
	*platformtest.FakeBase
	mu           sync.Mutex
	sent         []recordedEvent
	block        chan struct{}
	started      chan struct{}
	after        func(time.Duration, func())
	runCtx       context.Context
	ensureErr    error
	hidden       map[string]bool
	untold       map[string]bool
	untoldAll    bool
	leaderHide   bool
	leaderUntold bool
	judged       int // Visibility calls
	disabled     bool
}

type recordedEvent struct {
	name string
	raw  any
}

func (h *testHost) RunCtx() context.Context {
	if h.runCtx != nil {
		return h.runCtx
	}
	if h.FakeBase != nil {
		return h.FakeBase.RunCtx()
	}
	return context.Background()
}

func (h *testHost) Logf(format string, args ...any) {
	if h.FakeBase != nil {
		h.FakeBase.Logf(format, args...)
	}
}

func (h *testHost) TodoEvent(event string, params any) error {
	if h.started != nil {
		select {
		case h.started <- struct{}{}:
		default:
		}
	}
	if h.block != nil {
		<-h.block
	}
	h.mu.Lock()
	h.sent = append(h.sent, recordedEvent{name: event, raw: params})
	h.mu.Unlock()
	return nil
}

func (h *testHost) options() []Option {
	opts := []Option{
		WithPublisher(func() Publisher {
			if h.disabled {
				return nil
			}
			return h
		}),
	}
	if h.after != nil {
		opts = append(opts, WithAfter(h.after))
	}
	return opts
}

func newTestOutbox(book *todobook.Book, store Settings, h *testHost) *Outbox {
	if h.FakeBase == nil {
		h.FakeBase = &platformtest.FakeBase{}
	}
	return New(book, store, h, h.options()...)
}

func (h *testHost) events() []recordedEvent {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.sent)
}

// told says whether the todo.decision of todo id was published.
func (h *testHost) told(id string) bool {
	return slices.ContainsFunc(h.events(), func(e recordedEvent) bool {
		d, ok := e.raw.(assistantwire.TodoDecisionEvent)
		return ok && d.ID.String() == id
	})
}

func (h *testHost) judgements() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.judged
}
func (h *testHost) EnsureLoaded(context.Context) error { return h.ensureErr }
func (h *testHost) Visibility(_ context.Context, ids []string, _ map[string]todobook.Todo) (map[string]bool, map[string]bool) {
	h.mu.Lock()
	h.judged++
	h.mu.Unlock()
	hidden, untold := map[string]bool{}, map[string]bool{}
	for _, id := range ids {
		if h.hidden[id] {
			hidden[id] = true
		}
		if h.untold[id] || h.untoldAll {
			untold[id] = true
		}
	}
	return hidden, untold
}
func (h *testHost) LeaderVisibility(context.Context, assistantwire.LeaderReportEvent) (bool, bool) {
	return h.leaderHide, h.leaderUntold
}
func (h *testHost) Redact(v any) any { return v }

func TestOutboxIsOffWithoutPublisher(t *testing.T) {
	h := &testHost{FakeBase: platformtest.NewBase(t), disabled: true}
	o := newTestOutbox(nil, nil, h)
	o.mu.Lock()
	o.marks = map[string]savedTodoMark{"todo_example": {Title: "existing"}}
	o.mu.Unlock()
	o.ChangedSoon()
	o.mu.Lock()
	armed := o.armed
	o.mu.Unlock()
	if armed {
		t.Fatal("a flush was scheduled with nobody to tell")
	}
}

func TestOutboxBacklogIsMergedAndBounded(t *testing.T) {
	h := &testHost{FakeBase: platformtest.NewBase(t), block: make(chan struct{}), started: make(chan struct{}, 1)}
	o := newTestOutbox(nil, nil, h)
	released := false
	release := func() {
		if !released {
			released = true
			close(h.block)
		}
	}
	defer release()
	o.Queue(assistantwire.EventTodoChanged, assistantwire.TodoChangedEvent{ID: "todo_example_first", Title: "x", What: "created"})
	select {
	case <-h.started:
	case <-time.After(5 * time.Second):
		t.Fatal("the first event was not published")
	}
	const todos = 400
	for i := range todos {
		id := fmt.Sprintf("todo_example_%d", i)
		for _, what := range []string{assistantwire.TodoCreated, assistantwire.TodoUpdated, assistantwire.TodoUpdated} {
			o.Queue(assistantwire.EventTodoChanged, assistantwire.TodoChangedEvent{ID: wireids.TodoID(id), Title: "t", What: what, Done: what == "updated"})
		}
		if i%2 == 1 {
			o.Queue(assistantwire.EventTodoChanged, assistantwire.TodoChangedEvent{ID: wireids.TodoID(id), Title: "t", What: assistantwire.TodoDeleted})
		}
	}
	o.qmu.Lock()
	n, dropped := len(o.pending), o.dropped
	o.qmu.Unlock()
	if n != todos/2 || dropped {
		t.Fatalf("%d events wait for %d todos (half deleted unseen), dropped %v", n, todos, dropped)
	}
	o.qmu.Lock()
	for _, p := range o.pending {
		if c := p.params.(assistantwire.TodoChangedEvent); c.What != assistantwire.TodoCreated || !c.Done {
			t.Errorf("not one created event with the latest state: %+v", c)
		}
	}
	o.pending = nil
	o.qmu.Unlock()

	for i := range Limit + 5 {
		o.Queue(assistantwire.EventTodoDecision, assistantwire.TodoDecisionEvent{ID: "todo_example_1", Title: "t",
			Decision: assistantwire.TodoEventDecision{ID: assistantwire.TodoEventDecisionID(fmt.Sprintf("dec_example_%d", i)), Source: "manual"}})
	}
	o.qmu.Lock()
	n, dropped = len(o.pending), o.dropped
	first := o.pending[0].params.(assistantwire.TodoDecisionEvent).Decision.ID
	o.qmu.Unlock()
	if n != Limit || !dropped || first != "dec_example_5" {
		t.Fatalf("past the limit: %d waiting, dropped %v, the oldest %s", n, dropped, first)
	}
	release()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := o.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	o.qmu.Lock()
	dropped = o.dropped
	o.qmu.Unlock()
	if dropped {
		t.Fatal("the dropped mark stays after the queue is empty")
	}
}
