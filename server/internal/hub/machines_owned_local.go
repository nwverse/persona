package hub

import (
	"context"
	"errors"
	"net/http"

	"github.com/nwverse/persona/server/internal/hub/machinecards/registry"
)

// addOwnedLocalMachine adds a dedicated local machine: only ever owner's, never the carrier's (OwnerRequired). It is
// exposed only through the authenticated admin machine endpoint.
func (h *Hub) addOwnedLocalMachine(ctx context.Context, mc *MachineConfig, owner string) error {
	if mc.Kind != "local" || owner == "" || owner == h.devicesOwner() {
		return refuseAdd(http.StatusBadRequest, "invalid_manager", errors.New("a local machine requires an explicit non-carrier manager"))
	}
	if owner == "" || owner == h.devicesOwner() {
		return refuseAdd(http.StatusBadRequest, "invalid_manager", errors.New("a machine added to a manager names one other than the carrier"))
	}
	return ownedAddError(h.reg().AddMachineTo(ctx, mc, owner, "admin"))
}

// addMachineTo adds mc as manager owner's (not the carrier) from the start: the owner is reserved durably before the
// entry can reach any manager. A crash between the writes leaves either an unused owner reservation or an entry with
// its owner already stored, never one the carrier ran first. A local machine is a dedicated one (OwnerRequired); any
// other is owner's as one moved to it is (moveMachine): owner offline, it waits in hub.json until owner connects. by
// is who added it, for the log.
func ownedAddError(err error) error {
	switch {
	case errors.Is(err, registry.ErrUnknownManager):
		return refuseAdd(http.StatusBadRequest, "no_manager", err)
	case errors.Is(err, registry.ErrOwnerStoreUnavailable):
		return refuseAdd(http.StatusServiceUnavailable, "ownership_unavailable", err)
	case errors.Is(err, registry.ErrMachineExists):
		return refuseAdd(http.StatusConflict, "exists", err)
	default:
		return err
	}
}
