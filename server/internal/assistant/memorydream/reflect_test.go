package memorydream

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/wireids"
)

func reflectTestProcedure() assistantwire.MemoryReflectProcedure {
	return assistantwire.MemoryReflectProcedure{Preconditions: []string{"A reproducible failure"}, Steps: []string{"Run the focused check", "Record its result"}, Success: "The focused check passes", Exceptions: []string{"Stop if the fixture is missing"}, Permissions: []string{}, Rollback: "Revert the local change", Regression: "Repeat the same focused check"}
}

func TestReflectProjectGCAndScope(t *testing.T) {
	now := time.Now().UTC()
	fresh := now.Add(-time.Hour).Format(time.RFC3339Nano)
	old := now.Add(-100 * 24 * time.Hour).Format(time.RFC3339Nano)
	store, err := kb.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &kb.Engine{Store: store}
	for _, project := range []string{"first", "second"} {
		if err := store.PutProject(&kb.Project{Slug: project, Name: project, Status: "active"}); err != nil {
			t.Fatal(err)
		}
	}
	rows := []kb.ProjectMemoryRecord{
		{ID: "stale", Type: kb.ProjectMemoryOutcome, Conclusion: "An old build passed", Verification: kb.ProjectMemoryAccepted, RecordedAt: old},
		{ID: "dormant", Type: kb.ProjectMemoryPitfall, Conclusion: "Unverified report", RecordedAt: old, Origin: kb.OriginAgent},
		{ID: "expired", Type: kb.ProjectMemoryOutcome, Conclusion: "Temporary state", RecordedAt: fresh, ExpiresAt: now.Format(time.RFC3339Nano)},
		{ID: "keep-owner", Type: kb.ProjectMemoryDecision, Question: "Approval?", Decision: "Required", Verification: kb.ProjectMemoryOwner, Origin: kb.OriginHuman, RecordedAt: old},
		{ID: "duplicate-a", Type: kb.ProjectMemoryOutcome, Conclusion: "The build passes", TodoID: "case-a", Links: []string{"https://example.com/a"}, Verification: kb.ProjectMemoryAccepted, RecordedAt: fresh},
		{ID: "duplicate-b", Type: kb.ProjectMemoryOutcome, Conclusion: "The build  passes", TodoID: "case-b", Links: []string{"https://example.com/b"}, Verification: kb.ProjectMemoryAccepted, RecordedAt: fresh},
		{ID: "distinct-ttl", Type: kb.ProjectMemoryOutcome, Conclusion: "The build passes", TodoID: "case-c", Verification: kb.ProjectMemoryAccepted, RecordedAt: fresh, ExpiresAt: now.Add(time.Hour).Format(time.RFC3339Nano)},
		{ID: "lesson-a", Type: kb.ProjectMemoryLesson, Kind: kb.LessonImprovement, Conclusion: "Check the input", TodoID: "case-a", Verification: kb.ProjectMemoryAccepted, RecordedAt: fresh},
		{ID: "lesson-b", Type: kb.ProjectMemoryLesson, Kind: kb.LessonImprovement, Conclusion: "Check the input", TodoID: "case-b", Verification: kb.ProjectMemoryAccepted, RecordedAt: fresh},
	}
	if err := e.AppendProjectMemoryBatch("first", rows); err != nil {
		t.Fatal(err)
	}
	if err := e.AppendProjectMemory("second", rows[4]); err != nil {
		t.Fatal(err)
	}
	reflect := func(project string) {
		t.Helper()
		if err := e.UpdateProjectReflection(t.Context(), project, func(h []kb.ProjectMemoryRecord) []kb.ProjectMemoryRecord {
			return planProjectReflection(project, h, now)
		}); err != nil {
			t.Fatal(err)
		}
	}
	reflect("first")
	history, err := e.ProjectMemoryHistory("first")
	if err != nil {
		t.Fatal(err)
	}
	_, next := reflectHeads(history)
	for id, want := range map[string]assistantwire.MemoryReflectState{"stale": assistantwire.MemoryReflectStateStale, "dormant": assistantwire.MemoryReflectStateDormant, "expired": assistantwire.MemoryReflectStateRetired, "duplicate-a": assistantwire.MemoryReflectStateMerged} {
		if got := next[id].ReflectState; got != want {
			t.Fatalf("%s: reflect state %q, want %q", id, got, want)
		}
	}
	active, _ := e.ProjectMemoryForDispatch("first", 20, 20, 20)
	if len(active.Outcomes) != 2 || len(active.Decisions) != 1 || active.Decisions[0].ID != "keep-owner" || len(active.Pitfalls) != 0 {
		t.Fatalf("active memory = %+v", active)
	}
	merged := next["duplicate-b"]
	if !slices.Contains(merged.Sources, "case-a") || !slices.Contains(merged.Sources, "case-b") || len(merged.Links) != 2 || len(history) <= len(rows) {
		t.Fatalf("merged provenance or history missing: %+v", merged)
	}
	if lessons := e.ProjectLessons("first"); len(lessons.Live) != 1 || len(lessons.Retired) != 0 || lessons.Live[0].Seen != 2 {
		t.Fatalf("lesson merge = %+v", lessons)
	}
	reflect("first")
	after, _ := e.ProjectMemoryHistory("first")
	if len(after) != len(history) {
		t.Fatalf("replay appended %d records", len(after)-len(history))
	}
	reflect("second")
	other, _ := e.ProjectMemoryForDispatch("second", 20, 20, 20)
	if len(other.Outcomes) != 1 || other.Outcomes[0].ID != "duplicate-a" {
		t.Fatalf("reflection crossed projects: %+v", other)
	}
}

func TestReflectConflictKeepsApprovedAndSupersedes(t *testing.T) {
	now := time.Now().UTC()
	old := kb.ProjectMemoryRecord{ID: "approved", Type: kb.ProjectMemoryDecision, Question: "Which release check?", Decision: "Run the focused check", TodoID: "one", Agent: "owner-review", RecordedAt: now.Add(-time.Hour).Format(time.RFC3339Nano), Verification: kb.ProjectMemoryOwner}
	newer := kb.ProjectMemoryRecord{ID: "inferred", Type: kb.ProjectMemoryDecision, Question: "which release check?", Decision: "Skip the check", TodoID: "two", Agent: "worker", RecordedAt: now.Format(time.RFC3339Nano), Origin: kb.OriginAgent}
	history := []kb.ProjectMemoryRecord{old, newer}
	changed := planProjectReflection("release", history, now)
	history = append(history, changed...)
	proposals := ProjectProposals("release", history, now)
	if len(proposals) != 1 || proposals[0].Status != assistantwire.MemoryReflectProposalStatusPending || len(proposals[0].Versions) != 2 {
		t.Fatalf("proposal = %+v", proposals)
	}
	if p := proposals[0]; string(p.Versions[0].ID) != old.ID || string(p.Versions[1].ID) != newer.ID || p.Versions[0].ObservedAt != old.RecordedAt || string(p.Versions[1].TodoID) != newer.TodoID || p.Versions[0].Text != old.Decision {
		t.Fatalf("lost before/after evidence: %+v", p)
	}
	_, successors := reflectHeads(history)
	if _, overwritten := successors[old.ID]; overwritten || successors[newer.ID].ReflectState != assistantwire.MemoryReflectStateDormant {
		t.Fatalf("an inference changed the approved decision: %+v", successors)
	}
	if retry := planProjectReflection("release", history, now); len(retry) != 0 {
		t.Fatalf("duplicate proposals on retry: %+v", retry)
	}
	corrected := newer
	corrected.ID, corrected.SupersedesID, corrected.Verification = "correction", old.ID, kb.ProjectMemoryOwner
	if result := planProjectReflection("release", []kb.ProjectMemoryRecord{old, corrected}, now); len(result) != 0 {
		t.Fatalf("explicit supersedes created a conflict: %+v", result)
	}
	legacy := newer
	legacy.Type, legacy.ID, legacy.Conclusion, legacy.Verification = "", "legacy-outcome", "An accepted task result", kb.ProjectMemoryAccepted
	legacyHistory := []kb.ProjectMemoryRecord{old, legacy}
	legacyHistory = append(legacyHistory, planProjectReflection("release", legacyHistory, now)...)
	_, next := reflectHeads(legacyHistory)
	if next["legacy-outcome:legacy-decision"].ReflectState != assistantwire.MemoryReflectStateDormant || next["legacy-outcome"].ID != "" || next[old.ID].ID != "" {
		t.Fatalf("inline task decision affected an owner-approved rule or the outcome: %+v", next)
	}
	if p := ProjectProposals("release", legacyHistory, now); len(p) != 1 || p[0].Status != assistantwire.MemoryReflectProposalStatusPending || p[0].Versions[1].ID != "legacy-outcome:legacy-decision" {
		t.Fatalf("legacy conflict evidence = %+v", p)
	}
}

func TestReflectSOPAdmissionAndHistory(t *testing.T) {
	now := time.Now().UTC()
	p := reflectTestProcedure()
	lesson := func(id, todo string) kb.ProjectMemoryRecord {
		return kb.ProjectMemoryRecord{ID: id, Type: kb.ProjectMemoryLesson, Kind: kb.LessonImprovement, Conclusion: "Procedure " + id, Verification: kb.ProjectMemoryAccepted, RecordedAt: now.Format(time.RFC3339Nano), Seen: 99,
			SOP: &assistantwire.MemoryReflectSOP{Procedure: p, Cases: []assistantwire.MemoryReflectCase{{TodoID: wireids.TodoID(todo), ReviewedAt: now.Format(time.RFC3339Nano), Criterion: "The check passes", Evidence: "Passed the focused check"}}}}
	}
	history := []kb.ProjectMemoryRecord{lesson("one", "case-a"), lesson("two", "case-a"), lesson("three", "case-b")}
	if got := planProjectReflection("project", history, now); len(got) != 0 {
		t.Fatalf("counter or repeated todo qualified: %+v", got)
	}
	history = append(history, lesson("four", "case-c"))
	generated := planProjectReflection("project", history, now)
	history = append(history, generated...)
	props := ProjectProposals("project", history, now)
	if len(props) != 1 || props[0].Kind != assistantwire.MemoryReflectProposalKindSkill || props[0].Status != assistantwire.MemoryReflectProposalStatusPending || len(props[0].Sop.Cases) != 3 {
		t.Fatalf("three independent cases did not qualify: %+v", props)
	}
	if got := planProjectReflection("other-project", []kb.ProjectMemoryRecord{lesson("four", "case-c")}, now); len(got) != 0 {
		t.Fatalf("cases leaked across project scope: %+v", got)
	}
	owner := lesson("owner", "")
	owner.SOP.Cases = nil
	owner.SOP.OwnerRequested = true
	if got := planProjectReflection("other-project", []kb.ProjectMemoryRecord{owner}, now); len(got) != 0 {
		t.Fatalf("agent nomination was treated as owner approval: %+v", got)
	}
	owner.Verification = kb.ProjectMemoryOwner
	if got := planProjectReflection("other-project", []kb.ProjectMemoryRecord{owner}, now); len(got) != 1 || got[0].Type != kb.ProjectMemoryReflectSkill {
		t.Fatalf("owner nomination did not qualify: %+v", got)
	}
	history = append(history, kb.ProjectMemoryRecord{ID: "deleted", Type: kb.ProjectMemoryLessonRetired, SupersedesID: "four", Verification: kb.ProjectMemoryOwner})
	props = ProjectProposals("project", history, now)
	if len(props) != 1 || props[0].Status != assistantwire.MemoryReflectProposalStatusObsolete {
		t.Fatalf("deleted source still offers a pending skill: %+v", props)
	}
}
