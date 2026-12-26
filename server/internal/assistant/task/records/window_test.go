package records

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type inventoryStub struct {
	WindowStore
	read func()
	fail error
}

func (s *inventoryStub) TodoGroup(ctx context.Context, id string) ([]string, error) {
	return []string{id}, s.fail
}
func (s *inventoryStub) VisitColdTodos(ctx context.Context, _ time.Time, ids []string, emit func(string, int64, time.Time, time.Time, bool)) error {
	for _, id := range ids {
		emit(id, 1, time.Time{}, time.Time{}, true)
	}
	if s.read != nil {
		s.read()
	}
	return s.fail
}

func TestTodoWindowConcurrentReopen(t *testing.T) {
	ctx := t.Context()
	now := time.Now()
	old := now.Add(-ResidentAge - time.Hour)
	st := &inventoryStub{}
	var mu sync.RWMutex
	var writer sync.Mutex
	var gen atomic.Uint64
	var w Window[time.Time]
	rows := map[string]*time.Time{"old": &old}
	w.Bind(st, &mu, &gen, rows, func(context.Context, []string, bool) (map[string]*time.Time, error) {
		return map[string]*time.Time{"old": &old}, nil
	}, func(batch map[string]*time.Time) bool { rows["old"] = batch["old"]; return true })
	sweep := func() error {
		return w.Sweep(ctx, now, func(at *time.Time) *time.Time { return at }, func(*time.Time, int64, time.Time, time.Time) bool { return true }, func(id string, _ *time.Time, _ bool) { delete(rows, id) }, &writer)
	}
	st.fail = errors.New("invalid history")
	if sweep() == nil || rows["old"] == nil {
		t.Fatal("evicted on failed read")
	}
	st.fail = nil
	writer.Lock()
	if sweep() != nil || rows["old"] == nil {
		t.Fatal("evicted during write")
	}
	writer.Unlock()
	release := w.Pin()
	if sweep() != nil || rows["old"] == nil {
		t.Fatal("evicted a pinned request")
	}
	release()
	started, done := make(chan struct{}), make(chan struct{})
	st.read = func() { close(started); <-done }
	go func() {
		<-started
		mu.Lock()
		rows["old"] = &now
		gen.Add(1)
		mu.Unlock()
		close(done)
	}()
	if err := sweep(); err != nil || rows["old"] != &now {
		t.Fatal("lost concurrent reopen", err)
	}
	st.read = nil
	rows["old"] = &old
	if err := sweep(); err != nil || rows["old"] != nil {
		t.Fatal("missed sweep", err)
	}
	if err := w.Ensure(ctx, "old"); err != nil || rows["old"] != &old {
		t.Fatal("missed lookup", err)
	}
}
