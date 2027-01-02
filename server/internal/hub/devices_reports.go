package hub

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/machinecards/assignment"
	"github.com/nwverse/persona/server/internal/hub/machinecards/registry"
	"github.com/nwverse/persona/server/internal/hub/sessioncache"
	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/streams"
)

// ---- what the manager reports ----

// startDevices makes the machines of hub.json before the managers report them: shown as before a restart while they
// come back (what the last hub process saw them report, saveDevicesWarm), offline otherwise, as their manager last
// reported them (machine_entries.go); a call waits for its manager meanwhile (waitDevicesFor).
func (h *Hub) startDevices(ctx context.Context) {
	h.reg().ReplaceConfigEntries(h.cfg.Machines, true)
	if err := h.reg().LoadOwners(ctx, h); err != nil {
		h.logf("devices: ownership unavailable; dedicated local machines stay unassigned: %v", err)
	}
	_ = h.reg().LoadKept(ctx, h)        // and the machines their managers keep out of hub.json (machines_kept.go)
	_ = h.reg().LoadMachineEntries(ctx) // what each manager last reported of them (machine_entries.go)
	saved := registry.WarmState{Spaces: &h.reported.places}
	if h.store != nil {
		ok, err := h.store.TakeSetting(ctx, registry.DevicesWarmKey, &saved)
		for id, w := range saved.Machines { // what an older hub's record says of the workspaces' names, however old
			h.reported.places.Take(id, w.Sessions, saved.SavedAt)
		}
		if err != nil || !ok || time.Since(saved.SavedAt) > registry.DevicesWarmStale {
			saved.Machines = nil
		}
	}
	until := time.Now().Add(registry.DevicesWarmGrace)
	n := 0
	known := h.knownEntries()
	for _, mc := range known {
		if h.reg().HasMachine(mc.ID) {
			continue
		}
		m := h.newManagedMachine(mc)
		m.engine = saved.Engines[mc.ID]
		if c, ok := saved.EngineHosts[mc.ID]; ok {
			m.engineHosts = &c
		}
		if w, ok := saved.Machines[mc.ID]; ok && (w.Until.IsZero() || w.Until.After(time.Now())) {
			m.info, m.sessions, m.listedOnce, m.warmUntil = w.Info, w.Sessions, true, until
			if len(w.Archived) > 0 {
				m.archived, m.archivedAt, m.archivedBy = w.Archived, sessioncache.ArchivedIndex(w.Archived), w.ArchivedBy
			}
			if !w.Until.IsZero() && w.Until.Before(until) {
				m.warmUntil = w.Until
			}
			m.indexWarmUntil = m.warmUntil
			n++
		}
		h.reg().AddInitialMachine(mc.ID, m)
	}
	h.reg().SetWarmUntil(until)
	h.reg().SetFleetReady(true)
	if n > 0 {
		h.logf("warm start: %d machines shown as before while the manager reconnects them", n)
	}
	time.AfterFunc(registry.DevicesWarmGrace, h.reg().DevicesWarmEnded)
}

// newManagedMachine is a machine the hub lists while its manager has not reported it yet, with what that manager last
// reported of it.
func (h *Hub) newManagedMachine(mc MachineConfig) *Machine {
	m := newMachine(h, mc)
	m.managed, m.peer = true, &busNode{h: h, id: mc.ID, done: make(chan struct{})}
	m.owner = h.reg().EntryOwner(mc.ID)
	if e, ok := h.reg().ReportedEntryOf(m.owner, mc.ID); ok {
		m.info, m.lastSeen = e.Info, e.LastSeen
	}
	return m
}

// retryMachineAssignments reads what startDevices could not. The move locks make a recovered read and its handover one
// move against the managers' moves and removals. False leaves the trust loop retrying at trustRetryEvery.
func (h *Hub) retryMachineAssignments(ctx context.Context) bool {
	ownersRead, keptRead := h.reg().RetryAssignments(ctx)
	return ownersRead && keptRead
}

// markUnknownLocked shows m's sessions that are not offline as unknown, its archived rows told apart (archived) as
// well, as when they were in its list, in copies: the kept lists are never changed in place (Machine.sessions). m.mu
// is held.
func (m *Machine) markUnknownLocked() {
	m.sessions = markedUnknown(m.sessions)
	if len(m.archived) > 0 {
		m.archived = markedUnknown(m.archived) // the same rows in the same order: archivedAt still holds
	}
}

// markedUnknown is a copy of list with the sessions that are not offline shown as unknown.
func markedUnknown(list []proto.Session) []proto.Session {
	list = slices.Clone(list)
	for i := range list {
		if list[i].Status != proto.StatusOffline {
			list[i].Status = proto.StatusUnknown
			if list[i].PendingInteractions == 0 { // the manager's states as it would show them: a card still waits
				list[i].State = proto.StateUnknown
			}
		}
	}
	return list
}

// devicesUp reports readiness of the configured carrier.
func (h *Hub) devicesUp() bool { return h.devicesUpFor(h.devicesOwner()) }

// devicesUpFor: manager owner is connected and has reported its machines.
func (h *Hub) devicesUpFor(owner string) bool { return h.reg().UpOpen(owner) }

// Only a known owner awaiting its first inventory gets the ordinary warm-start wait.
func (h *Hub) waitDevicesFor(ctx context.Context, owner string) error {
	if owner == assignment.Unavailable {
		return errManagerOffline
	}
	wait, up, until := h.reg().WaitReadiness(owner, time.Now())
	if !wait {
		if h.reg().UpOpen(owner) {
			return nil
		}
		return errManagerOffline
	}
	return hubedge.WaitManagerSignal(ctx, up, nil, until, errManagerOffline)
}

// The old inventory can outlive its bus connection until devicesGone runs.
func (h *Hub) linkManagerReady() bool {
	h.bus.mu.Lock()
	defer h.bus.mu.Unlock()
	c := h.bus.current[busAssistant]
	return c != nil && !c.replaced && h.reg().ManagerLinkReady(busAssistant)
}

// awaitManager is awaitManagerFor the carrier.
func (h *Hub) awaitManager(ctx context.Context, limit time.Duration) bool {
	return h.awaitManagerFor(ctx, h.devicesOwner(), limit)
}

// awaitManagerFor caps the warm-start wait for a WebSocket handshake or a peer request.
func (h *Hub) awaitManagerFor(ctx context.Context, owner string, limit time.Duration) bool {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	return h.waitDevicesFor(ctx, owner) == nil
}

// mirrorConfig is a reported machine's entry: hub.json's for one of its own, else the member's, with the id the
// manager gave it.
func (h *Hub) mirrorConfig(s devicewire.State) MachineConfig {
	if mc := h.cfgEntry(s.Machine.ID); mc != nil && !s.Derived {
		return *mc
	}
	var mc MachineConfig
	_ = json.Unmarshal(s.Config, &mc)
	mc.ID, mc.Kind = s.Machine.ID, s.Machine.Kind
	if s.Machine.Name != "" {
		mc.Name = s.Machine.Name
	}
	return mc
}

// End streams from the previous connection, preserving a terminal waiting for its first watch.
func (h *Hub) resetDeviceStreams(owner string, generation int64) {
	for _, m := range h.reg().MachinesNow() {
		m.mu.Lock()
		if h.reg().DeviceGeneration(owner) != generation {
			m.mu.Unlock()
			return
		}
		mux := m.streams
		if !m.managed || mux == nil || cmp.Or(m.owner, h.devicesOwner()) != owner {
			m.mu.Unlock()
			continue
		}
		m.streams = streams.New(m.notify)
		m.mu.Unlock()
		mux.CloseAll()
	}
	t := &h.terms
	t.mu.Lock()
	ran := map[[2]string]*termRelay{}
	for k, r := range t.relays {
		if r.synced != nil || r.observing {
			ran[k] = r
		}
	}
	t.mu.Unlock()
	for k, r := range ran {
		if m := h.reg().MachineByID(k[0]); m != nil && m.managed && m.ownerOrCarrier() == owner && h.reg().DeviceGeneration(owner) == generation {
			h.terminalEnded(k[0], k[1], errAssistantOffline.Error(), r)
		}
	}
}

// watchAgain asks a manager that is new to watch the sessions the apps watch (it watches them again itself whenever
// a node reconnects). A few at a time: one slow computer does not hold up the others' items.
func (h *Hub) watchAgain(list []*Machine) {
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for _, m := range list {
		m.mu.Lock()
		managed := m.managed
		// The sessions the apps watch, and those the old manager was told to watch: the new one watches none of them
		// yet (watchAgainFresh).
		ids := map[string]bool{}
		for id, n := range m.watchers {
			if n > 0 {
				ids[id] = true
			}
		}
		for id := range m.nodeWatch {
			ids[id] = true
		}
		m.mu.Unlock()
		if !managed {
			continue
		}
		for id := range ids {
			sem <- struct{}{}
			wg.Add(1)
			go func() {
				defer func() { <-sem; wg.Done() }()
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				m.watchAgainFresh(ctx, id)
			}()
		}
	}
	wg.Wait()
}

// connectionEnded ends what ran on a node's connection that is gone: its terminals, the text being generated.
func (h *Hub) connectionEnded(m *Machine, why string) {
	h.connectionEndedIf(m, why, func() bool { return true })
}

// Check the generation under each resource's lock. Captured relays are
// subsequently closed by identity, never by looking up the machine again.
func (h *Hub) connectionEndedIf(m *Machine, why string, current func() bool) {
	h.mu.Lock()
	if current() {
		m.clearLiveToolsLocked()
		h.forgetLiveTextLocked(m.cfg.ID)
		m.watchRetry.CancelAll()
	}
	h.mu.Unlock()
	h.terminalsEndedIf(m.cfg.ID, why, current)
	h.fullsOfflineIf(m.cfg.ID, current)
}

// Detach the mux under the same lock as the owner check. Close only that mux after unlocking.
func (m *Machine) offlineLocked(why string) *streams.Mux {
	if m.connected { // seen until now
		m.lastSeen = time.Now().UTC()
	}
	mux := m.streams
	m.streams, m.connected = nil, false
	m.online, m.err = false, why
	m.endWarmLocked()
	if m.snap != nil {
		s := *m.snap
		s.Online, s.Error, s.Transport, s.TailcatPath, s.Link = false, m.err, "", "", nil
		m.snap = &s
	}
	m.markUnknownLocked()
	m.watchRetry.CancelAll()
	return mux
}

// machineConnected is the hub's part of a node's new connection (devices.connected): what it adds to the node's
// configuration and the calls right after it, and what it starts for the computer.
func (h *Hub) machineConnected(ctx context.Context, m *Machine, at time.Time) devicewire.ConnectedReply {
	m.mu.Lock()
	m.hookedAt = at
	m.mu.Unlock()
	out := devicewire.ConnectedReply{Configure: map[string]json.RawMessage{}}
	// Nodes use the same explicit capability announcement as the app hello. The
	// manager forwards this authenticated response in node.configure on reconnect.
	if b, err := json.Marshal(h.features()); err == nil {
		out.Configure["hub_features"] = b
	}
	if b, err := json.Marshal(m.codexConfig(ctx)); err == nil {
		out.Configure["codex"] = b
	}
	if list := m.echoesToSend(ctx); len(list) > 0 {
		if b, err := json.Marshal(map[string]any{"echoes": list}); err == nil {
			out.Calls = append(out.Calls, devicewire.NodeCall{MachineID: m.cfg.ID, Method: "session.echoes", Params: b})
		}
	}
	return out
}

var liveNodeModuleFeatures []string

// RegisterLiveNodeModuleFeature declares a built-in module flag the hub can forward to connected nodes.
// The hub's program calls it at startup, including in core-only builds that relay to separate nodes.
func RegisterLiveNodeModuleFeature(feature string) {
	liveNodeModuleFeatures = append(liveNodeModuleFeatures, feature)
}

// disabledNodeModules follows the handshake rule: without the modules marker, the node assumes the module is on.
func disabledNodeModules(features []string) []string {
	if !slices.Contains(features, managerModulesMarker) {
		return nil
	}
	var disabled []string
	for _, name := range liveNodeModuleFeatures {
		if !slices.Contains(features, name) {
			disabled = append(disabled, name)
		}
	}
	return disabled
}

// pushNodeFeatures runs outside the bus read loop: it calls the node through its manager, which may be the
// manager that reported the change. Each push reads the latest features when it takes its turn.
func (h *Hub) pushNodeFeatures(from string) {
	h.reg().WithNodeFeatures(cmp.Or(h.deployCtx, context.Background()), func(ctx context.Context) (features, disabled []string, ok bool) {
		id, err := h.defaultOwnerOrErr(ctx)
		if err != nil || (from != "" && from != id) {
			return nil, nil, false
		}
		features = h.features()
		return features, disabledNodeModules(features), true
	}, h.pushNodeFeaturesNow)
}

func (h *Hub) pushNodeFeaturesNow(ctx context.Context, features []string) {
	params := struct {
		HubFeatures []string `json:"hub_features"`
	}{HubFeatures: features}
	var sends sync.WaitGroup
	for _, m := range h.reg().MachinesNow() {
		if !m.isOnline() {
			continue // the next devices.connected hands over the current features
		}
		sends.Go(func() {
			if err := m.call(ctx, nodeproto.MethodConfigure, params, nil); err != nil {
				h.logf("[%s] update node hub features: %v", m.cfg.ID, err)
			}
		})
	}
	sends.Wait()
}

// updateNodes tells connected managers to check their own computers after
// the Hub publishes packages or the operator enables automatic updates.
func (h *Hub) updateNodes(ctx context.Context) {
	for _, p := range h.busRoster() {
		if p.Role != bus.RoleManager {
			continue
		}
		call, cancel := context.WithTimeout(ctx, updateRequestLimit)
		_, err := buswire.Call(call, h.managerCaller(p.ID), devicewire.UpdateNodesMethod, buswire.None{})
		cancel()
		if err != nil {
			h.logf("update: [%s] checks its node packages: %v", p.ID, err)
		}
	}
}

func (h *Hub) HasKnownEntry(id string) bool { return h.knownEntry(id) != nil }

func (h *Hub) ConfigNameKind(id, reportedName, reportedKind string, derived bool) (string, string) {
	if own := h.cfgEntry(id); own != nil && !derived {
		return cmp.Or(own.Name, id), own.Kind
	}
	return reportedName, reportedKind
}

func (h *Hub) NewReportMachine(s devicewire.State) *Machine {
	m := newMachine(h, h.mirrorConfig(s))
	m.managed, m.peer = true, &busNode{h: h, id: s.Machine.ID, done: make(chan struct{})}
	return m
}

func (h *Hub) UpdateReportMachine(owner string, m *Machine, s devicewire.State, name, kind string, now time.Time, current func() bool) (registry.ReportMachineUpdate, bool) {
	m.mu.Lock()
	if !current() {
		m.mu.Unlock()
		return registry.ReportMachineUpdate{}, false
	}
	var u registry.ReportMachineUpdate
	kindChanged := kindName(kind) != kindName(m.kind())
	if kindChanged {
		m.setKind(kind)
	}
	m.owner = owner
	was := m.online || m.warmLocked(now)
	wasConn, wasAt := m.connected, m.connectedAt
	snap := s.Machine
	m.snap, m.info, m.online, m.err = &snap, s.Info, s.Connected, s.Machine.Error
	m.setName(name)
	if s.Machine.LastSeen.After(m.lastSeen) {
		m.lastSeen = s.Machine.LastSeen
	}
	m.derived, m.paths = s.Derived, s.Paths
	m.connected, m.connectedAt = s.Connected, s.ConnectedAt
	m.warmUntil = s.WarmUntil
	u.Ended = wasConn && (!s.Connected || !s.ConnectedAt.Equal(wasAt) || kindChanged)
	u.Began = s.Connected && (!wasConn || !s.ConnectedAt.Equal(wasAt) || kindChanged)
	if u.Ended || s.Connected && !wasConn {
		var old *streams.Mux
		old, m.streams = m.streams, nil
		if old != nil {
			u.OldMux = old
		}
	}
	if s.Connected && m.streams == nil {
		m.streams = streams.New(m.notify)
	}
	if was && !m.online && !m.warmLocked(now) {
		m.markUnknownLocked()
		m.watchRetry.CancelAll()
		u.Offline = true
	}
	m.mu.Unlock()
	return u, true
}

func (h *Hub) MarkReportMachineGone(m *Machine, owner string, current func() bool) (registry.ResourceCloser, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if current() && cmp.Or(m.owner, h.devicesOwner()) == owner {
		mux := m.streams
		m.streams = nil
		if mux != nil {
			return mux, true
		}
		return nil, true
	}
	return nil, false
}

func (h *Hub) MachineManaged(m *Machine) bool { return m.managed }
func (h *Hub) ManagerReadChanged() {
	if h.slot != nil {
		h.slot.ManagerReadChanged()
	}
}

func (h *Hub) OwnsList(owner string) bool          { return h.ownsList(owner) }
func (h *Hub) FleetLeft(keep func(id string) bool) { h.trust.FleetLeft(keep) }
func (h *Hub) WatchAgain(order []*Machine)         { h.watchAgain(order) }
func (h *Hub) ConnectionEndedIf(m *Machine, why string, current func() bool) {
	h.connectionEndedIf(m, why, current)
}

func (h *Hub) OfflineReason() string {
	return i18n.T(h.userLang(), "hub-devices_link.computer_offline")
}

func (h *Hub) FSWatchReconnected(m *Machine, fresh bool) {
	h.fsWatchReconnected(m)
	if !fresh {
		m.recoverUnknownWatches()
	}
}

func (h *Hub) Stopping() bool                     { return h.stopping.Load() }
func (h *Hub) ManagerConnected(owner string) bool { return h.busConnOf(owner) != nil }
func (h *Hub) DevicesUpFor(owner string) bool     { return h.devicesUpFor(owner) }
func (h *Hub) OfflineMachine(owner string, generation int64, m *Machine, why string) (registry.ResourceCloser, bool) {
	m.mu.Lock()
	if !m.managed || cmp.Or(m.owner, h.devicesOwner()) != owner || h.reg().DeviceGeneration(owner) != generation {
		m.mu.Unlock()
		return nil, false
	}
	mux := m.offlineLocked(why)
	m.mu.Unlock()
	if mux == nil {
		return nil, true
	}
	return mux, true
}

func (h *Hub) OfflineText() string                         { return i18n.Localize(errAssistantOffline, h.userLang()) }
func (h *Hub) NewManagedMachine(mc MachineConfig) *Machine { return h.newManagedMachine(mc) }
func (h *Hub) ConfiguredEntry(id string) bool              { return h.cfgEntry(id) != nil }
