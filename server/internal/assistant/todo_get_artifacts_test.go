//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"strings"
	"testing"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func TestTodoGetIncludesCriterionArtifacts(t *testing.T) {
	s, _, task := newSupervisedService(t)
	_, _, err := s.updateSupervision(context.Background(), task.ID, func(v *todobook.Supervision) bool {
		v.ApplyChecks([]todobook.ReviewCheck{{Criterion: v.DoneWhen[0], Met: true, Evidence: "Verified report", Artifacts: []assistantwire.CriterionArtifact{{Kind: assistantwire.CriterionArtifactKindPr, URL: "https://github.com/example/demo/pull/13", HeadOid: "checked-head"}}}}, time.Now().UTC(), "supervisor:conv1")
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	output, err := s.toolTodoGet(context.Background(), "box", "conv1", []byte(`{"id":"`+task.ID+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Verified report", "artifacts:", `"kind":"pr"`, `"head_oid":"checked-head"`, `"url":"https://github.com/example/demo/pull/13"`} {
		if !strings.Contains(output, want) {
			t.Fatalf("missing %q: %s", want, output)
		}
	}
}

// TestTodoGetPrintsDecisionIDs keeps the generic decision-history lines (id, question and
// choice) visible on the task even though investigation findings no longer gate anything.
func TestTodoGetPrintsDecisionIDs(t *testing.T) {
	database := todoTestDB(t)
	s, _, todo := newSupervisedServiceOn(t, database)
	if ok, err := s.insertDecision(context.Background(), database, db.TodoDecisionRow{
		ID: "dec_todo_get_visible", TodoID: todo.ID, Question: "Which path?", Choice: "Keep the safe path",
		Reason: "The safer path is already supported.", Source: db.DecisionManual, CreatedAt: time.Now().UTC(),
	}); err != nil || !ok {
		t.Fatalf("insert decision: ok=%v err=%v", ok, err)
	}
	out, err := s.toolTodoGet(context.Background(), "server", "conv1", []byte(`{"id":"`+todo.ID+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"[dec_todo_get_visible]", "Which path?", "Keep the safe path"} {
		if !strings.Contains(out, want) {
			t.Fatalf("todo_get output lacks %q:\n%s", want, out)
		}
	}
}
