package registry

import (
	"maps"
	"slices"
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
)

// ResourceCloser is a detached stream mux that may block while closing.
type ResourceCloser interface{ CloseAll() }

// ReportMachineUpdate is the runtime result of updating one reported machine.
type ReportMachineUpdate = reportMachineUpdate

type reportMachineUpdate struct {
	Ended, Offline, Began bool
	OldMux                ResourceCloser
}

// ReportHost contains only runtime and communication effects around the registry algorithm.
type ReportHost[M any] interface {
	HasKnownEntry(id string) bool
	ConfigNameKind(id, reportedName, reportedKind string, derived bool) (name, kind string)
	NewReportMachine(s devicewire.State) M
	UpdateReportMachine(owner string, m M, s devicewire.State, name, kind string, now time.Time, current func() bool) (ReportMachineUpdate, bool)
	MarkReportMachineGone(m M, owner string, current func() bool) (ResourceCloser, bool)
	MachineManaged(m M) bool
	MachineOwnerOrCarrier(m M) string
	MachineID(m M) string
	ManagerReadChanged()
	OwnsList(owner string) bool
	FleetLeft(keep func(id string) bool)
	WatchAgain(order []M)
	ConnectionEndedIf(m M, why string, current func() bool)
	OfflineReason() string
	BroadcastMachines()
	SessionsChanged(m M)
	FSWatchReconnected(m M, fresh bool)
	DevicesConfigChanged()
}

type reportChange[M any] struct {
	m M
	ReportMachineUpdate
}

// ApplyDeviceReport accepts one complete manager generation. Generation checks:
// entry, each machine update under Machine.mu, roster commit, and resource cleanup.
func (s *service[M, C]) ApplyDeviceReport(owner string, generation int64, st devicewire.States, h ReportHost[M]) {
	var zero M
	s.fleet.mu.Lock()
	if s.DeviceGeneration(owner) != generation {
		s.fleet.mu.Unlock()
		return
	}
	validAliases := map[string]bool{}
	for _, state := range st.Machines {
		id, parent := state.Machine.ID, state.TransportFor
		if id == "" || parent == "" || id == parent || s.EntryOwner(parent) != owner {
			continue
		}
		if h.HasKnownEntry(id) && s.EntryOwner(id) != owner {
			continue
		}
		d := &s.devices
		d.mu.Lock()
		if d.transportOwners == nil {
			d.transportOwners = map[string]string{}
		}
		old := d.transportOwners[id]
		if old == "" || old == owner {
			d.transportOwners[id] = owner
			validAliases[id] = true
		}
		d.mu.Unlock()
	}
	d := &s.devices
	d.mu.Lock()
	for id, aliasOwner := range d.transportOwners {
		if aliasOwner == owner && !validAliases[id] {
			delete(d.transportOwners, id)
		}
	}
	d.mu.Unlock()

	now := time.Now()
	var changes []reportChange[M]
	prev := s.fleet.byID
	order := make([]M, 0, len(st.Machines))
	byID := map[string]M{}
	for _, state := range st.Machines {
		id := state.Machine.ID
		if id == "" || byID[id] != zero {
			continue
		}
		m := prev[id]
		known := h.HasKnownEntry(id)
		if known && s.EntryOwner(id) != owner || !known && owner != s.host.CarrierManager() && !validAliases[id] {
			continue
		}
		name, kind := h.ConfigNameKind(id, state.Machine.Name, state.Machine.Kind, state.Derived)
		if m == zero || !h.MachineManaged(m) {
			m = h.NewReportMachine(state)
		}
		current := func() bool { return s.DeviceGeneration(owner) == generation }
		u, ok := h.UpdateReportMachine(owner, m, state, name, kind, now, current)
		if !ok {
			break
		}
		order = append(order, m)
		byID[id] = m
		changes = append(changes, reportChange[M]{m: m, ReportMachineUpdate: u})
	}
	var gone []M
	groups := map[string][]M{owner: order}
	var unmanaged []M
	for _, m := range s.fleet.machines {
		if byID[h.MachineID(m)] != zero {
			continue
		}
		if !h.MachineManaged(m) {
			unmanaged = append(unmanaged, m)
			continue
		}
		if o := h.MachineOwnerOrCarrier(m); o != owner {
			groups[o] = append(groups[o], m)
		} else {
			gone = append(gone, m)
		}
	}
	for id, m := range prev {
		if byID[id] == zero && !containsMachine(s.fleet.machines, m) && !h.MachineManaged(m) {
			unmanaged = append(unmanaged, m)
		}
	}
	owners := make([]string, 0, len(groups))
	for o := range groups {
		if o != s.host.CarrierManager() {
			owners = append(owners, o)
		}
	}
	sort.Strings(owners)
	all := append([]M(nil), groups[s.host.CarrierManager()]...)
	for _, o := range owners {
		all = append(all, groups[o]...)
	}
	all = append(all, unmanaged...)
	for _, m := range all {
		byID[h.MachineID(m)] = m
	}

	d.mu.Lock()
	if d.conns[owner] != generation {
		d.mu.Unlock()
		s.fleet.mu.Unlock()
		for _, c := range changes {
			if c.OldMux != nil {
				c.OldMux.CloseAll()
			}
		}
		return
	}
	s.fleet.machines, s.fleet.byID = all, byID
	if d.recEntries == nil {
		d.recEntries = map[string][]devicewire.RecMachine{}
	}
	d.recEntries[owner] = slices.Clone(st.Entries)
	if owner == s.host.CarrierManager() {
		d.absorbed = maps.Clone(st.Absorbed)
	}
	if !d.upOpen[owner] && !d.reportedForgot[owner] {
		if d.reportedSince == nil {
			d.reportedSince = map[string]bool{}
		}
		d.reportedSince[owner] = true
		close(reportUpChanLocked(d, owner))
		d.upOpen[owner] = true
	}
	fresh := d.fresh[owner]
	delete(d.fresh, owner)
	d.mu.Unlock()
	if fresh && owner == assistantwire.AssistantID {
		h.ManagerReadChanged()
	}
	current := func() bool { return s.DeviceGeneration(owner) == generation }
	for _, m := range gone {
		if mux, ok := h.MarkReportMachineGone(m, owner, current); ok {
			changes = append(changes, reportChange[M]{m: m, ReportMachineUpdate: ReportMachineUpdate{Ended: true, OldMux: mux}})
		}
	}
	s.fleet.mu.Unlock()
	for _, c := range changes {
		if c.OldMux != nil {
			c.OldMux.CloseAll()
		}
	}
	s.TakeMachineEntriesFor(owner, generation, st)
	named := map[string]bool{}
	for _, e := range st.Entries {
		named[e.ID] = true
	}
	d.mu.Lock()
	if d.ownListHeld == nil {
		d.ownListHeld, d.lastNamed = map[string]bool{}, map[string]map[string]bool{}
	}
	heldBefore := d.ownListHeld[owner]
	if d.conns[owner] != generation {
		d.mu.Unlock()
		return
	}
	d.ownListHeld[owner], d.lastNamed[owner] = st.OwnList, named
	d.mu.Unlock()
	if heldBefore != st.OwnList {
		h.DevicesConfigChanged()
	}
	if st.OwnList && h.OwnsList(owner) {
		go s.SettleOwnList(owner)
	}
	h.FleetLeft(func(id string) bool { return !current() || byID[id] != zero || st.Absorbed[id] != "" })
	if fresh {
		go h.WatchAgain(order)
	}
	for _, c := range changes {
		if c.Ended {
			h.ConnectionEndedIf(c.m, h.OfflineReason(), current)
		}
	}
	h.BroadcastMachines()
	for _, c := range changes {
		if !current() {
			return
		}
		if c.Offline {
			h.SessionsChanged(c.m)
		}
		if c.Began {
			h.FSWatchReconnected(c.m, fresh)
		}
	}
}

func reportUpChanLocked[C comparable](d *deviceState[C], owner string) chan struct{} {
	if d.up == nil {
		d.up = map[string]chan struct{}{}
	}
	if d.upOpen == nil {
		d.upOpen = map[string]bool{}
	}
	if d.up[owner] == nil {
		d.up[owner] = make(chan struct{})
	}
	return d.up[owner]
}

func containsMachine[M comparable](list []M, m M) bool {
	for _, x := range list {
		if x == m {
			return true
		}
	}
	return false
}
