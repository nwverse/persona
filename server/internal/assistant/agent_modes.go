package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentwait"
	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/custody"
	"github.com/nwverse/persona/server/internal/assistant/outboundonce"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/proto"
)

// agent_modes adjusts a running coding Agent's model, effort, or permission_mode via DeviceSessionModes (#17863, #10297).

const agentModesWait = 90 * time.Second

// checkModeChangeCaller refuses a mode change from a guest, Inbox/external-source or unverifiable caller.
func (s *Service) checkModeChangeCaller(ctx context.Context, callerMachine, self string) error {
	r := s.callerRestrictions(ctx, s.canonical(callerMachine), self)
	return permconfirm.ModeChangeCallerError(r.guest, r.waking, r.external, r.tainted, r.failed)
}

type agentModesArgs struct{ Machine, SessionID, Model, Effort, PermissionMode string }

func (s *Service) toolAgentModes(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	m, sid, model, effort, perm, err := agentwait.DecodeAgentModesArgs(args)
	if err != nil {
		return "", err
	}
	a := agentModesArgs{Machine: m, SessionID: sid, Model: model, Effort: effort, PermissionMode: perm}
	am, c, err := s.findAgentFor(ctx, machine, self, a.Machine, a.SessionID, custody.ActionModes())
	if err != nil {
		return "", err
	}
	effPerm, noop, err := s.validateAgentModesTarget(ctx, self, am, c, a)
	if err != nil {
		return "", err
	}
	if noop {
		return fmt.Sprintf("%s on %s is already in permission_mode %s: nothing changed.", agentLabel(c), am.Name, c.PermissionMode), nil
	}

	approvedFrom := c.PermissionMode
	approvalInput, err := agentwait.MarshalAgentModesProposal(am.ID, c.SessionID, approvedFrom, a.Model, a.Effort, effPerm)
	if err != nil {
		return "", err
	}

	changesSummary := agentwait.FormatAgentModesChanges(approvedFrom, a.Model, a.Effort, effPerm)
	directWithinCeiling := false
	callerCeiling := ""
	if effPerm != "" {
		// Guests, Inbox, external turns and unverifiable callers cannot change permissions, even below the ceiling.
		if err := s.checkModeChangeCaller(ctx, machine, self); err != nil {
			return "", err
		}
		callerCeiling, _ = s.callerCapabilityCeiling(ctx, machine, self, true)
		if permconfirm.DirectModeChangeAllowed(callerCeiling, c.PermissionMode, effPerm, c.StartedByPersona) {
			// Within the supervisor's verified authority: apply directly. The session_mode_changes row and the work
			// event below keep the record; only a wider mode asks the owner.
			directWithinCeiling = true
		} else {
			resText, allowed, err := s.confirmAgentPermissionMode(ctx, machine, self, am, c, approvedFrom, effPerm, changesSummary, approvalInput)
			if err != nil {
				return "", err
			}
			if !allowed {
				return resText, nil
			}
		}
	} else {
		summary := agentLabel(c) + " · " + am.Name + "\n\n" + changesSummary
		if ok, outcome, err := s.outboundGate().ConfirmTo(ctx, machine, self, am.ID, c.SessionID, false, "agent_modes", "", summary, approvalInput); err != nil {
			return "", err
		} else if !ok {
			return outboundonce.NotDone(outcome, "The user declined on the phone: nothing changed.", "nothing changed"), nil
		}
	}

	// Re-check after confirmation wait: the target may have stopped, moved spaces, become read-only, or gained an
	// unresolved approval while the card was waiting.
	am, c, err = s.findAgentFor(ctx, machine, self, am.ID, c.SessionID, custody.ActionModes())
	if err != nil {
		return "", fmt.Errorf("the Agent is no longer available in this space after confirmation: %w. Nothing changed", err)
	}
	recheckArgs := a
	recheckArgs.PermissionMode = effPerm
	effPerm, noop, err = s.validateAgentModesTarget(ctx, self, am, c, recheckArgs)
	if err != nil {
		return "", err
	}
	if noop {
		return fmt.Sprintf("%s on %s is already in permission_mode %s: nothing changed.", agentLabel(c), am.Name, c.PermissionMode), nil
	}
	// A direct change had no wait; re-verify source and ceiling right before writing in case authority narrowed.
	if directWithinCeiling && effPerm != "" {
		if err := s.checkModeChangeCaller(ctx, machine, self); err != nil {
			return "", err
		}
		level, _ := s.callerCapabilityCeiling(ctx, machine, self, true)
		if err := permconfirm.ModeChangeCeilingError(level, c.PermissionMode, effPerm, c.StartedByPersona); err != nil {
			return "", err
		}
		callerCeiling = level
	}

	params := map[string]any{"session_id": c.SessionID}
	for _, kv := range [][2]string{{"model", a.Model}, {"effort", a.Effort}, {"permission_mode", effPerm}} {
		if kv[1] != "" {
			params[kv[0]] = kv[1]
		}
	}

	wctx, cancel := context.WithTimeout(ctx, agentModesWait)
	defer cancel()
	var reply struct {
		Changed       *bool  `json:"changed"`
		Applied       string `json:"applied"`
		PendingEffort string `json:"pending_effort"`
		Queued        bool   `json:"queued"`
	}
	if err := s.call(wctx, am.ID, DeviceSessionModes, params, &reply); err != nil {
		return "", fmt.Errorf("%s on %s: %w", agentLabel(c), am.Name, err)
	}

	appliedChanges := agentwait.FormatAgentModesChanges(c.PermissionMode, a.Model, a.Effort, effPerm)
	s.logf("agent_modes %s on %s: %s (from %s)", short(c.SessionID), am.ID, appliedChanges, short(self))
	if directWithinCeiling {
		if _, changingPerm := params["permission_mode"]; changingPerm {
			// The change was admitted inside the caller's own ceiling, so no owner card existed; keep the audit trail
			// the owner-answered card path writes ("ask_supervisor_answered"). The node additionally records the
			// session_mode_changes row with the assistant actor.
			s.workEvent(machine, self, permconfirm.WorkEventModeWithinCeiling,
				permconfirm.WithinCeilingEventPayload("agent_modes", am.ID, c.SessionID, c.PermissionMode, effPerm, callerCeiling))
		}
	}
	if reply.Changed != nil && !*reply.Changed && reply.Applied != "restart" && reply.Applied != "queued" && reply.PendingEffort == "" && !reply.Queued {
		return fmt.Sprintf("%s on %s already matched (%s): nothing changed.", agentLabel(c), am.Name, appliedChanges), nil
	}
	// A Codex pane can acknowledge a next-turn selection with applied alone.
	queuedPick := reply.Queued || (reply.Applied == "queued" && effPerm == "" && c.Agent == "codex")
	if notes := agentwait.AgentModesNotes(reply.Applied, reply.PendingEffort, queuedPick); len(notes) > 0 {
		return fmt.Sprintf("Updated %s on %s: %s (%s).", agentLabel(c), am.Name, appliedChanges, strings.Join(notes, "; ")), nil
	}
	return fmt.Sprintf("Updated %s on %s: %s.", agentLabel(c), am.Name, appliedChanges), nil
}

// validateAgentModesTarget checks every policy and capability guard for changing c's modes. It returns the effective
// permission mode to apply (empty when already equal to c.PermissionMode) and whether the entire request is a no-op.
func (s *Service) validateAgentModesTarget(ctx context.Context, self string, am Device, c proto.Session, a agentModesArgs) (effPerm string, noop bool, err error) {
	label := agentLabel(c)
	if c.Assistant {
		return "", false, errors.New("that is an assistant conversation, not a coding agent: change its model or settings in Model settings or conversations_switch")
	}
	if (stoppedAgent(c) || c.Status == proto.StatusOffline) && !agentwait.StoppedClaudeModesTarget(c) {
		return "", false, fmt.Errorf("%s on %s has stopped or is offline: session.modes only adjusts running Agents or stopped Claude Code terminal sessions. Nothing changed", label, am.Name)
	}
	if err := s.externalSessionRefusal(ctx, self, am, c); err != nil {
		return "", false, err
	}
	effPerm = a.PermissionMode
	if effPerm != "" && c.PermissionMode != "" && c.PermissionMode == effPerm {
		effPerm = ""
	}
	if a.Model == "" && a.Effort == "" && effPerm == "" {
		return "", true, nil
	}
	if effPerm != "" {
		if s.sessionUnresolvedApproval(c) {
			return "", false, fmt.Errorf("%s has an unresolved approval or question waiting for the owner: resolve it directly first; changing permission_mode never grants or dismisses approvals. Nothing changed", label)
		}
		ro, err := s.isReadonlyTaskSession(ctx, am.ID, c.SessionID)
		if err != nil {
			return "", false, fmt.Errorf("cannot verify whether %s is a read-only task: %w. Nothing changed", label, err)
		}
		if ro {
			return "", false, fmt.Errorf("%s is running a read-only task: its permission_mode cannot be changed through agent_modes. For write access, continue the same task with task_plan: continues, continues_why and readonly: false. Nothing changed", label)
		}
	}
	if err := agentwait.ModesCapabilityRefusal(c, agentLabel(c), am.Name, a.Model, a.Effort, effPerm); err != nil {
		return "", false, err
	}
	return effPerm, false, nil
}

// isReadonlyTaskSession reports an open read-only started-plan task; store errors fail closed against permission changes.
func (s *Service) isReadonlyTaskSession(ctx context.Context, machine, sid string) (bool, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return false, err
	}
	todo, ok := s.taskOf(ctx, machine, sid)
	if !ok {
		return false, nil
	}
	plans, err := s.conversationPlans(ctx, todo.Origin)
	if err != nil {
		return false, err
	}
	for _, plan := range plans {
		if plan.State == planStarted && slices.ContainsFunc(plan.Tasks, func(t PlanTask) bool {
			return t.TodoID == todo.ID && t.Readonly
		}) {
			return true, nil
		}
	}
	return false, nil
}

func (s *Service) confirmAgentPermissionMode(ctx context.Context, machine, self string, am Device, c proto.Session, fromMode, toMode, changes string, input json.RawMessage) (string, bool, error) {
	now := time.Now().UTC()
	cwd := ""
	if conv, ok := s.session(ctx, machine, self); ok {
		cwd = conv.Cwd
	}
	ix := permconfirm.PermissionModeCard(s.lang(ctx), "ix_"+randomHex(6), machine, self, toMode, agentLabel(c), am.Name, changes, cwd, input, now)
	r, err := s.Ask(withCard(ctx, cardSecretForm), ix)
	if errors.Is(err, cardanswer.ErrUserSpoke) {
		return "The user wrote in the conversation instead of confirming: nothing changed.", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if !validInternalAnswer(ix, r) {
		return outboundonce.NotDone(r.Outcome(), "The user declined on the phone: nothing changed.", "nothing changed"), false, nil
	}
	return "", true, nil
}
