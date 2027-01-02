//go:build !assistant_shard || assistant_task

package assistant

import (
	"testing"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestRequestEchoIsFilteredOnBriefReads(t *testing.T) {
	s, _ := newQuietService(t)
	task, err := s.createTaskTodo(t.Context(), "Read report", "", "conv1", "", "")
	if err != nil {
		t.Fatal(err)
	}
	task.Supervision = &todobook.Supervision{}
	request := "Use the research agent and wait for approval."
	_, err = s.tbriefs.Create(t.Context(), s, briefs.BriefRecord{StartedBy: briefs.ByOwner, Goal: "Report", Request: &briefs.BriefRequest{Text: request}, DoneWhen: []string{"Report opens"}}, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	task.Supervision.DoneWhen = []string{"Report opens", request}
	task.Supervision.Criteria = nil
	task.Supervision.Reviews = []todobook.TaskReview{{Checks: []todobook.ReviewCheck{{Criterion: request}, {Criterion: "Report opens", Met: true}}}}
	for name, read := range map[string]func(todobook.Todo) todobook.Todo{"detail": s.withBrief, "list": func(v todobook.Todo) todobook.Todo { return s.withBriefFrom(v, s.briefLinksWith(nil)) }} {
		got := read(task)
		if len(got.Supervision.DoneWhen) != 1 || len(got.Supervision.Reviews[0].Checks) != 1 || got.Brief.Request.Text != request {
			t.Fatalf("%s: done_when=%v checks=%v request=%+v", name, got.Supervision.DoneWhen, got.Supervision.Reviews[0].Checks, got.Brief.Request)
		}
	}
}

func TestZeroCriteriaResearchGoalOnListAndDetailReads(t *testing.T) {
	s, _ := newQuietService(t)
	task, err := s.createTaskTodo(t.Context(), "Research report", "", "conv1", "", "")
	if err != nil {
		t.Fatal(err)
	}
	goal := "Research the levels and get my approval before closing."
	_, err = s.tbriefs.Create(t.Context(), s, briefs.BriefRecord{TaskContract: briefs.TaskContract{WorkMode: assistantwire.WorkModeResearch}, StartedBy: briefs.ByOwner, Goal: goal, Request: &briefs.BriefRequest{Text: goal}, DoneWhen: []string{}}, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	task.Supervision = &todobook.Supervision{State: todobook.ReviewUserCheck, DoneWhen: []string{}, Reviews: []todobook.TaskReview{{Verdict: todobook.ReviewAccepted, Checks: []todobook.ReviewCheck{{Criterion: goal, Met: true, Artifacts: []assistantwire.CriterionArtifact{{Kind: assistantwire.CriterionArtifactKindFile, MachineID: "demo", Path: "/tmp/report.html"}}}}}}}
	for name, read := range map[string]func(todobook.Todo) todobook.Todo{"detail": s.withBrief, "list": func(v todobook.Todo) todobook.Todo { return s.withBriefFrom(v, s.briefLinksWith(nil)) }} {
		got := read(task)
		if got.GoalReview == nil || got.GoalReview.Text != goal || len(got.Supervision.Reviews[0].Checks) != 0 || len(got.Brief.Criteria) != 0 || got.Brief.WorkModeNow != assistantwire.WorkModeResearch || len(got.GoalReview.Artifacts) != 1 {
			t.Fatalf("%s misclassified zero-criteria research goal: %+v", name, got)
		}
	}
	if len(task.Supervision.Reviews[0].Checks) != 1 {
		t.Fatal("read projection changed stored check")
	}
}
