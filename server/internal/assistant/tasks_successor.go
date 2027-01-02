package assistant

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/agentnaming"
	"github.com/nwverse/persona/server/internal/assistant/models"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// A task whose agents have all stopped (read-only: node stopped.go, #4754) goes on with a new agent when the user asks
// it to: a message on its card (route) or its Retry. The new agent starts on the computer, in the directory and with
// the current configuration of the previous role when enabled; its first message is the user's, after who worked on the task before and
// that agent's last reply (prompts agents/task_successor); it is linked to the task as the first was, and the card's
// feed line says a new agent took it. Persona's own follow-ups (relayed answers, rework, digests) are not delivered to
// a stopped agent and start nothing: errTaskAgentsStopped.

// errTaskAgentsStopped: every agent of the task has stopped; nothing was sent.
var errTaskAgentsStopped = errors.New("every agent of this task has stopped and is read-only: nothing was sent. " +
	"A message on the task's card starts a new agent for it; to go on with a stopped agent's own context, resume it on " +
	"purpose with agent_send (resume true, resume_why), or the user can with Resume on its terminal page")

// liveTaskAgents are the task's agents that have not stopped; last is the latest of all when none is left.
func liveTaskAgents(agents []proto.Session) ([]proto.Session, proto.Session) {
	return agentdelivery.LiveTaskAgents(agents)
}

// successorRuntimeKey is scoped to a single owner reply, including a replay of its saved receipt.
type successorRuntimeKey struct{}

// startTaskSuccessor starts a new agent for task t after its stopped agent last, with the user's text as its first
// message, and links it to t.
func (s *Service) startTaskSuccessor(ctx context.Context, t todobook.Todo, last proto.Session, text string) (proto.Session, error) {
	m, lookupErr := s.taskDevice(ctx, last.MachineID)
	if lookupErr != nil {
		return proto.Session{}, lookupErr
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), agentStartTimeout)
	defer cancel()
	sctx = s.withVisitorOrigin(context.WithValue(sctx, placementTaskKey{}, t.ID), t.Origin)
	prev, known := s.resolvedLaunchFor(sctx, last.MachineID, last.SessionID)
	prior := agentdelivery.OptionalLaunch(prev, known)
	runtime, _ := ctx.Value(successorRuntimeKey{}).(string)
	var fit models.StartAgent
	confirmed, err := agentdelivery.LoadSuccessorConfirmed(prev, last.PermissionMode, t.ID,
		func() (*PlanTask, error) { return s.confirmedExecution(sctx, t) },
		func(pt *PlanTask) string { return pt.Permission })
	if err != nil {
		return proto.Session{}, err
	}
	mode, planCap := confirmed.replacementPermission()
	resolved, pick, err := s.models().ResolveTaskSuccessor(sctx, m, last, t.ID, runtime, prior, mode, planCap, &fit)
	if err != nil {
		return proto.Session{}, err
	}
	resolved = resolved.FollowReadonlyMode(prev, "")
	if err := s.checkReplacement(sctx, confirmed, m, resolved, fit, last.Cwd); err != nil {
		return proto.Session{}, err
	}
	agent := agentdelivery.SuccessorAgent(last.Agent, resolved, pick != nil, func() string { return s.models().LauncherAgent(sctx, last.MachineID, last.Launcher) })
	lang, planTask := answerLanguage(s.hello(ctx).Locale), s.planTaskForTodo(sctx, t, confirmed)
	ownerOK := s.todoAllowsOwnerContext(sctx, t, planTask)
	successor := prompts.TaskSuccessor{Previous: agentLabel(last), PreviousID: last.SessionID,
		LastReply: clip(last.LastText, 2000), Files: prompts.RenderTaskFiles(lang)}
	prompt := agentdelivery.RenderSuccessorPrompt(agent, text, lang, successor, resolved.Capability == "readonly", ownerOK, func() string {
		return s.todoHandoffDecisionsContext(sctx, t.ID)
	})
	prompt = s.withRoleInstruction(sctx, agent, prompt, pick)
	if ownerOK {
		prompt = s.withTodoAgentNotes(sctx, m, last.Cwd, t.ID, planTask, &t, prompt)
	}
	params := map[string]any{"cwd": last.Cwd, "tab_name": t.Title, "prompt": prompt}
	taskapp.ApplyReplyImagesToParams(ctx, params, text, decisionTextMax)
	agentnaming.SetExplicitStartTitle(params, t.Title)
	bc := proto.MergeBoundaryConstraints(s.sessionBoundaryConstraints(sctx, last.MachineID, last.SessionID), s.todoBoundaryConstraints(t.ID, confirmed))
	agentdelivery.ApplySuccessorPermissionParams(params, &resolved, bc, last.PermissionMode, pick != nil, pick != nil && pick.Tier.Readonly, confirmed != nil, fit, func() {
		s.models().ApplyResolvedToParams(sctx, resolved, params, fit)
		delete(params, "permission_mode")
		dispatchAllowAll(sctx, s, m, cmp.Or(resolved.LegacyLauncher, last.Launcher), params)
	})
	if err := s.holdToPlan(sctx, t, nil, resolved, fit, params); err != nil {
		return proto.Session{}, err
	}
	c, err := s.startResolved(agentdelivery.ForSuccessor(sctx), resolved, params, launchCustodyMeta{
		ParentKind: db.CustodyParentConversation, ParentSession: todobook.SupervisorOf(t), Origin: "task_successor", TodoID: t.ID, confirmed: confirmed,
	})
	if err != nil {
		if agentdelivery.StartUnsure(sctx, err, sendUnknown(err)) {
			return proto.Session{}, &uncertainTaskStart{Message: i18n.Message{
				Key: "assistant-tasks.route_start_unconfirmed", Args: i18n.Args{"reason": err},
			}, cause: err}
		}
		return proto.Session{}, err
	}
	c.MachineID = cmp.Or(c.MachineID, m.ID)
	if err := agentdelivery.PickTodoLink(t.DoneAt != nil, s.linkTodoAgent, s.linkTodoAgentOfDoneTask)(sctx, t.ID, m.ID, c.SessionID, t.Title, cmp.Or(c.Cwd, last.Cwd), cmp.Or(c.Agent, last.Agent)); err != nil {
		s.logf("task %s: new agent %s/%s not linked: %v", t.ID, m.ID, short(c.SessionID), err)
	}
	// The task's ledger goes on with the new agent: an open task without a supervisor gets one, as any Agent Persona
	// starts does (#4669); a done one is left as it is.
	s.ensureSupervisor(sctx, t.ID)
	s.logf("task %s: its agents had stopped; started %s/%s for the user's message", t.ID, m.ID, short(c.SessionID))
	return c, nil
}

// Keep the node's original result available to callers while giving the owner a localized explanation.
type uncertainTaskStart struct {
	i18n.Message
	cause error
}

func (e *uncertainTaskStart) Unwrap() error { return e.cause }

// taskStartWait bounds how long a message for a task waits for the start of its agent already on its way: that start's
// own bound and a margin (tests shorten it).
var taskStartWait = func() time.Duration { return agentStartTimeout + time.Minute }
