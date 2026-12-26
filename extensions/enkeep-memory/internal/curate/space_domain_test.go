package curate

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
)

func TestObserveSpaceDomainSingleSource(t *testing.T) {
	obs := schema.Observation{
		Facet: string(entry.World),
		Text:  "Keep quarterly notes in one folder.",
	}

	cases := []struct {
		name        string
		space       string
		spaceDomain string
		want        string
	}{
		{
			name:        "explicit life domain wins on custom space",
			space:       "custom-space",
			spaceDomain: entry.Life,
			want:        entry.Life,
		},
		{
			name:        "Hub work domain overrides exact life slug",
			space:       "life",
			spaceDomain: entry.Work,
			want:        entry.Work,
		},
		{
			name:        "Hub work domain overrides life-space slug",
			space:       "life-space",
			spaceDomain: entry.Work,
			want:        entry.Work,
		},
		{
			name:        "unset named non-life space defaults to work",
			space:       "team-ops",
			spaceDomain: entry.Work,
			want:        entry.Work,
		},
		{
			name:        "main space stays work default for plain world note",
			space:       "",
			spaceDomain: "",
			want:        entry.Work,
		},
		{
			name:        "old Hub without space_domain preserves legacy life slug fallback",
			space:       "life",
			spaceDomain: "",
			want:        entry.Life,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u := &Unit{
				Meta: kbsrc.Meta{
					Space:       tc.space,
					SpaceDomain: tc.spaceDomain,
				},
			}
			got := inferObservationDomain(u, entry.World, entry.SessionDirectHuman, obs)
			if got != tc.want {
				t.Fatalf("inferObservationDomain(space=%q, spaceDomain=%q) = %q, want %q", tc.space, tc.spaceDomain, got, tc.want)
			}
			evGot := resolvePrimaryDomainForEvent(u, []*entry.Entry{
				{Facet: entry.World, Text: obs.Text},
			})
			if evGot != tc.want {
				t.Fatalf("resolvePrimaryDomainForEvent(space=%q, spaceDomain=%q) = %q, want %q", tc.space, tc.spaceDomain, evGot, tc.want)
			}
		})
	}
}
