package devices

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// slotsNode is the part of one connection's node that takes the slots of its node.configure calls, as
// modelpool.RunSlots.Configure does. It is slow with those that say 8, so a later call passes them.
type slotsNode struct {
	slow        time.Duration
	mu          sync.Mutex
	slots, seen int64
}

func (n *slotsNode) configure(params json.RawMessage) error {
	var u struct {
		Slots *int64 `json:"model_run_slots"`
		Seq   int64  `json:"model_run_slots_seq"`
	}
	if err := json.Unmarshal(params, &u); err != nil || u.Slots == nil {
		return err
	}
	if *u.Slots == 8 {
		time.Sleep(n.slow) // sleep-ok: the tests run in synctest bubbles
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if u.Seq == 0 || u.Seq >= n.seen {
		n.slots, n.seen = *u.Slots, max(n.seen, u.Seq)
	}
	return nil
}

func (n *slotsNode) now() int64 {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.slots
}

// A change the node is late with does not undo the one made after it, which the node always gets: on a slow node, and
// on a link that goes silent and is resumed, whenever the second change falls. Nobody waits longer than ten seconds.
func TestALateModelRunSlotsChangeDoesNotUndoTheNext(t *testing.T) {
	for _, tc := range []struct {
		name               string
		slow, second, down time.Duration // the node with the first change; from it to the second; the link's silence
	}{
		{"slow node", 25 * time.Second, 10 * time.Second, 0},
		{"both before the loss is noticed, 20 s", time.Second, 10 * time.Second, 20 * time.Second},
		{"both before the loss is noticed, 28 s", time.Second, 10 * time.Second, 28 * time.Second},
		{"both before the loss is noticed, 32 s", time.Second, 10 * time.Second, 32 * time.Second},
		{"both before the loss is noticed, 40 s", time.Second, 10 * time.Second, 40 * time.Second},
		{"the second while the link is down, 25 s", time.Second, 20 * time.Second, 25 * time.Second},
		{"the second while the link is down, 40 s", time.Second, 20 * time.Second, 40 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m, n, logs := resumingMachine(t)
				synctest.Wait() // "connected" comes before the first node.configure, which would wait for configureMu and stop the virtual clock
				node := &slotsNode{slow: tc.slow}
				n.mu.Lock()
				n.configure = node.configure
				n.mu.Unlock()
				start := time.Now()
				if tc.down > 0 {
					n.mu.Lock()
					n.downUntil = start.Add(tc.down)
					n.mu.Unlock()
					n.die()
				}
				if err := m.setModelRunSlots(t.Context(), 8); err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Until(start.Add(tc.second))) // sleep-ok: virtual time
				again := time.Now()
				ctx, leave := context.WithTimeout(t.Context(), time.Second) // who asked does not wait for the node
				defer leave()
				if err := m.setModelRunSlots(ctx, 4); err != nil {
					t.Fatal(err)
				}
				if first, second := again.Sub(start), time.Since(again); first > tc.second || second > 10*time.Second {
					t.Errorf("the changes took %s and %s", first, second)
				}
				time.Sleep(time.Minute) // sleep-ok: virtual time
				if got := node.now(); got != 4 {
					t.Errorf("the node ended on %d, want 4", got)
				}
				if transports, fresh := n.counts(); fresh != 1 || (transports == 2) != (tc.down > 0) {
					t.Errorf("%d transports, %d connections from the start: %q", transports, fresh, logs.since(0))
				}
			})
		})
	}
}
