package registry

import "time"

// GoneHost is the runtime boundary for manager disconnect and kept-list recovery.
type GoneHost[M any] interface {
	ReportHost[M]
	Stopping() bool
	ManagerConnected(owner string) bool
	DevicesUpFor(owner string) bool
	OfflineMachine(owner string, generation int64, m M, why string) (ResourceCloser, bool)
	OfflineText() string
	NewManagedMachine(mc Entry) M
	ConfiguredEntry(id string) bool
}

// DevicesGone marks one disconnected generation's machines offline and closes
// their resources. The owner/generation check is repeated under Machine.mu by
// OfflineMachine, before any stream is detached.
func (s *service[M, C]) DevicesGone(owner string, generation int64, h GoneHost[M]) {
	d := &s.devices
	s.UpGone(owner, generation, h.ManagerConnected(owner))
	time.Sleep(500 * time.Millisecond)
	if h.Stopping() || h.ManagerConnected(owner) || h.DevicesUpFor(owner) {
		return
	}
	d.mu.Lock()
	if d.conns[owner] != generation {
		d.mu.Unlock()
		return
	}
	delete(d.recEntries, owner)
	d.mu.Unlock()
	var off []M
	why := h.OfflineText()
	for _, m := range s.MachinesNow() {
		if !h.MachineManaged(m) || s.DeviceGeneration(owner) != generation {
			continue
		}
		mux, accepted := h.OfflineMachine(owner, generation, m, why)
		if !accepted {
			continue
		}
		if mux != nil {
			mux.CloseAll()
		}
		off = append(off, m)
	}
	current := func() bool { return s.DeviceGeneration(owner) == generation }
	for _, m := range off {
		h.ConnectionEndedIf(m, why, current)
	}
	if len(off) > 0 && current() {
		s.MachineEntriesChanged()
		h.BroadcastMachines()
		for _, m := range off {
			h.SessionsChanged(m)
		}
	}
}

// KeptRosterHost is the runtime boundary needed to add recovered kept machines.
type KeptRosterHost[M any] interface {
	NewManagedMachine(mc Entry) M
	ConfiguredEntry(id string) bool
	BroadcastMachines()
}

// reconcileKeptMachines adds kept entries whose records were first recovered.
func (s *service[M, C]) reconcileKeptMachines(h KeptRosterHost[M]) {
	known := s.KnownEntries()
	added := false
	s.fleet.mu.Lock()
	for _, mc := range known {
		if h.ConfiguredEntry(mc.ID) || s.fleet.byID[mc.ID] != zeroMachine[M]() {
			continue
		}
		m := h.NewManagedMachine(mc)
		s.fleet.machines = append(s.fleet.machines, m)
		s.fleet.byID[mc.ID] = m
		added = true
	}
	s.fleet.mu.Unlock()
	if added {
		h.BroadcastMachines()
	}
}

func zeroMachine[M any]() M { var z M; return z }
