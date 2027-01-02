package registry

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"github.com/nwverse/persona/server/internal/hub/machinecards/assignment"
)

// KeptHost contains only the keeper RPC, hub.json and runtime effects used by
// kept-entry workflows. It intentionally does not embed MoveHost.
type KeptHost[M any] interface {
	CarrierManager() string
	OwnerStore() assignment.Store
	Logf(format string, args ...any)
	ManagerConnected(owner string) bool
	OwnsList(owner string) bool
	KeepsList(owner string) bool
	KeptEntryFull(ctx context.Context, owner, mid string) (json.RawMessage, error)
	MachineGone(mid string)
	MachineAudit(ctx context.Context, mid, action, actor string, detail json.RawMessage)
	ConfigAvailable() bool
	BroadcastMachines()
	HubJSONEntry(mid string) (json.RawMessage, bool, error)
	MarshalEntry(mc Entry) (json.RawMessage, error)
	KeeperGet(ctx context.Context, owner, mid string) (json.RawMessage, error)
	KeeperPut(ctx context.Context, owner, mid string, entry json.RawMessage) error
	KeeperRemove(ctx context.Context, owner, mid string) error
	IsNoDevice(err error) bool
	KeeperAway(err error) bool
	SameKeptEntry(a, b json.RawMessage) bool
	CanonicalKeptEntry(raw json.RawMessage) string
	DefaultMachineError() error
	AppendEntryToHubJSON(raw json.RawMessage) error
	MoveEntriesOutOfHubJSON(ids []string) (moved []json.RawMessage, err error)
	EntryID(raw json.RawMessage) string
}

// removeKeptMachine is a removal (the admin page, a rejected computer) of a machine its manager keeps: it lets it go,
// and the hub's view of it goes now. false: no manager keeps mid.
func (s *service[M, C]) RemoveKeptMachine(ctx context.Context, mid string) (bool, error) {
	h := s.host.(KeptHost[M])
	d := &s.devices
	d.moving.Lock()
	defer d.moving.Unlock()
	o := s.KeptOwner(mid)
	if o == "" || s.ConfigEntry(mid) != nil { // hub.json's entry is the one in effect (machines_kept.go)
		return false, nil
	}
	if mc := s.KnownEntry(mid); mc != nil && mc.Kind == "local" {
		if _, listed, err := h.HubJSONEntry(mid); err == nil && !listed {
			return true, h.DefaultMachineError() // it comes back at every start
		}
	}
	if err := h.KeeperRemove(ctx, o, mid); err != nil {
		return true, err
	}
	// The roster move is already serialized. Publish the removal only after
	// the keeper and the durable keeper record have both let the machine go.
	if err := s.setKeptMoving(ctx, mid, ""); err != nil {
		return true, err
	}
	s.forgetMachineEntry(mid)
	s.dropReservation(ctx, mid)
	h.Logf("machines: [%s] removed: %s let it go", mid, o)
	h.MachineGone(mid)
	return true, nil
}

// settleOwnList, after a report of manager o that keeps its own list (its report says it holds it in its
// manager.json: States.OwnList), settles what is staged in hub.json for it, each machine as o has it (asked:
// devices.machines.get), never as the hub showed it last:
//   - a hub.json machine of o's that o has as hub.json has it moves out of hub.json (o keeps it now);
//   - one o lacks, or has otherwise (hub.json was edited while it was staged), is put to o as hub.json has it, and
//     moves out at o's next report; the same entry is put once;
//   - a machine o's report names that is no longer o's (moved away while o could not let it go) is taken out of o's
//     list again;
//   - a machine o's report names that the hub has no record of at all is recorded as kept by o, when o is the carrier
//     (keepOwnListed), unless the hub took it away from o (leaveBehind): that one is taken out of o's list;
//   - a machine the hub has as kept by o that o's report lacks is said in the log (o lost its manager.json).
//
// One at a time with the moves (d.moving); one waiting per manager.
func (s *service[M, C]) SettleOwnList(o string) {
	h := s.host.(KeptHost[M])
	d := &s.devices
	d.mu.Lock()
	if d.settleDue[o] {
		d.mu.Unlock()
		return
	}
	if d.settleDue == nil {
		d.settleDue = map[string]bool{}
	}
	d.settleDue[o] = true
	d.mu.Unlock()
	s.moves.managers.RLock() // not while a manager is being removed (removingManager): as a move
	defer s.moves.managers.RUnlock()
	d.moving.Lock()
	defer d.moving.Unlock()
	d.mu.Lock()
	delete(d.settleDue, o)
	named := d.lastNamed[o]
	read := s.devices.owners.Ready() && d.keptRead // whose each machine is: unread, every one would look the carrier's
	d.mu.Unlock()
	if !read || !h.KeepsList(o) || !h.ConfigAvailable() {
		return
	}
	ctx := context.Background()
	var out []string
	for _, mc := range s.ConfigEntries() {
		if s.EntryOwner(mc.ID) != o {
			continue
		}
		staged, listed, err := h.HubJSONEntry(mc.ID)
		if err != nil {
			continue
		}
		if staged == nil {
			if listed || mc.Kind != "local" {
				continue // left the file (removed there; gone at the restart): nothing to settle
			}
			// hub.json lists no machines: the hub's default one, as it has it
			if staged, err = h.MarshalEntry(mc); err != nil {
				continue
			}
		}
		got, err := h.KeeperGet(ctx, o, mc.ID)
		switch {
		case err == nil && h.SameKeptEntry(got, staged):
			out = append(out, mc.ID)
			continue
		case err != nil && !(h.IsNoDevice(err)):
			h.Logf("machines: [%s] staged in hub.json for %s: asking it: %v", mc.ID, o, err)
			continue
		}
		key := o + "\x00" + h.CanonicalKeptEntry(staged)
		d.mu.Lock()
		tried := d.putTried[mc.ID] == key
		d.mu.Unlock()
		if tried {
			continue // put already: its next report settles it
		}
		if err := h.KeeperPut(ctx, o, mc.ID, staged); err != nil {
			h.Logf("machines: [%s] staged in hub.json for %s: put there: %v", mc.ID, o, err)
			continue
		}
		d.mu.Lock()
		if d.putTried == nil {
			d.putTried = map[string]string{}
		}
		d.putTried[mc.ID] = key
		d.mu.Unlock()
		h.Logf("machines: [%s] staged in hub.json for %s, which lacked it as hub.json has it: put there", mc.ID, o)
	}
	away := s.takenAway(ctx, o, named)
	for mid := range named {
		switch {
		case away[mid]: // taken out of o's list, as one no longer o's
		case s.KnownEntry(mid) == nil: // neither hub.json's nor a machine a manager is recorded to keep
			s.keepOwnListed(ctx, o, mid)
			continue
		case s.EntryOwner(mid) == o:
			continue
		}
		if err := h.KeeperRemove(ctx, o, mid); err != nil {
			h.Logf("machines: [%s] is not %s's now, but it still has it: taking it out: %v", mid, o, err)
			continue
		}
		if away[mid] { // o let it go now
			if err := s.putKeptRecord(ctx, leftMachinesKey, mid, ""); err != nil {
				h.Logf("machines: [%s] let go by %s, but the note that the hub took it away: %v", mid, o, err)
			}
		}
		if s.KeptOwner(mid) == o { // an old record (hub.json has it with another owner)
			if err := s.setKeptMoving(ctx, mid, ""); err != nil {
				h.Logf("machines: [%s] its old record of %s: %v", mid, o, err)
			}
		}
		h.Logf("machines: [%s] is not %s's now: taken out of its own list", mid, o)
	}
	d.mu.Lock()
	for mid := range named {
		delete(d.saidLost, mid) // it has it again: a later loss is said again
	}
	var lost []string
	for mid, k := range d.kept {
		if k == o && !named[mid] && !d.saidLost[mid] {
			lost = append(lost, mid)
			if d.saidLost == nil {
				d.saidLost = map[string]bool{}
			}
			d.saidLost[mid] = true
		}
	}
	d.mu.Unlock()
	for _, mid := range lost {
		h.Logf("machines: [%s] is kept by %s, but its list does not have it (its manager.json lost?): put it back from "+
			"a hub.json.machines-kept-* copy beside hub.json, or remove it", mid, o)
	}
	if len(out) == 0 {
		return
	}
	if err := s.moveOutOfHubJSON(ctx, o, out); err != nil {
		h.Logf("machines: %s keeps %v now, but moving them out of hub.json failed: %v", o, out, err)
	}
}

// takenAway are the machines the hub took away from o (leaveBehind) that o's report still names: settleOwnList takes
// them out of o's list. The note of one o let go, or of one added again (in hub.json on disk, or recorded as kept), is
// dropped. What the hub runs cannot tell: a removed hub.json entry stays there until the hub restarts. d.moving is held.
func (s *service[M, C]) takenAway(ctx context.Context, o string, named map[string]bool) map[string]bool {
	h := s.host.(KeptHost[M])
	d := &s.devices
	d.mu.Lock()
	left := maps.Clone(d.left)
	d.mu.Unlock()
	away := map[string]bool{}
	for mid, lo := range left {
		if lo != o {
			continue
		}
		staged, _, err := h.HubJSONEntry(mid) // unreadable: not added again
		if named[mid] && (err != nil || staged == nil) && s.KeptOwner(mid) == "" {
			away[mid] = true
			continue
		}
		if err := s.putKeptRecord(ctx, leftMachinesKey, mid, ""); err != nil {
			h.Logf("machines: [%s] let go by %s, or added again, but the note that the hub took it away: %v", mid, o, err)
		}
	}
	return away
}

// keepOwnListed records manager o as the keeper of machine mid, which only o's own list has (written into manager.json
// outside the hub, an add whose record failed, a record lost): without the record its edits were answered 404 (#33193).
// Only the carrier, which owns an unrecorded id already (entryOwnerKnown); as o has it now (devices.machines.get), not
// as its report said, which may be older than a removal. d.moving is held.
func (s *service[M, C]) keepOwnListed(ctx context.Context, o, mid string) {
	h := s.host.(KeptHost[M])
	if owner, recorded := s.EntryOwnerKnown(mid); recorded || owner != o {
		return
	}
	entry, err := h.KeptEntryFull(ctx, o, mid)
	switch {
	case h.IsNoDevice(err):
		return // it let the machine go since that report
	case err != nil:
		h.Logf("machines: [%s] is in %s's own list, but the hub has no record of it: asking it: %v", mid, o, err)
		return
	}
	if err := s.setKeptMoving(ctx, mid, o); err != nil {
		h.Logf("machines: [%s] is in %s's own list, but the hub has no record of it: recording it: %v", mid, o, err)
		return
	}
	s.SeedMachineEntry(o, mid, entry)
	detail, _ := json.Marshal(map[string]string{"manager": o})
	h.MachineAudit(ctx, mid, "keep", "hub", detail)
	h.Logf("machines: [%s] is in %s's own list, and the hub had no record of it: %s keeps it now", mid, o, o)
	h.BroadcastMachines()
}

// moveOutOfHubJSON makes ids manager o's to keep, out of hub.json: recorded first (a stop in between leaves them in
// both, which reads the same), hub.json's entries kept in a copy beside it (0600) for an older build, then taken out.
// d.moving is held.
func (s *service[M, C]) moveOutOfHubJSON(ctx context.Context, o string, ids []string) error {
	h := s.host.(KeptHost[M])
	for _, mid := range ids {
		if was := s.KeptOwner(mid); was != "" && was != o { // an old record (hub.json had it back): that one lets it go
			if err := h.KeeperRemove(ctx, was, mid); err != nil {
				h.Logf("machines: [%s] was kept by %s, which could not let it go now: %v", mid, was, err)
			}
		}
		if err := s.setKeptMoving(ctx, mid, o); err != nil {
			return err
		}
	}
	d0 := &s.devices
	d0.mu.Lock()
	for _, mid := range ids {
		delete(d0.putTried, mid)
		delete(d0.saidLost, mid)
	}
	d0.mu.Unlock()
	moved, err := h.MoveEntriesOutOfHubJSON(ids)
	if err != nil {
		return err
	}
	var removed []string // out of the file: the record is their owner now; the default one stays by its owner
	for _, raw := range moved {
		removed = append(removed, h.EntryID(raw))
	}
	d := &s.devices
	d.mu.Lock()
	d.entries = slices.DeleteFunc(d.entries, func(mc Entry) bool { return slices.Contains(ids, mc.ID) })
	d.mu.Unlock()
	if err := s.devices.owners.HandToKeeper(ctx, h.OwnerStore(), removed); err != nil {
		return err
	}
	if len(moved) > 0 {
		h.Logf("machines: %s keeps %d of hub.json's machines in its own list now: moved out of hub.json (a copy is beside it)", o, len(moved))
	}
	return nil
}

// moveKept moves a machine its manager from keeps to manager to: its entry got from from (secrets too), put in to's
// own list when to keeps one, else written to hub.json (to's from there, as for any hub.json machine), then let go by
// from. from away: errKeeperAway, nothing moved. d.moving is held.
func (s *service[M, C]) moveKept(ctx context.Context, mid, from, to string) error {
	h := s.host.(KeptHost[M])
	entry, err := h.KeptEntryFull(ctx, from, mid)
	if err != nil {
		return err
	}
	var full Entry
	if json.Unmarshal(entry, &full) == nil && full.OwnerRequired && to == h.CarrierManager() { // its keeper's entry decides
		return errors.New("a dedicated local machine requires an explicit non-carrier manager")
	}
	if h.KeepsList(to) {
		if err := s.putKept(ctx, to, mid, entry); err != nil {
			return err
		}
		if s.devices.owners.Reservation(mid) != "" { // a dedicated machine's reservation moves with it (machines_owned_local.go)
			if err := s.devices.owners.Transfer(ctx, h.OwnerStore(), mid, to, h.CarrierManager()); err != nil {
				h.Logf("machines: [%s] moved to %s, but its reservation: %v", mid, to, err)
			}
		}
		// The hub's default machine (hub.json lists no machines) is in hub.json again at every start, where its
		// owner goes by the owners of hub.json's machines: that one follows the move too.
		if _, listed, err := h.HubJSONEntry(mid); err == nil && !listed {
			if err := s.devices.owners.Transfer(ctx, h.OwnerStore(), mid, to, h.CarrierManager()); err != nil { // the move is done: its settle repairs this meanwhile
				h.Logf("machines: [%s] moved to %s, but recording its owner failed: %v (a hub restart gives it back to "+
					"the one before)", mid, to, err)
			}
		}
	} else {
		if err := h.AppendEntryToHubJSON(entry); err != nil {
			return err
		}
		if err := s.devices.owners.Transfer(ctx, h.OwnerStore(), mid, to, h.CarrierManager()); err != nil {
			return err
		}
		if err := s.setKeptMoving(ctx, mid, ""); err != nil {
			return err
		}
		var mc Entry
		if err := json.Unmarshal(entry, &mc); err == nil {
			s.AddMachineLive(mc)
		}
	}
	if err := h.KeeperRemove(ctx, from, mid); err != nil {
		h.Logf("machines: [%s] moved to %s; %s could not take it out of its own list: %v", mid, to, from, err)
	}
	return nil
}

// ClearKept retires an old keeper record when a hub.json entry is removed.
// A keeper that is away must drop the entry on its next report.
func (s *service[M, C]) ClearKept(ctx context.Context, mid string) {
	h := s.host.(KeptHost[M])
	s.devices.moving.Lock()
	defer s.devices.moving.Unlock()
	o := s.KeptOwner(mid)
	if o == "" {
		o = s.EntryOwner(mid)
	} else {
		if err := s.setKeptMoving(ctx, mid, ""); err != nil {
			h.Logf("machines: [%s] removed from hub.json, but its old record: %v", mid, err)
			return
		}
		s.dropReservation(ctx, mid)
	}
	if h.ManagerConnected(o) && !h.OwnsList(o) {
		return
	}
	if err := h.KeeperRemove(ctx, o, mid); err != nil {
		h.Logf("machines: [%s] taken away from %s, which could not let it go now (it is taken out at its report): %v", mid, o, err)
		if err := s.putKeptRecord(ctx, leftMachinesKey, mid, o); err != nil {
			h.Logf("machines: [%s] taken away from %s: noting that: %v", mid, o, err)
		}
	}
}

// EditKeptMachine reads and writes the same keeper under one roster move.
func (s *service[M, C]) EditKeptMachine(ctx context.Context, mid string, edit func(json.RawMessage) (json.RawMessage, error)) (bool, error) {
	s.devices.moving.Lock()
	defer s.devices.moving.Unlock()
	o := s.KeptOwner(mid)
	if o == "" || s.ConfigEntry(mid) != nil {
		return false, nil
	}
	entry, err := s.host.(KeptHost[M]).KeptEntryFull(ctx, o, mid)
	if err != nil {
		return true, err
	}
	entry, err = edit(entry)
	if err != nil {
		return true, err
	}
	return true, s.putKept(ctx, o, mid, entry)
}

// putKept writes the idempotent keeper RPC first. Only a successful durable
// record allows the hub to use the entry before the next report.
func (s *service[M, C]) putKept(ctx context.Context, o, mid string, entry json.RawMessage) error {
	h := s.host.(KeptHost[M])
	if err := h.KeeperPut(ctx, o, mid, entry); err != nil {
		return err
	}
	if err := s.setKeptMoving(ctx, mid, o); err != nil {
		h.Logf("machines: [%s] put in %s's own list, but recording that failed: %v (its reports are refused until the "+
			"record is written by the next edit)", mid, o, err)
		return err
	}
	s.SeedMachineEntry(o, mid, entry)
	return nil
}
