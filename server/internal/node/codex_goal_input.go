package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask/codexdialog"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec/inputwire"
)

// CheckGoalInput uses the same write lease and screen admission as a message.
func (n *Node) CheckGoalInput(ctx context.Context, id string) error {
	return codexhome.CheckTerminalWakeInput(ctx, id, codexhome.NewWakeInputPorts(
		n.paneOf,
		n.execution().Writes().Enter,
		func(ctx context.Context, pane string) error {
			return n.terminalInput().Check(ctx, pane, n.cli("codex"), inputwire.SendOptions{})
		},
	))
}

func (n *Node) TypeGoal(ctx context.Context, id, path, cmd, want string) (bool, error) {
	pane := n.paneOf(id)
	if pane == "" {
		return false, nil
	}
	// The typed command flow and its rollout confirmation poll live in codexhome; the durable
	// ownership proof is recorded by the sync after the command succeeds.
	if _, err := codexhome.TypeGoalCommand(ctx, id, pane, path, cmd, want, codexhome.NewGoalCommandPorts(
		func(id string) (func(), bool) { return n.execution().Writes().TryTake(id) },
		func(ctx context.Context, pane string) error {
			return n.terminalInput().Check(ctx, pane, n.cli("codex"), inputwire.SendOptions{})
		},
		n.terminalInput().Prompt,
		func(pane, cmd string) { n.execution().Input().Typed(pane, cmd) },
		sessionexec.Uncertain,
		codexdialog.Confirm,
		codexdialog.Step,
	)); err != nil {
		return false, err
	}
	return true, nil
}

func init() {
	nodeRPC(methodName(assistantwire.NodeGoalSync), func(n *Node, ctx context.Context, p assistantwire.GoalSyncParams) (assistantwire.GoalSyncReply, error) {
		return n.codexPool.SyncGoal(ctx, p, n, n.identityReader().Path)
	})
}
