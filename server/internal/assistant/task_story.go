package assistant

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/journey"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/deeplink"
	"github.com/nwverse/persona/server/internal/i18n"
)

// taskStoryNotice is the package-local notification adapter, not a wire-level Task Story contract.
// Shared projections supply its fields; the legacy constructors below keep older hubs/read failures
// working without inventing goal, status, verification, blocker or decision state.
type taskStoryNotice struct {
	Goal            string    `json:"goal,omitempty"`
	WhyNow          string    `json:"why_now,omitempty"`
	Impact          string    `json:"impact,omitempty"`
	AsOf            time.Time `json:"as_of,omitzero"`
	SourceRevision  string    `json:"source_revision,omitempty"`
	DecisionAskedAt time.Time `json:"decision_asked_at,omitzero"`
	Scene           string    `json:"scene"`
	// PolicyKnown/PolicyBlocked snapshot the outbound check for this immutable story text. Reusing
	// it while redrawing the same round keeps card edits off the tagging model; retries and reminders
	// refresh both the story and this decision before another outbound send.
	PolicyKnown   bool `json:"policy_known,omitempty"`
	PolicyBlocked bool `json:"policy_blocked,omitempty"`
}

// taskStoryNoticeFromShared is the only shared-to-notification mapping. Goal/title fallback and
// pending-decision reconstruction are deliberately absent: Known and PendingDecision come from the
// same TodoStory revision that Web consumes.
func taskStoryNoticeFromShared(shared *assistantwire.TodoStory) *taskStoryNotice {
	if shared == nil || strings.TrimSpace(string(shared.Task.ID)) == "" {
		return nil
	}
	goal, whyNow := "", ""
	if shared.Goal.Known {
		goal = shared.Goal.Text
	}
	if shared.Origin.Known {
		whyNow = shared.Origin.Reason
	}
	out := &taskStoryNotice{
		Goal: clip(oneLine(goal), 160), WhyNow: clip(oneLine(whyNow), 160),
		AsOf: shared.AsOf.UTC(), SourceRevision: shared.SourceRevision, Scene: deeplink.Todo(string(shared.Task.ID)),
	}
	if pending := shared.PendingDecision; pending != nil {
		out.Impact = clip(oneLine(pending.Ask.CostOfWaiting), 160)
		out.DecisionAskedAt = pending.AskedAt.UTC()
	}
	return out
}

// taskStoryNoticeFor uses the full route projection and falls back only when that projection is
// unavailable, as on an older hub or a failed read.
func (s *Service) taskStoryNoticeFor(ctx context.Context, t Todo) *taskStoryNotice {
	if shared, err := taskWorkspaceOf(s).TodoStory(ctx, t.ID); err == nil {
		if notice := taskStoryNoticeFromShared(shared); notice != nil {
			return notice
		}
	}
	return taskStoryNoticeOf(s.withBrief(t))
}

// decisionStoryNoticeFor injects the just-prepared round into the route builder before its durable
// in-flight claim becomes readable. Once saved, the Web route reads that same round from the ledger.
func (s *Service) decisionStoryNoticeFor(ctx context.Context, t Todo, a *acceptAsk) *taskStoryNotice {
	round := awaitingAccept{todo: t.ID, title: t.Title, machine: a.MachineID, session: a.SessionID,
		since: a.AskedAt, ask: *a, delivery: currentDelivery(t)}
	if r := triageLatestReview(t.Supervision); t.Supervision.state(t) == reviewUserCheck && r != nil && r.Verdict == reviewAccepted {
		round.review = r
	}
	current := journey.PendingDecision(s.projectTodoAsk(ctx, s.location(ctx), round))
	if shared, err := taskWorkspaceOf(s).TodoStory(ctx, t.ID, current); err == nil {
		if notice := taskStoryNoticeFromShared(shared); notice != nil {
			// A resolved/closed legacy round is not pending in the shared projection. Preserve its
			// recorded impact while keeping the shared task revision and all other shared fields.
			if current != nil && notice.DecisionAskedAt.IsZero() {
				notice.Impact = clip(oneLine(a.CostOfWaiting), 160)
				notice.DecisionAskedAt = a.AskedAt.UTC()
			}
			return notice
		}
	}
	return decisionStoryNoticeOf(s.withBrief(t), a)
}

// decisionStoryNoticeChecked builds and privacy-checks one story snapshot before an outbound send.
// decisionConclusionCard may therefore redraw an unchanged round without invoking the tagging model.
func (s *Service) decisionStoryNoticeChecked(ctx context.Context, t Todo, a *acceptAsk) *taskStoryNotice {
	story := s.decisionStoryNoticeFor(ctx, t, a)
	if story == nil {
		return nil
	}
	policyAsk := *a
	policyAsk.Story = story
	story.PolicyBlocked = s.askPolicyBlocked(ctx, t, &policyAsk)
	story.PolicyKnown = true
	return story
}

// taskStoryNoticeOf is the legacy fallback from an owner-facing Todo and its brief.
func taskStoryNoticeOf(t Todo) *taskStoryNotice {
	if strings.TrimSpace(t.ID) == "" {
		return nil
	}
	goal := strings.TrimSpace(t.Title)
	whyNow := ""
	if t.Brief != nil {
		if briefGoal := strings.TrimSpace(t.Brief.Goal); briefGoal != "" {
			goal = briefGoal
		}
		whyNow = strings.TrimSpace(t.Brief.Reason)
	}
	revision := ""
	if t.StateRevision != 0 {
		revision = strconv.FormatInt(t.StateRevision, 10)
	}
	return &taskStoryNotice{
		Goal: clip(oneLine(goal), 160), WhyNow: clip(oneLine(whyNow), 160),
		AsOf: t.UpdatedAt.UTC(), SourceRevision: revision, Scene: deeplink.Todo(t.ID),
	}
}

// decisionStoryNoticeOf is the legacy decision fallback. The recommendation stays in the existing
// option text/buttons, the only way to execute it.
func decisionStoryNoticeOf(t Todo, a *acceptAsk) *taskStoryNotice {
	story := taskStoryNoticeOf(t)
	if story == nil {
		return nil
	}
	story.Impact = clip(oneLine(a.CostOfWaiting), 160)
	story.DecisionAskedAt = a.AskedAt.UTC()
	return story
}

// text renders only context. The change/ask, blocker, recommendation and decision actions stay in
// their existing card fields so this adapter never becomes a second, competing narrative.
func (s *taskStoryNotice) text(l i18n.Lang) string {
	if s == nil {
		return ""
	}
	goal := strings.TrimSpace(s.Goal)
	why := strings.TrimSpace(s.WhyNow)
	lines := make([]string, 0, 2)
	switch {
	case goal != "" && why != "":
		lines = append(lines, i18n.T(l, "assistant-reports.story_goal_why", i18n.Args{"goal": oneLine(goal), "why_now": oneLine(why)}))
	case goal != "":
		lines = append(lines, i18n.T(l, "assistant-reports.story_goal", i18n.Args{"goal": oneLine(goal)}))
	case why != "":
		lines = append(lines, i18n.T(l, "assistant-reports.story_why", i18n.Args{"why_now": oneLine(why)}))
	}
	if impact := strings.TrimSpace(s.Impact); impact != "" {
		lines = append(lines, i18n.T(l, "assistant-reports.story_impact", i18n.Args{"impact": oneLine(impact)}))
	}
	return strings.Join(lines, "\n")
}
