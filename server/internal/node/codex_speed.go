package node

import (
	"context"
	"errors"
	"slices"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart/codexterminal"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Speed is a separate RPC so an older node cannot silently ignore it in modes.
// There is no optimistic or next-message fallback for a billable speed choice.
func (n *Node) setSessionSpeed(ctx context.Context, id, tier string) error {
	tier = codex.TierID(tier)
	if !codex.ValidSpeedTier(tier) {
		return speedUnsupported()
	}
	unlock, err := n.execution().InputTurn(ctx, id, &n.sessionLaunch, n.books().Switches())
	if err != nil {
		return err
	}
	defer unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	n.mu.Lock()
	proc := n.processes.Session(id)
	n.mu.Unlock()
	if proc != nil && proc.StartedWith().Agent == "codex" && proc.Codex() != nil {
		return n.setCodexSpeed(ctx, proc.Codex(), tier)
	}
	c, thread, ok := n.codexPool.EffortThreadCtx(ctx, id)
	if !ok {
		return n.setTerminalSpeed(ctx, id, tier)
	}
	return n.codexPool.SetSpeed(ctx, id, tier, c, thread, n.metaOf(id).Tail().Model)
}

// setCodexTerminalSpeed uses the same rollout acknowledgment as terminal model changes, with the input lock held by
// setSessionSpeed through confirmation.
func (n *Node) setCodexTerminalSpeed(ctx context.Context, id, tier string) error {
	t, why, live := n.terminalModes().OnTerminalCtx(ctx, id, true)
	if !live {
		return speedUnsupported()
	}
	if why != nil {
		var rejected *rpc.Error
		if errors.As(why, &rejected) && rejected.Code == proto.CodeModesCodexNoRollout {
			return why
		}
		return speedUnsupported()
	}
	n.forgetMeta(t.Rollout)
	now := n.terminalModes().TerminalSettingsOf(id, t, terminalFacts(n.metaOf(id)))
	model, _ := codexterminal.ModelEffortsIn(t.Home, now.Model)
	if !slices.ContainsFunc(codex.SpeedChoices(model.Tiers), func(choice proto.ServiceTier) bool { return choice.ID == tier }) {
		return speedUnsupported()
	}
	native := tier
	switch tier {
	case "default":
		native = "standard"
	case "priority":
		native = "fast"
	}
	_, err := n.terminalModes().ApplyTerminalSettings(ctx, id, t, "/model --speed="+native, codexterminal.TerminalSettings{Tier: tier})
	var outcome *rpc.Error
	if errors.As(err, &outcome) {
		switch outcome.Code {
		case proto.CodeModesCodexRefused:
			return sessionexec.Refusal("session_speed_refused", outcome.Message, nil)
		case proto.CodeModesCodexUnconfirmed:
			return terminalSpeedUnconfirmed()
		}
	}
	return err
}
