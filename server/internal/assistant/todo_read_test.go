package assistant

import (
	"testing"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/workspace"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// todoViewForTest is a lone row's canonical view, its runs' sessions as look finds them.
func todoViewForTest(row listedTodo, look triageLookup, now time.Time) assistantwire.TodoSummary {
	sessions := map[[2]string]proto.Session{}
	for _, a := range row.Agents {
		if look == nil {
			break
		}
		if c, ok := look(a.MachineID, a.SessionID); ok {
			sessions[[2]string{a.MachineID, a.SessionID}] = c
		}
	}
	return projection.View(projectionFacts(row, sessions, time.UTC), now)
}

// placeForTest is where the hub's readers place a lone row: its canonical view, named as they name it.
func placeForTest(row listedTodo, look triageLookup, now time.Time) todoTriage {
	return todoTriageFromProjectionView(row, todoViewForTest(row, look, now), look)
}

// requireOpenFailedStart holds a supervised failed start to the view: open work its supervisor is to retry or give up on
// (spec/fixtures/todo-view failed_start_supervised), and the owner's to act on once nobody supervises it.
func requireOpenFailedStart(t *testing.T, todo todobook.Todo) {
	t.Helper()
	v := todoViewForTest(listedTodo{Todo: todo}, noSessions, time.Now())
	if v.Section != assistantwire.TodoListSectionWorking || v.Reason != assistantwire.TodoReasonPersonaWorking || !workspace.ViewCountsAsOpen(v) {
		t.Fatalf("a supervised failed start reads %s / %s", v.Section, v.Reason)
	}
	todo.Supervision = nil
	if tr := placeForTest(listedTodo{Todo: todo}, noSessions, time.Now()); tr.Section != triageWaiting || tr.Rule != ruleFailedStart {
		t.Fatalf("an unsupervised failed start = %+v, want waiting / failed_start", tr)
	}
}
