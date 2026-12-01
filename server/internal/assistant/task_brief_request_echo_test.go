package assistant

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestRequestEchoIsNotAnExtraAcceptanceCriterion(t *testing.T) {
	request := "Use the research agent; wait for my approval before closing."
	original := Todo{Supervision: &Supervision{DoneWhen: []string{"Report opens", request}, Reviews: []TaskReview{{Checks: []ReviewCheck{{Criterion: request}, {Criterion: "Report opens", Met: true}}}}}}
	before, _ := json.Marshal(original)
	brief := TaskBrief{briefRecord: briefRecord{Request: &BriefRequest{Text: request}}, Criteria: []string{"Report opens"}}
	got := withoutRequestEcho(original, brief)
	if len(got.Supervision.DoneWhen) != 1 || len(got.Supervision.Reviews[0].Checks) != 1 {
		t.Fatalf("request rendered as criterion: %+v", got.Supervision)
	}
	after, _ := json.Marshal(original)
	if string(after) != string(before) || brief.Request.Text != request {
		t.Fatal("mutated original request or stored review")
	}
	brief.Criteria = append(brief.Criteria, request)
	if got := withoutRequestEcho(original, brief); !reflect.DeepEqual(got.Supervision, original.Supervision) {
		t.Fatal("hid an explicit formal criterion")
	}
	brief.Criteria = nil
	brief.Request.Truncated = true
	if got := withoutRequestEcho(original, brief); !reflect.DeepEqual(got.Supervision, original.Supervision) {
		t.Fatal("guessed a truncated source")
	}
}

func TestRequestEchoDoesNotMatchOnlyAPrefix(t *testing.T) {
	prefix := strings.Repeat("a", 210)
	task := Todo{Supervision: &Supervision{DoneWhen: []string{prefix + "actual criterion"}}}
	brief := TaskBrief{briefRecord: briefRecord{Request: &BriefRequest{Text: prefix + "different original request"}}, Criteria: []string{"Report opens"}}
	if got := withoutRequestEcho(task, brief); !reflect.DeepEqual(got.Supervision, task.Supervision) {
		t.Fatal("matched only a 200-byte prefix")
	}
}

func TestRequestEchoIsFilteredOnBriefReads(t *testing.T) {
	s, _ := newQuietService(t)
	task, err := s.createTaskTodo(t.Context(), "Read report", "", "conv1", "", "")
	if err != nil {
		t.Fatal(err)
	}
	task.Supervision = &Supervision{}
	request := "Use the research agent and wait for approval."
	_, err = s.putTaskBrief(t.Context(), briefRecord{StartedBy: briefByOwner, Goal: "Report", Request: &BriefRequest{Text: request}, DoneWhen: []string{"Report opens"}}, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	task.Supervision.DoneWhen = []string{"Report opens", request}
	task.Supervision.Criteria = nil
	task.Supervision.Reviews = []TaskReview{{Checks: []ReviewCheck{{Criterion: request}, {Criterion: "Report opens", Met: true}}}}
	for name, read := range map[string]func(Todo) Todo{"detail": s.withBrief, "list": func(v Todo) Todo { return s.withBriefFrom(v, s.briefLinksNow()) }} {
		got := read(task)
		if len(got.Supervision.DoneWhen) != 1 || len(got.Supervision.Reviews[0].Checks) != 1 || got.Brief.Request.Text != request {
			t.Fatalf("%s: done_when=%v checks=%v request=%+v", name, got.Supervision.DoneWhen, got.Supervision.Reviews[0].Checks, got.Brief.Request)
		}
	}
}
