package trust

import (
	"errors"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/hub/machineremove"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Caller uses the authenticated role and pairing identity. A pairing code
// cannot act as the full device that requested it.
func Caller(id, role, pairHash string) httpauth.MachineTrustCaller {
	if id == "" {
		id = "master"
	}
	return httpauth.MachineTrustCaller{Actor: id, Allowed: role == httpauth.RoleFull && pairHash == ""}
}

// Access resolves aliases against the same book used by revocation and
// connection admission. A pending computer may connect but cannot run work.
type Access struct {
	state *State
	book  *machineremove.RevokeBook
	uid   func(wireids.MachineID) devicewire.NodeUID
}

func NewAccess(state *State, book *machineremove.RevokeBook, uid func(wireids.MachineID) devicewire.NodeUID) Access {
	return Access{state, book, uid}
}

func (a Access) Revoked(id wireids.MachineID, uid devicewire.NodeUID) bool {
	if uid == "" && id != "" {
		uid = a.uid(id)
	}
	return a.book.IsRevoked(id, uid)
}

func (a Access) RevokedID(id string) bool { return a.Revoked(wireids.MachineID(id), "") }

func (a Access) Blocked(id string) bool { return a.state.Untrusted(id) || a.RevokedID(id) }

// CheckPair checks the identities supplied by the caller before the route
// checks membership and TLS. Enrollment checks the resolved ID under the
// registry transaction, including IDs generated from a computer name.
func (a Access) CheckPair(machine string, add *httpauth.MachineAddRequest) *Refusal {
	if machine != "" && a.RevokedID(machine) {
		return revokedError()
	}
	if add != nil {
		if id := strings.TrimSpace(add.ID); id != "" && a.RevokedID(id) {
			return revokedError()
		}
	}
	return nil
}

// StartError preserves the route-specific pending explanation. Revocation
// wins if a computer is also waiting for confirmation.
func (a Access) StartError(id string, pending error) *Refusal {
	if a.RevokedID(id) {
		return revokedError()
	}
	if a.state.Untrusted(id) {
		return Refuse(http.StatusConflict, "machine_pending", pending)
	}
	return nil
}

func revokedError() *Refusal {
	return Refuse(http.StatusForbidden, "machine_revoked", errors.New("machine is revoked"))
}
