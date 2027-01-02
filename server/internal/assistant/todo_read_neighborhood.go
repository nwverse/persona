package assistant

import (
	"slices"
	"time"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistant/todo/readmodel"
)

// todoSupersededFor maps each superseded failed start in rows to its covering to-do's [id, title].
func (s *Service) todoSupersededFor(rows []readmodel.ListedTodo, now time.Time) map[string][2]string {
	if !slices.ContainsFunc(rows, func(r readmodel.ListedTodo) bool { return r.StartError != "" && !r.Cancelled() }) {
		return nil
	}
	candidates := make([]todobook.Todo, len(rows))
	for i := range rows {
		candidates[i] = rows[i].Todo
	}
	out := make(map[string][2]string)
	for _, group := range s.book().SupersededRelatedGroups(candidates) {
		facts := make([]projection.Facts, len(group))
		for i, row := range group {
			facts[i] = supersededFacts(row)
		}
		if target, ok := projection.SupersededTargetsWithSessionsAt(facts, now, s.nodeSession)[facts[0].ID]; ok {
			out[facts[0].ID] = target
		}
	}
	return out
}

// todoSuperseded reports whether failed start t is already covered by a related active or completed to-do.
func (s *Service) todoSuperseded(t todobook.Todo) bool {
	_, ok := s.todoSupersededFor([]readmodel.ListedTodo{{Todo: t}}, s.viewBook.Now())[t.ID]
	return ok
}
