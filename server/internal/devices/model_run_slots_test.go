package devices

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A machine runs two model.run calls at once until the user says otherwise (#52264). The choice is per machine, within
// its range, kept in the hub's settings table and told to the node at once, with the directories it would forget.
func TestModelRunSlots(t *testing.T) {
	h := newTestDevices(t)
	m, seen := herdrMac(t, h, "mac", false)
	other, _ := herdrMac(t, h, "box", false)
	mux := h.Handler(http.NotFoundHandler())
	const route = "/api/v1/machines/mac/model-run-slots"

	if code, out := call(t, mux, "GET", route, ""); code != 200 || out["slots"] != float64(proto.DefaultModelRunSlots) {
		t.Fatalf("default: %d %v", code, out)
	}
	for _, bad := range []string{`{}`, `{"slots": 0}`, `{"slots": 17}`, `{"slots": 2.5}`, `{"slots": "8"}`} {
		if code, _ := call(t, mux, "PUT", route, bad); code != 400 {
			t.Errorf("%s: %d", bad, code)
		}
	}
	for _, slots := range []string{"16", "1"} {
		if code, _ := call(t, mux, "PUT", route, `{"slots": `+slots+`}`); code != 200 {
			t.Errorf("%s: %d", slots, code)
		}
	}
	if code, out := call(t, mux, "PUT", route, `{"slots": 8}`); code != 200 || out["slots"] != float64(8) {
		t.Fatalf("set: %d %v", code, out)
	}
	eventually(t, 2*time.Second, "the node being told, with its claude_dirs", func() bool {
		calls := seen()
		last := calls[len(calls)-1]
		_, dirs := last["claude_dirs"]
		return last["method"] == "node.configure" && last["model_run_slots"] == float64(8) && dirs
	})
	if code, out := call(t, mux, "GET", route, ""); code != 200 || out["slots"] != float64(8) {
		t.Fatalf("read back: %d %v", code, out)
	}
	if slots, err := other.modelRunSlots(t.Context()); err != nil || slots != proto.DefaultModelRunSlots {
		t.Fatalf("per machine: the other one is on %d, %v, want the default", slots, err)
	}
	if err := h.opts.Store.PutSetting(t.Context(), modelRunSlotsKey("mac"), 99); err != nil {
		t.Fatal(err)
	}
	update, err := m.modelRunSlotsUpdate(t.Context())
	if code, out := call(t, mux, "GET", route, ""); err != nil || *update.Slots != proto.MaxModelRunSlots || code != 200 || out["slots"] != float64(*update.Slots) {
		t.Fatalf("99 kept by another version: %d %v, the node is told %d, %v", code, out, *update.Slots, err)
	}
}

// Connecting tells the node how many model.run calls it runs at once, each time with a higher seq than the last, also
// when the machine was made again for a changed entry.
func TestConfigureNodeSaysModelRunSlots(t *testing.T) {
	_, _, m, _ := dirsHub(t)
	f := connectDirsNode(t, m)
	ctx, peer := context.Background(), m.peer
	m.configureNode(ctx, peer, nil, true)
	m = newMachine(m.d, m.cfg)
	if err := m.d.opts.Store.PutSetting(ctx, modelRunSlotsKey(m.cfg.ID), 8); err != nil {
		t.Fatal(err)
	}
	m.configureNode(ctx, peer, nil, true)
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, want := range []map[string]string{{"model_run_slots": "2", "model_run_slots_seq": "1"}, {"model_run_slots": "8", "model_run_slots_seq": "2"}} {
		for field, value := range want {
			if got := string(f.configure[i][field]); got != value {
				t.Errorf("node.configure %d: %s is %q, want %s", i, field, got, value)
			}
		}
	}
}

// stallingStore holds the first call of op on a machine's slots, once it is done, until resume closes.
type stallingStore struct {
	dirsStore
	op              string
	stalled, resume chan struct{}
	once            atomic.Bool
}

func (s *stallingStore) stall(op, key string) {
	if op == s.op && key == modelRunSlotsKey("m1") && s.once.CompareAndSwap(false, true) {
		close(s.stalled)
		<-s.resume
	}
}

func (s *stallingStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	defer s.stall("read", key)
	return s.dirsStore.Setting(ctx, key, out)
}

func (s *stallingStore) PutSetting(ctx context.Context, key string, v any) error {
	defer s.stall("write", key)
	return s.dirsStore.PutSetting(ctx, key, v)
}

// Of two changes at once, or of a handoff and a change, the node ends on the number that is kept, wherever the first is
// held up: after its write, or after reading the number it will send.
func TestModelRunSlotsEndOnTheOneKept(t *testing.T) {
	change := func(ctx context.Context, m *Machine) error { return m.setModelRunSlots(ctx, 8) }
	handoff := func(ctx context.Context, m *Machine) error { return m.configureNode(ctx, m.peer, nil, true) }
	for _, tc := range []struct {
		name, op string
		first    func(context.Context, *Machine) error
	}{
		{"a change held up after its write", "write", change},
		{"a change held up after its read", "read", change},
		{"a handoff held up after its read", "read", handoff},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, st, m, _ := dirsHub(t)
			store := &stallingStore{dirsStore: dirsStore{st}, op: tc.op, stalled: make(chan struct{}), resume: make(chan struct{})}
			d.opts.Store = store
			f := connectDirsNode(t, m)
			first := make(chan error, 1)
			go func() { first <- tc.first(t.Context(), m) }()
			<-store.stalled
			if err := m.setModelRunSlots(t.Context(), 4); err != nil {
				t.Fatal(err)
			}
			close(store.resume)
			if err := <-first; err != nil {
				t.Fatal(err)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			var node slotsNode
			for _, c := range f.configure {
				raw, _ := json.Marshal(c)
				if err := node.configure(raw); err != nil {
					t.Fatal(err)
				}
			}
			if kept, err := m.modelRunSlots(t.Context()); err != nil || kept != 4 || node.now() != 4 {
				t.Fatalf("kept %d, %v, the node ended on %d; want 4 for both", kept, err, node.now())
			}
		})
	}
}

// A change the node did not take is made again until it does, for the connection may go on: when the node announced a
// restart and took it back late, when it refused the call for a restart that did not come, and when the number could not
// be read.
func TestModelRunSlotsAreToldOnceTheyCanBe(t *testing.T) {
	for name, hold := range map[string]func(*Machine, *residentNode) (release func()){
		"calls suspended": func(m *Machine, _ *residentNode) func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			m.reloadUntil = time.Now().Add(m.reconnectGrace)
			m.peer.SuspendCalls()
			return m.peer.ResumeCalls
		},
		"call refused": func(m *Machine, n *residentNode) func() {
			m.mu.Lock()
			m.updateHandoff = true // else m.call itself makes the call again, for a while
			m.mu.Unlock()
			n.mu.Lock()
			defer n.mu.Unlock()
			take := n.configure
			n.configure = func(json.RawMessage) error {
				return &rpc.Error{Code: nodeproto.CodeRestarting, Message: nodeproto.CodeRestarting}
			}
			return func() { n.mu.Lock(); n.configure = take; n.mu.Unlock() }
		},
		"number not read": func(m *Machine, _ *residentNode) func() {
			store := m.d.opts.Store.(*memStore)
			fail := func(err error) { store.mu.Lock(); store.fail = err; store.mu.Unlock() }
			fail(errors.New("no database"))
			return func() { fail(nil) }
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m, n, _ := resumingMachine(t)
				synctest.Wait() // "connected" comes before the first node.configure, which would tell the node its own number
				var node slotsNode
				n.mu.Lock()
				n.configure = node.configure
				n.mu.Unlock()
				if err := m.d.opts.Store.PutSetting(t.Context(), modelRunSlotsKey(m.cfg.ID), 4); err != nil {
					t.Fatal(err)
				}
				release := hold(m, n)
				go m.tellModelRunSlots(t.Context())
				time.Sleep(30 * time.Second) // sleep-ok: virtual time
				if got := node.now(); got != 0 {
					t.Fatalf("told %d already", got)
				}
				release()
				time.Sleep(30 * time.Second) // sleep-ok: virtual time
				if got := node.now(); got != 4 {
					t.Fatalf("the node is on %d, want 4", got)
				}
			})
		})
	}
}
