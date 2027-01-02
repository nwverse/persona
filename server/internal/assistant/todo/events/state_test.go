package events

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/wireids"
)

type memSettings struct {
	mu     sync.Mutex
	values map[string]json.RawMessage
	puts   int
}

func (s *memSettings) Setting(_ context.Context, key string, out any) (bool, error) {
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

func (s *memSettings) PutSetting(_ context.Context, key string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.values == nil {
		s.values = map[string]json.RawMessage{}
	}
	s.values[key] = raw
	s.puts++
	return nil
}

func newTestBook(t *testing.T) *todobook.Book {
	t.Helper()
	b := todobook.New(todobook.Config{})
	if _, err := b.LoadInventory(context.Background(), todobook.InventoryDeps{}); err != nil {
		t.Fatal(err)
	}
	return b
}

func addBookTodo(t *testing.T, b *todobook.Book, id, title string) {
	t.Helper()
	now := time.Now().UTC()
	b.AddRow(context.Background(), db.TodoRow{ID: id, Title: title, CreatedAt: now, UpdatedAt: now})
}

func decisionNotice(id string) notice {
	return notice{event: assistantwire.EventTodoDecision, params: assistantwire.TodoDecisionEvent{ID: wireids.TodoID(id)}}
}

func decisionRow(todo string) db.TodoDecisionRow {
	return db.TodoDecisionRow{ID: "dec_1", TodoID: todo, Question: "First?", Choice: "A", Source: "manual"}
}

func leaderNotice(todo, leader string) notice {
	return notice{event: assistantwire.EventLeaderReport, params: assistantwire.LeaderReportEvent{Todo: todo, Leader: leader}}
}

func TestDecisionVerdictSameKeyOrder(t *testing.T) {
	h := &testHost{}
	o := newTestOutbox(nil, nil, h)
	o.held = []notice{decisionNotice("d1")}

	if got := o.decisionVerdict(decisionNotice("d1")); got != verdictUntold {
		t.Fatalf("same decision = %v, want untold", got)
	}
	if got := o.decisionVerdict(decisionNotice("d2")); got != verdictShown {
		t.Fatalf("other decision = %v, want shown", got)
	}

	o.held = []notice{leaderNotice("t1", "l1")}
	if got := o.decisionVerdict(leaderNotice("t1", "other")); got != verdictUntold {
		t.Fatalf("same todo leader = %v, want untold", got)
	}
	o.held = []notice{leaderNotice("", "l1")}
	if got := o.decisionVerdict(leaderNotice("t1", "l1")); got != verdictUntold {
		t.Fatalf("todo query behind leader-only report = %v, want untold", got)
	}
	if got := o.decisionVerdict(leaderNotice("", "l1")); got != verdictUntold {
		t.Fatalf("same leader without todo = %v, want untold", got)
	}
	if got := o.decisionVerdict(leaderNotice("t2", "l2")); got != verdictShown {
		t.Fatalf("different leader key = %v, want shown", got)
	}
}

func TestDecisionVerdictLoadFailureHiddenPriority(t *testing.T) {
	h := &testHost{ensureErr: errors.New("store unavailable")}
	o := newTestOutbox(nil, nil, h)
	if got := o.decisionVerdict(decisionNotice("d1")); got != verdictUntold {
		t.Fatalf("load error = %v, want untold", got)
	}

	h.ensureErr = nil
	h.hidden = map[string]bool{"d1": true}
	h.untold = map[string]bool{"d1": true}
	if got := o.decisionVerdict(decisionNotice("d1")); got != verdictHidden {
		t.Fatalf("hidden priority = %v, want hidden", got)
	}
}

func TestRetryDelayBackoffAndReset(t *testing.T) {
	want := []time.Duration{30 * time.Second, 60 * time.Second, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 10 * time.Minute}
	for i, want := range want {
		if got := RetryDelay(i); got != want {
			t.Fatalf("RetryDelay(%d) = %s, want %s", i, got, want)
		}
	}
	if got := RetryDelay(20); got != RetryMost {
		t.Fatalf("RetryDelay(20) = %s, want cap %s", got, RetryMost)
	}

	h := &testHost{after: func(time.Duration, func()) {}}
	o := newTestOutbox(nil, nil, h)
	o.retries = 3
	o.retried(false)
	if o.retries != 0 {
		t.Fatalf("retries = %d after success, want 0", o.retries)
	}

	o.heldTries = 2
	o.Queue(assistantwire.EventTodoDecision, assistantwire.TodoDecisionEvent{ID: "d1", Title: "t"})
	if err := o.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	o.qmu.Lock()
	tries := o.heldTries
	o.qmu.Unlock()
	if tries != 0 {
		t.Fatalf("heldTries = %d after delivery, want 0", tries)
	}
}

// A retry that comes due after the manager stopped judges and tells nothing; the live case proves the same setup does
// both, so a missing check fails the canceled one.
func TestRetryStopsAfterContextCancel(t *testing.T) {
	for _, canceled := range []bool{false, true} {
		t.Run(fmt.Sprintf("changed/canceled=%v", canceled), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var timers []func()
			h := &testHost{runCtx: ctx, after: func(_ time.Duration, f func()) { timers = append(timers, f) }}
			b := newTestBook(t)
			addBookTodo(t, b, "todo_example", "old")
			o := newTestOutbox(b, nil, h)
			o.MarksBaseline(b.TodoMarks())
			addBookTodo(t, b, "todo_example", "new")
			o.retried(true)
			if len(timers) != 1 {
				t.Fatalf("armed %d retries, want 1", len(timers))
			}
			if canceled {
				cancel()
			}
			timers[0]()
			drain(t, o)
			o.mu.Lock()
			mark := o.marks["todo_example"].Title
			o.mu.Unlock()
			wantEvents, wantMark := 1, "new"
			if canceled {
				wantEvents, wantMark = 0, "old"
			}
			if judged, sent := h.judgements(), h.events(); judged != wantEvents || len(sent) != wantEvents || mark != wantMark {
				t.Fatalf("judged %d, told %+v, mark %q; want %d, %d and %q", judged, sent, mark, wantEvents, wantEvents, wantMark)
			}
		})
		t.Run(fmt.Sprintf("held/canceled=%v", canceled), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var timers []func()
			h := &testHost{runCtx: ctx, untoldAll: true, after: func(_ time.Duration, f func()) { timers = append(timers, f) }}
			o := newTestOutbox(nil, nil, h)
			o.queue(decisionNotice("d1"))
			drain(t, o)
			if len(timers) != 1 || h.judgements() != 1 {
				t.Fatalf("armed %d retries after %d judgements, want 1 and 1", len(timers), h.judgements())
			}
			h.untoldAll = false
			if canceled {
				cancel()
			}
			timers[0]()
			o.qmu.Lock()
			held := len(o.held)
			o.qmu.Unlock()
			drain(t, o)
			wantHeld, wantJudged := 0, 2
			if canceled {
				wantHeld, wantJudged = 1, 1
			}
			if held != wantHeld || h.judgements() != wantJudged || h.told("d1") == canceled {
				t.Fatalf("held %d, judged %d, told %v; want %d, %d and %v", held, h.judgements(), h.told("d1"), wantHeld, wantJudged, !canceled)
			}
		})
	}
}

func TestFlushDropsOverLimitUntold(t *testing.T) {
	b := newTestBook(t)
	for i := range Limit + 1 {
		id := fmt.Sprintf("todo_%04d", i)
		addBookTodo(t, b, id, "old")
	}
	o := newTestOutbox(b, &memSettings{}, &testHost{untoldAll: true})
	o.MarksBaseline(b.TodoMarks())
	for i := range Limit + 1 {
		id := fmt.Sprintf("todo_%04d", i)
		addBookTodo(t, b, id, "new")
	}
	o.flush()
	o.mu.Lock()
	n := len(o.heldChanged)
	o.mu.Unlock()
	if n != Limit {
		t.Fatalf("held changed = %d, want %d", n, Limit)
	}
}

func TestGoneSnapshotAndHoldGoneParent(t *testing.T) {
	h := &testHost{after: func(time.Duration, func()) {}}
	o := newTestOutbox(nil, nil, h)
	o.mu.Lock()
	o.marks = map[string]savedTodoMark{"child": {Title: "child"}}
	o.mu.Unlock()
	todo := todobook.Todo{ID: "child", PartOf: "parent"}
	o.Gone(&todo)
	o.mu.Lock()
	got, ok := o.gone["child"]
	o.mu.Unlock()
	if !ok || got.PartOf != "parent" {
		t.Fatalf("gone snapshot = %+v, ok=%v", got, ok)
	}

	gone := map[string]todobook.Todo{"child": {ID: "child", PartOf: "missing-parent"}}
	held := holdGone(map[string]todobook.Todo{}, gone, "child", func(t *todobook.Todo) *string { return &t.PartOf })
	if held["child"].PartOf != "" {
		t.Fatalf("missing parent kept PartOf=%q", held["child"].PartOf)
	}
	child := gone["child"]
	child.PartOf = "parent"
	gone["child"] = child
	gone["parent"] = todobook.Todo{ID: "parent"}
	held = holdGone(map[string]todobook.Todo{}, gone, "child", func(t *todobook.Todo) *string { return &t.PartOf })
	if held["child"].PartOf != "parent" {
		t.Fatalf("present parent PartOf=%q", held["child"].PartOf)
	}

	st := &memSettings{}
	o.BindStore(st)
	o.heldChanged = map[string]savedChanged{"child": {ID: "child"}}
	o.GonePersist(&todobook.Todo{ID: "child"})
	if st.puts == 0 {
		t.Fatal("GonePersist did not write the held key")
	}
	var saved []savedChanged
	if ok, err := st.Setting(context.Background(), ChangedHeldKey, &saved); err != nil || !ok || len(saved) != 1 || saved[0].Gone == nil {
		t.Fatalf("persisted gone = %+v ok=%v err=%v", saved, ok, err)
	}
}

func TestMarksBaselineRestoresHeldChanged(t *testing.T) {
	b := newTestBook(t)
	st := &memSettings{}
	raw, err := json.Marshal([]savedChanged{{ID: "gone", Known: true, Was: &savedTodoMark{Title: "old"}}})
	if err != nil {
		t.Fatal(err)
	}
	st.values = map[string]json.RawMessage{ChangedHeldKey: raw}
	armed := false
	h := &testHost{after: func(time.Duration, func()) { armed = true }}
	o := newTestOutbox(b, st, h)
	o.MarksBaseline(b.TodoMarks())
	if !o.changedRetryPending {
		t.Fatal("changedRetryPending was not set")
	}
	if len(o.heldChanged) != 1 {
		t.Fatalf("heldChanged = %d, want 1", len(o.heldChanged))
	}
	if !o.HasChangedHeld(context.Background()) {
		t.Fatal("HasChangedHeld returned false")
	}
	o.ArmRecoveredChanged()
	if o.changedRetryPending || !armed {
		t.Fatalf("pending=%v armed=%v", o.changedRetryPending, armed)
	}
}

func TestHoldLimitDropsOldest(t *testing.T) {
	h := &testHost{after: func(time.Duration, func()) {}}
	o := newTestOutbox(nil, nil, h)
	for i := range Limit + 1 {
		o.hold(decisionNotice(fmt.Sprintf("d%d", i)))
	}
	o.qmu.Lock()
	defer o.qmu.Unlock()
	if len(o.held) != Limit {
		t.Fatalf("held = %d, want %d", len(o.held), Limit)
	}
	first := o.held[0].params.(assistantwire.TodoDecisionEvent).ID
	if first != "d1" {
		t.Fatalf("oldest held = %s, want d1", first)
	}
}

func TestLoadHeldNoticesFiltersCorruptRecords(t *testing.T) {
	st := &memSettings{}
	raw, err := json.Marshal([]savedNotice{
		{Event: "unknown.event", Params: json.RawMessage(`{"id":"x"}`)},
		{Event: assistantwire.EventTodoDecision, Params: json.RawMessage(`123`)},
		{Event: assistantwire.EventTodoDecision, Params: json.RawMessage(`{"id":""}`)},
		{Event: assistantwire.EventTodoDecision, Params: json.RawMessage(`{"id":"d1"}`)},
	})
	if err != nil {
		t.Fatal(err)
	}
	st.values = map[string]json.RawMessage{NoticesHeldKey: raw}
	o := newTestOutbox(nil, st, &testHost{})
	if !o.loadHeldNotices(context.Background()) {
		t.Fatal("valid held notice was not loaded")
	}
	o.qmu.Lock()
	n := len(o.held)
	loaded := o.heldLoaded
	o.qmu.Unlock()
	if n != 1 || !loaded {
		t.Fatalf("held=%d loaded=%v, want 1/true", n, loaded)
	}
	if o.loadHeldNotices(context.Background()) {
		t.Fatal("held notices loaded twice")
	}
}

func TestNilStoreDoesNotSetLoadedOrSavedState(t *testing.T) {
	o := newTestOutbox(nil, nil, &testHost{after: func(time.Duration, func()) {}})
	o.saveHeldChanged([]savedChanged{{ID: "x"}})
	if o.changedSaved {
		t.Fatal("nil store marked changedSaved")
	}
	if o.loadHeldNotices(context.Background()) {
		t.Fatal("nil store loaded held notices")
	}
	o.qmu.Lock()
	loaded := o.heldLoaded
	o.qmu.Unlock()
	if loaded {
		t.Fatal("nil store marked heldLoaded")
	}

	// An event is held in memory while no store is bound: that must not count as having read the store either.
	o.hold(decisionNotice("in_memory"))

	// The store arrives with what an earlier manager saved: both keys are restored, and nothing of them is overwritten.
	st := &memSettings{}
	ctx := context.Background()
	notice, ok := marshalNotice(decisionNotice("persisted"))
	if !ok {
		t.Fatal("the notice was not marshaled")
	}
	if err := st.PutSetting(ctx, NoticesHeldKey, []savedNotice{notice}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, ChangedHeldKey, []savedChanged{{ID: "todo_example", Known: true, Was: &savedTodoMark{Title: "old"}}}); err != nil {
		t.Fatal(err)
	}
	o.BindStore(st)
	o.hold(decisionNotice("later")) // before any recovery: the hold itself must read what is saved first
	want := []string{"persisted", "in_memory", "later"}
	if got := heldIDs(t, st); !slices.Equal(got, want) {
		t.Fatalf("saved notices after the first hold = %v, want %v", got, want)
	}

	late := newTestOutbox(nil, nil, &testHost{after: func(time.Duration, func()) {}})
	late.RecoverNotices(ctx) // no store yet
	late.BindStore(st)
	late.RecoverNotices(ctx)
	late.qmu.Lock()
	recovered, armed := len(late.held), late.heldArmed
	late.qmu.Unlock()
	if recovered != len(want) || !armed || !slices.Equal(heldIDs(t, st), want) {
		t.Fatalf("recovered %d, armed %v, saved %v; want %d, true and %v", recovered, armed, heldIDs(t, st), len(want), want)
	}

	if !o.HasChangedHeld(ctx) {
		t.Fatal("the persisted todo.changed was not found")
	}
	o.MarksBaseline(nil)
	o.mu.Lock()
	restored, saved := o.heldChanged["todo_example"], o.changedSaved
	o.mu.Unlock()
	if !saved || restored.Was == nil || restored.Was.Title != "old" {
		t.Fatalf("restored todo.changed = %+v, changedSaved=%v", restored, saved)
	}
}
