package registry

import "github.com/nwverse/persona/server/internal/proto"

// BroadcastHost enqueues one already encoded machines event.
type BroadcastHost interface {
	BroadcastMachinesEvent(event any)
}

// PublishMachines holds the event-ordering lock from roster snapshot generation
// through broadcast enqueue. Mesh, device-change and Assistant notifications run
// after it returns in the Hub coordinator.
func (s *service[M, C]) PublishMachines(h BroadcastHost) {
	s.machineEventsMu.Lock()
	h.BroadcastMachinesEvent(proto.NewMachinesEvent(s.MachineList()))
	s.machineEventsMu.Unlock()
}
