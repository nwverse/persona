package modapi

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// TaskWorkspacePath is the module's manager-local route prefix.
const TaskWorkspacePath = assistantwire.TaskWorkspacePath

type WorkspaceDirectionID = wireids.ConversationID
type WorkspaceRepositoryID = assistantwire.TodoRepositoryID

// WorkspaceBoardQuery narrows the board to matching tasks. Zero values leave the corresponding filter off.
type WorkspaceBoardQuery struct {
	Direction  WorkspaceDirectionID
	Repository WorkspaceRepositoryID
	StaleAfter time.Duration
}

// WorkspaceBoard uses the same wire contract as the board in the legacy to-do list.
type WorkspaceBoard = assistantwire.TodoBoardProjection
