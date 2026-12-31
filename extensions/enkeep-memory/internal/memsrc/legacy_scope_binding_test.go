package memsrc

import (
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
)

func TestLedgerClaimsContextAdmission(t *testing.T) {
	base := func(id string) entry.ResidentLedgerItem {
		return entry.ResidentLedgerItem{ID: id, Kind: entry.LedgerKindRule, Origin: "extracted"}
	}
	tests := []struct {
		name string
		rule entry.ResidentLedgerItem
		want bool
	}{
		{name: "lr", rule: base("lr-old"), want: true},
		{name: "lg", rule: base("lg-old"), want: true},
		{name: "lp", rule: base("lp-old")},
		{name: "ops-runbook", rule: func() entry.ResidentLedgerItem {
			r := base("lr-ops")
			r.MemoryClassV06 = string(entry.ClassOpsRunbook)
			return r
		}()},
		{name: "cognitive-portrait", rule: func() entry.ResidentLedgerItem {
			r := base("lg-portrait")
			r.Kind = entry.LedgerKindCognitivePattern
			return r
		}()},
		{name: "backing-persona", rule: func() entry.ResidentLedgerItem {
			r := base("lr-persona")
			r.BackingFacet = "persona"
			return r
		}()},
		{name: "user-edited", rule: func() entry.ResidentLedgerItem {
			r := base("lr-edited")
			r.UserEdited = true
			return r
		}()},
		{name: "explicit-confirmation", rule: func() entry.ResidentLedgerItem {
			r := base("lr-confirmed")
			r.ConfirmedBy = "user"
			return r
		}()},
		{name: "new-origin", rule: func() entry.ResidentLedgerItem {
			r := base("lr-new")
			r.Origin = "daily/21"
			return r
		}()},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := ledgerClaimsContext(tc.rule, settle.ClaimsContext{})
			if ctx.ReviewLegacyProjectScope != tc.want {
				t.Fatalf("review=%v, want %v", ctx.ReviewLegacyProjectScope, tc.want)
			}
		})
	}
}

func TestUniversalProjectMarkersClearedOnStandingPageAndSelfCard(t *testing.T) {
	for _, surface := range []string{"standing", "page", "selfcard"} {
		t.Run(surface, func(t *testing.T) {
			e := &entry.Entry{ID: "j-universal", Facet: entry.Judgement, MemoryClassV06: entry.ClassUniversalContract}
			ent := Entry{ID: e.ID, Subjects: []string{ProjectScopeSubject("project-alpha")}}
			if surface != "selfcard" {
				ent = entryOf(nil, item{e: e, standing: surface == "standing"})
				ent.Subjects = append(ent.Subjects, ProjectScopeSubject("project-alpha"))
			}
			wa := wirePoolAttached{where: &settle.WireWhere{Mode: settle.WireModeUnstated}, reviewLegacy: true}
			ws := &wirePoolState{palette: []wirePoolAttached{wa}, standingIdx: map[string]uint32{ent.ID: 1}}
			got, _ := applyWirePoolStateAt(ent, ws, 0, true)
			for _, s := range got.Subjects {
				if hasProjectScopePrefix(s) {
					t.Fatalf("%s retained project marker: %v", surface, got.Subjects)
				}
			}
		})
	}
}

func TestWireProjectMarkersFollowFoldReview(t *testing.T) {
	marker := ProjectScopeSubject("project-alpha")
	for _, tc := range []struct {
		name       string
		mode       string
		review     bool
		wantMarker bool
	}{
		{name: "reviewed-unstated", mode: settle.WireModeUnstated, review: true},
		{name: "reviewed-any", mode: settle.WireModeAny, review: true},
		{name: "reviewed-limited", mode: settle.WireModeLimited, review: true, wantMarker: true},
		{name: "not-reviewed", mode: settle.WireModeUnstated, wantMarker: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wa := wirePoolAttached{where: &settle.WireWhere{Mode: tc.mode}, reviewLegacy: tc.review}
			ent := Entry{ID: "j-synthetic", Subjects: []string{"project-alpha", marker}}
			ws := &wirePoolState{palette: []wirePoolAttached{wa}, standingIdx: map[string]uint32{ent.ID: 1}}
			got, keep := applyWirePoolStateAt(ent, ws, 0, true)
			if !keep {
				t.Fatal("entry was dropped")
			}
			found := false
			for _, s := range got.Subjects {
				if s == marker {
					found = true
				}
			}
			if found != tc.wantMarker {
				t.Fatalf("marker present=%v, want %v; subjects=%v", found, tc.wantMarker, got.Subjects)
			}
			if !strings.Contains(strings.Join(got.Subjects, ","), "project-alpha") {
				t.Fatalf("bare project topic was lost: %v", got.Subjects)
			}
		})
	}

	ent := Entry{ID: "j-synthetic", Subjects: []string{marker}}
	got, _ := applyWirePoolStateAt(ent, nil, -1, true)
	if len(got.Subjects) != 1 || got.Subjects[0] != marker {
		t.Fatalf("wire-off path changed subjects: %v", got.Subjects)
	}
}
