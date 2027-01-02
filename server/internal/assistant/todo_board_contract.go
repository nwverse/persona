package assistant

import (
	"cmp"
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/task/workspace"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistant/todo/readmodel"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

func (s *Service) todoBoardOf(ctx context.Context, rows []readmodel.ListedTodo, p readmodel.TodoProjection, directions map[string]string, options todoBoardOptions) *assistantwire.TodoBoardProjection {
	items := readmodel.BoardRows(rows)
	board := workspace.Project(items, directions, options.foldChildren, options.includeOpenChildren, options.listCounts)
	board.ProjectGroups = workspace.ProjectGroups(items, p.Repos, s.todoProjectTitles(ctx, p.Facts))
	board.PendingDecisions = s.pendingBoardDecisions(ctx, rows)
	return board
}

func (s *Service) pendingBoardDecisions(ctx context.Context, rows []readmodel.ListedTodo) []assistantwire.TodoPendingDecision {
	out := make([]assistantwire.TodoPendingDecision, 0)
	for i := range rows {
		row := &rows[i]
		if row.DecisionHidden() || !batchDecisionCandidate(row.Todo, row.Ask) {
			continue
		}
		round, err := s.askRound(ctx, row.ID, row.Ask.AskedAt.Format(timeKeyLayout))
		if err != nil {
			rejectTodoListCache(ctx)
		}
		if err != nil || round == nil {
			continue
		}
		out = append(out, assistantwire.TodoPendingDecision{
			TodoID: wireids.TodoID(row.ID), AskID: assistantwire.TodoAskID(projection.DecisionAskID(round.AskedAt)),
			AskedAt: round.AskedAt, Ask: row.Ask.TodoDecisionAsk,
		})
	}
	slices.SortFunc(out, func(a, b assistantwire.TodoPendingDecision) int {
		return cmp.Or(a.AskedAt.Compare(b.AskedAt), cmp.Compare(a.TodoID, b.TodoID))
	})
	return out
}
