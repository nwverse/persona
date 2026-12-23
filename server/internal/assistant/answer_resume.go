package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

var errOwnerAnswerActiveAgent = errors.New("another Agent is already active on this task")

// resumeForOwnerAnswer tries the task's stopped Agent before an explicit owner answer is handed to its supervisor.
// The second result says the answer was written to the task feed after a successful resume. A returned error may be
// uncertain; the router then stops rather than risking a second start or a successor.
func (s *Service) resumeForOwnerAnswer(ctx context.Context, t Todo, c proto.Session, text string,
	guard func(Todo) bool, answer *ownerDecisionAnswer) (item FeedItem, delivered bool, err error) {
	link, ok := ownerAnswerLink(t, c)
	if !ok {
		return FeedItem{}, false, agentUnavailable("assistant-tasks.route_no_agent")
	}
	// The listed row may use a companion id while the task link keeps the pane/placeholder id. The node resolves
	// that alias on session.start; keeping the stored id also makes supervision lookup and rollback exact.
	entity := agentdelivery.DecisionEntity(c)
	c = agentdelivery.PinDecisionSession(c, link.SessionID)
	ctx = s.withDecisionLink(ctx, t.ID, c, link)
	preflight := func(cause error) (FeedItem, bool, error) {
		if at, ok := taskDecisionSend(ctx); ok && answerResumeCanTakeOver(cause) {
			key := decisionSendClientMsgID(t.ID, at, c.SessionID, text)
			if saveErr := agentdelivery.RefuseDecisionResume(ctx, c.MachineID, c.SessionID, entity, key); saveErr != nil {
				return FeedItem{}, false, saveErr
			}
		}
		return FeedItem{}, false, cause
	}
	answer.guard = func() error { return s.checkAnswerResumeGuard(t.ID, guard) }
	if err := answer.guard(); err != nil {
		return FeedItem{}, false, err
	}
	am, ok := s.device(ctx, c.MachineID)
	if !ok || !am.Reachable {
		return preflight(agentUnavailable("assistant-tasks.route_offline"))
	}
	if current, ok := s.openTodoOfAgent(am.ID, c.SessionID); ok && current.ID != t.ID {
		return preflight(agentdelivery.MarkResumePreflight(fmt.Errorf("%s is already active on another open task %s", agentLabel(c), current.ID)))
	}
	if current, ok := s.todoNow(t.ID); ok {
		if active := s.otherRunningOwnerAnswerAgent(ctx, current, c); active != nil {
			return FeedItem{}, false, agentdelivery.MarkResumePreflight(fmt.Errorf("%w: %s/%s", errOwnerAnswerActiveAgent,
				active.MachineID, active.SessionID))
		}
	}
	// A stopped row usually retains its task link. A released link must be reactivated before resumeAllowed's
	// open-task supervision check and restored if this start definitely did not happen. The router has already
	// established that this answer is for t and that no linked Agent can receive it, so the explicit agent_send
	// "latest released Agent" restriction does not apply here.
	if _, open := s.openTodoOfAgent(am.ID, c.SessionID); !open {
		if err := s.relinkAgentForOwnerAnswer(ctx, t, c, link); err != nil {
			return preflight(err)
		}
		defer func() {
			if err != nil && !answer.startSucceeded && !answerResumeUncertain(err) {
				s.rollbackResumeTodo(context.WithoutCancel(ctx), t.ID, am.ID, c.SessionID)
			}
		}()
	}
	why := i18n.T(s.lang(ctx), "assistant-tasks.answer_resume_why")
	if err := s.resumeAllowed(ctx, t.Origin, am, c, why, nil, resumeReview{}); err != nil {
		return preflight(agentdelivery.MarkResumePreflight(err))
	}
	params := map[string]any{"session_id": c.SessionID, "text": text}
	if askedAt, ok := taskDecisionSend(ctx); ok {
		key := decisionSendClientMsgID(t.ID, askedAt, c.SessionID, text)
		if err := agentdelivery.PrepareDecisionResume(ctx, c.MachineID, c.SessionID, entity, key); err != nil {
			return FeedItem{}, false, err
		}
		params["client_msg_id"] = key
	}
	if entity != c.SessionID && agentdelivery.HasDecisionProbe(ctx) {
		answer.guard = func() error {
			if _, found := agentdelivery.OriginalDecisionSession(s.decisionRecipientSessions(ctx, c.MachineID), c.MachineID, c.SessionID, entity); !found {
				return agentdelivery.ErrDecisionResumePending
			}
			return s.checkAnswerResumeGuard(t.ID, guard)
		}
	}
	if err := answer.guard(); err != nil {
		return FeedItem{}, false, err
	}
	_, err = s.resumeAndSend(ctx, t.Origin, am, c, params, why, text, "", nil)
	if err != nil {
		if answer.startSucceeded {
			err = agentdelivery.MarkResumeAfterStart(err)
		}
		return FeedItem{}, false, err
	}
	if answer.feedErr != nil {
		return FeedItem{}, true, wordsSent{answer.feedErr}
	}
	return answer.item, true, nil
}

func (s *Service) checkAnswerResumeGuard(id string, guard func(Todo) bool) error {
	if guard != nil {
		cur, ok := s.todoNow(id)
		if !ok {
			return db.ErrTodoNotFound
		}
		if !guard(cur) {
			return db.ErrTodoCompleted
		}
	}
	return nil
}

// ownerAnswerResumeCandidate resolves the latest non-dismissed task link even after the active link was released or
// omitted from the machine's list. It never chooses a subagent. The node's own resume guards remain authoritative.
func (s *Service) ownerAnswerResumeCandidate(ctx context.Context, t Todo) (proto.Session, bool) {
	links := slices.Clone(t.Agents)
	slices.SortFunc(links, func(a, b TodoAgent) int { return b.LinkedAt.Compare(a.LinkedAt) })
	pipeline, err := s.loadRolePipeline(ctx, t.ID)
	if err != nil {
		s.logf("task %s: owner answer resume pipeline lookup: %v", t.ID, err)
	}
	for _, a := range links {
		if a.DismissedAt != nil || a.ReleasedAt != nil && rolepipeline.IsReleasedReadonlyStageCandidate(pipeline, a.MachineID, a.SessionID) {
			continue
		}
		c, _, ok := s.resolveTaskSession(ctx, a.MachineID, a.SessionID)
		if !ok || c.IsSubagent {
			continue
		}
		c.MachineID = a.MachineID
		c.Cwd = cmp.Or(c.Cwd, a.Cwd)
		c.Agent = cmp.Or(c.Agent, a.Agent)
		return c, true
	}
	return proto.Session{}, false
}

// ownerAnswerLink finds the task link represented by c, including a listed companion/alias row.
func ownerAnswerLink(t Todo, c proto.Session) (TodoAgent, bool) {
	var alias TodoAgent
	aliases := 0
	agy := agentdelivery.IsAGYDecisionAddress(c.SessionID)
	for _, a := range t.Agents {
		if a.DismissedAt != nil || a.MachineID != c.MachineID || !sessionNamesID(c, a.SessionID) {
			continue
		}
		if a.SessionID == c.SessionID && (!agy || a.active()) {
			return a, true
		}
		if !agy || alias.SessionID == "" || a.active() && (!alias.active() || a.LinkedAt.After(alias.LinkedAt)) {
			alias = a
		}
		aliases++
	}
	return alias, aliases == 1 || agy && aliases > 0
}

func decisionAddressLinked(t Todo, c proto.Session, matches func(time.Time) bool) bool {
	a, ok := ownerAnswerLink(t, c)
	return ok && a.active() && matches(a.LinkedAt)
}

func (s *Service) withDecisionLink(ctx context.Context, id string, c proto.Session, a TodoAgent) context.Context {
	if !agentdelivery.IsAGYDecisionAddress(c.SessionID) || !agentdelivery.HasDecisionProbe(ctx) {
		return ctx
	}
	address := proto.Session{SessionID: c.SessionID, MachineID: c.MachineID}
	return agentdelivery.WithDecisionLink(ctx, a.LinkedAt, func() bool {
		t, _ := s.todoNow(id)
		return decisionAddressLinked(t, address, func(at time.Time) bool { return rolepipeline.SameLinkTime(a.LinkedAt, at) })
	}, s.decisionRecipientSessions)
}

// Keep the decision on an existing address even if the inventory has no uniquely routable row.
func (s *Service) rememberUnlistedDecision(ctx context.Context, t Todo, text string) error {
	at, ok := taskDecisionSend(ctx)
	if !ok || !agentdelivery.HasDecisionProbe(ctx) {
		return nil
	}
	i := slices.IndexFunc(t.Agents, func(a TodoAgent) bool { return a.active() && agentdelivery.IsAGYDecisionAddress(a.SessionID) })
	if i < 0 {
		return nil
	}
	a := t.Agents[i]
	address := proto.Session{MachineID: a.MachineID, SessionID: a.SessionID}
	ctx = s.withDecisionLink(ctx, t.ID, address, a)
	return cmp.Or(agentdelivery.PrepareDecisionRecipient(ctx, address, decisionSendClientMsgID(t.ID, at, address.SessionID, text)), agentdelivery.ErrDecisionResumePending)
}

// otherRunningOwnerAnswerAgent returns another linked Agent that can actually receive a send. An unreleased link is
// not proof that its process runs: a successor can leave the stopped predecessor's link active. A list/read failure
// is not treated as a running competitor; the existing node resume guards still reject real conflicts.
func (s *Service) otherRunningOwnerAnswerAgent(ctx context.Context, t Todo, c proto.Session) *TodoAgent {
	for i := range t.Agents {
		a := &t.Agents[i]
		if a.DismissedAt != nil || a.MachineID != c.MachineID || a.SessionID == c.SessionID || sessionNamesID(c, a.SessionID) {
			continue
		}
		row, _, ok := s.resolveTaskSession(ctx, a.MachineID, a.SessionID)
		if !ok || stoppedAgent(row) || row.Status == proto.StatusOffline || row.Status == proto.StatusInterrupted ||
			row.Capabilities != nil && !row.Capabilities.Send {
			continue
		}
		return a
	}
	return nil
}

// relinkAgentForOwnerAnswer reactivates the exact session selected by the router. It deliberately does not revive a
// dismissed link: dismissal is an explicit removal. The normal task-state and ownership guards still apply.
func (s *Service) relinkAgentForOwnerAnswer(ctx context.Context, t Todo, c proto.Session, link TodoAgent) error {
	if err := othersTask(c, t, t.Origin); err != nil {
		return err
	}
	if t.DoneAt != nil {
		return db.ErrTodoCompleted
	}
	if active := s.otherRunningOwnerAnswerAgent(ctx, t, c); active != nil {
		return agentdelivery.MarkResumePreflight(fmt.Errorf("%w: %s/%s", errOwnerAnswerActiveAgent,
			active.MachineID, active.SessionID))
	}
	return s.linkTodoAgentWithSource(ctx, t.ID, c.MachineID, c.SessionID, link.Title, link.Cwd,
		cmp.Or(c.Agent, link.Agent), "", "answer_resume", "resume")
}

// noteAnswerTakeover records why the owner's answer could not stay with the original session. The supervisor handoff
// itself remains the existing decisionNotDelivered path; this line only explains the recovery choice in task history.
func (s *Service) noteAnswerTakeover(ctx context.Context, conversation, todoID string, c proto.Session, cause error) {
	_, _ = s.appendFeed(context.WithoutCancel(ctx), conversation, feedRouted, todoID, agentdelivery.AnswerTakeoverNote(s.lang(ctx), c, cause))
}

func answerResumeUncertain(err error) bool {
	return err != nil && !agentdelivery.ResumeFailedBeforeStart(err) && (sendUnknown(err) || startResultUnknown(err))
}

func answerResumeCanTakeOver(err error) bool {
	var notKept errSendNotKept
	return !errors.As(err, &notKept) && agentdelivery.CanTakeOverResume(err, answerResumeUncertain(err),
		db.ErrTodoCompleted, db.ErrTodoNotFound, errAcceptStore, errOwnerAnswerActiveAgent, errAskStale)
}
