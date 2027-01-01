package hub

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/hub/machinecards/registry"
)

func (h *Hub) EntryStore() registry.SettingsStore {
	s, _ := h.store.(registry.SettingsStore)
	return s
}

func (h *Hub) RosterHas(ctx context.Context, id string) (bool, bool) { return h.rosterHas(ctx, id) }
func (h *Hub) HasManagerStore() bool                                 { return h.managerStore() != nil }
func (h *Hub) EntryWritePermit(ctx context.Context, deferred func()) (func(), bool) {
	if quiesceHeld(ctx) {
		return func() {}, true
	}
	if !h.quiesce.beginOrDefer(deferred) {
		return func() {}, false
	}
	return h.quiesce.end, true
}

func (h *Hub) GoEntrySave(fn func()) {
	h.nodeWorkers.Add(1)
	go func() { defer h.nodeWorkers.Done(); fn() }()
}

func (h *Hub) MachineSeen(m *Machine, now time.Time) (id, owner string, at time.Time, ok bool) {
	owner = m.ownerOrCarrier()
	m.mu.Lock()
	defer m.mu.Unlock()
	at = m.lastSeen
	if m.connected {
		at = now
	}
	if m.managed && !m.derived && !at.IsZero() {
		return m.cfg.ID, owner, at, true
	}
	return "", "", time.Time{}, false
}
