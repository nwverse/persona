package node

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/node/secgate"
)

// The socket owns caller proof and acknowledgment after a complete write.
func (n *Node) hookRequest(ctx context.Context, req sockRequest, owns func(string) bool, postWrite *func()) (any, error) {
	gate := permissionGate{bashGate{n}, req}
	approvals := hooks.NewApprovals(n.toolGate.Authorizer(), n.toolGate.Questions(), n.toolGate.Receipts()).
		WithPermission(gate, gate, gate).WithTerminal(n, n, planThenWatch, planThenEvery)
	tools := hooks.NewTools(approvals, n.state, &n.answerOnly, gate).
		WithBash(gate, gate, n.guests(nil)).WithCards(gate, agentWatch, agentGone)
	dispatch := n.flow.Observation(n, n, gate).Live(n.peer, n.resumeWindow > 0, n.hookGuard()).
		WithEvents(n, n, n, conversationEditor{n}).WithTools(tools)
	out, err := dispatch.Handle(ctx, req, owns, postWrite)
	switch v := out.(type) {
	case hooks.Decision:
		return preToolOutput(v, err)
	case hookwire.Continue:
		return map[string]any{"continue": true}, err
	case hookwire.Elicited:
		return elicitationOutput(v.Card, v.Resolution), err
	case hookwire.Refusal:
		return permissionDecision(map[string]any{"behavior": "deny", "message": v.Message}), err
	case hookwire.PlanRejection:
		return permissionDecision(map[string]any{"behavior": "deny", "message": secgate.PlanDenyMessage(v.Resolution)}), err
	case hookwire.PlanApproval:
		return permissionDecision(secgate.PlanAllowDecision(v.Input, v.Mode)), err
	case hookwire.Answers:
		var input map[string]any
		_ = json.Unmarshal(v.Input, &input)
		input["answers"] = v.Resolution.Answers
		return permissionDecision(map[string]any{"behavior": "allow", "updatedInput": input}), err
	}
	return out, err
}

func permissionDecision(d map[string]any) any {
	return map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": "PermissionRequest", "decision": d}}
}

func (n *Node) replay() *hooks.Replay {
	return hooks.NewReplay(n.peer, n.flow.Ahead(), n.toolGate.Questions(), n.ownPane, n.flow.Observation(n, n, bashGate{n}).Replay, hooks.NewScripts(n.peer, n.flow.Outbox(), n).NotifyCall, n.logf).
		WithStopLoss(n.processes.StopLoss(), n.lookupStopLossSession, func(pane string) string { id, _ := n.ScriptPane(pane); return id }, n.reportTodo)
}

func (n *Node) hookGuard() secgate.HookGuard {
	return secgate.NewHookGuard(n.state, n.flow.Turns(), n, n.commandGate()).WithDirectories(n.home, n.dir)
}
