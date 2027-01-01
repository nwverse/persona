package registry

import "context"

// RemovalHost contains only the side effects specific to manager removal.
// It deliberately does not embed MoveHost: each operation-facing port stays small.
type RemovalHost[M any] interface {
	MachineGone(mid string)
	DropPending(ctx context.Context, mid, why string)
}

// ReleaseMachines carries a removed manager's machines back under registry
// serialization. Kept machines and dedicated reservations are handled before
// ordinary moves, matching the original manager-removal order.
func (s *service[M, C]) ReleaseMachines(ctx context.Context, id string) {
	h := s.moveHost()
	rh := s.host.(RemovalHost[M])
	d := &s.devices
	d.moving.Lock()
	defer d.moving.Unlock()
	if err := s.readOwnersMoving(ctx); err != nil {
		h.Logf("managers: %s's machines back to %s: %v", id, h.CarrierManager(), err)
		return
	}
	mine := d.owners.MachinesOf(id)
	kept := s.KeptSnapshot()
	var keptMine []string
	for mid, owner := range kept {
		if owner == id {
			keptMine = append(keptMine, mid)
		}
	}
	for _, mid := range keptMine {
		if err := s.setKeptMoving(ctx, mid, ""); err != nil {
			h.Logf("managers: [%s] kept by %s, which was removed: %v", mid, id, err)
			continue
		}
		if d.owners.Reservation(mid) != "" {
			if err := d.owners.Transfer(ctx, h.OwnerStore(), mid, h.CarrierManager(), h.CarrierManager()); err != nil {
				h.Logf("managers: [%s] kept by %s, which was removed: its owner record: %v", mid, id, err)
			}
		}
		s.forgetMachineEntry(mid)
		rh.MachineGone(mid)
		rh.DropPending(ctx, mid, "gone with the manager that kept it")
		h.Logf("managers: [%s] kept by %s in its own list: gone with it", mid, id)
	}
	for _, mid := range mine {
		if k := s.KeptOwner(mid); k != "" && k != id && s.ConfigEntry(mid) == nil {
			if err := d.owners.Transfer(ctx, h.OwnerStore(), mid, h.CarrierManager(), h.CarrierManager()); err != nil {
				h.Logf("managers: [%s] kept by %s: %s's old reservation: %v", mid, k, id, err)
			}
			continue
		}
		if mc := s.KnownEntry(mid); mc != nil && mc.OwnerRequired {
			if err := s.releaseDedicatedMachineMoving(ctx, mid); err != nil {
				h.Logf("managers: [%s] release dedicated owner: %v", mid, err)
			}
			continue
		}
		if _, err := s.moveMachineMoving(ctx, mid, h.CarrierManager()); err != nil {
			h.Logf("managers: [%s] back to %s: %v", mid, h.CarrierManager(), err)
		}
	}
}

// forgetMachineOwner removes a removed entry's durable assignment under the
// same roster-move serialization as the former Hub implementation.
func (s *service[M, C]) forgetMachineOwner(ctx context.Context, mid string) {
	h := s.moveHost()
	_ = h.RetireShareMachine(ctx, mid)
	s.devices.moving.Lock()
	defer s.devices.moving.Unlock()
	if err := s.devices.owners.ForgetRemoved(ctx, h.OwnerStore(), mid); err != nil {
		h.Logf("managers: [%s] forget who carried it: %v", mid, err)
	}
}
