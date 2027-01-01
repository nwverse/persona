package registry

import (
	"context"
	"slices"
	"time"
)

// LiveHost is the hub effect boundary for entries added or removed at runtime.
type LiveHost interface {
	Logf(format string, args ...any)
	SetLeaving(id string, leaving bool)
	DevicesConfigChanged()
	MeshTouch()
	RetireShareMachine(ctx context.Context, id string) error
}

// AddMachineLive appends a newly admitted hub.json entry once.
func (s *service[M, C]) AddMachineLive(mc Entry) {
	h := s.host.(LiveHost)
	d := &s.devices
	d.mu.Lock()
	if !d.started {
		d.mu.Unlock()
		return
	}
	for _, e := range d.entries {
		if e.ID == mc.ID {
			d.mu.Unlock()
			return
		}
	}
	d.entries = append(d.entries, mc)
	d.mu.Unlock()
	h.SetLeaving(mc.ID, false)
	h.Logf("[%s] added (%s): the manager connects it", mc.ID, entryKind(mc.Kind))
	h.DevicesConfigChanged()
	h.MeshTouch()
}

// RemoveMachineLive removes a live entry and its retained ownership/report state.
func (s *service[M, C]) RemoveMachineLive(id string) {
	h := s.host.(LiveHost)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	_ = h.RetireShareMachine(ctx, id)
	cancel()
	d := &s.devices
	d.mu.Lock()
	if !d.started {
		d.mu.Unlock()
		return
	}
	n := len(d.entries)
	d.entries = slices.DeleteFunc(d.entries, func(e Entry) bool { return e.ID == id })
	gone := len(d.entries) != n
	d.mu.Unlock()
	if !gone {
		return
	}
	h.Logf("[%s] removed: the manager lets it go", id)
	s.forgetMachineOwner(context.Background(), id)
	s.forgetMachineEntry(id)
	h.DevicesConfigChanged()
	h.MeshTouch()
}

func entryKind(kind string) string {
	if kind == "" {
		return "ssh"
	}
	return kind
}
