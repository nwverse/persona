package assistant

import (
	"context"
	"testing"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/workspace"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistant/todo/readmodel"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// projectTodosForTest gives list its views at now, as a read of the whole list does.
func projectTodosForTest(ctx context.Context, s *Service, list []readmodel.ListedTodo, now time.Time) readmodel.TodoProjection {
	cfg, _ := s.settingsLastGood(ctx)
	p := s.todoReads().Project(ctx, list, now, s.todoReadRequest(ctx, cfg), nil, false, true)
	p.Apply(list)
	return p
}

// listTodosForTest lists every to-do without views, its role pipeline summed up as the projection sums it.
func listTodosForTest(ctx context.Context, s *Service, briefs bool) ([]readmodel.ListedTodo, error) {
	zone := s.location(ctx)
	rows, err := s.todoReads().Collect(ctx, briefs, true, nil, zone)
	if err != nil || !s.rolePipelineOn(ctx) {
		return rows, err
	}
	facts, runs := s.todoReads().RunFacts(ctx, rows, zone), readmodel.RunInputs{Sessions: map[[2]string]proto.Session{}}
	for i := range facts {
		for _, c := range facts[i].Sessions {
			runs.Sessions[[2]string{c.MachineID, c.SessionID}] = c
		}
	}
	return rows, s.projectRolePipelines(ctx, rows, facts, runs, nil, s.viewBook.Now())
}

func todosViewedForTest(ctx context.Context, s *Service, briefs bool) ([]readmodel.ListedTodo, readmodel.TodoProjection, error) {
	list, err := s.readTodoList(ctx, briefs)
	return list.rows, list.projection, err
}

// viewForTest is a lone row's canonical view, its runs' sessions as look finds them.
func viewForTest(row readmodel.ListedTodo, look triageLookup, now time.Time) assistantwire.TodoSummary {
	sessions := map[[2]string]proto.Session{}
	for _, a := range row.Agents {
		if look == nil {
			break
		}
		if c, ok := look(a.MachineID, a.SessionID); ok {
			sessions[[2]string{a.MachineID, a.SessionID}] = c
		}
	}
	return projection.View(readmodel.Facts(row, sessions, time.UTC), now)
}

// placeForTest is where the hub's readers place a lone row: its canonical view, named as they name it.
func placeForTest(row readmodel.ListedTodo, look triageLookup, now time.Time) todoTriage {
	return todoTriageFromProjectionView(row, viewForTest(row, look, now), look)
}

// requireOpenFailedStart holds a supervised failed start to the view: open work its supervisor is to retry or give up on
// (spec/fixtures/todo-view failed_start_supervised), and the owner's to act on once nobody supervises it.
func requireOpenFailedStart(t *testing.T, todo todobook.Todo) {
	t.Helper()
	v := viewForTest(readmodel.ListedTodo{Todo: todo}, noSessions, time.Now())
	if v.Section != assistantwire.TodoListSectionWorking || v.Reason != assistantwire.TodoReasonPersonaWorking || !workspace.ViewCountsAsOpen(v) {
		t.Fatalf("a supervised failed start reads %s / %s", v.Section, v.Reason)
	}
	todo.Supervision = nil
	if tr := placeForTest(readmodel.ListedTodo{Todo: todo}, noSessions, time.Now()); tr.Section != triageWaiting || tr.Rule != ruleFailedStart {
		t.Fatalf("an unsupervised failed start = %+v, want waiting / failed_start", tr)
	}
}

// The reader is handed the assistant's real books: a read through it sees a write made through the service.
func TestTodoReadsShareTheServicesBooks(t *testing.T) {
	s, _ := newQuietService(t)
	todo, err := s.createTodo(t.Context(), "first", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	rows, _, err := todosViewedForTest(t.Context(), s, false)
	if err != nil || len(rows) != 1 || rows[0].ID != todo.ID || rows[0].View == nil {
		t.Fatalf("rows %+v: %v", rows, err)
	}
}
