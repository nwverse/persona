package settle

import (
	"reflect"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func legacyProjectTestInput() ApplicabilityInput {
	return ApplicabilityInput{
		Scopes:                []entry.Scope{{Kind: entry.ScopeProject, Name: "proj-alpha"}},
		KnownProjects:         []string{"proj-alpha"},
		legacyScopeReviewable: true,
	}
}

func TestLegacyScopeReviewableProtection(t *testing.T) {
	old := &entry.Entry{OriginVersion: "daily/20@rules/5"}
	tests := []struct {
		name string
		edit func(*entry.Entry)
		want bool
	}{
		{name: "old", want: true},
		{name: "pinned", edit: func(e *entry.Entry) { e.Pinned = true }},
		{name: "self-report", edit: func(e *entry.Entry) { e.Origin = entry.SelfReport }},
		{name: "onboarding", edit: func(e *entry.Entry) { e.Origin = entry.FromOnboarding }},
		{name: "seed-origin", edit: func(e *entry.Entry) { e.Origin = entry.Seed }},
		{name: "seed-record", edit: func(e *entry.Entry) { e.Seed = &entry.SeedInfo{ID: "seed"} }},
		{name: "user-edit", edit: func(e *entry.Entry) { e.User = &entry.UserEdit{Text: "owned"} }},
		{name: "user-right-verdict", edit: func(e *entry.Entry) {
			e.Verdicts = []entry.Verdict{{Mark: "right", By: "user"}}
		}},
		{name: "empty-origin", edit: func(e *entry.Entry) { e.OriginVersion = "" }},
		{name: "new-extraction", edit: func(e *entry.Entry) { e.OriginVersion = "daily/21@rules/5" }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := *old
			if tc.edit != nil {
				tc.edit(&e)
			}
			if got := LegacyScopeReviewable(&e, nil); got != tc.want {
				t.Fatalf("reviewable=%v, want %v", got, tc.want)
			}
		})
	}
	if LegacyScopeReviewable(nil, nil) {
		t.Fatal("nil entry must stay limited")
	}
	if LegacyScopeReviewable(old, &entry.SeedInfo{ID: "seed"}) {
		t.Fatal("external seed protection was ignored")
	}
}

func TestLegacyProjectAndReachReadSameBoolean(t *testing.T) {
	in := legacyProjectTestInput()
	if app := ComputeApplicability(in); app.Place.Value == TriLimited {
		t.Fatalf("reviewable project stayed limited: %+v", app.Place)
	}
	in.legacyScopeReviewable = false
	if app := ComputeApplicability(in); app.Place.Value != TriLimited {
		t.Fatalf("protected project was widened: %+v", app.Place)
	}
	in = legacyProjectTestInput()
	in.Scopes = nil
	in.Reach = entry.ReachProject
	in.Evidence = []entry.Evidence{{Source: "S8", Ref: "chats/synthetic", Workspace: "proj-alpha", Role: "user"}}
	if app := ComputeApplicability(in); app.Place.Value == TriLimited {
		t.Fatalf("reviewable reach=project stayed bound: %+v", app.Place)
	}
	in.legacyScopeReviewable = false
	if app := ComputeApplicability(in); app.Place.Value != TriLimited {
		t.Fatalf("protected reach=project was widened: %+v", app.Place)
	}
}

func TestExplicitProjectCorrectionStillNarrowsReviewedScope(t *testing.T) {
	in := legacyProjectTestInput()
	gamma := Place{System: SystemPersona, Project: "project-gamma"}
	in.Corrections = []ApplicabilityCorrection{
		{ID: "exclude-all", At: "2026-12-30", Type: ApplicabilityNotHere, Dimension: CorrectionDimensionPlace, All: true},
		{ID: "restore-gamma", At: "2026-12-30", Type: ApplicabilityHereToo, Dimension: CorrectionDimensionPlace, Place: &gamma},
	}
	app := ComputeApplicability(in)
	if !app.Place.ExcludeAll || app.Place.Value != TriLimited || len(app.Place.LimitedTo) != 1 ||
		app.Place.LimitedTo[0].Project != "project-gamma" {
		t.Fatalf("explicit HereToo narrowing was lost: %+v", app.Place)
	}
}

func TestHotMemberUsesTopLevelReviewAndOwnProtection(t *testing.T) {
	group := entry.ClaimGroup{K: entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "proj-alpha"}}}}
	claims := &entry.Claims{G: []entry.ClaimGroup{group}}
	member := &entry.Entry{ID: "i-old", OriginVersion: "daily/20@rules/5", Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "proj-alpha"}}}
	beforeScopes := append([]entry.Scope(nil), member.Scopes...)
	ctx := ClaimsContext{ID: "j-carrier", KnownProjects: []string{"proj-alpha"}, ReviewLegacyProjectScope: true}
	reading := readClaims(claims, ctx, false, member)
	if got := reading.Groups[0].App.Place.Value; got == TriLimited {
		t.Fatalf("old hot member remained limited: %+v", reading.Groups[0].App.Place)
	}
	if !reflect.DeepEqual(member.Scopes, beforeScopes) || member.OriginVersion != "daily/20@rules/5" {
		t.Fatal("read mutated persisted entry scope provenance")
	}
	member.Pinned = true
	reading = readClaims(claims, ctx, false, member)
	if got := reading.Groups[0].App.Place.Value; got != TriLimited {
		t.Fatalf("pinned hot member was widened: %+v", reading.Groups[0].App.Place)
	}
	ctx.ReviewLegacyProjectScope = false
	member.Pinned = false
	reading = readClaims(claims, ctx, false, member)
	if got := reading.Groups[0].App.Place.Value; got != TriLimited {
		t.Fatalf("top-level carrier gate was not fixed: %+v", reading.Groups[0].App.Place)
	}
}

func TestColdLookupOnlyForProjectScopedGroupsAndHotParity(t *testing.T) {
	projectGroup := entry.ClaimGroup{K: entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "proj-alpha"}}}}
	otherGroup := entry.ClaimGroup{}
	oldEntry := &entry.Entry{ID: "j-old", OriginVersion: "daily/20@rules/5"}
	for _, tc := range []struct {
		name      string
		group     entry.ClaimGroup
		wantCalls int
		limited   bool
	}{
		{name: "project", group: projectGroup, wantCalls: 1},
		{name: "no-project", group: otherGroup, wantCalls: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cm := &entry.ColdClaimMember{ID: "j-old", Groups: []entry.ClaimGroup{tc.group}}
			calls := 0
			ctx := ClaimsContext{ID: "j-carrier", KnownProjects: []string{"proj-alpha"}, ReviewLegacyProjectScope: true,
				ColdEntryLookup: func(id string) *entry.Entry { calls++; return oldEntry }}
			groups := readColdClaimMember(cm, ctx, false, false)
			if calls != tc.wantCalls {
				t.Fatalf("cold lookup calls=%d, want %d", calls, tc.wantCalls)
			}
			if tc.name == "project" && groups[0].App.Place.Value == TriLimited {
				t.Fatalf("old cold project remained limited: %+v", groups[0].App.Place)
			}
			if tc.name == "no-project" && groups[0].Input.legacyScopeReviewable {
				t.Fatal("group without a project scope was marked reviewable")
			}
		})
	}

	cm := &entry.ColdClaimMember{ID: "j-old", Groups: []entry.ClaimGroup{projectGroup}}
	ctx := ClaimsContext{ID: "j-carrier", KnownProjects: []string{"proj-alpha"}, ReviewLegacyProjectScope: true,
		ColdEntryLookup: func(string) *entry.Entry { return oldEntry }}
	cold := readColdClaimMember(cm, ctx, false, false)
	hotClaims := &entry.Claims{G: []entry.ClaimGroup{projectGroup}}
	hot := readClaims(hotClaims, ctx, false, oldEntry)
	if cold[0].App.Place.Value != hot.Groups[0].App.Place.Value {
		t.Fatalf("hot/cold place differs: cold=%s hot=%s", cold[0].App.Place.Value, hot.Groups[0].App.Place.Value)
	}

	ctx.ColdEntryLookup = nil
	missing := readColdClaimMember(cm, ctx, false, false)
	if missing[0].App.Place.Value != TriLimited {
		t.Fatalf("missing cold lookup must preserve limit: %+v", missing[0].App.Place)
	}
}
