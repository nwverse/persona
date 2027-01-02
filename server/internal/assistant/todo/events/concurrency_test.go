package events

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func (o *Outbox) holdForTest(ids ...string) {
	o.qmu.Lock()
	defer o.qmu.Unlock()
	for _, id := range ids {
		o.held = append(o.held, decisionNotice(id))
	}
}

func drain(t *testing.T, o *Outbox) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := o.Drain(ctx); err != nil {
		t.Fatal(err)
	}
}

// requireDrainBusy says Drain reports work in progress: a context that is already over returns its error, not nil.
func requireDrainBusy(t *testing.T, o *Outbox) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := o.Drain(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Drain while the worker is busy = %v, want %v", err, context.Canceled)
	}
}

// Every path that reads the store runs while BindStore replaces it (run with -race).
func TestBindStoreWhileHeldStateIsLoadedAndSaved(t *testing.T) {
	const rounds = 300
	ctx := context.Background()
	first := &memSettings{}
	o := newTestOutbox(nil, first, &testHost{after: func(time.Duration, func()) {}})
	o.loadHeldNotices(ctx) // recovery is over: a load below reads the store but must not restore what a save just wrote
	o.holdForTest("d1")
	stores := []Settings{first, nil, &memSettings{}}
	var wg sync.WaitGroup
	for _, op := range []func(int){
		func(i int) { o.BindStore(stores[i%len(stores)]) },
		func(int) { o.loadHeldNotices(ctx) },
		func(int) { o.saveHeldNotices() },
		func(int) { o.loadHeldChanged(ctx) },
		func(int) { o.saveHeldChanged([]savedChanged{{ID: "t1"}}) },
		func(int) { o.GonePersist(&todobook.Todo{ID: "t1"}) },
	} {
		wg.Go(func() {
			for i := range rounds {
				op(i)
			}
		})
	}
	wg.Wait()

	final := &memSettings{}
	o.BindStore(final)
	o.saveHeldNotices()
	o.saveHeldChanged([]savedChanged{{ID: "t1"}})
	if got := heldIDs(t, final); !slices.Equal(got, []string{"d1"}) {
		t.Fatalf("held notices in the store bound last = %v, want d1", got)
	}
	var changed []savedChanged
	if ok, err := final.Setting(ctx, ChangedHeldKey, &changed); err != nil || !ok || len(changed) != 1 {
		t.Fatalf("held changes in the store bound last = %+v, ok=%v err=%v", changed, ok, err)
	}
}

// Queue, releaseHeld and Drain run at once while the worker keeps stopping and starting again: nothing is lost, and
// Drain never returns before what was queued ahead of it is told.
func TestDrainWhileQueueAndReleaseHeldRun(t *testing.T) {
	const workers, rounds = 4, 100
	h := &testHost{}
	o := newTestOutbox(nil, nil, h)
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			for i := range rounds {
				id := fmt.Sprintf("queued_%d_%d", w, i)
				o.queue(decisionNotice(id))
				drain(t, o)
				if !h.told(id) {
					t.Errorf("Drain returned before %s was told", id)
					return
				}
			}
		})
		wg.Go(func() {
			for i := range rounds {
				id := fmt.Sprintf("held_%d_%d", w, i)
				o.holdForTest(id)
				o.releaseHeld()
				drain(t, o)
				if !h.told(id) {
					t.Errorf("Drain returned before %s was told", id)
					return
				}
			}
		})
	}
	wg.Wait()
	if t.Failed() {
		return
	}
	drain(t, o)
	if got, want := len(h.events()), 2*workers*rounds; got != want {
		t.Fatalf("told %d events, want %d", got, want)
	}
	o.qmu.Lock()
	defer o.qmu.Unlock()
	if o.running || o.idle != nil || len(o.pending) != 0 || len(o.held) != 0 {
		t.Fatalf("after Drain: running=%v idle=%v pending=%d held=%d", o.running, o.idle != nil, len(o.pending), len(o.held))
	}
}

// Whoever sees that held events were released finds the worker that sends them: Drain cannot slip in between.
func TestDrainSeesReleasedEventsAsSoonAsTheyLeaveHeld(t *testing.T) {
	h := &testHost{}
	o := newTestOutbox(nil, nil, h)
	for i := range 500 {
		id := fmt.Sprintf("d%d", i)
		o.holdForTest(id)
		done := make(chan struct{})
		go func() {
			defer close(done)
			o.releaseHeld()
		}()
		for released := false; !released; runtime.Gosched() {
			o.qmu.Lock()
			released = len(o.held) == 0
			o.qmu.Unlock()
		}
		drain(t, o)
		if !h.told(id) {
			t.Fatalf("Drain returned before the released %s was told", id)
		}
		<-done
	}
}

func TestDrainStopsWithItsContextAndLeavesNothingBehind(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := &testHost{block: make(chan struct{})}
		o := newTestOutbox(nil, nil, h)
		o.queue(decisionNotice("d1"))
		synctest.Wait() // the worker is blocked in Publish
		before := runtime.NumGoroutine()
		for range 50 {
			requireDrainBusy(t, o)
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			if err := o.Drain(ctx); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("Drain past its deadline = %v, want %v", err, context.DeadlineExceeded)
			}
			cancel()
		}
		synctest.Wait()
		if after := runtime.NumGoroutine(); after > before {
			t.Fatalf("goroutines went from %d to %d: a canceled Drain left one waiting", before, after)
		}

		// Any number of waiters return once the worker is idle.
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() { drain(t, o) })
		}
		synctest.Wait()
		close(h.block)
		wg.Wait()
		if !h.told("d1") {
			t.Fatal("Drain returned before the blocked event was told")
		}
	})
}

// The worker is not idle while it still writes the event it holds.
func TestDrainWaitsForTheHeldEventToBeSaved(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := &gatedSettings{gate: make(chan struct{})}
		o := newTestOutbox(nil, st, &testHost{untoldAll: true, after: func(time.Duration, func()) {}})
		o.queue(decisionNotice("d1"))
		synctest.Wait() // the worker is blocked in PutSetting
		requireDrainBusy(t, o)
		close(st.gate)
		drain(t, o)
		var saved []savedNotice
		if ok, err := st.Setting(context.Background(), NoticesHeldKey, &saved); err != nil || !ok || len(saved) != 1 {
			t.Fatalf("held after Drain = %+v, ok=%v err=%v", saved, ok, err)
		}
	})
}

type gatedSettings struct {
	memSettings
	gate chan struct{}
}

func (s *gatedSettings) PutSetting(ctx context.Context, key string, value any) error {
	<-s.gate
	return s.memSettings.PutSetting(ctx, key, value)
}

func TestNilBookIsIgnored(t *testing.T) {
	h := &testHost{}
	o := newTestOutbox(nil, nil, h)
	o.MarksBaseline(map[string]todobook.TodoMark{})
	o.ChangedFlush()
	o.Decision(decisionRow("todo_example"))
	drain(t, o)
	if got := h.events(); len(got) != 0 {
		t.Fatalf("told without a book: %+v", got)
	}
}

func heldIDs(t *testing.T, st Settings) []string {
	t.Helper()
	var saved []savedNotice
	if _, err := st.Setting(context.Background(), NoticesHeldKey, &saved); err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(saved))
	for _, n := range saved {
		var p assistantwire.TodoDecisionEvent
		if err := json.Unmarshal(n.Params, &p); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, p.ID.String())
	}
	return ids
}
