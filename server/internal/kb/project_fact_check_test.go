package kb

import (
	"testing"
	"time"
)

func TestProjectFactReplacementRequiresLiveRevision(t *testing.T) {
	e := testEngine(t, &scriptModel{})
	s := e.Store
	s.RecordSourceEvents = func() bool { return true }
	putMemoryProject(t, e, "orchard")
	if err := s.PutSummary(KindProject, "orchard", "Current field map"); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	in := NewAcceptedProjectMemoryInput("plan", "", at, "done", nil, nil)
	in.AddDecision("Water supply", "Use drip lines", "Reduce loss")
	if err := e.SettleAcceptedProjectMemory("orchard", in); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.ProjectFactCheck("orchard")("Use drip lines"); ok {
		t.Fatal("unpublished decision authorized by summary")
	}
	if err := s.PublishAcceptedDecisions("orchard", in); err != nil {
		t.Fatal(err)
	}
	d, _ := e.ProjectMemoryForDispatch("orchard", 0, 1, 0)
	if len(d.Decisions) != 1 {
		t.Fatal("missing decision")
	}
	if stamp, ok := s.ProjectFactCheck("orchard")("Use drip lines"); !ok || stamp.UTC().Format(time.RFC3339Nano) != d.Decisions[0].RecordedAt {
		t.Fatal("missing publication time", stamp)
	}
	if err := e.AppendProjectMemory("orchard", ProjectMemoryRecord{Type: ProjectMemoryDecision, Verification: ProjectMemoryAccepted, ID: "replacement", RecordedAt: at.Add(time.Hour).Format(time.RFC3339), Decision: "Use pump", SupersedesID: d.Decisions[0].ID}); err != nil {
		t.Fatal(err)
	}
	check := s.ProjectFactCheck("orchard")
	for _, text := range []string{"Use drip lines", "Water supply Use drip lines Reduce loss", "Old unverified paraphrase", "Use pump"} {
		if _, ok := check(text); ok {
			t.Errorf("unverified evidence %q", text)
		}
	}
	if _, ok := check("Current field map"); !ok {
		t.Fatal("independent summary lost")
	}
}
