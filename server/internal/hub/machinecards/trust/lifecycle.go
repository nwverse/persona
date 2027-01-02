package trust

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/hub/machinecards/registry"
	"github.com/nwverse/persona/server/internal/hub/machinecards/trust/truststore"
	"github.com/nwverse/persona/server/internal/i18n"
)

// pendingFor is how long a computer may wait to be confirmed.
const pendingFor = 24 * time.Hour

// trustSweepEvery is how often the computers that waited too long are looked for.
const trustSweepEvery = 10 * time.Minute

// RetryEvery is how often the pending computers are read again while the store has not answered.
const RetryEvery = 5 * time.Second

// Store is the store's side of it (truststore.Store has it; a store without it has no pending computers).
type Store interface {
	PendingMachines(ctx context.Context) ([]truststore.PendingMachine, error)
	SetMachinePending(ctx context.Context, id, actor string) error
	ConfirmMachine(ctx context.Context, id string) (bool, error)
	ForgetMachineTrust(ctx context.Context, id string) error
	CredentialRevoker
	AddMachineAudit(ctx context.Context, machine, action, actor string, detail json.RawMessage) error
}

// CredentialRevoker revokes a computer's Persona Link (truststore.Store has it): its credentials, and its pairing codes
// not used yet. The ids of the credentials revoked.
type CredentialRevoker interface {
	RevokeMachineCredentials(ctx context.Context, machine string) ([]string, error)
}

// Effects are the hub-local consequences of an enrollment change.
type Effects interface {
	RetireShareMachine(context.Context, string) error
	CloseCredential(string)
	DevicesConfigChanged()
	BroadcastMachines()
	Logf(string, ...any)
}

// Service works with the hub's existing state, credential store and registry.
// Stores are optional independently (some stores keep credentials only).
type Service[M, C comparable] struct {
	access  Access
	reg     *registry.Service[M, C]
	store   Store
	creds   CredentialRevoker
	effects Effects
	dir     string
}

func New[M, C comparable](access Access, reg *registry.Service[M, C], store Store, creds CredentialRevoker, effects Effects, dir string) Service[M, C] {
	return Service[M, C]{access, reg, store, creds, effects, dir}
}

// NewFromRaw resolves optional trust.Store and CredentialRevoker capabilities from raw via truststore.Resolve.
func NewFromRaw[M, C comparable](access Access, reg *registry.Service[M, C], raw any, effects Effects, dir string) Service[M, C] {
	ts, _ := truststore.Resolve[Store](raw)
	cr, _ := truststore.Resolve[CredentialRevoker](raw)
	return New(access, reg, ts, cr, effects, dir)
}

// Load reads pending computers before links connect and on retry after a failed read.
func (s Service[M, C]) Load(ctx context.Context) bool {
	if s.store == nil {
		return true
	}
	t := s.access.state
	recovered, err := t.Load(ctx, s.store.PendingMachines)
	if err != nil {
		s.effects.Logf("machines: the pending computers: %v", err)
		return false
	}
	s.effects.DevicesConfigChanged()
	if recovered {
		s.effects.Logf("machines: the pending computers read again (%d)", len(t.PendingIDs()))
		s.effects.BroadcastMachines()
	}
	return true
}

// Register persists pending before a new computer can appear in any list.
func (s Service[M, C]) Register(ctx context.Context, id, actor string) error {
	if s.store == nil {
		return errors.New("no database")
	}
	if err := s.store.SetMachinePending(ctx, id, actor); err != nil {
		return err
	}
	s.access.state.mark(id, time.Now())
	s.effects.DevicesConfigChanged()
	s.Audit(ctx, id, "pending", actor, nil)
	s.effects.BroadcastMachines()
	return nil
}

// registerAndPublish compensates a failed publication even after the caller
// disconnects. As before, a failed cleanup leaves the row for the next load.
func (s Service[M, C]) registerAndPublish(ctx context.Context, id, actor string, publish func() error) error {
	if err := s.Register(ctx, id, actor); err != nil {
		return err
	}
	if err := publish(); err != nil {
		if ferr := s.store.ForgetMachineTrust(context.WithoutCancel(ctx), id); ferr != nil {
			s.effects.Logf("[%s] could not be added, and its pending row stays: %v", id, ferr)
		}
		s.clearPending(id)
		return err
	}
	return nil
}

func (s Service[M, C]) clearPending(id string) {
	s.access.state.clear(id)
	s.effects.DevicesConfigChanged()
}

func (s Service[M, C]) Confirm(ctx context.Context, id, actor string) (bool, error) {
	if s.store == nil {
		return false, nil
	}
	defer s.access.state.beginChange()()
	ok, err := s.store.ConfirmMachine(ctx, id)
	if err != nil || !ok {
		return false, err
	}
	s.clearPending(id)
	s.Audit(ctx, id, "confirm", actor, nil)
	s.effects.Logf("[%s] confirmed by %s", id, actor)
	s.effects.BroadcastMachines()
	return true, nil
}

var ErrNotPending = i18n.Err("hub-machine_trust.not_pending")

// Reject removes a pending entry before retiring credentials. Ordinary
// removal has a different order and belongs to machineremove.Remove.
func (s Service[M, C]) Reject(ctx context.Context, id, actor, action string) error {
	if s.store == nil {
		return ErrNotPending
	}
	t := s.access.state
	defer t.beginChange()()
	if !t.Pending(id) {
		return ErrNotPending
	}
	// After ForgetMachineTrust there is no row, the state of a confirmed
	// computer. Keep the machine out until its manager lets it go.
	t.MarkLeaving(id)
	kept, err := s.reg.RemoveKeptMachine(ctx, id)
	if !kept && s.dir != "" {
		_, err = httpauth.RemoveMachineEntry(s.dir, id)
	}
	if err != nil {
		t.ClearLeaving(id)
		return err
	}
	if !kept {
		s.reg.ClearKept(ctx, id)
		s.reg.RemoveMachineLive(id)
	}
	revoked, err := s.retirePending(ctx, id)
	if err != nil {
		return err
	}
	detail, _ := json.Marshal(map[string]any{"credentials_revoked": revoked})
	s.Audit(ctx, id, action, actor, detail)
	s.effects.Logf("[%s] %s by %s: removed", id, action, actor)
	s.effects.BroadcastMachines()
	return nil
}

// On failure the pending row and local block survive for the next attempt.
func (s Service[M, C]) retirePending(ctx context.Context, id string) (int, error) {
	revoked, err := s.RevokeComputer(ctx, id)
	if err != nil {
		return 0, err
	}
	if err := s.store.ForgetMachineTrust(ctx, id); err != nil {
		return 0, err
	}
	s.clearPending(id)
	return revoked, nil
}

// DropPending is called under the registry's manager-removal transaction.
// Never wait for a rejection here. It may itself be waiting for the registry.
func (s Service[M, C]) DropPending(ctx context.Context, id, why string) {
	if s.store == nil || !s.access.state.Pending(id) {
		return
	}
	revoked, err := s.retirePending(ctx, id)
	if err != nil {
		s.effects.Logf("[%s] %s, but it still waits to be confirmed: %v", id, why, err)
		return
	}
	detail, _ := json.Marshal(map[string]any{"credentials_revoked": revoked, "why": why})
	s.Audit(ctx, id, "remove", "hub", detail)
	s.effects.BroadcastMachines()
}

func (s Service[M, C]) RevokeComputer(ctx context.Context, id string) (int, error) {
	if err := s.effects.RetireShareMachine(ctx, id); err != nil {
		return 0, err
	}
	if s.creds == nil {
		return 0, nil
	}
	return s.revokeCredentials(ctx, id)
}

func (s Service[M, C]) revokeCredentials(ctx context.Context, id string) (int, error) {
	revoked, err := s.creds.RevokeMachineCredentials(ctx, id)
	if err != nil {
		return 0, err
	}
	for _, cred := range revoked {
		s.effects.CloseCredential(cred)
	}
	return len(revoked), nil
}

// Audit logs a failure without undoing the change. Link switch uses the
// durable write directly because a failed audit must undo that switch.
func (s Service[M, C]) Audit(ctx context.Context, id, action, actor string, detail json.RawMessage) {
	if err := s.writeAudit(ctx, id, action, actor, detail); err != nil {
		s.effects.Logf("[%s] audit %s: %v", id, action, err)
	}
}

func (s Service[M, C]) writeAudit(ctx context.Context, id, action, actor string, detail json.RawMessage) error {
	if s.store == nil {
		return nil
	}
	return s.store.AddMachineAudit(context.WithoutCancel(ctx), id, action, actor, detail)
}

// Sweep skips writes during a snapshot or disaster recovery quarantine.
func (s Service[M, C]) Sweep(ctx context.Context, now time.Time, permit func() func()) {
	for _, id := range s.access.state.due(now) {
		release := permit()
		if release == nil {
			return
		}
		err := s.Reject(ctx, id, "hub", "expire")
		release()
		if err != nil && !errors.Is(err, ErrNotPending) {
			s.effects.Logf("[%s] remove after waiting a day to be confirmed: %v", id, err)
		}
	}
}

func (s Service[M, C]) Run(ctx context.Context, permit func() func(), retryAssignments func(context.Context) bool) {
	for {
		wait := trustSweepEvery
		if s.access.state.Unknown() && !s.Load(ctx) {
			wait = RetryEvery
		} else {
			s.Sweep(ctx, time.Now(), permit)
		}
		if !retryAssignments(ctx) {
			wait = RetryEvery
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}
