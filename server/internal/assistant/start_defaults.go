package assistant

import (
	"context"
	crand "crypto/rand"
	"io"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/reworkescalation"
	"github.com/nwverse/persona/server/internal/assistant/startdefaults"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Start defaults: what a task Agent starts with beyond what its caller named, by the kind of work. The owner, or an
// installed extension granted the assistant.start_defaults hub scope, stores a policy of rules (GET/PUT
// /api/v1/assistant/start-defaults, start_defaults_routes.go); a policy an extension writes must expire within
// startdefaults.MaxExpiry, so a stopped or uninstalled extension leaves nothing in force. With no policy, an expired one
// or no rule that fits a task, the task starts exactly as it would without the feature (apart from the Codex goal
// default, startdefaults.GoalSource), and explicit caller values always win.
//
// The policy itself and its matching rules live in startdefaults; the task-facing values and candidate selection are
// in models. This file collects those facts from the task and applies the chosen values to the real start.

// candidateSource answers with the Service's injected source, or the model-profile one the models component owns.
func (s *Service) candidateSource() models.CandidateSource {
	if s.startCandidates != nil {
		return s.startCandidates
	}
	return s.models()
}

// presetEntropy is the trusted source the weight roll reads (swappable in tests).
var presetEntropy io.Reader = crand.Reader

// presetIntN rolls over the usable presets' weights from presetEntropy; injectable for tests.
var presetIntN = func(n int) int { return startdefaults.RollWeight(presetEntropy, n) }

// startDefaults is the defaults the policy in force gives a task with these facts; false when none applies (no
// policy, an expired one, or no rule fits). Tests stub it with startDefaultsFor.
func (s *Service) startDefaults(ctx context.Context, facts models.StartFacts) (models.StartDefaults, bool, error) {
	if s.startDefaultsFor != nil {
		return s.startDefaultsFor(ctx, facts)
	}
	policy := s.settings(ctx).StartDefaults.InForce(time.Now().UTC())
	ids, err := s.startDefaultSeats(ctx, policy)
	if err != nil {
		return models.StartDefaults{}, false, err
	}
	facts.Direction, _ = ids.Current(facts.Direction)
	start, fits := models.FitStartDefaults(policy.Shown(ids.Shown), facts)
	return models.StartDefaultsOf(start), fits, nil
}

// startDefaultSeats tell the directions that policies name: stored by the ids they keep, read by who leads them now.
// They are read once for a request, and only when a policy names a direction.
func (s *Service) startDefaultSeats(ctx context.Context, policies ...interface{ NamesDirections() bool }) (supervisionstore.Identities, error) {
	for _, policy := range policies {
		if policy.NamesDirections() {
			return s.directionIdentities(ctx)
		}
	}
	return supervisionstore.Identities{}, nil
}

// taskSupervisorClass is the class (dispatch policy's) of the conversation that follows a task up: the one its
// supervision ledger names (written when the plan started, before the agent), else the leader conversation the plan
// was handed to. A task leader's worker takes the class of the conversation that follows up its leader's task. ""
// when no conversation follows the task up.
func (s *Service) taskSupervisorClass(ctx context.Context, t *PlanTask) string {
	sup := s.taskSupervisorOf(t)
	if sup == "" || s.isLeaderRef(sup) {
		return ""
	}
	return s.dispatchConversationClass(ctx, s.settings(ctx).MachineID, sup)
}

// taskSupervisorOf is the conversation that follows task t up: the one its supervision ledger names (written when the
// plan started, before the agent), else the leader conversation the plan was handed to (PlanTask.Supervisor, set only
// when the main conversation hands a task over: a leader's own plan leaves it empty). A task leader's worker is
// followed up through its leader's task, so it takes that task's. "" when no conversation follows the task up.
func (s *Service) taskSupervisorOf(t *PlanTask) string {
	sup := t.Supervisor
	todoID := t.TodoID
	if t.Parent != "" {
		todoID, sup = t.Parent, "" // the leader's own task
	}
	if todoID != "" {
		if todo, ok := s.book().Now(todoID); ok && todo.Supervision != nil && todo.Supervision.Supervisor != "" {
			sup = todo.Supervision.Supervisor
		}
	}
	return sup
}

// taskDirectionOf is the conversation whose direction notes accompany the task's first prompt. Direction notes are
// prompt context; acceptance follows the current supervisor. A leader's own plan takes its
// origin; a worker takes the legacy direction label from its parent task's saved plan (#10623).
func (s *Service) taskDirectionOf(ctx context.Context, t *PlanTask) string {
	if t.Supervisor != "" {
		return t.Supervisor
	}
	todoID := t.TodoID
	if t.Parent != "" {
		todoID = t.Parent
	}
	if todoID != "" {
		if todo, ok := s.book().Now(todoID); ok {
			if s.isLeader(ctx, todo.Origin) {
				return todo.Origin
			}
			if t.Parent != "" && todo.PlanID != "" {
				if p, err := s.loadPlan(ctx, todo.PlanID); err == nil {
					for _, planned := range p.Tasks {
						if planned.TodoID == todoID && planned.Supervisor != "" {
							return planned.Supervisor
						}
					}
				}
			}
		}
	}
	return s.taskSupervisorOf(t)
}

// roleOf is the task's role as a fact: roleLeader for a task leader, else worker.
func roleOf(t *PlanTask) string {
	if t.Role == roleLeader {
		return roleLeader
	}
	return "worker"
}

// conversationAgyRestriction reports whether session belongs to an origin:inbox or guest
// conversation. Store read errors fail closed (unreadable guest book -> guest=true; unreadable
// origin book -> origin=conversationhistory.OriginInbox) so untrusted sessions never get agy_mode during an outage.
func (s *Service) conversationAgyRestriction(ctx context.Context, session string) (origin string, guest bool) {
	session = strings.TrimSpace(session)
	if session == "" {
		return "", false
	}
	if session == conversationhistory.OriginInbox || session == "origin:"+conversationhistory.OriginInbox {
		return conversationhistory.OriginInbox, false
	}
	// A guest-book read failure fails closed (guest=true) so untrusted sessions never get agy_mode during an outage.
	isGuest, gErr := s.meetingSession().GuestExists(ctx, session)
	if gErr != nil {
		isGuest = true
	}
	if isGuest {
		return "", true
	}
	if o, known := s.origins().Of(ctx, session); !known || o.Is(conversationhistory.OriginInbox) {
		return conversationhistory.OriginInbox, false
	}
	if hasInboxAgent, err := s.inboxAccess().HasAgentSession(ctx, session); err != nil || hasInboxAgent {
		if err != nil {
			s.logf("agy_mode restriction: inbox store unavailable for %q; failing closed: %v", session, err)
		}
		return conversationhistory.OriginInbox, false
	}
	return "", false
}

// taskOriginAndGuestFor checks extraConvs plus every conversation associated with task t
// (Supervisor, taskSupervisorOf, TodoID, ReuseTodo, Parent, Brief.Request.Conversation, and planID)
// for origin:inbox or guest restrictions. Any restricted conversation or unreadable plan/origin/guest/inbox
// store fails closed.
func (s *Service) taskOriginAndGuestFor(ctx context.Context, t *PlanTask, extraConvs ...string) (origin string, guest bool) {
	var convs []string
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" || s.isLeaderRef(id) || slices.Contains(convs, id) {
			return
		}
		convs = append(convs, id)
	}
	for _, id := range extraConvs {
		add(id)
	}
	if t != nil {
		add(t.Supervisor)
		add(s.taskSupervisorOf(t))
		for _, todoID := range []string{t.TodoID, t.ReuseTodo, t.Parent} {
			if todoID == "" {
				continue
			}
			if todo, ok := s.book().Now(todoID); ok {
				add(todo.Origin)
				if todo.Supervision != nil {
					add(todo.Supervision.Supervisor)
				}
			}
		}
		if t.Brief != nil && t.Brief.Request != nil {
			add(t.Brief.Request.Conversation)
		}
		if t.planID != "" {
			p, err := s.loadPlan(ctx, t.planID)
			if err != nil {
				s.logf("task %s: agy_mode restriction: load plan %q failed; failing closed: %v", t.TodoID, t.planID, err)
				return conversationhistory.OriginInbox, false
			}
			add(p.Conversation)
		}
	}
	for _, id := range convs {
		orig, g := s.conversationAgyRestriction(ctx, id)
		if g {
			guest = true
		}
		if orig == conversationhistory.OriginInbox {
			origin = conversationhistory.OriginInbox
		}
	}
	return origin, guest
}

// taskOriginAndGuest checks every conversation associated with task t for origin:inbox or guest
// restrictions. Any restricted conversation blocks agy_mode fail-closed.
func (s *Service) taskOriginAndGuest(ctx context.Context, t *PlanTask) (origin string, guest bool) {
	return s.taskOriginAndGuestFor(ctx, t)
}

// taskDirectionAndProject resolves the task's authoritative direction ID and project slug for
// start-defaults matching, never inferred from free-text titles or working directories.
func (s *Service) taskDirectionAndProject(ctx context.Context, t *PlanTask) (dirID, project string) {
	if t == nil {
		return "", ""
	}
	todos := make(map[string]todobook.Todo, 3)
	return startdefaults.ResolveDirectionAndProject(
		t.Project,
		[]string{t.TodoID, t.ReuseTodo, t.Parent},
		func(id string) (string, string, string, bool) {
			todo, ok := s.book().Now(id)
			if !ok {
				return "", "", "", false
			}
			todos[id] = todo
			sup := ""
			if todo.Supervision != nil {
				sup = todo.Supervision.Supervisor
			}
			return todo.Project, sup, s.supervisors(ctx).Filed(ctx, todo.DirectionID, s.logf), true
		},
		func(id string) (string, string, bool) {
			dID, d, found := s.directionForTodo(ctx, todos[id])
			if !found {
				return "", "", false
			}
			bound := ""
			if d != nil {
				bound = d.Project
			}
			return dID, bound, true
		},
		func(id string) bool { return s.agentSupervised(todos[id]) },
		func(id string) bool { return s.isLeader(ctx, id) },
		func(id string) (bool, bool, string) {
			d := s.directions().Of(id)
			if d == nil {
				return false, false, ""
			}
			return true, d.EndedAt != nil, d.Project
		},
		func() string { return s.taskDirectionOf(ctx, t) },
	)
}

// taskStartFacts collects the task's immutable work facts for start-defaults matching and safety guardrails.
func (s *Service) taskStartFacts(ctx context.Context, t *PlanTask) models.StartFacts {
	origin, guest := s.taskOriginAndGuest(ctx, t)
	direction, project := s.taskDirectionAndProject(ctx, t)
	workload := ""
	if t.PlacementConstraints != nil {
		workload = strings.ToLower(strings.TrimSpace(t.PlacementConstraints.Workload))
	}
	perm := strings.TrimSpace(t.Permission)
	if perm != "plan" && t.CallerPermission != nil && strings.TrimSpace(*t.CallerPermission) == "plan" {
		perm = "plan"
	}
	workMode := ""
	if t.Brief != nil && t.Brief.WorkModeNow != "" {
		workMode = string(t.Brief.WorkModeNow)
	} else if t.TodoID != "" {
		if brief, ok := s.tbriefs.OfTodo(s, t.TodoID); ok && brief.WorkModeNow != "" {
			workMode = string(brief.WorkModeNow)
		}
	}
	return models.StartFacts{
		Machine:    t.Machine,
		Role:       roleOf(t),
		Readonly:   t.Readonly,
		Supervisor: s.taskSupervisorClass(ctx, t),
		DoneWhen:   len(t.DoneWhen),
		Origin:     origin,
		Guest:      guest,
		Workload:   workload,
		Permission: perm,
		WorkMode:   workMode,
		Direction:  direction, Project: project, TaskType: startdefaults.NormalizeTaskType(t.TaskType),
	}
}

// taskStartDefaults is the policy's defaults for task t's start, with the computed StartFacts, false when none applies.
// It is asked once per start try, before anything is resolved, with only the kind of work.
func (s *Service) taskStartDefaults(ctx context.Context, t *PlanTask) (models.StartDefaults, models.StartFacts, bool) {
	facts := s.taskStartFacts(ctx, t)
	d, ok, err := s.startDefaults(ctx, facts)
	if err != nil {
		s.logf("task %s: start defaults: %v", t.TodoID, err)
		return models.StartDefaults{}, facts, false
	}
	return d, facts, ok
}

// applyStartPreset picks the defaults' preset for a task whose caller named no launcher, model or tier, before the
// start is resolved: the start then goes through the tier exactly as if the task had named it (the launcher fit, its
// permission and the launch fingerprint all follow). params' launcher, model and effort go back to the caller's own,
// so a preset chosen by an earlier try does not pin this one. The returned note is for the task's why.
func (s *Service) applyStartPreset(ctx context.Context, t *PlanTask, caller models.StartPick, d models.StartDefaults, params map[string]any) string {
	if caller.Launcher != "" || caller.Model != "" || caller.Tier != "" {
		return "" // a preset would override a launcher, model or tier the task named itself
	}
	// Start every try from what the task named, so a preset an earlier try picked cannot pin this one; only a new
	// pick below changes it.
	params["launcher"], params["model"], params["effort"], params["speed"], params["tier"] = "", "", caller.Effort, caller.Speed, ""
	t.Tier = ""
	if len(d.Presets) == 0 {
		return ""
	}
	name, note, found := models.ChoosePreset(ctx, s.candidateSource(), t.Machine, d.Presets, presetIntN)
	if !found {
		return note
	}
	params["launcher"], params["model"], params["effort"], params["speed"], params["tier"] = "", "", caller.Effort, caller.Speed, name
	t.Tier = name
	t.startFilled.Preset = true // the preset now decides the launch, from here to the end of this try
	return note
}

// applyStartExtras adds the defaults' effort, ultracode, agy_mode and self-planning prompt to a task's start, after the
// launcher fit (agent: what runs, "claude" for Claude Code, "agy" for Antigravity); the goal is applyStartGoal's. caller
// is what the task named before any tier, Model Settings, the fit or a preset filled something in. Explicit caller values
// always win; why is the preset's note, said with the rest.
func (s *Service) applyStartExtras(ctx context.Context, t *PlanTask, caller models.StartPick, facts models.StartFacts, d models.StartDefaults, agent string, params map[string]any, why string) {
	claude := agent == "claude"
	// Effort, strongest first: the caller's own effort, then the effort of a tier the caller named; otherwise the
	// policy's effort wins over a preset's and Model Settings' default (the policy says how this kind of task starts).
	// Claude Code only; other agents keep whatever they were given.
	tierEffort := false
	if caller.Tier != "" {
		if pick, err := s.models().PickTierCandidate(ctx, caller.Tier, models.TierFacts{Machine: t.Machine}); err == nil && pick.Tier.Effort != "" {
			tierEffort = true
		}
	}
	if claude && strings.TrimSpace(d.Effort) != "" && caller.Effort == "" && !tierEffort {
		params["effort"] = d.Effort
		t.Effort = d.Effort
		t.startFilled.Effort = true
	}
	if claude && d.Ultracode != nil && *d.Ultracode && t.Ultracode == nil {
		params["ultracode"] = true
		on := true
		t.Ultracode = &on
		t.startFilled.Ultracode = true
	}
	if d.AgyMode != "" && t.AgyMode == nil {
		// Preserve any read-only plan permission settled before or after fitting.
		if strings.TrimSpace(t.Permission) == "plan" || strings.TrimSpace(caller.Permission) == "plan" {
			facts.Permission = "plan"
		}
		if eff, ignored := startdefaults.ResolveAgyMode(d.AgyMode, facts.Guest, facts.Origin, conversationhistory.OriginInbox, agent, facts.Readonly, facts.Permission, facts.WorkMode, facts.Workload); eff != "" {
			mode := eff
			t.AgyMode = &mode
			t.startFilled.AgyMode = true
			if why != "" {
				why += "; agy_mode " + eff
			} else {
				why = "agy_mode " + eff
			}
		} else if ignored != "" && ignored != startdefaults.AgyModeIgnoredNonAgy {
			s.logf("task %s: start defaults agy_mode %q ignored: %s", t.TodoID, d.AgyMode, ignored)
		}
	}
	t.planFirst = d.PlanFirst
	if d.By != "" && why != "" {
		t.noteWhy(d.By + ": " + why)
	}
}

// applyStartGoal adds the task's goal to its start when startdefaults.GoalSource says so: Claude Code's /goal and Codex's
// alike, typed after the first message (docs/integrations/agent-goal.md). It runs on every start try, with or without
// a policy rule; a goal over proto.StartGoalMax is left out and logged. refusedHere says the start is one the node is
// known to refuse a goal for (models.DefaultGoalRefusedOn): the built-in default is then left out, logged, rather than sent
// to be refused and started again; a rule's goal still goes, so its refusal reaches the task's why. byDefault says the
// goal sent is the built-in default, whose refusal is only logged (startTaskAgent).
func (s *Service) applyStartGoal(ctx context.Context, t *PlanTask, d models.StartDefaults, ruled bool, agent string, refusedHere bool, params map[string]any) (byDefault bool) {
	resume, _ := params["resume_session_id"].(string)
	goal, byDefault := startdefaults.GoalSource(d.Goal, ruled, agent, resume != "", len(t.DoneWhen))
	if !goal {
		return false
	}
	if byDefault && refusedHere {
		s.logf("task %s: this start cannot take a goal; starting without the default goal", t.TodoID)
		return false
	}
	text := prompts.RenderTaskGoalWithFeedback(t.DoneWhen, reworkescalation.GoalFeedback(ctx))
	if utf8.RuneCountInString(text) > proto.StartGoalMax {
		s.logf("task %s: goal longer than %d runes, no /goal set", t.TodoID, proto.StartGoalMax)
		return false
	}
	params["goal"] = text
	return byDefault
}
