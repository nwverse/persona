package memsrc

import (
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestLegacyProjectSubjectAndNucleusAdmissionUseFinalScope(t *testing.T) {
	st := &store.State{Exits: &entry.Exits{Projects: []entry.KBProject{{ID: "project-alpha", Name: "project-alpha"}}}}
	e := &entry.Entry{
		ID: "i-old-interaction", Facet: entry.Interaction, OriginVersion: "daily/20@rules/5",
		Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "project-alpha"}},
	}
	bareProject := false
	for _, subject := range subjectsWithCtxOpts(st, e, false, nil, true, true) {
		if strings.HasPrefix(subject, ProjectScopePrefix) {
			t.Fatalf("suppressed scope emitted Hub marker: %v", subject)
		}
		if subject == "project-alpha" {
			bareProject = true
		}
	}
	if !bareProject {
		t.Fatal("suppressed scope lost its bare project topic")
	}
	e.Facet, e.MemoryClassV06 = entry.Judgement, entry.ClassOpsRunbook
	foundMarker := false
	for _, subject := range subjectsWithCtxOpts(st, e, false, nil, true, true) {
		if strings.HasPrefix(subject, ProjectScopePrefix) {
			foundMarker = true
		}
	}
	if !foundMarker {
		t.Fatal("ops-runbook control lost its existing project marker")
	}

	e.Facet, e.MemoryClassV06 = entry.Interaction, ""
	in := settle.ApplicabilityFromEntry(e, false, nil, []string{"project-alpha"})
	reading := &settle.ClaimsReading{Groups: []settle.ClaimGroupReading{{Input: in, App: settle.ComputeApplicability(in)}}}
	candidate := Candidate{ID: e.ID, Scope: "project:project-alpha", ApplicabilityReading: reading}
	universal, _ := nucleus4KWhereUniversal(candidate, "2026-12-30", ResidentOptions{WireApplicabilityActive: true})
	if !universal {
		t.Fatal("raw candidate Scope vetoed the recomputed final where")
	}
}
