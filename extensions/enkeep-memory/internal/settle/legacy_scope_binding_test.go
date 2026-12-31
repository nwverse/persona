package settle

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func legacyProjectTestInput() ApplicabilityInput {
	return ApplicabilityInput{
		Scopes:        []entry.Scope{{Kind: entry.ScopeProject, Name: "proj-alpha"}},
		KnownProjects: []string{"proj-alpha"},
	}
}

func TestLegacyProjectBindingReviewKinds(t *testing.T) {
	tests := []struct {
		name        string
		facet       string
		class       entry.MemoryClass
		origin      string
		ledger      bool
		wantLimited bool
	}{
		{name: "interaction-old", facet: string(entry.Interaction), origin: "daily/20@rules/5"},
		{name: "universal-old", facet: string(entry.Judgement), class: entry.ClassUniversalContract, origin: "consolidate/2"},
		{name: "ledger", ledger: true, origin: "extracted"},
		{name: "missing-origin-preserved", facet: string(entry.Interaction), wantLimited: true},
		{name: "new-extraction-preserved", facet: string(entry.Interaction), origin: "daily/21@rules/5", wantLimited: true},
		{name: "ops-runbook-preserved", facet: string(entry.Judgement), class: entry.ClassOpsRunbook, origin: "daily/18@rules/5", wantLimited: true},
		{name: "unclassified-preserved", facet: string(entry.Judgement), origin: "consolidate/2", wantLimited: true},
		{name: "people-preserved", facet: string(entry.People), class: entry.ClassEntityDossier, wantLimited: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := legacyProjectTestInput()
			in.ScopeFacet, in.ScopeMemoryClass = tc.facet, string(tc.class)
			in.ScopeOriginVersion, in.ScopeLedger = tc.origin, tc.ledger
			app := ComputeApplicability(in)
			if got := app.Place.Value == TriLimited; got != tc.wantLimited {
				t.Fatalf("limited=%v mode=%s places=%+v, want limited=%v", got, app.Place.Value, app.Place.LimitedTo, tc.wantLimited)
			}
		})
	}
}

func TestLegacyReachProjectUsesSameReview(t *testing.T) {
	in := legacyProjectTestInput()
	in.Scopes = nil
	in.Reach = entry.ReachProject
	in.Evidence = []entry.Evidence{{Source: "S8", Ref: "chats/synthetic", Workspace: "proj-alpha", Role: "user"}}
	in.ScopeFacet = string(entry.Interaction)
	in.ScopeOriginVersion = "daily/20@rules/5"
	if app := ComputeApplicability(in); app.Place.Value == TriLimited {
		t.Fatalf("old reach=project still bound: %+v", app.Place)
	}
	in.ScopeOriginVersion = "daily/22@rules/3"
	if app := ComputeApplicability(in); app.Place.Value != TriLimited {
		t.Fatalf("new reach=project was not preserved: %+v", app.Place)
	}
}

func TestApplicabilityFromEntryBindsScopeProvenance(t *testing.T) {
	e := &entry.Entry{
		ID: "i-synthetic", Facet: entry.Interaction, OriginVersion: "daily/20@rules/5",
		Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "proj-alpha"}},
	}
	in := ApplicabilityFromEntry(e, false, nil, []string{"proj-alpha"})
	if app := ComputeApplicability(in); app.Place.Value == TriLimited {
		t.Fatalf("direct old interaction remained limited: %+v", app.Place)
	}
	e.Facet, e.MemoryClassV06 = entry.People, entry.ClassEntityDossier
	in = ApplicabilityFromEntry(e, false, nil, []string{"proj-alpha"})
	if app := ComputeApplicability(in); app.Place.Value != TriLimited {
		t.Fatalf("person/entity scope was widened: %+v", app.Place)
	}
}

func TestColdMemberUsesCarrierClassification(t *testing.T) {
	group := entry.ClaimGroup{
		ID: "g1-synthetic",
		K:  entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "proj-alpha"}}},
	}
	cm := &entry.ColdClaimMember{ID: "j-synthetic", Groups: []entry.ClaimGroup{group}}
	ctx := ClaimsContext{ID: "j-parent", KnownProjects: []string{"proj-alpha"},
		ScopeEntry: &entry.Entry{Facet: entry.Judgement, MemoryClassV06: entry.ClassOpsRunbook, OriginVersion: "daily/18@rules/5"}}
	groups := readMember(ClaimsMember{ColdSummary: cm}, ctx, ClaimsSupersession)
	if len(groups) != 1 || groups[0].App.Place.Value != TriLimited {
		t.Fatalf("ops carrier was widened: %+v", groups)
	}
	ctx.ScopeEntry.MemoryClassV06 = entry.ClassUniversalContract
	ctx.ScopeEntry.OriginVersion = "consolidate/2"
	groups = readMember(ClaimsMember{ColdSummary: cm}, ctx, ClaimsSupersession)
	if len(groups) != 1 || groups[0].App.Place.Value == TriLimited {
		t.Fatalf("universal carrier remained limited: %+v", groups)
	}
	ctx.ScopeEntry = nil
	groups = readMember(ClaimsMember{ColdSummary: cm}, ctx, ClaimsSupersession)
	if len(groups) != 1 || groups[0].App.Place.Value != TriLimited {
		t.Fatalf("missing carrier classification must preserve binding: %+v", groups)
	}
	ctx.ID = "lr-synthetic"
	ctx.ScopeOriginVersion = "extracted"
	groups = readMember(ClaimsMember{ColdSummary: cm}, ctx, ClaimsSupersession)
	if len(groups) != 1 || groups[0].App.Place.Value == TriLimited {
		t.Fatalf("ledger carrier was not reviewed: %+v", groups)
	}
}
