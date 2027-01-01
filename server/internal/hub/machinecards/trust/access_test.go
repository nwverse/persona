package trust

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/hub/machineremove"
	"github.com/nwverse/persona/server/internal/wireids"
	"pgregory.net/rapid"
)

type revokeRead struct {
	RevokeStore
	err error
}

func (r revokeRead) ListMachineRevocations(context.Context) ([]db.MachineRevocation, error) {
	return []db.MachineRevocation{{MachineID: "id", MachineUID: "node"}}, r.err
}

func TestRevocationReadAndAliases(t *testing.T) {
	var state State
	var book machineremove.RevokeBook
	access := NewAccess(&state, &book, func(id wireids.MachineID) devicewire.NodeUID {
		if id == "alias" {
			return "node"
		}
		return ""
	})
	store := &revokeRead{err: errWrite}
	revocations := NewRevocations(&book, store, nil, nil)
	if err := revocations.Load(t.Context()); !errors.Is(err, errWrite) || !access.Blocked("unrelated") || !access.Revoked("other", "other-node") {
		t.Fatalf("failed read admitted a machine: %v", err)
	}
	store.err = nil
	if err := revocations.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	if access.Blocked("unrelated") || !access.Blocked("id") || !access.Blocked("alias") || !access.Revoked("other", "node") {
		t.Fatal("revocation must apply by machine ID and by node UID")
	}
	state.mark("id", time.Now())
	if e := access.StartError("id", errWrite); e == nil || e.Status() != 403 || e.Code() != "machine_revoked" {
		t.Fatalf("revoked and pending: %v", e)
	}
	state.mark("new", time.Now())
	if e := access.StartError("new", errWrite); e == nil || e.Status() != 409 || e.Code() != "machine_pending" || !errors.Is(e, errWrite) || access.RevokedID("new") {
		t.Fatalf("pending may connect but cannot start: %v", e)
	}
}

func TestTrustCallerRequiresFullUnpairedIdentity(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		role := rapid.SampledFrom([]string{httpauth.RoleFull, "answer", "readonly", "extension", "manager", ""}).Draw(t, "role")
		pair := rapid.String().Draw(t, "pair")
		id := rapid.String().Draw(t, "id")
		caller := Caller(id, role, pair)
		if caller.Allowed != (role == httpauth.RoleFull && pair == "") || (id != "" && caller.Actor != id) || (id == "" && caller.Actor != "master") {
			t.Fatalf("unexpected trust caller %+v", caller)
		}
	})
}
