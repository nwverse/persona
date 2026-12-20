package hub

import (
	"context"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// The filtered conversation list is a display projection. Pin the complete
// machine roster and its current connections independently of that list.
type switchTarget struct {
	machine    *Machine
	peer       nodeCaller
	connected  time.Time
	uid, owner string
}

func switchSource(m *Machine) (switchTarget, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.peer == nil || !reflect.TypeOf(m.peer).Comparable() || !m.online || !m.listedOnce || m.info.MachineUID == "" || time.Now().Before(m.warmUntil) ||
		slices.ContainsFunc(m.sessions, proto.BlocksPlannedSwitch) {
		return switchTarget{}, false
	}
	select {
	case <-m.peer.Done():
		return switchTarget{}, false
	default:
	}
	return switchTarget{machine: m, peer: m.peer, connected: m.connectedAt, uid: m.info.MachineUID, owner: m.owner}, true
}

// Check all nodes in parallel within one deadline, below Edge's idleCheckWait.
// No admission is paused until the whole roster returns fresh native proof.
// Old nodes, disconnected managers and partial replies cannot authorize a switch.
func (h *Hub) verifyIdleRelease() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	return h.verifyIdleRoster(ctx)
}

func (h *Hub) verifyIdleRoster(ctx context.Context) bool {
	machines := h.machinesNow()
	if len(machines) == 0 {
		return false
	}
	targets := make([]switchTarget, len(machines))
	seen := map[string]bool{}
	for i, m := range machines {
		t, ok := switchSource(m)
		if !ok || seen[t.uid] {
			return false
		}
		seen[t.uid] = true
		targets[i] = t
	}
	proofs := make([]string, len(targets))
	for _, seal := range []bool{false, true} {
		if ctx.Err() != nil {
			return false
		}
		var wg sync.WaitGroup
		ok := make([]bool, len(targets))
		for i, t := range targets {
			wg.Go(func() {
				var response struct {
					Proof string `json:"proof"`
					Held  bool   `json:"held"`
				}
				params := map[string]string{"machine_uid": t.uid}
				if seal {
					params["confirm"] = proofs[i]
				}
				if t.machine.call(ctx, nodeproto.MethodUpdateCheckIdle, params, &response) != nil {
					return
				}
				if seal {
					ok[i] = response.Held
					return
				}
				proofs[i] = response.Proof
				ok[i] = response.Proof != ""
			})
		}
		wg.Wait()
		if ctx.Err() != nil || slices.Contains(ok, false) || !slices.Equal(machines, h.machinesNow()) || len(h.updateBusy()) != 0 {
			return false
		}
		for _, t := range targets {
			current, valid := switchSource(t.machine)
			if !valid || t != current {
				return false
			}
		}
	}
	return ctx.Err() == nil
}
