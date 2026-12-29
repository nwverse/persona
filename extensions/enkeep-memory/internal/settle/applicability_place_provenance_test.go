package settle

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestClaimGroupInputUnverifiedCoordsDoNotBindAgentPlace(t *testing.T) {
	tests := []struct {
		name       string
		verified   bool
		stalePF    bool
		oneOff     bool
		wantPlace  TriState
		wantPerson bool
	}{
		{name: "role user with unverified speaker", wantPlace: TriUnstated},
		{name: "stale person fact cannot widen", stalePF: true, wantPlace: TriUnstated},
		{name: "one-off reach cannot narrow", oneOff: true, wantPlace: TriUnstated},
		{name: "verified owner unchanged", verified: true, wantPlace: TriUnlimited, wantPerson: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ev := entry.Evidence{
				Source: entry.SrcAgent, Ref: "agents/synthetic-session", Day: "2026-12-01",
				Role: "user", Speaker: "来源待核",
			}
			if tc.verified {
				ev.Speaker = ""
				ev.Who = entry.WhoSelf
				ev.Authority = entry.AuthDirectSelfStatement
				ev.SessionClass = entry.SessionDirectHuman
				ev.Quote = "synthetic direct owner statement"
			}
			e := &entry.Entry{
				ID: "u-synthetic", Facet: entry.Persona, Type: "current_work",
				Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "project-alpha"}},
				Evidence: []entry.Evidence{ev},
			}
			if tc.oneOff {
				e.Leverage = &entry.Leverage{Reach: entry.ReachOneOff}
			}
			r := ReadEntryClaims(e, nil, "", ClaimsContext{
				ID: e.ID, KnownProjects: []string{"Project-Alpha"}, PersonFact: tc.stalePF,
			})
			if len(r.Groups) != 1 {
				t.Fatalf("groups = %d, want 1", len(r.Groups))
			}
			g := r.Groups[0]
			if g.Input.PersonFact != tc.wantPerson {
				t.Fatalf("person_fact = %v, want %v", g.Input.PersonFact, tc.wantPerson)
			}
			if g.App.Place.Value != tc.wantPlace || len(g.App.Place.LimitedTo) != 0 {
				t.Fatalf("place = %q limited=%+v used=%+v, want %q without limits",
					g.App.Place.Value, g.App.Place.LimitedTo, g.App.Place.UsedAt, tc.wantPlace)
			}
		})
	}
}

func TestClaimGroupInputLegacyUnknownKDDoesNotReplaceEvidence(t *testing.T) {
	for _, verified := range []bool{false, true} {
		name := "unverified stays excluded"
		if verified {
			name = "available verified evidence is recomputed"
		}
		t.Run(name, func(t *testing.T) {
			ev := entry.Evidence{
				Source: entry.SrcAgent, Ref: "agents/synthetic-session", Day: "2026-12-01",
				Role: "user", Speaker: "来源待核",
			}
			if verified {
				ev.Speaker = ""
				ev.Who = entry.WhoSelf
				ev.Authority = entry.AuthDirectSelfStatement
				ev.SessionClass = entry.SessionDirectHuman
			}
			e := &entry.Entry{
				ID: "u-synthetic-old", Facet: entry.Persona, Type: "current_work",
				Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "project-alpha"}},
				Evidence: []entry.Evidence{ev},
			}
			claims, err := entry.LegacyClaims(e, "")
			if err != nil {
				t.Fatal(err)
			}
			g := claims.G[0]
			g.K.D = true
			for i := range g.P {
				g.P[i].Ow = 0
			}
			in := ClaimGroupInput(g, ClaimsContext{
				ID: e.ID, KnownProjects: []string{"Project-Alpha"}, CurrentEntry: e,
			})
			app := ComputeApplicability(in)
			if !verified && (app.Place.Value != TriUnstated || len(app.Place.LimitedTo) != 0) {
				t.Fatalf("K.D promoted unverified old group: %+v", app.Place)
			}
			if verified && (app.Place.Value != TriLimited || len(app.Place.LimitedTo) != 1) {
				t.Fatalf("verified old evidence was not recomputed: %+v", app.Place)
			}
		})
	}
}

func TestClaimGroupInputLegacyRefRequiresEveryRowVerified(t *testing.T) {
	owner := entry.Evidence{
		Source: entry.SrcAgent, Ref: "agents/synthetic-session", Day: "2026-12-01", N: 1,
		Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement,
		SessionClass: entry.SessionDirectHuman,
	}
	unverified := owner
	unverified.N = 2
	unverified.Who = ""
	unverified.Authority = ""
	unverified.Speaker = "来源待核"
	e := &entry.Entry{
		ID: "u-synthetic-mixed-ref", Facet: entry.Persona, Type: "current_work",
		Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "project-alpha"}},
		Evidence: []entry.Evidence{owner, unverified},
	}
	claims, err := entry.LegacyClaims(e, "")
	if err != nil {
		t.Fatal(err)
	}
	g := claims.G[0]
	for i := range g.P {
		g.P[i].Ow = 0
	}
	in := ClaimGroupInput(g, ClaimsContext{
		ID: e.ID, KnownProjects: []string{"Project-Alpha"}, CurrentEntry: e,
	})
	app := ComputeApplicability(in)
	if app.Place.Value != TriUnstated || len(app.Place.LimitedTo) != 0 {
		t.Fatalf("one owner row promoted a mixed session coordinate: %+v", app.Place)
	}
}
