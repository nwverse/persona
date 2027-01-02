package hub

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/federation"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/hub/machinecards/trust"
	"github.com/nwverse/persona/server/internal/hub/machineremove"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Removing a computer (docs/protocol/protocol.md "Removing a computer"): the admin page (DELETE /api/v1/admin/machines/{id})
// and a signed-in full device (DELETE /api/v1/machines/{id}) share one removal, internal/hub/machineremove: member hubs
// that have the computer remove it first, its credentials are revoked, then its entry goes (hub.json: after a restart).
const featureMachineRemove = "machine_remove"

// machineRemoveDeps adapts the hub's principal, removal port, restart summary and revoke book to the component's
// device route. It carries no route literals; http.go mounts machineremove.RegisterDeviceRoutes directly.
func (h *Hub) machineRemoveDeps() machineremove.DeviceDeps {
	return machineremove.DeviceDeps{
		Actor: func(r *http.Request) (string, bool) {
			caller := principalOf(r.Context()).machineCaller()
			if !caller.Allowed {
				return "", false
			}
			return caller.Actor, true
		},
		Remove: func(ctx context.Context, id, actor, via string) ([]string, error) {
			return machineremove.Remove(ctx, removePort{h}, id, actor, via)
		},
		WriteRemoveError: writeAddMachineErr,
		PendingRestart: func(r *http.Request) machineremove.Restart {
			v := h.pendingRestart(h.requestLang(r))
			return machineremove.Restart{Required: v.Required, Reasons: v.Reasons}
		},
		Revoke: func(w http.ResponseWriter, r *http.Request, actor string) {
			httpauth.ServeMachineRevoke(w, r, h.machineRevokeDeps(), actor, "device")
		},
	}
}

// serveMachineRemove is the administrator mux's removal entry (admin.go): the admin component owns its route and
// calls this with its actor and "admin" via. The response envelope and error mapping live in machineremove.
func (h *Hub) serveMachineRemove(w http.ResponseWriter, r *http.Request, actor, via string) {
	machineremove.ServeRemove(w, r, h.machineRemoveDeps(), actor, via)
}

func (h *Hub) machineRevokeDeps() httpauth.MachineRevokeDeps {
	return httpauth.MachineRevokeDeps{
		Revoke: func(ctx context.Context, id wireids.MachineID, reason, actor, via string) (machineremove.RevokeResult, error) {
			return machineremove.RevokeMachine(ctx, revokePort{h}, id, "", reason, actor, via)
		},
		Unrevoke: func(ctx context.Context, id wireids.MachineID, actor, via string) (machineremove.UnrevokeResult, error) {
			return machineremove.UnrevokeMachine(ctx, revokePort{h}, id, actor, via)
		},
		List: h.machineRevocations().List,
	}
}

type revokePort struct{ *Hub }

func (p revokePort) Book() *machineremove.RevokeBook                    { return &p.trust.revocations }
func (p revokePort) ResolveUID(id wireids.MachineID) devicewire.NodeUID { return p.machineUIDOf(id) }
func (p revokePort) MachinesWithUID(u devicewire.NodeUID) []wireids.MachineID {
	return p.machinesWithUID(u)
}
func (p revokePort) RetireShare(ctx context.Context, id wireids.MachineID) error {
	return p.retireShareMachine(ctx, string(id))
}
func (p revokePort) RevokeCredential(id wireids.DeviceID) {
	p.devtok.devices.RevokeCredential(string(id), p.revocationDeps())
}
func (p revokePort) CloseMachineLinks(id wireids.MachineID) int { return p.closeMachineLinks(id) }
func (p revokePort) NotifyManagersRevoke(ctx context.Context, id wireids.MachineID, u devicewire.NodeUID, reason string) {
	p.notifyManagersRevoke(ctx, id, u, reason)
}
func (p revokePort) PushDevicesConfig() { p.pushDevicesConfigForce() }
func (p revokePort) BroadcastChanged()  { p.broadcastMachines() }
func (p revokePort) Audit(ctx context.Context, id wireids.MachineID, action, actor string, d json.RawMessage) {
	p.machineTrust().Audit(ctx, string(id), action, actor, d)
}
func (p revokePort) Logf(f string, a ...any) { p.logf(f, a...) }
func (p revokePort) IsCenter() bool          { return p.peerComponent().IsCenter() }
func (p revokePort) Primary(id wireids.HubID) bool {
	return !p.peerComponent().IsCenter() && string(id) == p.peerComponent().CenterID()
}
func (p revokePort) CallMesh(ctx context.Context, hubID wireids.HubID, method string, params, out any) error {
	return p.peerComponent().MeshCall(ctx, string(hubID), method, params, out)
}
func (p revokePort) PersistRevoke(ctx context.Context, id wireids.MachineID, u devicewire.NodeUID, reason, actor string) (machineremove.RevocationRecord, []wireids.DeviceID, bool, bool, error) {
	return p.machineRevocations().PersistRevoke(ctx, id, u, reason, actor)
}
func (p revokePort) PersistUnrevoke(ctx context.Context, id wireids.MachineID) (bool, error) {
	return p.machineRevocations().PersistUnrevoke(ctx, id)
}
func (p revokePort) MemberTargets(id wireids.MachineID) []machineremove.MemberRevokeTarget {
	if !p.peerComponent().IsCenter() {
		return nil
	}
	byHub := map[wireids.HubID]machineremove.MemberRevokeTarget{}
	self := p.hubID()
	v := p.topologyView()
	if m := p.reg().MachineByID(string(id)); m != nil {
		for _, pi := range p.pathInfos(m) {
			if pi.Via == "hub" && pi.HubID != "" && pi.HubID != self {
				hid := wireids.HubID(pi.HubID)
				byHub[hid] = machineremove.MemberRevokeTarget{HubID: hid, MachineID: wireids.MachineID(pi.ID), Online: v.Reachable(pi.HubID)}
			}
		}
	}
	for _, hid := range p.peerComponent().MemberAndPeerHubIDs(self) {
		whid := wireids.HubID(hid)
		if _, ok := byHub[whid]; !ok {
			byHub[whid] = machineremove.MemberRevokeTarget{HubID: whid, Online: v.Reachable(hid)}
		}
	}
	out := make([]machineremove.MemberRevokeTarget, 0, len(byHub))
	for _, t := range byHub {
		out = append(out, t)
	}
	return out
}

// removePort is the hub as a removal sees it (machineremove.Port): its own parts of one, and the mesh.
type removePort struct{ *Hub }

func (p removePort) HoldLinkSwitch(ctx context.Context, id string) (func(), error) {
	return p.holdLinkSwitch(ctx, id)
}
func (p removePort) Pending(id string) bool { return p.trust.Pending(id) }
func (p removePort) Reject(ctx context.Context, id, actor string) error {
	return p.machineTrust().Reject(ctx, id, actor, "remove")
}
func (p removePort) KeeperAway(err error) bool { return errors.Is(err, errKeeperAway) }
func (p removePort) NotPending(err error) bool { return errors.Is(err, trust.ErrNotPending) }
func (p removePort) Revoke(ctx context.Context, id string) (int, error) {
	return p.machineTrust().RevokeComputer(ctx, id)
}
func (p removePort) RemoveKept(ctx context.Context, id string) (bool, error) {
	return p.reg().RemoveKeptMachine(ctx, id)
}
func (p removePort) KeeperRefusal(err error) (int, string) { return keeperErr(err) }
func (p removePort) RemoveEntry(id string) (bool, error) {
	return httpauth.RemoveMachineEntry(p.cfg.dir, id)
}
func (p removePort) ClearKept(ctx context.Context, id string) { p.reg().ClearKept(ctx, id) }
func (p removePort) Gone(id string)                           { p.machineGone(id) }
func (p removePort) Audit(ctx context.Context, id, actor string, detail json.RawMessage) {
	p.machineTrust().Audit(ctx, id, "remove", actor, detail)
}
func (p removePort) Logf(format string, args ...any) { p.logf(format, args...) }
func (p removePort) Lang() i18n.Lang                 { return p.userLang() }
func (p removePort) Refuse(status int, code string, err error) error {
	return trust.Refuse(status, code, err)
}
func (p removePort) MemberPaths(id string) (string, []pathInfo) {
	if m := p.reg().MachineByID(id); p.peerComponent().IsCenter() && m != nil && m.cfg.ID == id {
		return p.hubID(), p.pathInfos(m)
	}
	return "", nil
}
func (p removePort) Call(ctx context.Context, hubID, method string, params, out any) error {
	return p.peerComponent().MeshCall(ctx, hubID, method, params, out)
}
func (p removePort) Unreachable() error          { return federation.ErrHubUnreachable }
func (p removePort) HubName(hubID string) string { return cmp.Or(p.hubNameOf(hubID), shortID(hubID)) }
func (p removePort) Lists(hubID, machineID string) bool {
	rec := p.peerComponent().RecordOf(hubID)
	return rec != nil && slices.ContainsFunc(rec.Machines, func(rm federation.RecMachine) bool { return rm.ID == machineID })
}
func (p removePort) Primary(hubID string) bool {
	return !p.peerComponent().IsCenter() && hubID == p.peerComponent().CenterID()
}
