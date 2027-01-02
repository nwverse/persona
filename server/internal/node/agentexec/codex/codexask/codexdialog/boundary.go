package codexdialog

import (
	"context"
	"encoding/json"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhooks"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// Codex 0.177.4 only lists this as sessionFlags before thread creation with -c.
// Thread config arrives too late to attest its hash; config.toml reports source user.
type codexBoundaryInput struct {
	Session, Cwd, Tool, ToolUse, Turn string
	Input                             json.RawMessage
}

// BoundarySource captures the process identity at the socket request. The
// memory stays tied to that connection if the conversation is restarted.
type boundarySource struct {
	Session, Directory, Origin string
	Main                       bool
	// Restricted marks a visitor's, guest's or router's process: no pre-tool hook is registered for those.
	Restricted bool
	Launched   proto.AssistantWriteBoundary
	Connection interface {
		Usable() (string, string, bool)
		RememberBoundaryApproval(string, string, string, string, []string, proto.AssistantWriteBoundary, int64)
	}
}

type BoundarySource = boundarySource

// CheckBoundary answers Codex's pre-tool hook. The main conversation is held to the write boundary; every owner
// conversation, main or not, has its Bash commands checked while the hub defines command gates or rules.
func CheckBoundary(ctx context.Context, p BoundarySource, raw json.RawMessage, gate BoundaryGate) nodeclient.CodexBoundaryReply {
	reject := func(reason string) nodeclient.CodexBoundaryReply {
		return nodeclient.NewCodexBoundaryReply(false, reason)
	}
	c := p.Connection
	id, launchDir, origin := p.Session, p.Directory, p.Origin
	thread, activeTurn, open := c.Usable()
	var in codexBoundaryInput
	if !open || json.Unmarshal(raw, &in) != nil || thread == "" || in.Session != thread ||
		!filepath.IsAbs(in.Cwd) || in.ToolUse == "" || in.Turn == "" || (activeTurn != "" && in.Turn != activeTurn) ||
		p.Restricted || origin == "inbox" {
		return reject(nodeclient.CodexBoundaryUnavailable)
	}
	var input struct{ Command string }
	if json.Unmarshal(in.Input, &input) != nil {
		return reject(nodeclient.CodexBoundaryUnavailable)
	}
	// The process's own boundary (immutable) says it was started with it. The main conversation goes without the write
	// boundary only when the node's policy is known to have it off; while it has none to go by, and while its state
	// does not mark the conversation main, the process's word keeps it checked as the main conversation's.
	launched := p.Launched
	policy, generation, known, gated := gate.BoundarySnapshot(ctx)
	writeBoundary := p.Main && (!policy.IsZero() || (!known && !launched.IsZero()))
	if writeBoundary {
		if !gate.BoundaryMain(id) && launched.IsZero() {
			return reject(nodeclient.CodexBoundaryUnavailable)
		}
	} else if !gated {
		return nodeclient.NewCodexBoundaryReply(true, "")
	}
	ctx = gate.WithOwner(ctx)
	if writeBoundary && !launched.IsZero() {
		ctx = hooks.WithWriteBoundaryVouched(ctx)
	}
	now := time.Now()
	ix := proto.Interaction{ID: gate.ToolID(id, in.ToolUse), SessionID: id,
		Cwd: identity.CardCwd(launchDir, in.Cwd), ExecutionCwd: in.Cwd, ToolUseID: in.ToolUse,
		ToolName: in.Tool, ToolInput: in.Input, CreatedAt: now, ExpiresAt: now.Add(nodeclient.CodexBoundaryBudget),
		SessionTitle: gate.MainTitle(id, launchDir)}
	// remember keeps what this call allowed for the approval Codex may ask for next, under the policy it was decided
	// under: only when the node's policy is still the one read above, at the same generation (the check may have
	// refreshed it, even back to the same value); otherwise that approval is checked afresh.
	remember := func(command string, paths []string) {
		if now, nowGeneration, current, _ := gate.BoundarySnapshot(ctx); current && nowGeneration == generation && now.Equal(policy) {
			c.RememberBoundaryApproval(in.ToolUse, in.Turn, in.Cwd, command, paths, policy, generation)
		}
	}
	switch in.Tool {
	case "Bash":
		decision, reason, err := gate.CheckCommand(ctx, input.Command, ix)
		if err != nil {
			return reject(nodeclient.CodexBoundaryUnavailable)
		}
		if decision == "deny" {
			return reject(reason)
		}
		if decision == "allow" {
			remember(gate.Command(input.Command), nil)
		}
	case "apply_patch":
		if !writeBoundary { // command gates check commands only
			return nodeclient.NewCodexBoundaryReply(true, "")
		}
		paths := codexhooks.PatchPaths(input.Command)

		if res, handled, err := gate.CheckPaths(ctx, ix, paths); handled || err != nil {
			if err != nil || res.Allow == nil || !*res.Allow {
				return reject(res.Message)
			}
			remember("", paths)
		}
	default:
		return reject(nodeclient.CodexBoundaryUnavailable)
	}
	return nodeclient.NewCodexBoundaryReply(true, "")
}

type BoundaryGate interface {
	// BoundarySnapshot reads one snapshot of the node's policy: its write boundary and generation, whether it is
	// known, and whether it defines any command gate or rule.
	BoundarySnapshot(context.Context) (policy proto.AssistantWriteBoundary, generation int64, known, gated bool)
	ToolID(string, string) string
	Command(string) string
	BoundaryMain(string) bool
	WithOwner(context.Context) context.Context
	MainTitle(string, string) string
	CheckCommand(context.Context, string, proto.Interaction) (string, string, error)
	CheckPaths(context.Context, proto.Interaction, []string) (proto.Resolution, bool, error)
}
