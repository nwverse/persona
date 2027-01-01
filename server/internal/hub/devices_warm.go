package hub

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/hub/machinecards/registry"
	"github.com/nwverse/persona/server/internal/hub/sessioncache"
	"github.com/nwverse/persona/server/internal/proto"
)

// warmLocked: shown as before a restart — the hub's, the manager not back yet, or the manager's (State.WarmUntil),
// its node not back yet; m.mu is held.
func (m *Machine) warmLocked(now time.Time) bool { return !m.online && now.Before(m.warmUntil) }

func (m *Machine) endWarmLocked() { m.warmUntil = time.Time{} }

func (h *Hub) WarmSpaces() *sessioncache.SpaceBook { return &h.reported.places }
func (h *Hub) WarmMachineView(m *Machine, savedAt time.Time) registry.WarmMachineView {
	m.mu.Lock()
	defer m.mu.Unlock()
	v := registry.WarmMachineView{ID: m.cfg.ID, Managed: m.managed && !m.derived}
	if !v.Managed {
		return v
	}
	shown := m.online || m.warmLocked(savedAt)
	if m.snap != nil && m.snap.Engine != "" {
		v.Engine = m.snap.Engine
	} else {
		v.Engine = m.engine
	}
	if m.snap != nil && m.snap.EngineHosts != nil {
		v.EngineHosts = &proto.EngineChoice{Hosts: m.snap.EngineHosts, Default: m.snap.EngineDefault}
	} else if m.engineHosts != nil {
		v.EngineHosts = m.engineHosts
	}
	if shown {
		v.Shown = true
		v.Row = registry.WarmMachine{Info: m.info, Sessions: slices.Clone(m.sessions), Archived: slices.Clone(m.archived), ArchivedBy: m.archivedBy}
		if !m.online {
			v.Row.Until = m.warmUntil
		}
	}
	return v
}

func (h *Hub) EndWarmMachine(m *Machine) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.managed && !m.warmUntil.IsZero() && m.snap == nil {
		m.endWarmLocked()
		m.markUnknownLocked()
		return true
	}
	return false
}
