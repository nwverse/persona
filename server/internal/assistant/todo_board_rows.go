package assistant

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The board projection's root side (#15774): the section constants, the options a board read passes, the section a
// listed to-do files under, and its effective direction.

const (
	boardSectionNeedsYou      = assistantwire.TodoBoardSectionKeyNeedsYou
	boardSectionCanWait       = assistantwire.TodoBoardSectionKeyCanWait
	boardSectionInProgress    = assistantwire.TodoBoardSectionKeyInProgress
	boardSectionPendingReview = assistantwire.TodoBoardSectionKeyPendingReview
	boardSectionWaiting       = assistantwire.TodoBoardSectionKeyWaiting
	boardSectionTodo          = assistantwire.TodoBoardSectionKeyTodo
	boardSectionSomeday       = assistantwire.TodoBoardSectionKeySomeday
	boardSectionDone          = assistantwire.TodoBoardSectionKeyDone
	boardSectionCancelled     = assistantwire.TodoBoardSectionKeyCancelled
)

type todoBoardOptions struct {
	foldChildren        bool
	includeOpenChildren bool
	listCounts          *assistantwire.TodoCounts // Legacy rollup. When nil, count all tasks in their own buckets.
}

// buildTodoBoardProjectionWithOptions deterministically computes the complete server-owned board projection tree
// for GET /api/v1/todos under todos_v2=true from the projected rows and their list counts.
func buildTodoBoardProjectionWithOptions(items []listedTodo, directions map[string]string, foldChildren bool, listCounts assistantwire.TodoCounts) *assistantwire.TodoBoardProjection {
	return projectTodoBoard(items, directions, todoBoardOptions{foldChildren: foldChildren, listCounts: &listCounts})
}

// classifyBoardSection maps a listedTodo to a board section and a deterministic
// sub-section priority, respecting the server-computed todo_view when present.
func classifyBoardSection(t listedTodo) (section assistantwire.TodoBoardSectionKey, subOrder int) {
	if t.stateSection != "" {
		if t.stateSection == "can_wait" && t.View != nil && t.View.Section == assistantwire.TodoListSectionNeedsYou && t.View.CanWait {
			return boardSectionNeedsYou, 0
		}
		if t.stateSection == string(assistantwire.TodoListSectionWorking) {
			return boardSectionInProgress, 0
		}
		return assistantwire.TodoBoardSectionKey(t.stateSection), 0
	}
	if v := t.View; v != nil {
		switch {
		case v.Reason == assistantwire.TodoReasonCanceled || projectionViewIsClosed(*v) && t.Cancelled():
			return boardSectionCancelled, 0
		case v.Section == assistantwire.TodoListSectionCanWait:
			return boardSectionCanWait, 0
		case v.Section == assistantwire.TodoListSectionNeedsYou || v.Phase == assistantwire.TodoPhaseNeedsYou:
			return boardSectionNeedsYou, 0
		case projectionViewIsClosed(*v):
			if v.Section == assistantwire.TodoListSectionJustFinished {
				return boardSectionDone, 0
			}
			return boardSectionDone, 1
		case v.Section == assistantwire.TodoListSectionSomeday || v.Phase == assistantwire.TodoPhaseSomeday:
			return boardSectionSomeday, 0
		case t.Supervision != nil && t.Supervision.State == reviewPending:
			return boardSectionPendingReview, 0
		case v.Section == assistantwire.TodoListSectionJustFinished:
			return boardSectionPendingReview, 1
		case v.Section == assistantwire.TodoListSectionWorking || v.Phase == assistantwire.TodoPhaseWorking:
			return boardSectionInProgress, 0
		case v.Section == assistantwire.TodoListSectionWaiting || v.Phase == assistantwire.TodoPhaseWaiting:
			return boardSectionWaiting, 0
		default:
			return boardSectionTodo, 0
		}
	}

	// Fallback for direct unit-test inputs without precomputed View.
	switch {
	case t.Cancelled():
		return boardSectionCancelled, 0
	case t.closedForGood():
		return boardSectionDone, 1
	case t.SomedayUntil != nil:
		return boardSectionSomeday, 0
	case t.StartError != "" || t.Ask != nil || (t.Supervision != nil && t.Supervision.State == reviewNeedsUser):
		return boardSectionNeedsYou, 0
	case t.Supervision != nil && t.Supervision.State == reviewPending:
		return boardSectionPendingReview, 0
	case t.Supervision != nil && t.Supervision.State == reviewParked,
		t.Wait != nil,
		repoGateOpenNonDraftPR(t.RepoGate):
		return boardSectionWaiting, 0
	default:
		for _, a := range t.Agents {
			if a.ReleasedAt == nil && a.DismissedAt == nil {
				return boardSectionInProgress, 0
			}
		}
		return boardSectionTodo, 0
	}
}

// populateTodoEffectiveDirections attaches read-only effective_direction_id and
// effective_direction_name onto each listedTodo in items. Callers must invoke this only when
// todos_v2 is enabled.
func (s *Service) populateTodoEffectiveDirections(items []listedTodo, directions map[string]string) {
	if len(items) == 0 {
		return
	}
	resolved := s.directionOwners(items).resolveEffectiveDirections(items, directions)
	for i := range items {
		dirID := resolved[items[i].ID]
		items[i].EffectiveDirectionID = dirID
		items[i].EffectiveDirectionName = strings.TrimSpace(directions[dirID])
	}
}
