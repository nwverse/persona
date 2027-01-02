package readmodel

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistant/task/stages"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func TestRequestEchoIsNotAnExtraAcceptanceCriterion(t *testing.T) {
	request := "Use the research agent; wait for my approval before closing."
	original := todobook.Todo{Supervision: &todobook.Supervision{DoneWhen: []string{"Report opens", request}, Reviews: []todobook.TaskReview{{Checks: []todobook.ReviewCheck{{Criterion: request}, {Criterion: "Report opens", Met: true}}}}}}
	original.Supervision.Criteria = db.AlignTodoCriteria(original.Supervision.DoneWhen, nil)
	before, _ := json.Marshal(original)
	brief := briefs.TaskBrief{BriefRecord: briefs.BriefRecord{Request: &briefs.BriefRequest{Text: request}}, Criteria: []string{"Report opens"}}
	view := todobook.CopyTodo(&original)
	view.Supervision.State = todobook.ReviewPending
	view.Supervision.Criteria[0].State = "met"
	view.Supervision.Reviews[0].Checks[0].Met = true // a read owns its copy of the review history
	got := WithoutRequestEcho(original, brief)
	if len(got.Supervision.DoneWhen) != 1 || len(got.Supervision.Reviews[0].Checks) != 1 {
		t.Fatalf("request rendered as criterion: %+v", got.Supervision)
	}
	after, _ := json.Marshal(original)
	if string(after) != string(before) || brief.Request.Text != request {
		t.Fatal("mutated original request or stored review")
	}
	brief.Criteria = append(brief.Criteria, request)
	if got := WithoutRequestEcho(original, brief); !reflect.DeepEqual(got.Supervision, original.Supervision) {
		t.Fatal("hid an explicit formal criterion")
	}
	brief.Criteria = nil
	brief.Request.Truncated = true
	if got := WithoutRequestEcho(original, brief); !reflect.DeepEqual(got.Supervision, original.Supervision) {
		t.Fatal("guessed a truncated source")
	}
}

func TestRequestEchoDoesNotMatchOnlyAPrefix(t *testing.T) {
	prefix := strings.Repeat("a", 210)
	task := todobook.Todo{Supervision: &todobook.Supervision{DoneWhen: []string{prefix + "actual criterion"}}}
	brief := briefs.TaskBrief{BriefRecord: briefs.BriefRecord{Request: &briefs.BriefRequest{Text: prefix + "different original request"}}, Criteria: []string{"Report opens"}}
	if got := WithoutRequestEcho(task, brief); !reflect.DeepEqual(got.Supervision, task.Supervision) {
		t.Fatal("matched only a 200-byte prefix")
	}
}

func TestZeroCriteriaGoalCheckIsProjectedWithoutChangingScope(t *testing.T) {
	goal := "Research the capability levels and wait for my approval."
	artifact := assistantwire.CriterionArtifact{Kind: assistantwire.CriterionArtifactKindFile, MachineID: "demo", Path: "/tmp/report.html"}
	task := todobook.Todo{Supervision: &todobook.Supervision{State: todobook.ReviewUserCheck, DoneWhen: []string{}, Reviews: []todobook.TaskReview{{Verdict: todobook.ReviewAccepted, Checks: []todobook.ReviewCheck{{Criterion: goal, Met: true, Evidence: "Report ready", Artifacts: []assistantwire.CriterionArtifact{artifact}}}}}}}
	before, _ := json.Marshal(task)
	brief := briefs.TaskBrief{BriefRecord: briefs.BriefRecord{Goal: goal, Request: &briefs.BriefRequest{Text: goal}}, Criteria: []string{}}
	got := WithoutRequestEcho(task, brief)
	if got.GoalReview == nil || got.GoalReview.Text != goal || !got.GoalReview.Checked || !got.GoalReview.Met || len(got.GoalReview.Artifacts) != 1 || len(got.Supervision.Reviews[0].Checks) != 0 || len(got.Supervision.DoneWhen) != 0 {
		t.Fatalf("goal counted or products lost: %+v", got)
	}
	again := WithoutRequestEcho(got, brief)
	if !reflect.DeepEqual(again, got) {
		t.Fatal("goal projection was not idempotent")
	}
	got.GoalReview.Artifacts[0].Label = "projection only"
	after, _ := json.Marshal(task)
	if string(before) != string(after) {
		t.Fatal("projection changed persisted input")
	}
	brief.Criteria = []string{goal}
	task.Supervision.DoneWhen = []string{goal}
	formal := WithoutRequestEcho(task, brief)
	if formal.GoalReview != nil || len(formal.Supervision.DoneWhen) != 1 || len(formal.Supervision.Reviews[0].Checks) != 1 {
		t.Fatal("formal criterion was reclassified")
	}
}

func TestZeroCriteriaGoalKeepsObservedReferenceProducts(t *testing.T) {
	const goal = "Read the reference report"
	const reference = "https://github.com/example/demo/pull/99"
	at := time.Now().UTC()
	artifact := assistantwire.CriterionArtifact{Kind: assistantwire.CriterionArtifactKindPr, URL: reference, HeadOid: "checked"}
	task := todobook.Todo{PRURL: "https://github.com/example/demo/pull/12", OtherPRs: []stages.TodoPRStatus{{URL: reference, State: "merged", HeadOID: "current", CheckedAt: at}}, Supervision: &todobook.Supervision{Reviews: []todobook.TaskReview{{At: at, Checks: []todobook.ReviewCheck{{Criterion: goal, Met: true, Artifacts: []assistantwire.CriterionArtifact{artifact}}}}}}}
	brief := briefs.TaskBrief{BriefRecord: briefs.BriefRecord{Goal: goal}, Criteria: []string{}}
	got := WithoutRequestEcho(task, brief)
	if got.GoalReview == nil || got.GoalReview.Artifacts[0].ObservedState != "merged" || got.GoalReview.Artifacts[0].HeadOid != "checked" {
		t.Fatalf("lost goal product observation or proof: %+v", got.GoalReview)
	}
	if !slices.Equal(todobook.ObservedPRsExcept(task, nil, 1), todobook.PolledPRs(task)) || slices.Contains(todobook.PolledPRs(task), reference) {
		t.Fatal("goal reference acquired a delivery role or scheduled poll")
	}
	if task.Supervision.Reviews[0].Checks[0].Artifacts[0].ObservedState != "" {
		t.Fatal("projected observation rewrote stored check")
	}
}

func TestZeroCriteriaGoalDoesNotPromoteOlderReviewProducts(t *testing.T) {
	goal := "Review the report"
	task := todobook.Todo{Supervision: &todobook.Supervision{Reviews: []todobook.TaskReview{{Checks: []todobook.ReviewCheck{{Criterion: goal, Met: true, Artifacts: []assistantwire.CriterionArtifact{{Kind: assistantwire.CriterionArtifactKindFile, MachineID: "demo", Path: "/tmp/old-report.html"}}}}}, {Checks: []todobook.ReviewCheck{}}}}}
	got := WithoutRequestEcho(task, briefs.TaskBrief{BriefRecord: briefs.BriefRecord{Goal: goal}, Criteria: []string{}})
	if got.GoalReview == nil || got.GoalReview.Checked || len(got.GoalReview.Artifacts) != 0 {
		t.Fatal("historical goal products displaced current-report fallback")
	}
	if len(task.Supervision.Reviews[0].Checks) != 1 {
		t.Fatal("historical goal check was changed in storage")
	}
}
