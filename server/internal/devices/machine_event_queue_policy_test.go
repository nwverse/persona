package devices

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestEventQueueOverflowKeepsQueuedStateWrite(t *testing.T) {
	const stateA = `{"session_id":"A","state":{"launcher":"claude","cwd":"/work/a"}}`
	type delivery struct{ event, params string }
	var got []delivery
	var logs []string
	q := &machineEventQueue{
		maxDepth:  1,
		drainWait: eventQueueDrainWait,
		wake:      make(chan struct{}, 1),
		handle: func(_ *rpc.Peer, event string, params json.RawMessage) {
			got = append(got, delivery{event, string(params)})
		},
		logf: func(format string, args ...any) {
			logs = append(logs, fmt.Sprintf(format, args...))
		},
	}

	if !q.enqueue(nil, "state.put", json.RawMessage(stateA)) {
		t.Fatal("live queue refused state.put(A)")
	}
	if !q.enqueue(nil, "sessions.revs", json.RawMessage(`{}`)) {
		t.Fatal("live queue sent sessions.revs to the synchronous fallback")
	}
	q.drain()
	flushed := q.flush(t.Context())
	want := []delivery{{"state.put", stateA}}
	if !flushed || !slices.Equal(got, want) {
		t.Fatalf("drain dispatched %v, want %v (flush=%t)", got, want, flushed)
	}
	if dropped := q.dropped.Load(); dropped != 1 {
		t.Fatalf("dropped = %d, want 1", dropped)
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "dropped \"sessions.revs\" (total dropped=1)") {
		t.Fatalf("drop logs = %q, want one entry reporting sessions.revs", logs)
	}
}

func TestEventQueueSustainedSessionFlood(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const depth = defaultEventQueueMaxDepth
		const overflow = 32
		const rounds = 3
		type delivery struct{ event, token string }
		delivered := make(chan delivery, 2*depth+1)
		advance := make(chan struct{})
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		unblock := sync.OnceFunc(func() { close(advance) })
		defer unblock()
		q := &machineEventQueue{
			maxDepth: depth, lifecycle: ctx, drainWait: eventQueueDrainWait,
			wake: make(chan struct{}, 1), done: make(chan struct{}),
			handle: func(_ *rpc.Peer, event string, params json.RawMessage) {
				delivered <- delivery{event, string(params)}
				<-advance
			},
		}
		send := func(event string, token int) {
			t.Helper()
			if !q.enqueue(nil, event, json.RawMessage(strconv.Itoa(token))) {
				t.Fatalf("queue refused %s %d", event, token)
			}
		}
		wantDelivery := func(event string, token int) {
			t.Helper()
			want := delivery{event, strconv.Itoa(token)}
			select {
			case got := <-delivered:
				if got != want {
					t.Fatalf("delivery = %+v, want %+v", got, want)
				}
			default:
				t.Fatalf("missing delivery %+v", want)
			}
		}
		go q.run()
		send("session.items", 0)
		synctest.Wait()
		wantDelivery("session.items", 0)
		for i := 1; i <= rounds+1; i++ {
			send("usage", i)
		}
		for i := 1; i <= depth+overflow; i++ {
			send("session.items", i)
		}
		advanceAndCheck := func(event string, token int) {
			t.Helper()
			advance <- struct{}{}
			synctest.Wait()
			wantDelivery(event, token)
		}
		for i := 1; i <= rounds; i++ {
			// Refill the main FIFO while its handler is busy, then overwrite
			// a sample while the full main FIFO and the usage FIFO both wait.
			if i > 1 {
				send("session.items", depth+overflow+i-1)
			}
			send("metrics", 2*i-1)
			send("metrics", 2*i)
			advanceAndCheck("metrics", 2*i)
			advanceAndCheck("usage", i)
			send("metrics", 2*i+1) // A ready sample cannot starve the main FIFO.
			advanceAndCheck("session.items", overflow+i)
		}
		if got := q.dropped.Load(); got != overflow {
			t.Fatalf("dropped = %d, want %d session events only", got, overflow)
		}

		stop()
		unblock()
		synctest.Wait()
		wantDelivery("metrics", 2*rounds+1)
		wantDelivery("usage", rounds+1)
		for i := overflow + rounds + 1; i <= depth+overflow+rounds-1; i++ {
			wantDelivery("session.items", i)
		}
		select {
		case <-q.done:
		default:
			t.Fatal("worker did not exit after draining")
		}
		if len(delivered) != 0 || !q.flush(t.Context()) {
			t.Fatal("shutdown did not deliver and flush exactly the queued survivors")
		}
	})
}

func TestEventQueueFlushWaitsForOlderMainEvent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := &machineEventQueue{
			maxDepth: 2, wake: make(chan struct{}, 1),
			handle: func(*rpc.Peer, string, json.RawMessage) {},
		}
		q.enqueue(nil, "state.put", nil)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		flushed := make(chan bool, 1)
		go func() { flushed <- q.flush(ctx) }()
		synctest.Wait()
		q.enqueue(nil, "metrics", nil)
		q.enqueue(nil, "usage", nil)
		q.enqueue(nil, "session.items", nil)
		for _, want := range []string{"metrics", "usage", "state.put"} {
			select {
			case <-flushed:
				t.Fatalf("flush returned before %s was handled", want)
			default:
			}
			q.mu.Lock()
			ev, ok := q.popLocked()
			q.mu.Unlock()
			if !ok || ev.event != want {
				t.Fatalf("pop = %q, want %q", ev.event, want)
			}
			q.dispatch(ev)
			synctest.Wait()
		}
		select {
		case ok := <-flushed:
			if !ok {
				t.Fatal("flush failed after the captured write was handled")
			}
		default:
			t.Fatal("flush waited for an event that arrived after it began")
		}
	})
}

func TestEventQueueDrainDeadlineReleasesBacklog(t *testing.T) {
	q := &machineEventQueue{maxDepth: 1, wake: make(chan struct{}, 1)}
	for _, event := range []string{"metrics", "usage", "session.items"} {
		q.enqueue(nil, event, json.RawMessage(`{}`))
	}
	q.drain() // The zero drain budget is already exhausted.
	if q.flush(t.Context()) || q.enqueue(nil, "usage", nil) {
		t.Fatal("queue reported a complete flush or accepted work after the deadline")
	}
	if len(q.items) != 0 || len(q.usage) != 0 || q.metrics.seq != 0 {
		t.Fatal("expired queue retained pending payloads")
	}
}

func TestEventQueueOverflowStateLoadReadsPersistedWrite(t *testing.T) {
	t.Setenv(EnvAsyncEventQueue, "1")
	synctest.Test(t, func(t *testing.T) {
		store := newBlockingSettingsStore()
		store.stallSetting.Store(true)
		devices := New(Options{Hub: &fakeHost{}, Store: store})
		m := newMachine(devices, MachineConfig{ID: "box-overflow", Kind: "ssh"})
		m.ctx, m.stop = context.WithCancel(t.Context())
		defer m.stop()

		releaseStore := sync.OnceFunc(func() {
			store.stallSetting.Store(false)
			close(store.release)
		})
		defer releaseStore()

		queue := m.ensureEventQueue()
		queue.mu.Lock()
		queue.maxDepth = 1
		queue.mu.Unlock()

		// Keep the real worker busy in a fake Store read so both arrivals see a stable queue.
		m.dispatchPeerEvent(nil, "claude.dirs", json.RawMessage(`{"dirs":["/work/a"]}`))
		synctest.Wait()
		select {
		case <-store.entered:
		default:
			t.Fatal("worker did not reach the fake Store gate")
		}
		m.dispatchPeerEvent(nil, "state.put", json.RawMessage(`{"session_id":"A","state":{"launcher":"claude","cwd":"/work/a"}}`))
		sample := json.RawMessage(fmt.Sprintf(`{"sample":{"t":%d}}`, time.Now().Unix()))
		m.dispatchPeerEvent(nil, "metrics", sample)

		type loadResult struct {
			sessions map[string]db.NodeSession
			err      error
		}
		loaded := make(chan loadResult, 1)
		go func() {
			reply, err := m.onRequest(t.Context(), "state.load", nil)
			body, _ := reply.(map[string]any)
			sessions, _ := body["sessions"].(map[string]db.NodeSession)
			loaded <- loadResult{sessions, err}
		}()
		synctest.Wait()
		select {
		case got := <-loaded:
			t.Fatalf("state.load passed the queue while the worker was held: %+v", got)
		default:
		}

		releaseStore()
		synctest.Wait()
		select {
		case got := <-loaded:
			if got.err != nil || got.sessions["A"].Cwd != "/work/a" {
				t.Fatalf("state.load did not read persisted state A: %+v", got)
			}
		default:
			t.Fatal("state.load still waiting after the worker completed")
		}
		if got := devices.metrics.now(m.cfg.ID, time.Now()); got == nil {
			t.Fatal("metrics did not reach the manager with the main FIFO full")
		}
	})
}
