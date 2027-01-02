package trust

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/machinecards/registry"
	"github.com/nwverse/persona/server/internal/hub/machinecards/trust/truststore"
	"github.com/nwverse/persona/server/internal/hub/machineremove"
	"github.com/nwverse/persona/server/internal/wireids"
)

// RevokeStore is the optional compromised-node revocation persistence capability (db.DB has it).
type RevokeStore interface {
	RevokeMachine(ctx context.Context, machineID wireids.MachineID, machineUID devicewire.NodeUID, reason, revokedBy string) (db.MachineRevokeResult, error)
	UnrevokeMachine(ctx context.Context, machineID wireids.MachineID) (bool, error)
	ListMachineRevocations(ctx context.Context) ([]db.MachineRevocation, error)
	IsMachineRevoked(ctx context.Context, machineID wireids.MachineID, machineUID devicewire.NodeUID) (bool, error)
}

var _ RevokeStore = (*db.DB)(nil)

func dbRevocationsToBook(in []db.MachineRevocation) []machineremove.RevocationRecord {
	out := make([]machineremove.RevocationRecord, len(in))
	for i, r := range in {
		out[i] = machineremove.RevocationRecord{
			MachineID: r.MachineID, MachineUID: r.MachineUID, Reason: r.Reason, RevokedBy: r.RevokedBy, RevokedAt: r.RevokedAt,
		}
	}
	return out
}

// Revocations adapts the optional database operations to the one book
// that also admits links. There is no independent trust-side revocation set.
type Revocations struct {
	book       *machineremove.RevokeBook
	store      RevokeStore
	creds      CredentialRevoker
	connectors ConnectorDeletion
}

type ConnectorDeletion interface {
	DeleteConnectorCredential(ctx context.Context, machine string) (bool, error)
}

func NewRevocations(book *machineremove.RevokeBook, rs RevokeStore, creds CredentialRevoker, connectors ConnectorDeletion) Revocations {
	return Revocations{book, rs, creds, connectors}
}

// NewRevocationsFromRaw resolves RevokeStore and CredentialRevoker from raw.
func NewRevocationsFromRaw(book *machineremove.RevokeBook, raw any, connectors ConnectorDeletion) Revocations {
	rs, _ := raw.(RevokeStore)
	cr, _ := truststore.Resolve[CredentialRevoker](raw)
	return NewRevocations(book, rs, cr, connectors)
}

func (p Revocations) Load(ctx context.Context) error {
	if p.store == nil {
		return nil
	}
	list, err := p.List(ctx)
	return p.book.Load(list, err)
}

func (p Revocations) List(ctx context.Context) ([]machineremove.RevocationRecord, error) {
	if p.store == nil {
		return p.book.List(), nil
	}
	list, err := p.store.ListMachineRevocations(ctx)
	return dbRevocationsToBook(list), err
}

func (p Revocations) PersistRevoke(ctx context.Context, id wireids.MachineID, u devicewire.NodeUID, reason, actor string) (machineremove.RevocationRecord, []wireids.DeviceID, bool, bool, error) {
	if rs := p.store; rs != nil {
		res, err := rs.RevokeMachine(ctx, id, u, reason, actor)
		if err != nil {
			return machineremove.RevocationRecord{}, nil, false, false, err
		}
		return machineremove.RevocationRecord{
			MachineID: res.Record.MachineID, MachineUID: res.Record.MachineUID,
			Reason: res.Record.Reason, RevokedBy: res.Record.RevokedBy, RevokedAt: res.Record.RevokedAt,
		}, res.RevokedTokenIDs, res.ConnectorRevoked, res.AlreadyRevoked, nil
	}
	var creds []wireids.DeviceID
	if cr := p.creds; cr != nil {
		raw, err := cr.RevokeMachineCredentials(ctx, string(id))
		if err != nil {
			return machineremove.RevocationRecord{}, nil, false, false, err
		}
		for _, c := range raw {
			creds = append(creds, wireids.DeviceID(c))
		}
	}
	connRev := false
	if cs := p.connectors; cs != nil {
		var delErr error
		connRev, delErr = cs.DeleteConnectorCredential(ctx, string(id))
		if delErr != nil {
			return machineremove.RevocationRecord{}, nil, false, false, delErr
		}
	}
	already := p.book.IsRevoked(id, "")
	return machineremove.RevocationRecord{MachineID: id, MachineUID: u, Reason: reason, RevokedBy: actor, RevokedAt: time.Now().UTC()}, creds, connRev, already, nil
}

func (p Revocations) PersistUnrevoke(ctx context.Context, id wireids.MachineID) (bool, error) {
	if rs := p.store; rs != nil {
		return rs.UnrevokeMachine(ctx, id)
	}
	return p.book.IsRevoked(id, ""), nil
}

func ResolveUID[M, C comparable](r *registry.Service[M, C], id wireids.MachineID, machineID func(M) string, nodeUID func(M) devicewire.NodeUID) devicewire.NodeUID {
	var zero M
	if id == "" {
		return ""
	}
	if m := r.MachineByID(string(id)); m != zero {
		if uid := nodeUID(m); uid != "" {
			return uid
		}
	}
	for _, m := range r.MachinesNow() {
		if machineID(m) == string(id) {
			if uid := nodeUID(m); uid != "" {
				return uid
			}
		}
	}
	if uid := r.ReportedMachineUID(string(id)); uid != "" {
		return uid
	}
	return ""
}

func MachinesWithUID[M, C comparable](r *registry.Service[M, C], uid devicewire.NodeUID, machineID func(M) string, nodeUID func(M) devicewire.NodeUID) []wireids.MachineID {
	if uid == "" {
		return nil
	}
	seen := map[wireids.MachineID]bool{}
	var out []wireids.MachineID
	add := func(id wireids.MachineID) {
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	for _, m := range r.MachinesNow() {
		if nodeUID(m) == uid {
			add(wireids.MachineID(machineID(m)))
		}
	}
	r.AbsorbedAndReportedIDs(uid, func(id string) bool { return seen[wireids.MachineID(id)] }, func(id string) { add(wireids.MachineID(id)) })
	slices.Sort(out)
	return out
}
