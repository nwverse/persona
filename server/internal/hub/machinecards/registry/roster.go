package registry

import (
	"slices"

	"github.com/nwverse/persona/server/internal/hub/machinecards"
	"github.com/nwverse/persona/server/internal/hub/machinecards/assignment"
	"github.com/nwverse/persona/server/internal/proto"
)

// Roster is one immutable point-in-time read: Order and Index are private copies.
type Roster[M any] = roster[M]

type roster[M any] struct {
	Order []M
	Index map[string]M
}

// SnapshotRoster copies order and index under one fleet generation.
func (s *service[M, C]) SnapshotRoster() Roster[M] {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	return Roster[M]{Order: slices.Clone(s.fleet.machines), Index: cloneIndex(s.fleet.byID)}
}

// MachinesNow returns an independent copy of the current order.
func (s *service[M, C]) MachinesNow() []M {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	return slices.Clone(s.fleet.machines)
}

// MachineByID resolves a live id or an absorbed alias without nesting fleet and devices locks.
func (s *service[M, C]) MachineByID(id string) M {
	var zero M
	if id == "" {
		return zero
	}
	s.fleet.mu.Lock()
	m, ok := s.fleet.byID[id]
	s.fleet.mu.Unlock()
	if ok {
		return m
	}
	to := s.AbsorbedTarget(id)
	if to == "" {
		return zero
	}
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	return s.fleet.byID[to]
}

// MachineList renders one consistent roster generation.
func (s *service[M, C]) MachineList() []proto.Machine {
	self, name := s.host.HubIdentity()
	roster := s.SnapshotRoster()
	out := make([]proto.Machine, 0, len(roster.Order))
	for _, m := range roster.Order {
		id := s.host.MachineID(m)
		if s.host.MachineLeaving(id) {
			continue
		}
		row := s.host.MachineSnapshot(m)
		if row.HubID == "" {
			row.HubID, row.HubName = self, name
		}
		kind := s.host.MachineKind(m)
		if row.Route == nil {
			row.Route = &proto.MachineRoute{Via: kindName(kind)}
		}
		s.host.WithMachineTrust(&row, kind)
		if owner := s.host.MachineOwnerOrCarrier(m); owner != assignment.Unavailable {
			row.Manager = owner
		}
		out = append(out, row)
	}
	return machinecards.DedupeByUID(out)
}

func cloneIndex[M any](in map[string]M) map[string]M {
	out := make(map[string]M, len(in))
	for id, m := range in {
		out[id] = m
	}
	return out
}
func kindName(kind string) string {
	if kind == "" {
		return "ssh"
	}
	return kind
}

// AddInitialMachine appends one recovered machine if its id is absent.
func (s *service[M, C]) AddInitialMachine(id string, m M) bool {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	if s.fleet.byID[id] != zeroMachine[M]() {
		return false
	}
	s.fleet.machines = append(s.fleet.machines, m)
	s.fleet.byID[id] = m
	return true
}

// RemoveMachine removes one exact runtime object from both roster generations.
func (s *service[M, C]) RemoveMachine(id string, m M) {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	s.fleet.machines = slices.DeleteFunc(s.fleet.machines, func(x M) bool { return x == m })
	delete(s.fleet.byID, id)
}

// HasMachine reports whether the live roster already contains id.
func (s *service[M, C]) HasMachine(id string) bool {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	return s.fleet.byID[id] != zeroMachine[M]()
}
