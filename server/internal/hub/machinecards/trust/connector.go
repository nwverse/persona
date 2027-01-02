package trust

import (
	"context"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/hub/machinecards/registry"
	"github.com/nwverse/persona/server/internal/textfmt"
)

type ConnectorStore interface {
	ConnectorCredential(context.Context, string) (*db.ConnectorCredential, error)
	SaveConnectorCredential(context.Context, db.ConnectorCredential) error
}

type ConnectorIO interface {
	OpenToken(string) (string, error)
	SealToken(string) (string, error)
	Pair(context.Context, string, devicewire.PairConnector) (string, string, error)
}

type Connectors[M, C comparable] struct {
	access Access
	reg    *registry.Service[M, C]
	store  ConnectorStore
	io     ConnectorIO
}

func NewConnectors[M, C comparable](access Access, reg *registry.Service[M, C], store ConnectorStore, io ConnectorIO) Connectors[M, C] {
	return Connectors[M, C]{access, reg, store, io}
}

// Credential is a service machine's pin and credential, opened for the manager.
func (s Connectors[M, C]) Credential(ctx context.Context, caller C, machine string) (devicewire.ConnectorCred, error) {
	if err := s.reg.OwnsMachine(caller, machine); err != nil {
		return devicewire.ConnectorCred{}, err
	}
	if s.access.RevokedID(machine) {
		return devicewire.ConnectorCred{}, errors.New("machine is revoked")
	}
	cs := s.store
	if cs == nil {
		return devicewire.ConnectorCred{}, errors.New("no database")
	}
	row, err := cs.ConnectorCredential(ctx, machine)
	if err != nil {
		return devicewire.ConnectorCred{}, err
	}
	if row == nil {
		return devicewire.ConnectorCred{MachineID: machine}, nil
	}
	tok, err := s.io.OpenToken(row.Token)
	if err != nil {
		return devicewire.ConnectorCred{}, err
	}
	return devicewire.ConnectorCred{MachineID: machine, FP: row.FP, Token: tok, Version: row.Version}, nil
}

// Keep seals and keeps what pairing made.
func (s Connectors[M, C]) Keep(ctx context.Context, caller C, c devicewire.ConnectorCred) error {
	if err := s.reg.OwnsMachine(caller, c.MachineID); err != nil {
		return err
	}
	if s.access.RevokedID(c.MachineID) {
		return errors.New("machine is revoked")
	}
	cs := s.store
	if cs == nil {
		return errors.New("no database")
	}
	if mc := s.reg.KnownEntry(c.MachineID); mc == nil || mc.Kind != httpauth.KindService {
		// Pairing for an entry being added: it is written to hub.json right after.
		if mc != nil {
			return fmt.Errorf("%s is not of kind service", c.MachineID)
		}
	}
	sealed, err := s.io.SealToken(c.Token)
	if err != nil {
		return err
	}
	return cs.SaveConnectorCredential(ctx, db.ConnectorCredential{MachineID: c.MachineID, FP: c.FP, Token: sealed,
		Version: textfmt.Clip(textfmt.OneLine(c.Version), 80)})
}

// Pair has the machine's manager (the carrier for one being added) pair a service machine's connector (the
// admin page); it keeps the credential (devices.connector_paired, its own machine's only).
func (s Connectors[M, C]) Pair(ctx context.Context, pairLink, id, address, proxyURL string) (string, string, error) {
	if s.access.RevokedID(id) {
		return "", "", errors.New("machine is revoked")
	}
	owner := s.reg.MachineOwner(id)
	return s.io.Pair(ctx, owner, devicewire.PairConnector{Link: pairLink, MachineID: id, Address: address, Proxy: proxyURL})
}
