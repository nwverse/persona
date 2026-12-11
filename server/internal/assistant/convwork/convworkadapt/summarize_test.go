package convworkadapt_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convwork/convworkadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func timePtr(t time.Time) *time.Time { return &t }

func decorate(t *testing.T, sessions []proto.Session, facts []convworkadapt.TodoFact, now time.Time) {
	t.Helper()
	convworkadapt.Decorate(sessions, now, func(yield func(convworkadapt.TodoFact)) {
		for _, fact := range facts {
			yield(fact)
		}
	})
}

func TestDecorateAggregatesEverySourceOnce(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	recent := now.Add(-time.Hour)
	old := now.Add(-25 * time.Hour)
	facts := []convworkadapt.TodoFact{
		{Origin: "conv"},
		{Origin: "conv", WaitState: &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitUser}},
		{Origin: "conv", StartError: "start failed"},
		{Origin: "conv", DoneAt: &recent},
		{Origin: "conv", DoneAt: &old},
		{Origin: "conv", DoneAt: &recent, CancelledAt: &recent},
		{Origin: "conv", WaitState: &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitExternal}},
		{Origin: "other"},
	}
	sessions := []proto.Session{
		{
			SessionID: "conv",
			Subagents: []proto.Subagent{
				{ID: "a1", Running: true},
				{ID: "a2", UpdatedAt: recent},
				{ID: "a3", UpdatedAt: old},
			},
			Workflows: []proto.Workflow{
				{RunID: "w1", Running: true, Status: proto.WorkflowRunning},
				{RunID: "w2", Status: proto.WorkflowFailed, EndedAt: recent},
			},
			Background: []proto.BackgroundTask{{ID: "b1", Kind: proto.BackgroundTaskKindShell}},
		},
		{SessionID: "child-run", ParentSessionID: "conv", State: proto.StateWorking},
		{SessionID: "child-ask", ParentSessionID: "conv", State: proto.StateNeedsYou},
	}
	decorate(t, sessions, facts, now)
	work := sessions[0].Work
	if work == nil {
		t.Fatal("conversation has no Work")
	}
	if work.Running != 5 || work.NeedsYou != 2 || work.Failed != 2 || work.DoneRecent != 2 {
		t.Fatalf("counts = running %d needs_you %d failed %d done_recent %d, want 5/2/2/2",
			work.Running, work.NeedsYou, work.Failed, work.DoneRecent)
	}
}

func TestFoldedChildrenWinOverDirectRows(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	sessions := []proto.Session{
		{SessionID: "conv", Hierarchy: &proto.SessionHierarchy{Children: &proto.SessionChildren{Working: 2, NeedsYou: 1}}},
		{SessionID: "child", ParentSessionID: "conv", State: proto.StateWorking},
	}
	decorate(t, sessions, nil, now)
	work := sessions[0].Work
	if work == nil || work.Running != 2 || work.NeedsYou != 1 {
		t.Fatalf("folded children = %+v, want running 2 needs_you 1", work)
	}
}

func TestDecoratePreservesTriageAndLeavesEmptyRowsUnset(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	original := &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser, Line: "Choose a date"}
	sessions := []proto.Session{
		{SessionID: "triaged", Work: original},
		{SessionID: "empty"},
	}
	decorate(t, sessions, nil, now)
	if got := sessions[0].Work; got == nil || got.Phase != proto.WorkBlocked || got.On != proto.WaitUser || got.Line != "Choose a date" {
		t.Fatalf("triage Work = %+v", got)
	}
	if sessions[0].Work == original {
		t.Fatal("Decorate reused the old WorkState pointer")
	}
	if sessions[1].Work != nil {
		t.Fatalf("empty row got Work: %+v", sessions[1].Work)
	}
}

func TestDoneRecentWindowBoundary(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	at := now.Add(-convworkadapt.RecentWindow)
	justPast := at.Add(-time.Nanosecond)
	sessions := []proto.Session{{SessionID: "conv"}, {SessionID: "conv2"}}
	facts := []convworkadapt.TodoFact{
		{Origin: "conv", DoneAt: &at},
		{Origin: "conv2", DoneAt: &justPast},
	}
	decorate(t, sessions, facts, now)
	if sessions[0].Work == nil || sessions[0].Work.DoneRecent != 1 {
		t.Fatalf("exactly 24h old todo: %+v", sessions[0].Work)
	}
	if sessions[1].Work != nil {
		t.Fatalf("older than 24h todo produced Work: %+v", sessions[1].Work)
	}
}
