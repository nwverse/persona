package registry

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/hub/machinecards/assignment"
	"github.com/nwverse/persona/server/internal/textfmt"
)

var (
	ErrOwnershipReserved     = errors.New("machine ID has a pending manager ownership reservation; retry dedicated local creation or choose another ID")
	ErrNotMovable            = errors.New("only a computer of this hub's own list can move to another manager")
	ErrMoveOffline           = errors.New("the manager is not connected")
	ErrOwnersUnknown         = errors.New("the hub could not read which manager carries which machine; try again")
	ErrOwnerStoreUnavailable = errors.New("ownership store is unavailable")
)

// MoveHost is the narrow set of hub effects around an ownership commit.
type MoveHost[M any] interface {
	CarrierManager() string
	KnownManager(ctx context.Context, id string) bool
	OwnerStore() assignment.Store
	HoldLinkSwitch(ctx context.Context, mids ...string) (func(), error)
	CarryEngine(ctx context.Context, mid, from, to string) error
	RetireShareMachine(ctx context.Context, id string) error
	MachineHandedOver(mid, to string)
	KeepsList(id string) bool
	RemoveFromKeeper(ctx context.Context, from, mid string)
	OwnerRoster() (assignment.Roster, bool)
	MachineOwnerOrCarrier(m M) string
	Logf(format string, args ...any)
}

// Admission checks and stages the entry while the registry holds the move
// lock. Implementations must not start another entry or move transaction.
type Admission interface {
	MachineIDTaken(id string) bool
	PrepareMachineAdd(mc *Entry) error
	StageMachine(mc *Entry, by string, exists bool) error
}

func (s *service[M, C]) moveHost() MoveHost[M] { return s.host.(MoveHost[M]) }

// MoveMachine holds the link-switch barrier, manager-removal read lock and the
// roster move lock in that order before reading or writing assignment.Book.
func (s *service[M, C]) MoveMachine(ctx context.Context, mid, to string) (from string, err error) {
	h := s.moveHost()
	if s.KnownEntry(mid) == nil {
		return "", ErrNotMovable
	}
	release, err := h.HoldLinkSwitch(ctx, mid)
	if err != nil {
		return s.EntryOwner(mid), err
	}
	defer release()
	s.moves.managers.RLock()
	defer s.moves.managers.RUnlock()
	s.devices.moving.Lock()
	defer s.devices.moving.Unlock()
	return s.moveMachineMoving(ctx, mid, to)
}

// moveMachineMoving performs one move while the roster move lock is held.
func (s *service[M, C]) moveMachineMoving(ctx context.Context, mid, to string) (from string, err error) {
	h := s.moveHost()
	d := &s.devices
	carrier := h.CarrierManager()
	if mc := s.KnownEntry(mid); mc != nil && mc.OwnerRequired && to == carrier {
		return s.EntryOwner(mid), errors.New("a dedicated local machine requires an explicit non-carrier manager")
	}
	if err := s.readOwnersMoving(ctx); err != nil {
		return s.MachineOwner(mid), err
	}
	if to != carrier && !h.KnownManager(ctx, to) {
		return s.EntryOwner(mid), fmt.Errorf("%w: %q", ErrUnknownManager, textfmt.Clip(to, 64))
	}
	from = s.EntryOwner(mid)
	if from == to {
		return from, nil
	}
	if err := h.CarryEngine(ctx, mid, from, to); err != nil {
		return from, err
	}
	if err := h.RetireShareMachine(ctx, mid); err != nil {
		return from, err
	}
	if s.KeptOwner(mid) != "" && s.ConfigEntry(mid) == nil {
		if err := s.moveKept(ctx, mid, from, to); err != nil {
			return from, err
		}
		s.handMachineEntry(mid, from, to)
		h.MachineHandedOver(mid, to)
		h.Logf("managers: [%s] moved from %s to %s", mid, from, to)
		return from, nil
	}
	if err := d.owners.Transfer(ctx, h.OwnerStore(), mid, to, carrier); err != nil {
		return from, err
	}
	d.mu.Lock()
	delete(d.putTried, mid)
	d.mu.Unlock()
	s.handMachineEntry(mid, from, to)
	h.MachineHandedOver(mid, to)
	h.Logf("managers: [%s] moved from %s to %s", mid, from, to)
	if h.KeepsList(from) {
		h.RemoveFromKeeper(ctx, from, mid)
	}
	if h.KeepsList(to) {
		go s.SettleOwnList(to)
	}
	return from, nil
}

// readOwnersMoving restores an unread ownership table while the move lock is held.
func (s *service[M, C]) readOwnersMoving(ctx context.Context) error {
	h := s.moveHost()
	if s.devices.owners.Ready() {
		return nil
	}
	if err := s.loadOwners(ctx, h); err != nil {
		return fmt.Errorf("%w: %v", ErrOwnersUnknown, err)
	}
	for _, mc := range s.KnownEntries() {
		if m := s.MachineByID(mc.ID); !isZero(m) && h.MachineOwnerOrCarrier(m) != s.EntryOwner(mc.ID) {
			h.MachineHandedOver(mc.ID, s.EntryOwner(mc.ID))
		}
	}
	return nil
}

// AddMachine checks ordinary additions against reservations in the same
// transaction that publishes the entry.
func (s *service[M, C]) AddMachine(mc *Entry, by string, admission Admission) error {
	s.devices.moving.Lock()
	defer s.devices.moving.Unlock()
	if s.ConfigEntry(mc.ID) == nil && s.ReservedOwner(mc.ID) != "" {
		return ErrOwnershipReserved
	}
	return s.publishMachine(mc, by, admission)
}

func (s *service[M, C]) publishMachine(mc *Entry, by string, admission Admission) error {
	h := s.moveHost()
	exists := s.KnownEntry(mc.ID) != nil
	if err := admission.PrepareMachineAdd(mc); err != nil {
		return err
	}
	target := cmp.Or(s.ReservedOwner(mc.ID), h.CarrierManager())
	if !exists && h.KeepsList(target) {
		keeper := s.host.(KeptHost[M])
		entry, err := keeper.MarshalEntry(*mc)
		if err != nil {
			return err
		}
		err = s.putKept(context.Background(), target, mc.ID, entry)
		if err == nil {
			h.Logf("%s: machine %q (%s) added to %s's own list", by, mc.ID, mc.Kind, target)
			live := s.host.(LiveHost)
			live.ClearLeaving(mc.ID)
			// Re-send the pending mark now that the keeper record is visible.
			live.DevicesConfigChanged()
			return nil
		}
		if !keeper.KeeperAway(err) {
			return err
		}
	}
	if err := admission.StageMachine(mc, by, exists); err != nil {
		return err
	}
	s.AddMachineLive(*mc)
	return nil
}

// AddMachineTo durably reserves a dedicated/manager-owned machine before its
// entry can become visible to any manager.
func (s *service[M, C]) AddMachineTo(ctx context.Context, mc *Entry, owner, by string, admission Admission) error {
	h := s.moveHost()
	if owner == "" || owner == h.CarrierManager() {
		return ErrInvalidManager
	}
	if mc.Kind == "local" {
		mc.OwnerRequired = true
	}
	s.moves.managers.RLock()
	defer s.moves.managers.RUnlock()
	d := &s.devices
	d.moving.Lock()
	defer d.moving.Unlock()
	if !h.KnownManager(ctx, owner) {
		return fmt.Errorf("%w: %q", ErrUnknownManager, owner)
	}
	store := h.OwnerStore()
	if store == nil {
		return ErrOwnerStoreUnavailable
	}
	if err := s.readOwnersMoving(ctx); err != nil {
		return err
	}
	if admission.MachineIDTaken(mc.ID) {
		return ErrMachineExists
	}
	return d.owners.ReserveAndPublish(ctx, store, mc.ID, owner, func() error { return s.publishMachine(mc, by, admission) })
}

// releaseDedicatedMachineMoving persists removal before Hub revokes the manager
// or makes the dedicated machine unavailable.
func (s *service[M, C]) releaseDedicatedMachineMoving(ctx context.Context, mid string) error {
	h := s.moveHost()
	store := h.OwnerStore()
	if store == nil {
		return ErrOwnersUnknown
	}
	if err := s.devices.owners.ReleaseDedicated(ctx, store, mid); err != nil {
		return err
	}
	h.MachineHandedOver(mid, assignment.Unavailable)
	return nil
}

func isZero[M comparable](m M) bool { var z M; return m == z }

var (
	ErrUnknownManager = errors.New("no such manager")
	ErrInvalidManager = errors.New("a machine added to a manager names one other than the carrier")
	ErrMachineExists  = errors.New("machine already exists")
)

// ReleaseManagerDedicatedMachines persists removal of every dedicated machine
// currently owned by owner before Hub revokes the manager identity.
func (s *service[M, C]) ReleaseManagerDedicatedMachines(ctx context.Context, owner string) error {
	d := &s.devices
	d.moving.Lock()
	defer d.moving.Unlock()
	relevant := false
	for _, mc := range s.ConfigEntries() {
		if mc.OwnerRequired {
			o := s.EntryOwner(mc.ID)
			if o == owner || o == assignment.Unavailable {
				relevant = true
				break
			}
		}
	}
	if !relevant {
		return nil
	}
	if err := s.readOwnersMoving(ctx); err != nil {
		return err
	}
	for _, mc := range s.ConfigEntries() {
		if mc.OwnerRequired && s.EntryOwner(mc.ID) == owner {
			if err := s.releaseDedicatedMachineMoving(ctx, mc.ID); err != nil {
				return err
			}
		}
	}
	return nil
}
