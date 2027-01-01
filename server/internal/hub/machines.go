package hub

import (
	"net/http"
	"slices"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/federation"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/hub/machinecards/registry"
	"github.com/nwverse/persona/server/internal/proto"
)

// The machines the apps see, as the manager that carries them reported (devices_reports.go): in its order, with the
// hub.json entries whose computer another entry has (absorbed) still reaching it.

const viaHub = "hub" // a path through a member hub

// pathInfo is a path as the admin page and the machine list show it (plan 5 "paths").
type pathInfo = devicewire.PathInfo

// machineIDs are the ids localMachine knows: the machines now, and the hub.json entries another one absorbed (the
// same computer: their id still reaches it), e.g. for the assistant, whose saved machine may be such an id. Not a
// computer waiting to be confirmed (machine_trust.go): the assistant runs on none of those.
func (h *Hub) machineIDs() []string {
	out := []string{}
	for _, m := range h.reg().MachinesNow() {
		if !h.machineUntrusted(m.cfg.ID) && !h.isRevokedID(m.cfg.ID) {
			out = append(out, m.cfg.ID)
		}
	}
	absorbed := make([]string, 0)
	for from := range h.reg().AbsorbedSnapshot() {
		if !slices.Contains(out, from) {
			absorbed = append(absorbed, from)
		}
	}
	absorbed = slices.DeleteFunc(absorbed, func(from string) bool { return h.machineUntrusted(from) || h.isRevokedID(from) })
	slices.Sort(absorbed) // the same order every time: the hello is compared with the last one
	return append(out, absorbed...)
}

// fleetRegroup: the mesh changed (the members' computers, who is the center); the manager regroups the machines.
func (h *Hub) fleetRegroup() { h.devicesConfigChanged() }

// pathInfos is a machine's paths for the admin page, as the manager reported them.
func (h *Hub) pathInfos(m *Machine) []pathInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.paths)
}

// recordEntries are this hub's hub.json computers as its mesh record lists them: how each one's manager says it
// reaches it now (another manager's report of it counts for nothing).
func (h *Hub) recordEntries() []federation.RecMachine {
	reach := h.reg().ReachSnapshot()
	var out []federation.RecMachine
	for _, mc := range h.knownEntries() {
		e := reach[h.reg().EntryOwner(mc.ID)][mc.ID]
		out = append(out, federation.RecMachine{ID: mc.ID, Cfg: registry.ForMesh(mc), Kind: kindOf(mc), Avail: e.Avail, RTTMS: e.RTTMS})
	}
	return out
}

// machineRoutes lists the machines the request may see; registration, the extension-token
// filter and the typed response live in hub/httpauth behind MachineOpsDeps.
func (h *Hub) machineRoutes(api *http.ServeMux) {
	httpauth.RegisterMachineListRoute(api, h.machineOpsDeps())
}

// assistantMachineForSession finds the machine whose listed session is an Assistant conversation. The manager's
// snapshot owns the durable conversation; this only locates the node that can provide a live projection.
func (h *Hub) assistantMachineForSession(sid string) (*Machine, bool) {
	for _, m := range h.reg().MachinesNow() {
		if row, ok := m.session(sid); ok && m.isAssistant(row) {
			return m, true
		}
	}
	return nil, false
}

// Compile-time checks for every runtime port Hub supplies to the registry.
// A missing adapter method fails the build instead of a later type assertion.
var (
	_ registry.Host[*Machine, *busConn]   = (*Hub)(nil)
	_ registry.MoveHost[*Machine]         = (*Hub)(nil)
	_ registry.KeptHost[*Machine]         = (*Hub)(nil)
	_ registry.RemovalHost[*Machine]      = (*Hub)(nil)
	_ registry.ReportHost[*Machine]       = (*Hub)(nil)
	_ registry.GoneHost[*Machine]         = (*Hub)(nil)
	_ registry.ConnectionHost[*busConn]   = (*Hub)(nil)
	_ registry.LiveHost                   = (*Hub)(nil)
	_ registry.KeptRecoveryHost[*Machine] = (*Hub)(nil)
	_ registry.WarmHost[*Machine]         = (*Hub)(nil)
	_ registry.EntryHost[*Machine]        = (*Hub)(nil)
	_ registry.BroadcastHost              = (*Hub)(nil)
	_ registry.ConfigHost                 = (*Hub)(nil)
)

func (h *Hub) reg() *registry.Service[*Machine, *busConn] {
	h.registryOnce.Do(func() {
		h.machineRegistry = registry.New[*Machine, *busConn](h)
	})
	return h.machineRegistry
}

func (h *Hub) CarrierManager() string { return h.devicesOwner() }

func (h *Hub) InitialEntries() []MachineConfig {
	if h.cfg == nil {
		return nil
	}
	return h.cfg.Machines
}

func (h *Hub) ConnectionManager(c *busConn) string { return c.managerID() }

func (h *Hub) ConversationMachine(sid string) string {
	id, _ := h.conversation(sid)
	return id
}

func (h *Hub) MachinesWithSession(sid string) []*Machine {
	var out []*Machine
	for _, m := range h.reg().MachinesNow() {
		if _, ok := m.session(sid); ok {
			out = append(out, m)
		}
	}
	return out
}

func (h *Hub) MachineID(m *Machine) string { return m.cfg.ID }

func (h *Hub) HubIdentity() (string, string)                  { return h.hubID(), h.hubName() }
func (h *Hub) MachineLeaving(id string) bool                  { return h.machineLeaving(id) }
func (h *Hub) MachineSnapshot(m *Machine) proto.Machine       { return m.snapshot() }
func (h *Hub) MachineKind(m *Machine) string                  { return m.kind() }
func (h *Hub) MachineOwnerOrCarrier(m *Machine) string        { return m.ownerOrCarrier() }
func (h *Hub) WithMachineTrust(s *proto.Machine, kind string) { h.withTrust(s, kind) }

func (h *Hub) BroadcastMachines()              { h.broadcastMachines() }
func (h *Hub) SessionsChanged(m *Machine)      { h.sessionsChanged(m) }
func (h *Hub) Logf(format string, args ...any) { h.logf(format, args...) }

func (h *Hub) BroadcastMachinesEvent(event any) { h.broadcast(event) }

func (h *Hub) SetLeaving(id string, leaving bool) { h.setLeaving(id, leaving) }
func (h *Hub) DevicesConfigChanged()              { h.devicesConfigChanged() }
func (h *Hub) FleetClientsRefresh()               { h.fleetClientsRefresh() }
func (h *Hub) MeshTouch()                         { h.peerComponent().MeshTouch() }
