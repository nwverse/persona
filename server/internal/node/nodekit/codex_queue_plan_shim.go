package nodekit

import (
	"github.com/nwverse/persona/server/internal/agentexec/codex/codexqueue"
	"github.com/nwverse/persona/server/internal/rpc"
)

// codexSubmission describes the information needed to match a queue entry.
// The app-server wire format stays with the connection that decodes it.
type codexSubmission interface {
	HasID() bool
	Text() string
	TextOnly() bool
}

// PlanCodexQueuedNow decides which persistent Codex queue entry a Send-now for `want`
// (the first message Persona shows as queued) must steer into the running turn. The pure
// decision moved to agentexec/codex/codexqueue; this generic wrapper keeps nodekit callers
// and tests bound to the local constraint.
func PlanCodexQueuedNow[T codexSubmission](want string, e []T) (T, *rpc.Error) {
	return codexqueue.Plan(want, e)
}

// PlanCodexQueuedStart selects the entry to start intact on an idle interrupted thread via
// thread/queue/start. The pure decision moved to agentexec/codex/codexqueue; this generic
// wrapper keeps nodekit callers and tests bound to the local constraint.
func PlanCodexQueuedStart[T codexSubmission](want string, e []T) (T, *rpc.Error) {
	return codexqueue.PlanStart(want, e)
}

// codexQueueTextMatches is a thin wrapper over the leaf matcher so the nodekit unit test keeps
// covering the normalized prefix rules.
func codexQueueTextMatches(projected, stored string) bool {
	return codexqueue.TextMatches(projected, stored)
}

func codexNormalizeQueueText(s string) string {
	return codexqueue.NormalizeQueueText(s)
}
