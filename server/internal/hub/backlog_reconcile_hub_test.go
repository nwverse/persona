package hub

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/sessioncache"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func drainMaps(t *testing.T, c *client) []map[string]any {
	t.Helper()
	var out []map[string]any
	for {
		select {
		case raw := <-c.out:
			var m map[string]any
			if err := json.Unmarshal(raw, &m); err != nil {
				t.Fatal(err)
			}
			out = append(out, m)
		default:
			return out
		}
	}
}

func TestSendBacklogReconcileHotCacheRetryStaleAndErrorFrame(t *testing.T) {
	intPtr := func(v int) *int { return &v }

	t.Run("hot_cache_hit_skips_node_rpc", func(t *testing.T) {
		h := &Hub{logger: log.New(io.Discard, "", 0)}
		var calls atomic.Int32
		m := newMachine(h, MachineConfig{ID: "m1", Name: "m1"})
		m.peer = pipedNodePeer(t, func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
			calls.Add(1)
			return nil, errors.New("node should not be called on hot-cache hit")
		})
		m.setSessionList([]proto.Session{{SessionID: "s1", Status: "done", State: "idle", Rev: 7}})
		k, sess := m.cacheSession("s1")
		h.sessionCache.ApplyPush(k, sess, sessioncache.NewSpan("hist-1", intPtr(0), intPtr(5), nil), false, []proto.Item{
			{ID: "i1", Seq: 1, Role: "user", Kind: proto.KindText, Text: "prompt"},
			{ID: "i4", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "step"},
			{ID: "i5", Seq: 5, Role: "assistant", Kind: proto.KindText, Text: "final reply"},
		})

		c := &client{out: make(chan []byte, 8), subs: map[[2]string]bool{}, lazy: true}
		h.sendBacklog(context.Background(), c, m, "s1", 3)
		frames := drainMaps(t, c)
		if calls.Load() != 0 {
			t.Fatalf("node RPC calls = %d, want 0", calls.Load())
		}
		if len(frames) != 1 || frames[0]["type"] != "items" || frames[0]["backlog"] != true {
			t.Fatalf("unexpected hot-cache frames: %+v", frames)
		}
		if frames[0]["stale"] == true || frames[0]["fallback"] == true || frames[0]["partial"] == true {
			t.Fatalf("hot-cache hit must not carry stale flags: %+v", frames[0])
		}
	})

	t.Run("transient_retry_recovers_and_bounds_attempt_timeout", func(t *testing.T) {
		h := &Hub{logger: log.New(io.Discard, "", 0)}
		var attempts atomic.Int32
		m := newMachine(h, MachineConfig{ID: "m1", Name: "m1"})
		m.peer = newNeverDoneCaller(func(callCtx context.Context, method string, _ any, out any) error {
			if method != "session.items" {
				return errors.New("unexpected method")
			}
			deadline, ok := callCtx.Deadline()
			if !ok {
				return errors.New("expected bounded attempt deadline")
			}
			if rem := time.Until(deadline); rem <= 0 || rem > sessioncache.DefaultBacklogAttemptTimeout+time.Second {
				return errors.New("attempt timeout exceeded DefaultBacklogAttemptTimeout")
			}
			if attempts.Add(1) == 1 {
				return errors.New("temporary connection reset")
			}
			raw, _ := json.Marshal(map[string]any{
				"items":    []proto.Item{{ID: "i11", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "recovered final"}},
				"history":  "hist-2",
				"from_seq": 10,
				"to_seq":   11,
			})
			return json.Unmarshal(raw, out)
		})
		c := &client{out: make(chan []byte, 8), subs: map[[2]string]bool{}}
		h.sendBacklog(context.Background(), c, m, "s1", 10)
		frames := drainMaps(t, c)
		if attempts.Load() != 2 {
			t.Fatalf("attempts = %d, want 2", attempts.Load())
		}
		if len(frames) != 1 || frames[0]["type"] != "items" || frames[0]["backlog"] != true {
			t.Fatalf("unexpected recovered frames: %+v", frames)
		}
	})

	t.Run("stale_fallback_sets_more_after_when_rev_lags", func(t *testing.T) {
		h := &Hub{logger: log.New(io.Discard, "", 0)}
		m := newMachine(h, MachineConfig{ID: "m1", Name: "m1"})
		m.peer = pipedNodePeer(t, func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
			return nil, &rpc.Error{Code: "runtime_away", Message: "runtime restarting"}
		})
		m.setSessionList([]proto.Session{{SessionID: "s1", Status: "done", State: "idle", Rev: 4}})
		k, oldSess := m.cacheSession("s1")
		h.sessionCache.ApplyPush(k, oldSess, sessioncache.NewSpan("hist-3", intPtr(10), intPtr(13), nil), false, []proto.Item{
			{ID: "i11", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "step a"},
			{ID: "i13", Seq: 13, Role: "assistant", Kind: proto.KindText, Text: "cached tail"},
		})
		m.setSessionList([]proto.Session{{SessionID: "s1", Status: "done", State: "idle", Rev: 5}})

		c := &client{out: make(chan []byte, 8), subs: map[[2]string]bool{}, lazy: true}
		h.sendBacklog(context.Background(), c, m, "s1", 10)
		frames := drainMaps(t, c)
		if len(frames) != 1 || frames[0]["type"] != "items" {
			t.Fatalf("expected 1 stale items frame, got %+v", frames)
		}
		if frames[0]["stale"] != true || frames[0]["fallback"] != true || frames[0]["partial"] != true || frames[0]["more_after"] != true {
			t.Fatalf("expected stale+fallback+partial+more_after flags, got %+v", frames[0])
		}
	})

	t.Run("zero_progress_stale_at_end_emits_structured_error_frame", func(t *testing.T) {
		h := &Hub{logger: log.New(io.Discard, "", 0)}
		m := newMachine(h, MachineConfig{ID: "m1", Name: "m1"})
		m.peer = pipedNodePeer(t, func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
			return nil, &rpc.Error{Code: "runtime_away", Message: "node timeout"}
		})
		m.setSessionList([]proto.Session{{SessionID: "s1", Status: "done", State: "idle", Rev: 4}})
		k, oldSess := m.cacheSession("s1")
		h.sessionCache.ApplyPush(k, oldSess, sessioncache.NewSpan("hist-4", intPtr(10), intPtr(13), nil), false, []proto.Item{
			{ID: "i11", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "step a"},
			{ID: "i13", Seq: 13, Role: "assistant", Kind: proto.KindText, Text: "cached tail"},
		})
		m.setSessionList([]proto.Session{{SessionID: "s1", Status: "done", State: "idle", Rev: 5}})
		m.mu.Lock()
		m.lastSeq["s1"] = 20
		m.lastHistory["s1"] = "hist-4"
		m.mu.Unlock()

		c := &client{out: make(chan []byte, 8), subs: map[[2]string]bool{}, lazy: true}
		h.sendBacklog(context.Background(), c, m, "s1", 13)
		frames := drainMaps(t, c)
		if len(frames) != 1 || frames[0]["type"] != "error" {
			t.Fatalf("expected 1 structured error frame, got %+v", frames)
		}
		f := frames[0]
		if f["machine_id"] != "m1" || f["session_id"] != "s1" || f["backlog"] != true || f["incomplete"] != true || f["retryable"] != true {
			t.Fatalf("unexpected error frame flags: %+v", f)
		}
		if f["since_seq"] != float64(13) || f["after_seq"] != float64(13) || f["latest_seq"] != float64(20) {
			t.Fatalf("unexpected error frame cursors: %+v", f)
		}
		if f["history"] != "hist-4" || f["session_status"] != "done" || f["session_state"] != "idle" || f["session_rev"] != float64(5) {
			t.Fatalf("unexpected error frame session metadata: %+v", f)
		}
	})

	t.Run("protocol_refusal_emits_non_retryable_error_without_retries", func(t *testing.T) {
		h := &Hub{logger: log.New(io.Discard, "", 0)}
		var calls atomic.Int32
		m := newMachine(h, MachineConfig{ID: "m1", Name: "m1"})
		m.peer = pipedNodePeer(t, func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
			calls.Add(1)
			return nil, &rpc.Error{Code: "not_found", Message: "session missing"}
		})
		c := &client{out: make(chan []byte, 8), subs: map[[2]string]bool{}}
		h.sendBacklog(context.Background(), c, m, "s1", 10)
		frames := drainMaps(t, c)
		if calls.Load() != 1 {
			t.Fatalf("not_found must not retry, calls = %d", calls.Load())
		}
		if len(frames) != 1 || frames[0]["type"] != "error" || frames[0]["backlog"] != true || frames[0]["incomplete"] != true || frames[0]["retryable"] != false {
			t.Fatalf("unexpected protocol-refusal error frame: %+v", frames)
		}
	})
}

func TestSyncWatchWithRetryLifecycle(t *testing.T) {
	t.Run("recovers_transient_unavailable_failure", func(t *testing.T) {
		n, m := newWatchNode(t)
		n.failWatch = 1
		m.watchRetry.Configure([]time.Duration{time.Millisecond, time.Millisecond}, func(_ context.Context, _ <-chan struct{}, _ time.Duration) error {
			return nil
		})
		m.watcherJoined("s1")
		m.syncWatchWithRetry(context.Background(), "s1")

		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if n.isWatched("s1") {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		if !n.isWatched("s1") {
			t.Fatal("syncWatchWithRetry did not recover after transient watch failure")
		}
		if got := n.count("session.watch"); got != 2 {
			t.Fatalf("session.watch calls = %d, want 2", got)
		}
	})

	t.Run("does_not_retry_protocol_refusals", func(t *testing.T) {
		for _, code := range []string{"not_found", "conversation_deleted", "node_outdated"} {
			t.Run(code, func(t *testing.T) {
				var calls atomic.Int32
				scheduled := make(chan struct{}, 1)
				m := newPipedMachine(t, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
					if method == "session.watch" {
						calls.Add(1)
						return nil, &rpc.Error{Code: code, Message: "refused"}
					}
					return map[string]any{}, nil
				})
				m.hub.logger = log.New(io.Discard, "", 0)
				m.watchRetry.Configure([]time.Duration{0}, func(_ context.Context, _ <-chan struct{}, _ time.Duration) error {
					select {
					case scheduled <- struct{}{}:
					default:
					}
					return nil
				})
				m.watcherJoined("s1")
				m.syncWatchWithRetry(context.Background(), "s1")

				select {
				case <-scheduled:
					t.Fatalf("protocol refusal %q must not schedule WatchRetry", code)
				case <-time.After(50 * time.Millisecond):
				}
				if got := calls.Load(); got != 1 {
					t.Fatalf("calls for %q = %d, want 1", code, got)
				}
			})
		}
	})

	t.Run("cancels_on_watcher_left_offline_and_shutdown", func(t *testing.T) {
		cases := []struct {
			name   string
			cancel func(h *Hub, m *Machine)
		}{
			{"watcher_left", func(_ *Hub, m *Machine) { m.watcherLeft("s1") }},
			{"offline_locked", func(_ *Hub, m *Machine) {
				m.mu.Lock()
				_ = m.offlineLocked("offline")
				m.mu.Unlock()
			}},
			{"connection_ended", func(h *Hub, m *Machine) { h.connectionEnded(m, "offline") }},
			{"hub_stop_websockets", func(h *Hub, _ *Machine) { _ = h.stopWebSockets(context.Background()) }},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				h := &Hub{
					logger:  log.New(io.Discard, "", 0),
					clients: map[*client]struct{}{},
					byID:    map[string]*Machine{},
				}
				var calls atomic.Int32
				m := newMachine(h, MachineConfig{ID: "m1", Name: "m1"})
				// Simulate a managed machine whose peer Done() channel never closes (like busNode).
				m.managed = true
				m.connected = true
				m.owner = "mgr1"
				h.devices.upOpen = map[string]bool{"mgr1": true}
				m.peer = newNeverDoneCaller(func(_ context.Context, method string, _ any, _ any) error {
					if method == "session.watch" {
						calls.Add(1)
						return errors.New("transient bus stall")
					}
					return nil
				})
				h.machines = []*Machine{m}
				h.byID["m1"] = m

				entered := make(chan struct{})
				canceled := make(chan struct{})
				m.watchRetry.Configure([]time.Duration{time.Hour}, func(ctx context.Context, _ <-chan struct{}, _ time.Duration) error {
					close(entered)
					<-ctx.Done()
					close(canceled)
					return ctx.Err()
				})
				m.watcherJoined("s1")
				m.syncWatchWithRetry(context.Background(), "s1")

				select {
				case <-entered:
				case <-time.After(5 * time.Second):
					t.Fatal("retry did not enter wait")
				}
				tc.cancel(h, m)
				select {
				case <-canceled:
				case <-time.After(5 * time.Second):
					t.Fatalf("%s did not cancel WatchRetry", tc.name)
				}
				if got := calls.Load(); got != 1 {
					t.Fatalf("unexpected retry call after %s: calls=%d, want 1", tc.name, got)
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
		gate := make(chan struct{})
		entered := make(chan struct{})
		m.watchRetry.Configure([]time.Duration{time.Millisecond}, func(_ context.Context, _ <-chan struct{}, _ time.Duration) error {
			close(entered)
			<-gate
			return nil
		})
		m.watcherJoined("s1")
		m.syncWatchWithRetry(context.Background(), "s1")
		<-entered

		// Hold s1's watchLock so a callback that wrongly calls syncWatch before checking stopping would block.
		unlock, ok := m.watchLock(context.Background(), "s1")
		if !ok {
			t.Fatal("failed to acquire watchLock")
		}
		defer unlock()
		h.stopping.Store(true)
		close(gate)

		// Verify the slot is released promptly (callback returned without waiting on watchLock).
		reentered := make(chan struct{})
		m.watchRetry.Configure([]time.Duration{0}, func(_ context.Context, _ <-chan struct{}, _ time.Duration) error { return nil })
		deadline := time.Now().Add(5 * time.Second)
		scheduled := false
		for time.Now().Before(deadline) {
			if m.watchRetry.Schedule(context.Background(), "s1", nil, func(_ context.Context) bool {
				close(reentered)
				return true
			}) {
				scheduled = true
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		if !scheduled {
			t.Fatal("callback blocked on watchLock instead of exiting early when stopping")
		}
		<-reentered
		if got := calls.Load(); got != 1 {
			t.Fatalf("stopping callback must not invoke session.watch again, calls=%d", got)
		}
	})
}

func TestManagedNodeReconnectRecoversUnknownWatches(t *testing.T) {
	h := newTestHub(t)
	owner := h.devicesOwner()
	gen := int64(1)
	h.devices.conns = map[string]int64{owner: gen}
	h.devices.upOpen = map[string]bool{owner: true}
	h.devices.fresh = map[string]bool{owner: false}

	var mu sync.Mutex
	watched := map[string]int{}
	recovered := make(chan string, 4)

	m := newMachine(h, MachineConfig{ID: "m1", Name: "Node One", Kind: "link"})
	m.managed = true
	m.owner = owner
	m.connected = false
	m.peer = newNeverDoneCaller(func(_ context.Context, method string, params any, _ any) error {
		if method == "session.watch" {
			pm, _ := params.(map[string]any)
			sid, _ := pm["session_id"].(string)
			mu.Lock()
			watched[sid]++
			mu.Unlock()
			recovered <- sid
		}
		return nil
	})
	m.watchers["s-unknown"] = 1
	m.nodeWatch = map[string]nodeWatchState{
		"s-unknown":   nodeWatchUnknown,
		"s-ok":        nodeWatching,
		"s-unwatched": nodeWatchUnknown,
	}
	m.watchers["s-ok"] = 1
	h.machines = []*Machine{m}
	h.byID["m1"] = m

	h.applyDeviceStatesFrom(owner, gen, devicewire.States{
		Machines: []devicewire.State{{
			Machine:     proto.Machine{ID: "m1", Name: "Node One", Kind: "link", Online: true},
			Connected:   true,
			ConnectedAt: time.Now().UTC(),
		}},
	})

	select {
	case sid := <-recovered:
		if sid != "s-unknown" {
			t.Fatalf("recovered unexpected session %q, want s-unknown", sid)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("managed node reconnect did not recover unknown watch")
	}

	// Give any unintended extra calls a brief window to surface, then assert only s-unknown was watched.
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if watched["s-unknown"] != 1 || watched["s-ok"] != 0 || watched["s-unwatched"] != 0 {
		t.Fatalf("unexpected watch calls on reconnect: %+v", watched)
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

func (n *neverDoneCaller) Done() <-chan struct{} { return n.done }

func (n *neverDoneCaller) Close(error) {}
