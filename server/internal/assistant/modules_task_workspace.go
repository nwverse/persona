package assistant

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/workspace"
	"github.com/nwverse/persona/server/internal/assistant/todo/readmodel"
	"github.com/nwverse/persona/server/internal/assistant/todolist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/telemetry"
)

type workspaceRead struct {
	rows []readmodel.ListedTodo
	readmodel.TodoProjection
	directions   map[string]string
	now          time.Time
	foldChildren bool
}

func (port briefTodoPort) TraceBoardPhase(ctx context.Context, phase string) (context.Context, func(int)) {
	return telemetry.ListPhase(ctx, telemetry.ListBoard, phase)
}
func (port briefTodoPort) TraceBoardLookup(ctx context.Context) (context.Context, func(string)) {
	return telemetry.ListLookupCtx(ctx, telemetry.ListBoard)
}
func (port briefTodoPort) TraceBoardLock(ctx context.Context, target string) func() {
	return telemetry.ListLock(ctx, telemetry.ListBoard, target)
}

func (port briefTodoPort) readWorkspaceRows(ctx context.Context) (workspaceRead, error) {
	s, list := port.s, telemetry.ListFromContext(ctx, telemetry.ListBoard)
	cfg := todolist.RunPhase(ctx, list, telemetry.PhaseSettings, s.todoListSettings)
	rows, err := todolist.RunPhaseRows(db.WithTerminalHeaders(records.WithHeaderOnly(ctx)), list, telemetry.PhaseCollect, func(ctx context.Context) ([]readmodel.ListedTodo, error) {
		return s.todoReads().Collect(ctx, false, false, nil, cfg.Zone.Location())
	})
	if err != nil {
		return workspaceRead{}, err
	}
	now := s.viewBook.Now()
	pctx, endProject := telemetry.ListPhase(ctx, list, telemetry.PhaseProject)
	p := s.todoReads().Project(pctx, rows, now, s.todoReadRequest(pctx, cfg), nil, false, true)
	p.Apply(rows)
	if p.Err != nil {
		endProject(len(rows))
		return workspaceRead{}, p.Err
	}
	directions := s.todoDirectionLabels(pctx, cfg)
	observeTodoListInput(ctx, directions, func(ctx context.Context) map[string]string { return s.todoDirectionLabels(ctx, cfg) })
	s.observeTodoDirectionAliases(ctx, rows)
	s.populateTodoEffectiveDirections(rows, directions)
	for i, task := range p.Tasks {
		if p.Facts[i].Canonical == nil {
			applyWorkspaceTerminalSection(&rows[i], task.Summary.Phase)
		}
	}
	endProject(len(rows))
	return workspaceRead{rows, p, directions, now, cfg.todosV2FoldChildrenOn()}, nil
}

func applyWorkspaceTerminalSection(row *readmodel.ListedTodo, phase assistantwire.CoreTaskPhase) {
	terminal := assistantwire.TodoBoardSectionKey(phase)
	// Keep the v2 sort order for rows already in the correct terminal bucket.
	if section, _ := row.BoardSection(); workspace.ClosedSection(terminal) && section != terminal {
		row.StateSection = string(terminal)
	}
}

// WorkspaceBoardRevision computes a lightweight revision key without building the board.
func (port briefTodoPort) WorkspaceBoardRevision(ctx context.Context, query modapi.WorkspaceBoardQuery) (string, error) {
	s := port.s
	views, known, taskFPs, stale := s.viewBook.BoardRevisionViews(ctx, &s.revision)
	if query.StaleAfter != 0 || !known || stale {
		return "", nil
	}
	cfg := todolist.RunPhase(ctx, telemetry.ListBoard, telemetry.PhaseSettings, s.todoListSettings)
	return workspace.BoardRevisionDigest(ctx, s.todoListSource(ctx).WithList(telemetry.ListBoard),
		s.revision.Instance(), s.viewBook.Now(), cfg.Zone.Location(), todoRevisionPrefsOf(cfg), s.todoDirectionLabels(ctx, cfg), views, taskFPs)
}

func (port briefTodoPort) WorkspaceBoard(ctx context.Context, query modapi.WorkspaceBoardQuery) (*modapi.WorkspaceBoard, error) {
	key, _ := json.Marshal(query)
	return port.s.todoListResponses.board.Read(todolist.WithRunDeadline(ctx), port.s.todoListSource(ctx).WithList(telemetry.ListBoard), string(key), func(ctx context.Context) (*modapi.WorkspaceBoard, error) {
		return port.buildWorkspaceBoard(ctx, query)
	})
}

func (port briefTodoPort) buildWorkspaceBoard(ctx context.Context, query modapi.WorkspaceBoardQuery) (*modapi.WorkspaceBoard, error) {
	ctx, endBuild := telemetry.ListPhase(ctx, telemetry.ListBoard, telemetry.PhaseBuild)
	read, err := port.readWorkspaceRows(ctx)
	if err != nil {
		endBuild(-1)
		return nil, err
	}
	matched, keptFacts := workspace.FilterBoardRows(ctx, query, read.rows, read.Facts, read.now, func(i int, row readmodel.ListedTodo) (bool, modapi.WorkspaceDirectionID, []repository.TaskRepository) {
		return read.Tasks[i].Listed, modapi.WorkspaceDirectionID(row.EffectiveDirectionID), read.Repos[row.ID]
	}, func(row readmodel.ListedTodo) (assistantwire.TodoBoardSectionKey, time.Time, string, string, bool, string) {
		section, _ := row.BoardSection()
		if sv := row.Supervision; sv != nil && sv.Progress != nil {
			return section, sv.Progress.At, sv.Progress.Line, sv.Progress.Text, row.Responsible != nil, row.Notes
		}
		return section, time.Time{}, "", "", row.Responsible != nil, row.Notes
	}, func(row *readmodel.ListedTodo) { row.ChildSummary = nil })
	readmodel.NameParents(matched)
	board := port.s.todoBoardOf(ctx, matched, readmodel.TodoProjection{Repos: read.Repos, Facts: keptFacts}, read.directions, todoBoardOptions{
		foldChildren: read.foldChildren, includeOpenChildren: query.IncludeOpenChildren,
	})
	endBuild(len(matched))
	return board, nil
}

type workspaceHistoryRow struct {
	item  modapi.WorkspaceHistoryItem
	repos []repository.TaskRepository
}

// Keep the full hierarchy and canonical projection, including superseded
// starts. Live sessions can only change placement among open sections.
type workspaceHistoryKey struct{}

func (port briefTodoPort) workspaceHistoryRows(ctx context.Context) ([]workspaceHistoryRow, error) {
	read, err := port.readWorkspaceRows(context.WithValue(ctx, workspaceHistoryKey{}, true))
	if err != nil {
		return nil, err
	}
	readmodel.NameParents(read.rows)
	var history []workspaceHistoryRow
	for i, row := range read.rows {
		section, _ := row.BoardSection()
		if !read.Tasks[i].Listed || !workspace.ClosedSection(section) {
			continue
		}
		history = append(history, workspaceHistoryRow{
			item:  workspace.HistoryItem(row.ID, row.Title, section, row.UpdatedAt, row.CreatedAt, row.EffectiveDirectionID, row.EffectiveDirectionName, row.PartOf, row.ParentTitle),
			repos: read.Repos[row.ID],
		})
	}
	return history, nil
}

func (port briefTodoPort) WorkspaceHistory(ctx context.Context, query modapi.WorkspaceHistoryQuery) (modapi.WorkspaceHistoryPage, bool, error) {
	rows, err := port.s.todoListResponses.history.Read(ctx, port.s.todoListSource(ctx), "", port.workspaceHistoryRows)
	if err != nil {
		return modapi.WorkspaceHistoryPage{}, false, err
	}
	page, more := taskapp.PageWorkspaceHistory(query, func(yield func(modapi.WorkspaceHistoryItem, []repository.TaskRepository) bool) {
		for _, row := range rows {
			if !yield(row.item, row.repos) {
				return
			}
		}
	})
	return page, more, nil
}
