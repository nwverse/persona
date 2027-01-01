package hub

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub/extterminal"
)

type extensionPairing struct{ h *Hub }

func (p extensionPairing) IsMember() bool       { return p.h.peerComponent().IsMember() }
func (p extensionPairing) StoreAvailable() bool { return p.h.store != nil }
func (p extensionPairing) LinkPairable() bool   { return p.h.linkPairable() }
func (p extensionPairing) NewMachineCode(ctx context.Context, id string) (string, time.Time, error) {
	code, err := p.h.newPairCode(ctx, id)
	if err != nil {
		return "", time.Time{}, err
	}
	return code.PairURL, code.ExpiresAt, nil
}
func (p extensionPairing) NotifyExtensionCode(actor, extID, id string) {
	p.h.notifyComputerCode(principal{ID: actor, Name: extID, Role: "extension", Extension: extID}, id)
}
func (p extensionPairing) ComputerInstall(url string) map[string]string {
	return p.h.computerInstall(url)
}

// execMachines is what machines.exec (hub/extterminal) reads of this hub's computers.
func (h *Hub) execMachines() extterminal.Machines {
	// The pending gate also covers unknown and leaving. The bus rejects
	// revoked computers separately so the caller retains machine_revoked.
	return extterminal.NewMachines(h.reg().EntryOwnerKnown, h.trust.Untrusted, func(id string) (extterminal.Machine, bool) {
		m := h.reg().MachineByID(id)
		if m == nil {
			return extterminal.Machine{}, false
		}
		return extterminal.NewMachine(m.cfg.ID, m.isOnline(), m.hasCapability, m.call), true
	})
}

// extTerminalCall hands a client's extension terminal frame to its manager (hub/extterminal).
func (h *Hub) extTerminalCall(c *client) extterminal.Call {
	return func(ctx context.Context, manager string, env extwire.ExtTerminalClientEnvelope) error {
		_, err := buswire.Call(ctx, h.managerCaller(manager), extwire.ExtTerminalMethod, extwire.ExtTerminalCall{Who: h.uiPrincipal(c), Envelope: env})
		return err
	}
}

// A manager's frame for one connection: queued there only, never broadcast or kept for replay.
func init() {
	handleBusEvent(extwire.EventExtTerminal, func(h *Hub, bus *busConn, params json.RawMessage) {
		who, frame, ok := extterminal.Event(params, h.hubID(), bus.managerID())
		if !ok {
			return
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		for c := range h.clients {
			if p := h.uiPrincipal(c); p.Connection == who.Connection && p.Principal == who.Principal && c.role == roleFull && c.extTerm.Asked(bus.managerID()) {
				c.queue(frame)
				return
			}
		}
	})
}
