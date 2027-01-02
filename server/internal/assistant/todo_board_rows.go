package assistant

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/task/workspace"
	"github.com/nwverse/persona/server/internal/assistant/todo/readmodel"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The board projection's root side (#15774): the options a board read passes, and each listed to-do's effective
// direction. The projection itself is task/workspace's, and the listed rows answer it in todo/readmodel.

type todoBoardOptions struct {
	foldChildren        bool
	includeOpenChildren bool
	listCounts          *assistantwire.TodoCounts // Legacy rollup. When nil, count all tasks in their own buckets.
}

// populateTodoEffectiveDirections attaches read-only effective_direction_id and
// effective_direction_name onto each readmodel.ListedTodo in items. Callers must invoke this only when
// todos_v2 is enabled.
func (s *Service) populateTodoEffectiveDirections(items []readmodel.ListedTodo, directions map[string]string) {
	if len(items) == 0 {
		return
	}
	resolved := s.directionOwners(items, true).resolveEffectiveDirections(items, directions)
	for i := range items {
		dirID := resolved[items[i].ID]
		items[i].EffectiveDirectionID = dirID
		items[i].EffectiveDirectionName = strings.TrimSpace(directions[dirID])
	}
}

// resolveEffectiveDirections is each of items' effective direction, by to-do id (workspace.EffectiveDirections).
func (tb *treeBuild) resolveEffectiveDirections(items []readmodel.ListedTodo, directions map[string]string) map[string]string {
	rows := make([]workspace.DirectionRow, len(items))
	for i := range items {
		rows[i] = listedDirectionRow{tb, &items[i]}
	}
	return workspace.EffectiveDirections(rows, directions)
}

// listedDirectionRow is a listed to-do as its effective direction is resolved (workspace.DirectionRow), its owner as tb
// reads it.
type listedDirectionRow struct {
	tb *treeBuild
	t  *readmodel.ListedTodo
}

func (r listedDirectionRow) ID() string            { return r.t.ID }
func (r listedDirectionRow) PartOf() string        { return r.t.PartOf }
func (r listedDirectionRow) OwnDirection() string  { return r.t.DirectionID }
func (r listedDirectionRow) DirectionStored() bool { return r.t.DirectionStored }
func (r listedDirectionRow) Owner() string         { return r.tb.taskOwner(r.t.Todo) }
func (r listedDirectionRow) Origin() string        { return r.t.Origin }
