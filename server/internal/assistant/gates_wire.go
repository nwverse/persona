package assistant

import (
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Weakest-link delivery gate states across a to-do's bound Target Repos under todos_v2.
const (
	repoGateBlockedCI       = assistantwire.TodoRepoGateStateBlockedCi
	repoGateBlockedConflict = assistantwire.TodoRepoGateStateBlockedConflict
	repoGateBlockedChanges  = assistantwire.TodoRepoGateStateBlockedChanges
	repoGateAwaitingReview  = assistantwire.TodoRepoGateStateAwaitingReview
	repoGateChecksPending   = assistantwire.TodoRepoGateStateChecksPending
	repoGateMissingPR       = assistantwire.TodoRepoGateStateMissingPr
	repoGateReady           = assistantwire.TodoRepoGateStateReady
	repoGateReferenceOnly   = assistantwire.TodoRepoGateStateReferenceOnly
)

func projectRepoGate(t Todo, bound []repository.TaskRepository) *assistantwire.RepoGate {
	gate := aggregateRepoGate(buildRepoGateInputs(t, bound))
	if gate != nil && gate.State == repoGateMissingPR {
		// Keep the target count and missing_pr state. Without a delivery PR there is no blocker to name.
		gate.BlockingRepo = ""
	}
	return gate
}
