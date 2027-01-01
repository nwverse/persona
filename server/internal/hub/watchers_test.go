package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// watchNode is a node over an rpc.Peer pair that keeps which sessions it watches the way the node does: a watch for
// a session it already watches does nothing, an unwatch drops it. Each request runs in its own goroutine (rpc.Serve),
// so a held watch or unwatch lets later calls overtake it, as they can on the way through the manager.
type watchNode struct {
	mu          sync.Mutex
	watched     map[string]bool
	since       map[string]int
	history     map[string]*string
	calls       []string
	failWatch   int // the next n session.watch calls fail
	failUnwatch int // the next n session.unwatch calls fail

	// Held: the handler signals entered, then waits for release before it acts.
	holdWatch, holdUnwatch bool
	entered, release       chan struct{}
}

func newWatchNode(t *testing.T) (*watchNode, *Machine) {
	t.Helper()
	n := &watchNode{watched: map[string]bool{}, since: map[string]int{}, history: map[string]*string{}, entered: make(chan struct{}, 4), release: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	h2nR, h2nW := io.Pipe()
	n2hR, n2hW := io.Pipe()
	hubSide := rpc.New("h", h2nW)
	nodeSide := rpc.New("n", n2hW)
	nodeSide.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		var p struct {
			SessionID string  `json:"session_id"`
			SinceSeq  int     `json:"since_seq"`
			History   *string `json:"history"`
		}
		_ = json.Unmarshal(params, &p)
		n.mu.Lock()
		n.calls = append(n.calls, method)
		hold := (method == "session.watch" && n.holdWatch) || (method == "session.unwatch" && n.holdUnwatch)
		fail := (method == "session.watch" && n.failWatch > 0) || (method == "session.unwatch" && n.failUnwatch > 0)
		if fail && method == "session.watch" {
			n.failWatch--
		} else if fail {
			n.failUnwatch--
		}
		n.mu.Unlock()
		if hold {
			n.entered <- struct{}{}
			<-n.release
		}
		n.mu.Lock()
		defer n.mu.Unlock()
		switch {
		case fail:
			return nil, errors.New("node busy")
		case method == "session.watch":
			n.since[p.SessionID] = p.SinceSeq
			n.history[p.SessionID] = p.History
			if !n.watched[p.SessionID] {
				n.watched[p.SessionID] = true
			}
		case method == "session.unwatch":
			delete(n.watched, p.SessionID)
		}
		return map[string]any{}, nil
	}
	go func() { _ = hubSide.Serve(ctx, n2hR) }()
	go func() { _ = nodeSide.Serve(ctx, h2nR) }()
	t.Cleanup(func() { cancel(); _ = h2nW.Close(); _ = n2hW.Close() })
	m := newMachine(&Hub{logger: log.New(io.Discard, "", 0)}, MachineConfig{ID: "m1", Name: "m1"})
	m.peer = hubSide
	return n, m
}

func (n *watchNode) isWatched(id string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.watched[id]
}

func (n *watchNode) callList() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]string(nil), n.calls...)
}

func (n *watchNode) count(method string) int {
	n.mu.Lock()
	defer n.mu.Unlock()
	c := 0
	for _, m := range n.calls {
		if m == method {
			c++
		}
	}
	return c
}

func (n *watchNode) hold(watch, unwatch bool) {
	n.mu.Lock()
	n.holdWatch, n.holdUnwatch = watch, unwatch
	n.mu.Unlock()
}

func waitEntered(t *testing.T, n *watchNode) {
	t.Helper()
	select {
	case <-n.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the node never got the held call")
	}
}

// waitDone fails the test when done is not closed in time.
func waitDone(t *testing.T, done <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s never returned", what)
	}
}

// The last app leaves (unwatch on its way, slow) while another subscribes: the node must end up watching.
func TestWatchAfterSlowUnwatchKeepsWatching(t *testing.T) {
	n, m := newWatchNode(t)
	ctx := context.Background()
	m.addWatcher(ctx, "s1")
	if !n.isWatched("s1") {
		t.Fatal("first subscriber: node not watching")
	}

	n.hold(false, true)
	left := make(chan struct{})
	go func() { m.removeWatcher("s1"); close(left) }()
	waitEntered(t, n) // the unwatch is at the node, not done yet
	n.hold(false, false)

	joined := make(chan struct{})
	go func() { m.addWatcher(ctx, "s1"); close(joined) }()
	// Before the fix the watch went out now, reached the node still watching (a no-op) and the unwatch then dropped it.
	time.Sleep(50 * time.Millisecond)
	close(n.release)
	waitDone(t, left, "removeWatcher")
	waitDone(t, joined, "addWatcher")

	if !n.isWatched("s1") {
		t.Fatalf("a subscriber is left with the node not watching (calls %v)", n.callList())
	}
	if got := n.count("session.watch"); got != 2 {
		t.Fatalf("session.watch sent %d times, want 2", got)
	}
}

// A subscriber leaves while its watch is still on its way: the node must not keep a watch nobody wants.
func TestUnwatchDuringSlowWatchLeavesNoWatch(t *testing.T) {
	n, m := newWatchNode(t)
	ctx := context.Background()

	n.hold(true, false)
	joined := make(chan struct{})
	go func() { m.addWatcher(ctx, "s1"); close(joined) }()
	waitEntered(t, n)
	n.hold(false, false)

	left := make(chan struct{})
	go func() { m.removeWatcher("s1"); close(left) }()
	time.Sleep(50 * time.Millisecond)
	close(n.release)
	waitDone(t, joined, "addWatcher")
	waitDone(t, left, "removeWatcher")

	if n.isWatched("s1") {
		t.Fatalf("the node keeps a watch with no subscriber (calls %v)", n.callList())
	}
}

// A failed watch is sent again on the next sync, and a second subscriber of a watched session sends nothing.
func TestWatchRetriedAfterFailure(t *testing.T) {
	n, m := newWatchNode(t)
	ctx := context.Background()
	n.mu.Lock()
	n.failWatch = 1
	n.mu.Unlock()

	m.addWatcher(ctx, "s1")
	if n.isWatched("s1") {
		t.Fatal("the failed watch took")
	}
	m.addWatcher(ctx, "s1")
	if !n.isWatched("s1") {
		t.Fatalf("the watch was not retried (calls %v)", n.callList())
	}
	m.addWatcher(ctx, "s1")
	if got := n.count("session.watch"); got != 2 {
		t.Fatalf("session.watch sent %d times, want 2 (calls %v)", got, n.callList())
	}

	for range 3 {
		m.removeWatcher("s1")
	}
	if n.isWatched("s1") {
		t.Fatal("still watched after every subscriber left")
	}
	if got := n.count("session.unwatch"); got != 1 {
		t.Fatalf("session.unwatch sent %d times, want 1", got)
	}
}

// A new manager watches nothing: watchAgain sends the watch again even though the old one was told.
func TestWatchAgainResendsToFreshManager(t *testing.T) {
	n, m := newWatchNode(t)
	m.managed = true
	m.addWatcher(context.Background(), "s1")
	n.mu.Lock()
	n.watched = map[string]bool{} // the new manager's node watches nothing
	n.mu.Unlock()

	(&Hub{logger: log.New(io.Discard, "", 0)}).watchAgain([]*Machine{m})
	if !n.isWatched("s1") {
		t.Fatalf("watchAgain did not watch the session again (calls %v)", n.callList())
	}
	m.removeWatcher("s1")
	if n.isWatched("s1") {
		t.Fatal("the unwatch after watchAgain did not go out")
	}
}

// The node never answers the first subscriber's watch: a second app's subscribe and unsubscribe must not wait on it
// past their own ctx, and the hung call itself ends at watchCallTimeout.
func TestHungWatchDoesNotBlockOtherSubscribers(t *testing.T) {
	old := watchCallTimeout
	watchCallTimeout = 300 * time.Millisecond
	t.Cleanup(func() { watchCallTimeout = old })
	n, m := newWatchNode(t)
	t.Cleanup(func() { close(n.release) }) // after the test: the node's handler goroutines end

	n.hold(true, false)
	first := make(chan struct{})
	go func() { m.addWatcher(context.Background(), "s1"); close(first) }()
	waitEntered(t, n)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	m.addWatcher(ctx, "s1") // a second app's subscribe, its connection gone soon
	if d := time.Since(start); d > 200*time.Millisecond {
		t.Fatalf("the second subscribe waited %v for the hung watch", d)
	}
	waitDone(t, first, "the hung addWatcher")
	m.mu.Lock()
	state := m.nodeWatch["s1"]
	m.mu.Unlock()
	if state != nodeWatchUnknown {
		t.Fatalf("after the timed-out watch the state is %v, want unknown", state)
	}
}

// A caller that gives up waiting for the turn loses nothing: the holder sends what changed while its call was out.
func TestHolderSendsWhatAWaiterGaveUpOn(t *testing.T) {
	n, m := newWatchNode(t)
	m.addWatcher(context.Background(), "s1")

	n.hold(false, true)
	left := make(chan struct{})
	go func() { m.removeWatcher("s1"); close(left) }()
	waitEntered(t, n)
	n.hold(false, false)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	m.addWatcher(ctx, "s1") // gives up while the unwatch holds the turn
	close(n.release)
	waitDone(t, left, "removeWatcher")

	if !n.isWatched("s1") {
		t.Fatalf("the subscriber that gave up waiting is left unwatched (calls %v)", n.callList())
	}
}

// TestMachineWatchStatePrunedWithSessionList: the per-session watch state a session left behind goes once no app
// watches it and the node no longer lists it, while a listed session keeps its since_seq and a watched one keeps all.
func TestMachineWatchStatePrunedWithSessionList(t *testing.T) {
	n, m := newWatchNode(t)
	ctx := context.Background()
	items := func(id string) json.RawMessage {
		b, _ := json.Marshal(map[string]any{"session_id": id, "items": []map[string]any{{"seq": 3}}})
		return b
	}
	for i := range 500 {
		id := fmt.Sprintf("s%d", i)
		m.addWatcher(ctx, id)
		m.onEvent("session.items", items(id))
		m.removeWatcher(id)
	}
	for _, id := range []string{"listed", "watched"} {
		m.addWatcher(ctx, id)
		m.onEvent("session.items", items(id))
	}
	m.removeWatcher("listed")

	m.setSessionList([]proto.Session{{SessionID: "listed"}})

	m.mu.Lock()
	slots, seqs := len(m.watchMu), len(m.lastSeq)
	listedSeq, watchedSeq := m.lastSeq["listed"], m.lastSeq["watched"]
	_, watchedSlot := m.watchMu["watched"]
	m.mu.Unlock()
	if slots != 1 || !watchedSlot {
		t.Fatalf("watchMu has %d slots (watched kept: %v), want only the watched session's", slots, watchedSlot)
	}
	if seqs != 2 || listedSeq != 3 || watchedSeq != 3 {
		t.Fatalf("lastSeq has %d entries (listed %d, watched %d), want listed and watched at 3", seqs, listedSeq, watchedSeq)
	}
	if !n.isWatched("watched") {
		t.Fatal("the watched session is no longer watched on the node")
	}

	// The watched session leaves nothing once its last app goes and the node lists none.
	m.removeWatcher("watched")
	m.setSessionList([]proto.Session{})
	m.mu.Lock()
	slots, seqs = len(m.watchMu), len(m.lastSeq)
	m.mu.Unlock()
	if slots != 0 || seqs != 0 {
		t.Fatalf("after the last unwatch and an empty list: %d watchMu slots, %d lastSeq entries, want none", slots, seqs)
	}
}

// A holder that ends while another call waits for the turn must not drop the slot the waiter has: a third caller
// would make a new slot and run its call alongside the waiter's.
func TestWatchSlotKeptForAWaiter(t *testing.T) {
	_, m := newWatchNode(t)
	ctx := context.Background()
	unlockHolder, ok := m.watchLock(ctx, "s1") // idle session: no watcher, nothing told to the node
	if !ok {
		t.Fatal("the first watchLock failed")
	}
	waiterHas := make(chan func())
	go func() {
		unlock, _ := m.watchLock(ctx, "s1")
		waiterHas <- unlock
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		m.mu.Lock()
		refs := m.watchMu["s1"].refs
		m.mu.Unlock()
		if refs == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the waiter never queued for the turn")
		}
		time.Sleep(time.Millisecond)
	}
	unlockHolder()
	var unlockWaiter func()
	select {
	case unlockWaiter = <-waiterHas:
	case <-time.After(5 * time.Second):
		t.Fatal("the waiter never got the turn")
	}

	third, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if unlock, ok := m.watchLock(third, "s1"); ok {
		unlock()
		t.Fatal("a third caller got the turn while the waiter holds it")
	}
	unlockWaiter()
	m.mu.Lock()
	slots := len(m.watchMu)
	m.mu.Unlock()
	if slots != 0 {
		t.Fatalf("%d watchMu slots after every call ended, want none", slots)
	}
}

// waitWatchStateGone waits until the hub keeps no watch state for session id.
func waitWatchStateGone(t *testing.T, m *Machine, id string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		m.mu.Lock()
		_, slot := m.watchMu[id]
		_, told := m.nodeWatch[id]
		_, seq := m.lastSeq[id]
		m.mu.Unlock()
		if !slot && !told && !seq {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s keeps watch state (slot %v, nodeWatch %v, lastSeq %v)", id, slot, told, seq)
		}
		time.Sleep(time.Millisecond)
	}
}

// A failed unwatch leaves the watch unknown: once the node no longer lists the session, the hub sends the unwatch
// again and keeps nothing for it; a session still listed keeps its unknown state for the next sync.
func TestUnknownWatchOfEndedSessionSettled(t *testing.T) {
	n, m := newWatchNode(t)
	ctx := context.Background()
	for _, id := range []string{"ended", "listed"} {
		m.addWatcher(ctx, id)
		m.onEvent("session.items", json.RawMessage(fmt.Sprintf(`{"session_id":%q,"items":[{"seq":3}]}`, id)))
	}
	n.mu.Lock()
	n.failUnwatch = 2
	n.mu.Unlock()
	m.removeWatcher("ended")
	m.removeWatcher("listed")
	m.mu.Lock()
	ended, listed := m.nodeWatch["ended"], m.nodeWatch["listed"]
	m.mu.Unlock()
	if ended != nodeWatchUnknown || listed != nodeWatchUnknown {
		t.Fatalf("after the failed unwatches: ended %v, listed %v, want both unknown", ended, listed)
	}

	m.setSessionList([]proto.Session{{SessionID: "listed"}})
	waitWatchStateGone(t, m, "ended")
	if n.isWatched("ended") {
		t.Fatalf("the ended session's unwatch was not sent again (calls %v)", n.callList())
	}
	m.mu.Lock()
	listed = m.nodeWatch["listed"]
	_, listedSlot := m.watchMu["listed"]
	m.mu.Unlock()
	if listed != nodeWatchUnknown || !listedSlot {
		t.Fatalf("the listed session's state is %v (slot kept: %v), want unknown and kept", listed, listedSlot)
	}
	if got := n.count("session.unwatch"); got != 3 {
		t.Fatalf("session.unwatch sent %d times, want 3 (calls %v)", got, n.callList())
	}
}

// A node that fails the unwatch again still leaves no state for a session it no longer lists, and an app watching
// an unlisted session keeps all of its state.
func TestUnknownWatchOfEndedSessionDroppedWhenUnwatchFailsAgain(t *testing.T) {
	n, m := newWatchNode(t)
	ctx := context.Background()
	m.addWatcher(ctx, "ended")
	m.addWatcher(ctx, "watched")
	n.mu.Lock()
	n.failUnwatch = 2
	n.mu.Unlock()
	m.removeWatcher("ended")

	m.setSessionList([]proto.Session{})
	waitWatchStateGone(t, m, "ended")
	if got := n.count("session.unwatch"); got != 2 {
		t.Fatalf("session.unwatch sent %d times, want 2 (calls %v)", got, n.callList())
	}
	m.mu.Lock()
	watched := m.nodeWatch["watched"]
	m.mu.Unlock()
	if watched != nodeWatching || !n.isWatched("watched") {
		t.Fatalf("the watched session's state is %v, want watching", watched)
	}
}

type neverDoneCaller struct {
	call func(ctx context.Context, method string, params, out any) error
	done chan struct{}
}

func newNeverDoneCaller(call func(ctx context.Context, method string, params, out any) error) *neverDoneCaller {
	return &neverDoneCaller{call: call, done: make(chan struct{})}
}

func (n *neverDoneCaller) Call(ctx context.Context, method string, params, out any) error {
	return n.call(ctx, method, params, out)
}
func (n *neverDoneCaller) Notify(string, any) error { return nil }
func (n *neverDoneCaller) Done() <-chan struct{}    { return n.done }
func (n *neverDoneCaller) Close(error)              {}

func TestSyncWatchWithRetryLifecycle(t *testing.T) {
	t.Run("recovers_transient_unavailable_failure", func(t *testing.T) {
		n, m := newWatchNode(t)
		n.failWatch = 1
		m.watchRetry.Configure([]time.Duration{0, 0}, func(_ context.Context, _ <-chan struct{}, _ time.Duration) error { return nil })
		m.watcherJoined("s1")
		m.syncWatchWithRetry(context.Background(), "s1")
		deadline := time.After(5 * time.Second)
		for !n.isWatched("s1") {
			select {
			case <-deadline:
				t.Fatal("syncWatchWithRetry did not recover after transient failure")
			default:
				runtime.Gosched()
			}
		}
		if got := n.count("session.watch"); got != 2 {
			t.Fatalf("session.watch calls = %d, want 2", got)
		}
	})

	t.Run("does_not_retry_protocol_refusals", func(t *testing.T) {
		for _, code := range []string{"not_found", "conversation_deleted", "node_outdated"} {
			var calls atomic.Int32
			var scheduled atomic.Int32
			m := newPipedMachine(t, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
				if method == "session.watch" {
					calls.Add(1)
					return nil, &rpc.Error{Code: code, Message: "refused"}
				}
				return map[string]any{}, nil
			})
			m.hub.logger = log.New(io.Discard, "", 0)
			m.watchRetry.Configure([]time.Duration{0}, func(_ context.Context, _ <-chan struct{}, _ time.Duration) error {
				scheduled.Add(1)
				return nil
			})
			m.watcherJoined("s1")
			m.syncWatchWithRetry(context.Background(), "s1")
			if scheduled.Load() != 0 || calls.Load() != 1 {
				t.Fatalf("protocol refusal %q: scheduled=%d calls=%d, want 0 and 1", code, scheduled.Load(), calls.Load())
			}
		}
	})

	t.Run("cancels_on_watcher_left_offline_and_shutdown", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			cancel func(h *Hub, m *Machine)
		}{
			{"watcher_left", func(_ *Hub, m *Machine) { m.watcherLeft("s1") }},
			{"offline_locked", func(_ *Hub, m *Machine) { m.mu.Lock(); _ = m.offlineLocked("offline"); m.mu.Unlock() }},
			{"connection_ended", func(h *Hub, m *Machine) { h.connectionEnded(m, "offline") }},
			{"hub_stop_websockets", func(h *Hub, _ *Machine) { _ = h.stopWebSockets(context.Background()) }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h := withHubRoster(&Hub{logger: log.New(io.Discard, "", 0), clients: map[*client]struct{}{}}, map[string]*Machine{}, nil)
				var calls atomic.Int32
				m := newMachine(h, MachineConfig{ID: "m1", Name: "m1"})
				m.managed, m.connected, m.owner = true, true, "mgr1"
				h.reg().ReplaceUpOpen(map[string]bool{"mgr1": true})
				m.peer = newNeverDoneCaller(func(_ context.Context, method string, _ any, _ any) error {
					if method == "session.watch" {
						calls.Add(1)
						return errors.New("transient stall")
					}
					return nil
				})
				h.reg().SetRosterMachine("m1", m)
				entered, canceled := make(chan struct{}), make(chan struct{})
				m.watchRetry.Configure([]time.Duration{time.Hour}, func(ctx context.Context, _ <-chan struct{}, _ time.Duration) error {
					close(entered)
					<-ctx.Done()
					close(canceled)
					return ctx.Err()
				})
				m.watcherJoined("s1")
				m.syncWatchWithRetry(context.Background(), "s1")
				waitDone(t, entered, "enter wait")
				tc.cancel(h, m)
				waitDone(t, canceled, tc.name+" cancel")
				if calls.Load() != 1 {
					t.Fatalf("%s ran extra calls=%d, want 1", tc.name, calls.Load())
				}
			})
		}
	})

	t.Run("callback_exits_before_watch_lock_when_stopping", func(t *testing.T) {
		h := &Hub{logger: log.New(io.Discard, "", 0)}
		var calls atomic.Int32
		m := newMachine(h, MachineConfig{ID: "m1", Name: "m1"})
		m.peer = pipedNodePeer(t, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
			if method == "session.watch" {
				calls.Add(1)
				return nil, errors.New("node busy")
			}
			return map[string]any{}, nil
		})
		gate, entered := make(chan struct{}), make(chan struct{})
		m.watchRetry.Configure([]time.Duration{time.Millisecond}, func(_ context.Context, _ <-chan struct{}, _ time.Duration) error {
			close(entered)
			<-gate
			return nil
		})
		m.watcherJoined("s1")
		m.syncWatchWithRetry(context.Background(), "s1")
		waitDone(t, entered, "enter wait")
		unlock, ok := m.watchLock(context.Background(), "s1")
		if !ok {
			t.Fatal("failed to acquire watchLock")
		}
		defer unlock()
		h.stopping.Store(true)
		close(gate)
		reentered := make(chan struct{})
		m.watchRetry.Configure([]time.Duration{0}, func(_ context.Context, _ <-chan struct{}, _ time.Duration) error { return nil })
		deadline := time.After(5 * time.Second)
		for !m.watchRetry.Schedule(context.Background(), "s1", nil, func(_ context.Context) bool { close(reentered); return true }) {
			select {
			case <-deadline:
				t.Fatal("callback blocked on watchLock instead of exiting early when stopping")
			default:
				runtime.Gosched()
			}
		}
		waitDone(t, reentered, "rescheduled")
		if calls.Load() != 1 {
			t.Fatalf("stopping callback invoked session.watch %d times, want 1", calls.Load())
		}
	})
}

func TestManagedNodeReconnectRecoversUnknownWatches(t *testing.T) {
	h := newTestHub(t)
	owner, gen := h.devicesOwner(), int64(1)
	h.reg().ReplaceConnectionGenerations(map[string]int64{owner: gen})
	h.reg().ReplaceUpOpen(map[string]bool{owner: true})
	h.reg().ReplaceFresh(map[string]bool{owner: false})
	var mu sync.Mutex
	watched := map[string]int{}
	recovered := make(chan string, 4)
	m := newMachine(h, MachineConfig{ID: "m1", Name: "Node One", Kind: "link"})
	m.managed, m.owner, m.connected = true, owner, false
	m.peer = newNeverDoneCaller(func(_ context.Context, method string, params any, _ any) error {
		if method == "session.watch" {
			sid, _ := params.(map[string]any)["session_id"].(string)
			mu.Lock()
			watched[sid]++
			mu.Unlock()
			recovered <- sid
		}
		return nil
	})
	m.watchers["s-unknown"], m.watchers["s-ok"] = 1, 1
	m.nodeWatch = map[string]nodeWatchState{"s-unknown": nodeWatchUnknown, "s-ok": nodeWatching, "s-unwatched": nodeWatchUnknown}
	h.reg().SetRosterMachine("m1", m)

	h.reg().ApplyDeviceReport(owner, gen, devicewire.States{Machines: []devicewire.State{{
		Machine: proto.Machine{ID: "m1", Name: "Node One", Kind: "link", Online: true}, Connected: true, ConnectedAt: time.Now().UTC(),
	}}}, h)
	select {
	case sid := <-recovered:
		if sid != "s-unknown" {
			t.Fatalf("recovered %q, want s-unknown", sid)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("managed node reconnect did not recover unknown watch")
	}
	deadline := time.After(5 * time.Second)
	for {
		m.mu.Lock()
		st := m.nodeWatch["s-unknown"]
		m.mu.Unlock()
		if st == nodeWatching {
			break
		}
		select {
		case <-deadline:
			t.Fatal("s-unknown did not transition to nodeWatching")
		default:
			runtime.Gosched()
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if watched["s-unknown"] != 1 || watched["s-ok"] != 0 || watched["s-unwatched"] != 0 {
		t.Fatalf("unexpected watch calls on reconnect: %+v", watched)
	}
}
