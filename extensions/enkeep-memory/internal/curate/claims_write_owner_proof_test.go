package curate

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestClaimObservationsCarryPerRowOwnerProof(t *testing.T) {
	owner := entry.Evidence{
		Source: entry.SrcAgent, Ref: "agents/synthetic/session", Day: "2026-12-01",
		Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement,
		SessionClass: entry.SessionDirectHuman, Workspace: "project-alpha",
	}
	unverified := owner
	unverified.Who = ""
	unverified.Authority = ""
	unverified.SessionClass = ""
	unverified.Speaker = "来源待核"
	unverified.Workspace = "project-beta"

	e := &entry.Entry{
		ID: "u-synthetic", Facet: entry.Persona, Type: "current_work",
		Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "project-alpha"}},
		Evidence: []entry.Evidence{owner, unverified},
	}
	obs, rejected := buildClaimObservationsForEvidence(e, e.Evidence)
	if rejected || len(obs) != 1 {
		t.Fatalf("obs=%d rejected=%v", len(obs), rejected)
	}
	if len(obs[0].Rows) != 2 || obs[0].Rows[0].Ow != entry.ClaimOwnerVerified || obs[0].Rows[1].Ow != -1 {
		t.Fatalf("rows=%+v, want verified and unverified conclusions", obs[0].Rows)
	}
	c := entry.NewClaims()
	if _, err := c.Observe(obs[0]); err != nil {
		t.Fatal(err)
	}
	if len(c.G) != 1 || len(c.G[0].P) != 2 || !c.GroupsWellFormed() {
		t.Fatalf("claims=%+v, want two well-formed coordinates", c)
	}
}

func TestClaimObservationOrderDoesNotChangeOwnerCoordinates(t *testing.T) {
	mk := func(verified bool, n int) entry.Evidence {
		ev := entry.Evidence{
			Source: entry.SrcAgent, Ref: "agents/synthetic/session", Day: "2026-12-01", N: n,
			Role: "user", Speaker: "来源待核", Workspace: "project-alpha",
		}
		if verified {
			ev.Speaker = ""
			ev.Who = entry.WhoSelf
			ev.Authority = entry.AuthDirectSelfStatement
			ev.SessionClass = entry.SessionDirectHuman
		}
		return ev
	}
	a, b := mk(true, 1), mk(false, 2)
	for _, evs := range [][]entry.Evidence{{a, b}, {b, a}} {
		e := &entry.Entry{ID: "u-order", Evidence: evs}
		obs, _ := buildClaimObservationsForEvidence(e, evs)
		c := entry.NewClaims()
		if _, err := c.Observe(obs[0]); err != nil {
			t.Fatal(err)
		}
		if !c.GroupsWellFormed() {
			t.Fatalf("malformed claims: %+v", c.G[0])
		}
	}
}
