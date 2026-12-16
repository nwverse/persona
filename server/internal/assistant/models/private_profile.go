package models

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// LeavesPrivateProfile reports whether saving to in place of from, a conversation's execution, leaves the managed
// private profile its transcript lives in (ExecDecl.LeavesPrivateProfile). Such a pick is refused as a pick of another
// engine is (explicit_switch_required), so the apps offer a switch with a handoff instead. External adapters keep
// their own binding path.
func (c *Component) LeavesPrivateProfile(ctx context.Context, from, to ModelPick) bool {
	if from.Launcher == to.Launcher && from.Runtime == to.Runtime && from.Channel == to.Channel ||
		proto.IsExternalLauncher(from.Launcher) || proto.IsExternalLauncher(to.Launcher) {
		return false
	}
	exec := func(p ModelPick) ConversationExecution {
		return ConversationExecution{Launcher: p.Launcher, Runtime: p.Runtime, Channel: p.Channel, Model: p.Model, Effort: p.Effort}
	}
	return c.ExecDecl(ctx).LeavesPrivateProfile(exec(from), exec(to))
}

// privateProfilePickRefusal refuses picking launcher (in) for conversation sid on machine, one that has not switched
// segments, when it leaves the private profile of the launcher its session runs on. A switched conversation's pick is
// checked where its segment is written (the root's logicalUpdatePick).
func (c *Component) privateProfilePickRefusal(ctx context.Context, machine, sid string, in proto.ModelPick) error {
	if switched, err := c.host.LogicalPickConversation(ctx, machine, sid); err != nil || switched != nil {
		return err
	}
	row, known := c.host.Session(ctx, machine, sid)
	if known && row.Launcher != "" && c.LeavesPrivateProfile(ctx, ModelPick{Launcher: row.Launcher}, ModelPick{Launcher: in.Launcher, Runtime: in.Runtime, Channel: in.Channel}) {
		return c.host.LogicalRefusal(ctx, "explicit_switch_required")
	}
	return nil
}

// SwitchConfigDir is the Claude Code profile a new segment on engine starts in: requested when a switch names one,
// else the assistant model binding's, for the native Claude Code launcher only. Runtime and external Claude adapters
// reject config_dir; sending one there would turn a valid switch into a prepare failure.
func (c *Component) SwitchConfigDir(ctx context.Context, engine, requested string) (string, error) {
	if engine != "claude" {
		return "", nil
	}
	if requested != "" {
		return requested, nil
	}
	binding, err := c.ResolveModel(ctx, "assistant")
	return binding.ConfigDir, err
}

// SignedOutFallback reports whether a direction Clear on machine should start its new conversation on ran, the
// launcher the conversation's session last ran on, instead of target, its current pick. A pick saved in place before
// the private profile boundary was checked can leave a conversation whose sends are refused; Clear then starts a new
// Claude Code conversation on target in its new-conversation profile, which the node refuses (not_logged_in) when
// Claude Code says it is signed out. Only that case moves: both launchers run Claude Code, target is not a managed
// connection (whose credentials need no sign-in), ran can run assistant conversations there, and the node answers
// claude.auth_status for that profile with signed out. Anything unknown keeps target, and the node's refusal says why.
func (c *Component) SignedOutFallback(ctx context.Context, machine, target, ran string) bool {
	if ran == "" || ran == target || proto.IsExternalLauncher(target) || proto.IsExternalLauncher(ran) {
		return false
	}
	if _, managed := c.ManagedNamed(ctx, target); managed || AssistantKind(c.LauncherAgent(ctx, machine, target)) != "claude" ||
		AssistantKind(c.LauncherAgent(ctx, machine, ran)) != "claude" || c.ModelPickRefusal(ctx, machine, ran, c.host.Lang(ctx), false) != nil {
		return false
	}
	dir, err := c.SwitchConfigDir(ctx, "claude", "")
	if err != nil {
		return false
	}
	params, err := json.Marshal(map[string]string{"name": target, "purpose": "assistant", "config_dir": dir})
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	raw, err := c.host.PhysicalDeviceLayer().CallNode(ctx, machine, assistantwire.DeviceClaudeAuthStatus, params)
	var st proto.ClaudeAuthStatus
	return err == nil && json.Unmarshal(raw, &st) == nil && st.State == proto.ClaudeNotLoggedIn
}
