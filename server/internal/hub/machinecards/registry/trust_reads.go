package registry

import "github.com/nwverse/persona/server/internal/devicewire"

// ReportedMachineUID finds a node UID in retained reports.
func (s *service[M, C]) ReportedMachineUID(id string) devicewire.NodeUID {
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, byMid := range d.reported {
		if e, ok := byMid[id]; ok && e.Info.MachineUID != "" {
			return devicewire.NodeUID(e.Info.MachineUID)
		}
	}
	return ""
}

// AbsorbedAndReportedIDs collects alias ids and retained report ids for a UID.
func (s *service[M, C]) AbsorbedAndReportedIDs(uid devicewire.NodeUID, seen func(string) bool, add func(string)) {
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	for from, to := range d.absorbed {
		if seen(to) {
			add(from)
		}
	}
	for _, byMid := range d.reported {
		for mid, e := range byMid {
			if devicewire.NodeUID(e.Info.MachineUID) == uid {
				add(mid)
			}
		}
	}
}
