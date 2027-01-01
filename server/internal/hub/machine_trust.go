package hub

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/federation"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/hub/machinecards/trust"
	"github.com/nwverse/persona/server/internal/hub/machineremove"
	"github.com/nwverse/persona/server/internal/wireids"
)

func (h *Hub) machineAccess() trust.Access {
	return trust.NewAccess(&h.trust.State, &h.trust.revocations, h.machineUIDOf)
}

func (h *Hub) machineTrust() trust.Service[*Machine, *busConn] {
	ts, _ := h.store.(trust.Store)
	cr, _ := h.store.(trust.CredentialRevoker)
	var dir string
	if h.cfg != nil {
		dir = h.cfg.dir
	}
	return trust.New(h.machineAccess(), h.reg(), ts, cr, h, dir)
}

func (h *Hub) machineRevocations() trust.Revocations {
	rs, _ := h.store.(trust.RevokeStore)
	cr, _ := h.store.(trust.CredentialRevoker)
	return trust.NewRevocations(&h.trust.revocations, rs, cr, h.centerStore())
}

func (h *Hub) CloseCredential(id string) { h.devtok.devices.RevokeCredential(id, h.revocationDeps()) }

func (h *Hub) expiryPermit() func() {
	if h.admin.dr.Quarantined() || !h.quiesce.begin() {
		return nil
	}
	return h.quiesce.end
}

func (h *Hub) isMachineRevoked(id wireids.MachineID, uid devicewire.NodeUID) bool {
	return h != nil && h.machineAccess().Revoked(id, uid)
}

func (h *Hub) machineUIDOf(id wireids.MachineID) devicewire.NodeUID {
	return trust.ResolveUID(h.reg(), id, h.MachineID, (*Machine).nodeUID)
}

func (h *Hub) machinesWithUID(uid devicewire.NodeUID) []wireids.MachineID {
	return trust.MachinesWithUID(h.reg(), uid, h.MachineID, (*Machine).nodeUID)
}

func (m *Machine) nodeUID() devicewire.NodeUID {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.info.MachineUID != "" {
		return devicewire.NodeUID(m.info.MachineUID)
	}
	if m.snap != nil && m.snap.MachineUID != "" {
		return devicewire.NodeUID(m.snap.MachineUID)
	}
	return ""
}

func (h *Hub) notifyManagersRevoke(ctx context.Context, id wireids.MachineID, uid devicewire.NodeUID, reason string) {
	req := devicewire.RevokeMachineRequest{MachineID: id, MachineUID: uid, Reason: reason}
	var wg sync.WaitGroup
	for _, p := range h.busRoster() {
		if p.Role != bus.RoleManager {
			continue
		}
		wg.Add(1)
		go func(mgrID string) {
			defer wg.Done()
			mctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			_, _ = buswire.Call(mctx, h.managerCaller(mgrID), devicewire.RevokeMachineMethod, req)
		}(p.ID)
	}
	wg.Wait()
	h.pushDevicesConfigForce()
}

func (h *Hub) syncCenterMachineRevocations(rec *federation.Record) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	machineremove.SyncFromCenter(ctx, revokePort{h}, rec.Epoch, rec.Rev, rec.RevokedEntries, rec.RevokedMachines, rec.RevokedNodeUIDs)
}

func (p principal) machineCaller() httpauth.MachineTrustCaller {
	return trust.Caller(p.ID, p.Role, p.PairHash)
}

func (h *Hub) machineTrustRoutes(api *http.ServeMux) {
	s := h.machineTrust()
	httpauth.RegisterMachineTrustRoutes(api, httpauth.MachineTrustDeps{
		Caller:        func(r *http.Request) httpauth.MachineTrustCaller { return principalOf(r.Context()).machineCaller() },
		IsRevoked:     h.machineAccess().RevokedID,
		Confirm:       s.Confirm,
		Reject:        s.Reject,
		LocalMachine:  func(id string) bool { return h.reg().MachineByID(id) != nil },
		KnownEntry:    func(id string) bool { return h.reg().KnownEntry(id) != nil },
		ErrNotPending: trust.ErrNotPending,
		ErrKeeperAway: errKeeperAway,
	})
}
