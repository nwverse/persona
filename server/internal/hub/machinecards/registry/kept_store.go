package registry

import (
	"context"
	"fmt"

	"github.com/nwverse/persona/server/internal/hub/machinecards/assignment"
	"github.com/nwverse/persona/server/internal/hub/machinecards/keptentry"
)

const (
	keptMachinesKey = "hub.machines_kept"
	leftMachinesKey = "hub.machines_left"
)

// KeptStoreHost persists the two keeper records and resolves manager presence.
type KeptStoreHost interface {
	OwnerStore() assignment.Store
	OwnerRoster() (assignment.Roster, bool)
	Logf(format string, args ...any)
	FleetClientsRefresh()
}

// KeptRecoveryHost is the small roster/configuration effect set used after a
// late kept-record read. It does not include report or manager-removal methods.
type KeptRecoveryHost[M any] interface {
	KeptStoreHost
	ConfiguredEntry(id string) bool
	NewManagedMachine(mc Entry) M
	BroadcastMachines()
	DevicesConfigChanged()
}

// LoadKept reads both records and, for a running fleet, performs the complete
// late recovery before marking the read complete.
func (s *service[M, C]) LoadKept(ctx context.Context, source AssignmentSource) error {
	s.devices.moving.Lock()
	defer s.devices.moving.Unlock()
	return s.loadKept(ctx, source)
}

func (s *service[M, C]) loadKept(ctx context.Context, source AssignmentSource) error {
	h := s.host.(KeptRecoveryHost[M])
	store := source.OwnerStore()
	roster, _ := source.OwnerRoster()
	var stored, left map[string]string
	if store != nil {
		if _, err := store.Setting(ctx, keptMachinesKey, &stored); err != nil {
			h.Logf("machines: which manager keeps which machine: %v", err)
			return err
		}
		if _, err := store.Setting(ctx, leftMachinesKey, &left); err != nil {
			return err
		}
	}
	kept := map[string]string{}
	for mid, owner := range stored {
		if owner == "" {
			continue
		}
		if has, sure := roster.Has(ctx, owner); sure && !has {
			continue
		}
		kept[mid] = owner
	}
	s.replaceKeptRecords(kept, left)
	reconcile := s.FleetReady()
	if reconcile {
		// The first entries read filtered out machines whose kept record was
		// unread. Do not mark the recovery complete until this re-read succeeds.
		if err := s.LoadMachineEntries(ctx); err != nil {
			return err
		}
	}
	s.setKeptRead(true)
	if reconcile {
		s.reconcileKeptMachines(h)
		h.DevicesConfigChanged()
	}
	return nil
}

// ensureKeptLoaded performs the former keptLoaded retry and error wrapping.
func (s *service[M, C]) ensureKeptLoaded(ctx context.Context) error {
	if s.KeptReadState() {
		return nil
	}
	if err := s.loadKept(ctx, s.host.(KeptStoreHost)); err != nil {
		return fmt.Errorf("%w: %v", ErrOwnersUnknown, err)
	}
	return nil
}

// putKeptRecord reads the current record copy, persists the whole next map
// before publishing it, and leaves the read flag unchanged on failure.
func (s *service[M, C]) putKeptRecord(ctx context.Context, key, mid, owner string) error {
	if err := s.ensureKeptLoaded(ctx); err != nil {
		return err
	}
	var next map[string]string
	if key == keptMachinesKey {
		next = s.KeptSnapshot()
	} else {
		next = s.LeftSnapshot()
	}
	next = keptentry.With(next, mid, owner)
	if store := s.host.(KeptStoreHost).OwnerStore(); store != nil {
		if err := store.PutSetting(ctx, key, next); err != nil {
			return err
		}
	}
	if key == keptMachinesKey {
		s.setKeptRecord(mid, owner)
	} else {
		s.setLeftRecord(mid, owner)
	}
	return nil
}

// setKeptMoving persists one keeper change while the caller holds the roster
// move lock, then performs the Hub's owner-change notification.
func (s *service[M, C]) setKeptMoving(ctx context.Context, mid, owner string) error {
	h := s.host.(KeptStoreHost)
	before := s.MachineOwner(mid)
	if err := s.putKeptRecord(ctx, keptMachinesKey, mid, owner); err != nil {
		return err
	}
	if before != s.MachineOwner(mid) {
		h.FleetClientsRefresh()
	}
	return nil
}

// dropReservation clears a removed machine's reservation through the Book.
// The caller holds the roster move lock; a missing reservation is a no-op.
func (s *service[M, C]) dropReservation(ctx context.Context, mid string) {
	h := s.host.(KeptHost[M])
	if s.ConfigEntry(mid) != nil || s.devices.owners.Reservation(mid) == "" {
		return
	}
	if err := s.devices.owners.Transfer(ctx, h.OwnerStore(), mid, h.CarrierManager(), h.CarrierManager()); err != nil {
		h.Logf("machines: [%s] removed, but its owner record: %v", mid, err)
	}
}

// RetryAssignments retries both unread records under the original lock order:
// manager-removal read lock, then the roster move lock.
func (s *service[M, C]) RetryAssignments(ctx context.Context) (ownersRead, keptRead bool) {
	ownersRead = s.devices.owners.Ready()
	keptRead = s.KeptReadState()
	if ownersRead && keptRead {
		return true, true
	}
	s.moves.managers.RLock()
	defer s.moves.managers.RUnlock()
	s.devices.moving.Lock()
	defer s.devices.moving.Unlock()
	ownersRead = s.readOwnersMoving(ctx) == nil
	keptRead = s.KeptReadState()
	if !keptRead {
		keptRead = s.loadKept(ctx, s.host.(KeptStoreHost)) == nil
	}
	return ownersRead, keptRead
}

// ChangeKept serializes a keeper change for callers outside a move transaction.
func (s *service[M, C]) ChangeKept(ctx context.Context, mid, owner string) error {
	s.devices.moving.Lock()
	defer s.devices.moving.Unlock()
	return s.setKeptMoving(ctx, mid, owner)
}

// KeepsAnyKnown checks a manager's keeper records before removal. A failed
// recovery leaves the answer unknown, so removal cannot discard its list.
func (s *service[M, C]) KeepsAnyKnown(ctx context.Context, id string) (keeps, known bool) {
	if !s.KeptReadState() && s.LoadKept(ctx, s.host.(KeptStoreHost)) != nil {
		return false, false
	}
	return s.keepsAny(id), true
}

func (s *service[M, C]) keepsAny(id string) bool {
	s.devices.mu.Lock()
	defer s.devices.mu.Unlock()
	for _, owner := range s.devices.kept {
		if owner == id {
			return true
		}
	}
	return false
}
