package assistant

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/subagentlife"
	"github.com/nwverse/persona/server/internal/proto"
)

// ErrOriginBusy: the conversation's origin changed while a process with the old one's tools works.
var ErrOriginBusy = errors.New("conversation origin changed while the previous assistant process is busy")

// Sender is who has a message sent, as far as it decides what becomes of the process that is not what it asks for.
type Sender struct {
	recovery, restarts, round, supervision bool
}

// SentBy: recovery, a failed turn's own chain, which restarts the process when restarts; round, the background
// supervisor's; supervision, a message of the manager's follow-up role. None of them: the owner, or a relay.
func SentBy(recovery, restarts, round, supervision bool) Sender {
	return Sender{recovery: recovery, restarts: restarts, round: round, supervision: supervision}
}

// Replaces says what a message does with the process it is bound to, which is not what it asks for: true for a new one in
// its place, false to go into it as it is (GoesInto says on what terms). An error refuses the message: the process works,
// and neither may happen.
func (t Target) Replaces(ctx context.Context, by Sender, e modelswitch.Execution, ask agentexec.ReplacementAsk, need agentexec.ReplacementNeed) (bool, error) {
	p := t.bound.ref.p
	// Recovery owns the hold on its failed turn. A role change still waits for pending asks on that process.
	if !need.Active || !p.Alive() || by.restarts && !(need.RoleChanged && need.PendingAsks) {
		return true, nil
	}
	if ask.WritePolicyStale {
		return false, errors.New(i18n.T(i18n.From(ctx), "node-write-boundary.profile_busy"))
	}
	if need.VisitorChanged {
		return false, nodekit.ErrVisitorBusy
	}
	if need.OriginChanged {
		// Unlike a model switch, an origin change cannot queue onto the old process: its built-in tools are the
		// security boundary. Keep the old work intact and let the manager retry once the process is idle.
		return false, ErrOriginBusy
	}
	if proto.IsExternalLauncher(p.start.Launcher) || proto.IsExternalLauncher(ask.Launcher) {
		return false, ExternalRefusal(ctx, "adapter_busy")
	}
	// An ordinary message, not one of the follow-up role's own deliveries, a supervision round or a recovery.
	ordinary := p.start.Agent == "claude" && !by.supervision && !by.recovery && !by.round && !e.Strict
	if (need.RoleChanged || need.SupervisionSwitch) && (!ordinary || need.SupervisionSwitch && (need.Foreground || need.Compacting)) {
		// Do not kill active work, or deliver a new role's message on the old system
		// policy. Manager-generated messages remain queued for an idle retry.
		return false, BusyRefusal(ctx, p, "rpc-errors.assistant_supervision_busy", "rpc-errors.assistant_supervision_background_tasks")
	}
	return false, nil
}

// GoesInto has a message go into the working process it is bound to on what that runs, though it asks for something else:
// a new process would kill the work, and refusing left the user unable to send while the conversation kept starting tasks
// (#1554). restyled: only the tone card differs. until says what the process still runs on, "" for nothing: it is let go
// once it settled then, so that the next message starts on the current one.
func (t Target) GoesInto(by Sender, e modelswitch.Execution, ask agentexec.ReplacementAsk, need agentexec.ReplacementNeed, restyled bool) (until string, err error) {
	if e.Strict && ask.ExecutionChanged && !restyled {
		return "", errors.New("task execution context differs from this conversation; start a new conversation")
	}
	switch {
	case by.recovery:
	case ask.OtherTools && !by.round:
		until = "a supervision round's tools" // still at work after its turn was waited for; a round kept as busy is the round's own
	case need.RoleChanged || need.SupervisionSwitch:
		until = "its earlier task follow-up role or model"
	case need.SameRoleRevision:
		until = "its earlier supervision policy text" // for example after a hub upgrade
	case ask.CategoriesStale:
		until = "its earlier start environment" // its commands already read the new categories
	case restyled:
		until = "its earlier tone card"
	}
	if until != "" {
		t.bound.ref.p.retireOnceSettled()
	}
	return until, nil
}

// BusyRefusal refuses what would cut p's work off: with bgKey when only background tasks hold p, else with msgKey.
func BusyRefusal(ctx context.Context, p *Process, msgKey, bgKey string) error {
	lang := i18n.From(ctx)
	busy, compacting, details := p.HoldsUp()
	if len(details) > 0 && !busy && !compacting {
		return BackgroundBusyRefusal(lang, bgKey, details)
	}
	reason := assistantwire.BusyReasonTurn
	if compacting && !busy {
		reason = assistantwire.BusyReasonCompacting
	}
	return queueRefusal(assistantwire.CodeConversationBusy, i18n.T(lang, msgKey), map[string]any{"reason": reason})
}

// BackgroundBusyRefusal names the background tasks that hold a conversation up.
func BackgroundBusyRefusal(lang i18n.Lang, key string, details []proto.BackgroundTask) error {
	msg, blocking := subagentlife.Blocking(lang, key, details)
	return queueRefusal(assistantwire.CodeConversationBusy, msg, map[string]any{"reason": assistantwire.BusyReasonBackgroundTasks,
		"background_tasks": blocking, "background_tasks_count": len(details)})
}

// CanKeepSettings reports whether p may go on with its own settings under a queued conversation edit: a live Claude or
// Codex process that no recovery replaces. Whether an edit is blocked is the caller's to ask, and only then.
func (p *Process) CanKeepSettings(recovery bool) bool {
	return p != nil && p.Alive() && (p.start.Agent == "claude" || p.start.Agent == "codex") && !recovery
}

// RoutineChanged reports whether a Codex process runs a different routine scope.
func (p *Process) RoutineChanged(execution modelswitch.Execution, want string) bool {
	return p != nil && p.StartedWith().Agent == "codex" &&
		p.StartedWith().CodexRoutine != CodexRoutineScope(execution, want)
}

// ToolsChanged reports whether the tool set or resume-tool visibility differs.
func (p *Process) ToolsChanged(toolSet string, resumeToolsDisabled bool) bool {
	return p != nil && (p.StartedWith().ToolSet != toolSet || p.WithoutResumeTools() != resumeToolsDisabled)
}

// NoAskStale reports that p lacks the no-ask rules it should have or, for Claude, that the MCP mounts prepared for cwd
// changed since it started.
func (o *Owner) NoAskStale(p *Process, cwd string) bool {
	return p != nil && (p.NoAskStale() || p.start.Agent == "claude" && p.start.MCPRevision != o.MCPRevision(cwd))
}

// WritePolicyStale reports that p runs under another write boundary than launch, the policy a start would get now. With
// no policy to go by (none fetched, or invalidated), or one that cannot be verified and would drop p's OS sandbox, p
// keeps the boundary it was started with and is never restarted without it.
func (p *Process) WritePolicyStale(launch proto.AssistantWriteBoundary, known, verified bool) bool {
	started := p.start.WritePolicy
	if !known && launch.IsZero() || !verified && execpolicy.KeepSandbox(started, launch) {
		return false
	}
	return !started.Equal(launch)
}

// replacementPlan is the one-moment decision for a bound process after its work and inventory were read. Its alive
// snapshot is taken once after ReplacementNeed and reused by settlement and exit selection.
type replacementPlan struct {
	p        *Process
	ask      agentexec.ReplacementAsk
	need     agentexec.ReplacementNeed
	alive    bool
	recovery bool
}

// ReplacementPlan reads the process comparison and captures the post-need alive snapshot.
func (p *Process) ReplacementPlan(execution modelswitch.Execution, ask agentexec.ReplacementAsk, recovery bool) replacementPlan {
	return replacementPlan{
		p:        p,
		ask:      ask,
		need:     p.ReplacementNeed(execution, ask),
		alive:    p.Alive(),
		recovery: recovery,
	}
}

// Need is the locked comparison the plan was built from.
func (plan replacementPlan) Need() agentexec.ReplacementNeed { return plan.need }

// StaleReasons records why the replacement path was entered, using the pre-refresh alive snapshot.
func StaleReasons(ask agentexec.ReplacementAsk, modeStale, noAskStale, toolSearchStale, alive, recovery bool) nodekit.RestartWhy {
	var reasons nodekit.RestartWhy
	reasons.When(!alive, "dead")
	reasons.When(ask.ExecutionChanged, "execution")
	reasons.When(modeStale, "mode")
	reasons.When(ask.McpSchemaStale, "mcp_schema")
	reasons.When(noAskStale, "no_ask")
	reasons.When(ask.OtherTools, "tools")
	reasons.When(toolSearchStale, "tool_search")
	reasons.When(ask.CategoriesStale, "categories")
	reasons.When(ask.WritePolicyStale, "write_boundary")
	reasons.When(recovery, "recovery")
	return reasons
}

// NeedsSettle reports whether root must wait for the process to settle before cutting it.
func (plan replacementPlan) NeedsSettle() bool {
	return (plan.ask.OtherTools || plan.ask.McpSchemaStale) && !plan.need.Active &&
		plan.alive && !plan.recovery && plan.p.StartedWith().Agent != "codex"
}

// CategoryResync reports whether the idle-category task inventory resync is relevant.
func (plan replacementPlan) CategoryResync() bool {
	return plan.ask.CategoriesStale && plan.need.Active && !plan.recovery &&
		plan.p.StartedWith().Agent == "claude"
}

// Exit selects the Codex exit path from the captured alive snapshot.
func (plan replacementPlan) Exit(roleChanged bool) (roleChangeCodex, ordinaryCodex, cleanCodexTasks bool) {
	p := plan.p
	roleChangeCodex = roleChanged && p.Codex() != nil && plan.alive
	ordinaryCodex = p.NativeCodex() != nil && plan.alive && !plan.recovery && !roleChangeCodex
	cleanCodexTasks = !plan.recovery && plan.need.CleanCodexTasks && plan.alive
	return roleChangeCodex, ordinaryCodex, cleanCodexTasks
}

// NeedsProcessRestart combines the model switch with root-probed stale tool search or categories.
func (a *Attempt) NeedsProcessRestart(toolSearchStale, categoriesStale bool) bool {
	return a.Switches() || toolSearchStale || categoriesStale
}

// SendContext marks the execution origin decision and attaches the recovery chain.
func (r *Recovery) SendContext(ctx context.Context, restart bool, execution modelswitch.Execution) (context.Context, modelswitch.Execution) {
	execution.OriginDecisionRequired = true
	return WithRecovery(ctx, r, restart), execution
}

// Holds reports whether chain still is conversation id's and, if so, whether it moved the conversation to another model.
func (rs *Recoveries) Holds(id string, chain *Recovery) (current, switched bool) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	current = chain != nil && rs.byID[id] == chain
	return current, current && chain.switched
}

// RecoveryRestarts reports whether a recovery's send replaces p: it was asked to, or p's cache proxy gave up. p nil is no
// process, which the caller refuses when a restart was asked for.
func (p *Process) RecoveryRestarts(asked bool) bool { return asked || p.CacheWarmTripped() }

// Alive is the single post-need process snapshot used by the plan.
func (plan replacementPlan) Alive() bool { return plan.alive }

// SetActive records whether p still works, as the settle probe or the re-read task inventory found it.
func (plan *replacementPlan) SetActive(active bool) { plan.need.Active = active }
