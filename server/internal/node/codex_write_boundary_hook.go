package node

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhooks"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

func (n *Node) codexBoundaryCommand(key string) string {
	return codexhooks.CommandLineFor(n.dir, n.bin, nodeclient.CodexBoundaryCommand) + " " + key
}

func (n *Node) handleCodexBoundaryHook(ctx context.Context, req sockRequest) nodeclient.CodexBoundaryReply {
	n.mu.Lock()
	p := n.processes.Provisional(req.SessionID)
	n.mu.Unlock()
	c := p.NativeCodex()
	return c.HandlePreToolHook(req.Input, func(id, launchDir, cwd, tool, toolUse, turn, command string, rawInput json.RawMessage, launched proto.AssistantWriteBoundary, isMain bool) nodeclient.CodexBoundaryReply {
		snap := n.commandLink().Snapshot(ctx)
		cfg := snap.Config()
		_, generation, known := snap.Boundary()
		writeBoundary := isMain && (!cfg.WriteBoundary.IsZero() || (!known && !launched.IsZero()))
		if writeBoundary {
			if _, main := n.writeBoundaryMain(id); !main && launched.IsZero() {
				return nodeclient.NewCodexBoundaryReply(false, nodeclient.CodexBoundaryUnavailable)
			}
		} else if len(cfg.Gates) == 0 && len(cfg.Policy.Rules) == 0 {
			return nodeclient.NewCodexBoundaryReply(true, "")
		}
		ctx = context.WithValue(ctx, codexApprovalOwner{}, c)
		if writeBoundary && !launched.IsZero() {
			ctx = hooks.WithWriteBoundaryVouched(ctx)
		}
		now := time.Now()
		ix := proto.Interaction{ID: codexInteractionID(id, "pre-tool", toolUse, "", ""), SessionID: id,
			Cwd: identity.CardCwd(launchDir, cwd), ExecutionCwd: cwd, ToolUseID: toolUse,
			ToolName: tool, ToolInput: rawInput, CreatedAt: now, ExpiresAt: now.Add(nodeclient.CodexBoundaryBudget),
			SessionTitle: n.assistantTitle(id, launchDir)}
		remember := func(cmd string, paths []string) {
			if now, nowGeneration, current := n.commandLink().Snapshot(ctx).Boundary(); current && nowGeneration == generation && now.Equal(cfg.WriteBoundary) {
				c.RememberBoundaryApproval(toolUse, turn, cwd, cmd, paths, cfg.WriteBoundary, generation)
			}
		}
		switch tool {
		case "Bash":
			decision, reason, err := n.commandGate().Check(ctx, id, cwd, command, ix)
			if err != nil {
				return nodeclient.NewCodexBoundaryReply(false, nodeclient.CodexBoundaryUnavailable)
			}
			if decision == "deny" {
				return nodeclient.NewCodexBoundaryReply(false, reason)
			}
			if decision == "allow" {
				remember(unwrapShell(command), nil)
			}
		case "apply_patch":
			if !writeBoundary {
				return nodeclient.NewCodexBoundaryReply(true, "")
			}
			paths := codexhooks.PatchPaths(command)
			d := n.FileBoundaryDecision(ctx, id, cwd, tool, rawInput, paths)
			if res, handled, err := n.ResolveWriteBoundary(ctx, ix, d); handled || err != nil {
				if err != nil || res.Allow == nil || !*res.Allow {
					return nodeclient.NewCodexBoundaryReply(false, res.Message)
				}
				remember("", paths)
			}
		default:
			return nodeclient.NewCodexBoundaryReply(false, nodeclient.CodexBoundaryUnavailable)
		}
		return nodeclient.NewCodexBoundaryReply(true, "")
	})
}
