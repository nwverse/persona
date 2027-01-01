package registry

import (
	"encoding/json"
	"fmt"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// EntryOwnerKnown resolves a configured, kept or transport-alias machine's owner.
// known is false for an unknown id and for an unreadable dedicated assignment.
func (s *service[M, C]) EntryOwnerKnown(mid string) (string, bool) {
	d := &s.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	entries := d.entries
	if !d.started {
		entries = s.host.InitialEntries()
	}
	found, required := false, false
	for _, mc := range entries {
		if mc.ID == mid {
			found, required = true, mc.OwnerRequired
			break
		}
	}
	if !found {
		if k := d.kept[mid]; k != "" {
			return k, true
		}
		if owner := d.transportOwners[mid]; owner != "" {
			return owner, true
		}
		return s.host.CarrierManager(), false
	}
	return d.owners.ForEntry(mid, s.host.CarrierManager(), required)
}

// EntryOwner is the manager carrying mid.
func (s *service[M, C]) EntryOwner(mid string) string {
	owner, _ := s.EntryOwnerKnown(mid)
	return owner
}

// MachineOwner is the only manager allowed to act for mid or its sessions.
func (s *service[M, C]) MachineOwner(mid string) string { return s.EntryOwner(mid) }

// OwnsMachine checks a manager connection against the machine owner.
func (s *service[M, C]) OwnsMachine(c C, mid string) error {
	owner := s.host.ConnectionManager(c)
	if s.MachineOwner(mid) == owner {
		return nil
	}
	err := &rpc.Error{Code: devicewire.CodeNoDevice,
		Message: fmt.Sprintf("machine %q is another manager's", textfmt.Clip(mid, 64))}
	if _, known := s.EntryOwnerKnown(mid); known {
		err.Data = json.RawMessage(`{"reason":"` + devicewire.RefusalOtherManager + `"}`)
	}
	return err
}

// OwnsRef checks a manager's right to name a machine/session pair.
func (s *service[M, C]) OwnsRef(owner, mid, sid string) bool {
	if mid != "" {
		return s.MachineOwner(mid) == owner
	}
	if sid == "" {
		return true
	}
	if id := s.host.ConversationMachine(sid); id != "" && id != owner {
		return false
	}
	for _, m := range s.host.MachinesWithSession(sid) {
		if s.MachineOwner(s.host.MachineID(m)) != owner {
			return false
		}
	}
	return true
}
