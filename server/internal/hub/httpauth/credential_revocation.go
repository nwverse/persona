package httpauth

import (
	"context"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/db"
)

// RevocationStore is the durable device-credential surface replacement and link dedup need.
type RevocationStore = revocationStore

type revocationStore interface {
	DeviceTokens(context.Context) ([]db.DeviceToken, error)
	RevokeDeviceToken(context.Context, string) (bool, error)
}

// RevocationDeps contains the host effects around the credential-owned revocation fence. Detach runs under the
// hub's connection-state lock and must only remove registrations and collect connections to close. Every other
// callback runs after that lock is released.
type RevocationDeps = revocationDeps

type revocationDeps struct {
	Store RevocationStore
	Logf  func(format string, args ...any)

	LinkSwitchUnderWay func(context.Context, string) (bool, error)
	SendRevocations    func()

	InvalidateSignedDevice   func(string)
	RevokeFederationIdentity func(string)
	PreviewDeviceRevoked     func(string)

	// NotifyManagers starts the best-effort manager revocation event after the connection-state lock is released.
	NotifyManagers func(string)
	// Detach removes connection/tool/ring registrations under h.mu and returns a closure that closes the collected
	// clients outside it, plus the number of clients collected.
	Detach func(id string) (closeClients func(), clients int)
	// CloseLinks closes link, peer and relayed connections and returns the number of closed connections.
	CloseLinks func(string) int
	// PeerUnpair finishes a peer pairing outside h.mu when id belongs to one.
	PeerUnpair  func(string)
	RevokePush  func(string)
	AfterDetach func()
}

func replaceableKind(kind string) bool {
	return kind == "web" || kind == "phone" || kind == "watch"
}

// RevokeSameKindToken revokes a live credential only when it has the same replaceable kind (web, phone or watch), so a
// client signing in again can retire its earlier credential without touching another kind or a computer's link.
func (c *credentials) RevokeSameKindToken(ctx context.Context, store RevocationStore, id, kind string) (bool, error) {
	if !replaceableKind(kind) {
		return false, nil
	}
	list, err := store.DeviceTokens(ctx)
	if err != nil {
		return false, err
	}
	i := slices.IndexFunc(list, func(t db.DeviceToken) bool { return t.ID == id })
	if i < 0 || list[i].Kind != kind || list[i].RevokedAt != nil {
		return false, nil
	}
	return store.RevokeDeviceToken(ctx, id)
}

// ReplaceDeviceToken retires the same-kind credential named by a new enrollment and returns its id when it did so.
func (c *credentials) ReplaceDeviceToken(ctx context.Context, d RevocationDeps, newID, kind, rawOld string) string {
	old := strings.TrimSpace(rawOld)
	if !replaceableKind(kind) || old == "" || old == newID {
		return ""
	}
	if ok, err := c.RevokeSameKindToken(ctx, d.Store, old, kind); err != nil {
		d.Logf("device token %s: replacing %s: %v", newID, old, err)
		return ""
	} else if ok {
		c.RevokeCredential(old, d)
		d.SendRevocations()
		d.Logf("device token %s replaces %s", newID, old)
		return old
	}
	return ""
}

// RevokeOtherLinkTokens revokes earlier live Persona Link credentials bound to the same machine_id so re-pairing a
// computer does not leave stale link rows behind (#15634). It does not run while a link switch is under way so
// rollback revokes only the switch's own credential. An uncertain switch state fails closed.
func (c *credentials) RevokeOtherLinkTokens(ctx context.Context, d RevocationDeps, machine, keepID string) {
	if machine == "" || d.Store == nil {
		return
	}
	if busy, err := d.LinkSwitchUnderWay(ctx, machine); err != nil || busy {
		if err != nil {
			d.Logf("device token %s: checking link switch for %s: %v", keepID, machine, err)
		}
		return
	}
	list, err := d.Store.DeviceTokens(ctx)
	if err != nil {
		d.Logf("device token %s: listing link tokens for %s: %v", keepID, machine, err)
		return
	}
	revokedAny := false
	for _, t := range list {
		if t.Kind != "link" || t.MachineID != machine || t.ID == keepID || t.RevokedAt != nil {
			continue
		}
		if ok, err := d.Store.RevokeDeviceToken(ctx, t.ID); err != nil {
			d.Logf("device token %s: revoking superseded link %s: %v", keepID, t.ID, err)
		} else if ok {
			c.RevokeCredential(t.ID, d)
			revokedAny = true
			d.Logf("device token %s replaces link %s for machine %s", keepID, t.ID, machine)
		}
	}
	if revokedAny {
		d.SendRevocations()
	}
}

// RevokeCredential forgets a device's cached lookups, clears derived grants, removes its live connections, stops its
// pushes and tells managers to fail queued messages. Durable revocation, when required, has already succeeded before
// this post-processing runs.
func (c *credentials) RevokeCredential(id string, d RevocationDeps) {
	// 1. The cache lock is released before the external actions and h.mu below.
	c.DeviceCache.Revoke(id)
	// 2. Signed links, federation identities and preview grants are invalidated.
	d.InvalidateSignedDevice(id)
	d.RevokeFederationIdentity(id)
	d.PreviewDeviceRevoked(id)
	// 3. h.mu only removes connection/tool/ring registrations. No close, DB, manager or push work under it.
	closeClients, clients := d.Detach(id)
	// 4. Connection closures and relay cleanup run after h.mu is released.
	d.AfterDetach()
	closeClients()
	links := d.CloseLinks(id)
	d.PeerUnpair(id)
	// 5. Managers and push services learn about the revocation outside h.mu.
	d.NotifyManagers(id)
	d.RevokePush(id)
	d.Logf("device token %s revoked (%d connections closed)", id, clients+links)
}
