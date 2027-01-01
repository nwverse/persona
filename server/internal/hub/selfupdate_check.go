package hub

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/hub/updateprogram"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/updatelayers"
)

func upgradeRequestedBy(ctx context.Context) updateprogram.Requester {
	c := requestClientOf(ctx)
	return updateprogram.UpgradeRequester(principalOf(ctx).ID, updateprogram.RequestClient{
		Platform: c.Platform, Channel: c.Channel, Version: c.Version, Build: c.Build,
		ClientProtocol: c.ClientProtocol, MinHubProtocol: c.MinHubProtocol,
	})
}

// Snapshot implements updateprogram.ClientInventory.
func (h *Hub) Snapshot(ctx context.Context, now time.Time) (map[string]assistantwire.ClientApp, bool) {
	return h.clientAppSnapshot(ctx, now)
}

// DeviceNames implements updateprogram.ClientInventory.
func (h *Hub) DeviceNames(ctx context.Context, now time.Time) (map[string]string, error) {
	return updateprogram.UpgradeDeviceNames(ctx, h.store, now)
}

// IsRevoked implements updateprogram.ClientInventory.
func (h *Hub) IsRevoked(id string) bool { return h.devtok.devices.Revoked(id) }

// LiveClients implements updateprogram.ClientInventory. h.mu → c.mu is the established client lock order: take the
// client pointers and each metadata snapshot while h.mu is held, in that order.
func (h *Hub) LiveClients() []updateprogram.LiveClient {
	h.mu.Lock()
	out := make([]updateprogram.LiveClient, 0, len(h.clients))
	for c := range h.clients {
		if c.role == roleFull || c.role == roleAnswer {
			c.mu.Lock()
			meta := c.meta
			c.mu.Unlock()
			app, _ := clientAppOf(meta) // empty without a usable version; the client is judged all the same
			out = append(out, updateprogram.ProjectLiveClient(c.device, c.role, app, meta.Platform, meta.Channel,
				meta.ClientProtocol, meta.MinHubProtocol))
		}
	}
	h.mu.Unlock()
	return out
}

// layerInputs gathers what the status layers merge: the online managers' switch objects and the computers' deploy
// states. It takes the roster's and machine list's own locks, so no update lock may be held when it is called. The
// pure construction belongs to updateprogram.
func (h *Hub) layerInputs() ([]updatelayers.ManagerInput, []updatelayers.NodeInput) {
	var managers []updateprogram.LayerManager
	for _, p := range h.busRoster() {
		if p.Role != bus.RoleManager {
			continue
		}
		managers = append(managers, updateprogram.LayerManager{ID: p.ID, Name: p.Name, Switch: p.Switch})
	}
	var nodes []updateprogram.LayerNode
	for _, m := range h.reg().MachineList() {
		nodes = append(nodes, updateprogram.LayerNode{ID: m.ID, Name: m.Name, DeployPhase: m.DeployPhase, LegacyRunners: m.LegacyRunners})
	}
	return updateprogram.LayerInputs(managers, nodes)
}

// busyFleet snapshots the machine facts and authoritative pending cards the update projection reads. Each machine
// lock is released before the next machine is read; no node RPC happens here.
func (h *Hub) busyFleet() updateprogram.BusyFleet {
	pendingCards, _ := h.reported.cards.Snapshot()
	f := updateprogram.BusyFleet{Cards: pendingCards, Lang: h.userLang()}
	for _, m := range h.reg().MachinesNow() {
		f.Machines = append(f.Machines, h.activity(m))
	}
	return f
}

// activity assembles one machine's restart-relevant facts. It is the single
// mapping from machine state to MachineActivity; callers that already hold
// m.mu use activityLocked with the session lists they read under that lock.
func (h *Hub) activity(m *Machine) updateprogram.MachineActivity {
	deploying := m.snapshot().Deploying
	list, archived := m.keptWhole()
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.activityLocked(deploying, list, archived)
}

func (m *Machine) activityLocked(deploying bool, list, archived []proto.Session) updateprogram.MachineActivity {
	localSlot := false
	if m.hub != nil {
		localSlot = m.hub.slot != nil
	}
	return updateprogram.MachineActivity{ID: m.cfg.ID, Name: m.name(), Info: m.info, Local: m.cfg.Kind == "local",
		LocalSlot: localSlot, Deploying: deploying,
		Offline: !m.online && !m.warmLocked(time.Now()), Sessions: list, Archived: archived}
}

func (m *Machine) activity() updateprogram.MachineActivity {
	deploying := m.snapshot().Deploying
	list, archived := m.keptWhole()
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.activityLocked(deploying, list, archived)
}

func (h *Hub) updateBusy() []busyItem { return updateprogram.ActivityBusy(h.busyFleet()) }

// idleRefusalBusy adapts the refusing machine's sessions to the pure refusal projection in updateprogram.
func (h *Hub) idleRefusalBusy(err error, shown []busyItem) []busyItem {
	device, reason, ok := updateprogram.IdleRefusalParts(err)
	if !ok {
		return nil
	}
	lang := h.userLang()
	name := device
	var sessions []busyItem
	if m := h.reg().MachineByID(device); m != nil {
		pendingCards, _ := h.reported.cards.Snapshot()
		cards := updateprogram.UnwaitedCards(pendingCards)
		m.mu.Lock()
		name = m.name()
		if reason == "session_busy_or_unknown" {
			sessions = updateprogram.ActivitySwitchBlockers(device, name, m.sessions, cards, lang)
		}
		m.mu.Unlock()
	}
	return updateprogram.ActivityRefusalBusy(err, shown, name, sessions, lang)
}

// verifyIdleOf runs the ordinary update switch check with its shared deadline.
func (h *Hub) verifyIdleOf(reserve bool, until time.Time, asked func(owner string) bool) error {
	return updateprogram.VerifyIdleOf(until, h.idleFleet(true), asked, reserve)
}

// idleFleet supplies the Hub's roster and connection facts to updateprogram's idle checker. hubSwitch marks the
// ordinary update switch, whose resident nodes survive the Hub restart; the front-process refresh builds a filtered
// fleet with hubSwitch=false. Source is called under m.mu and only constructs an IdleSource; the checker performs
// every RPC after releasing that lock.
func (h *Hub) idleFleet(hubSwitch bool) updateprogram.IdleFleet[*Machine] {
	return updateprogram.IdleFleet[*Machine]{
		Machines:     h.reg().MachinesNow,
		MissingEntry: h.reg().MissingEntry,
		DevicesOwner: h.devicesOwner,
		DevicesUp:    h.devicesUp,
		Owner:        func(m *Machine) string { return m.ownerOrCarrier() },
		Source: func(m *Machine) updateprogram.IdleSource {
			pendingCards, _ := h.reported.cards.Snapshot()
			cards := updateprogram.UnwaitedCards(pendingCards)
			m.mu.Lock()
			defer m.mu.Unlock()
			owner := m.owner
			if owner == "" {
				owner = h.devicesOwner() // ownerOrCarrier's body; m.mu is already held here
			}
			activity := m.activityLocked(false, m.sessions, nil)
			return updateprogram.NewIdleSource(m.peer, m.connectedAt, owner, activity, cards,
				m.online, m.listedOnce && !time.Now().Before(m.warmUntil), hubSwitch)
		},
		Activity: h.activity, Fleet: h.busyFleet,
		BuiltinUp: func() bool { return !h.cfg.Assistant.StartsBuiltin() || h.devicesUpFor(busAssistant) },
	}
}
