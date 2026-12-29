package settle

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestClaimGroupInputUnverifiedCoordsDoNotBindPlace(t *testing.T) {
	coord := entry.ClaimCoord{
		S: entry.SrcAgent, RK: "agents", T: "agents/synthetic-session",
	}
	tests := []struct {
		name        string
		personFact  bool
		reach       string
		coord       entry.ClaimCoord
		wantPlace   TriState
		wantLimited int
	}{
		{name: "unverified without person fact", coord: coord, wantPlace: TriUnstated},
		{name: "stale person fact cannot widen", personFact: true, coord: coord, wantPlace: TriUnstated},
		{name: "one-off reach cannot narrow", reach: entry.ReachOneOff, coord: coord, wantPlace: TriUnstated},
		{
			name: "non-owner",
			coord: func() entry.ClaimCoord {
				c := coord
				c.Ro = "other"
				c.Au = "automated_dispatch"
				return c
			}(),
			wantPlace: TriUnstated,
		},
		{
			name: "verified owner unchanged",
			coord: func() entry.ClaimCoord {
				c := coord
				c.Ro = "user"
				c.Au = "direct_self_statement"
				c.Cls = "direct_human"
				return c
			}(),
			personFact:  true,
			wantPlace:   TriUnlimited,
			wantLimited: 0,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			g := entry.ClaimGroup{
				ID: "g1-synthetic",
				K: entry.ClaimKey{
					Ss: entry.ClaimLegacy, R: tc.reach,
					Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-alpha"}},
				},
				P: []entry.ClaimCoord{tc.coord},
			}
			ctx := ClaimsContext{
				ID:            "u-synthetic",
				KnownProjects: []string{"Project-Alpha"},
				PersonFact:    tc.personFact,
			}
			in := ClaimGroupInput(g, ctx)
			app := ComputeApplicability(in)
			if app.Place.Value != tc.wantPlace || len(app.Place.LimitedTo) != tc.wantLimited {
				t.Fatalf("place = %q limited=%+v used=%+v, want %q (%d limited)",
					app.Place.Value, app.Place.LimitedTo, app.Place.UsedAt, tc.wantPlace, tc.wantLimited)
			}
		})
	}
}
