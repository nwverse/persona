package assistant

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/inboxlink"
	"github.com/nwverse/persona/server/internal/i18n"
)

// plannedInbox converts the root's plan task to the linker's input. It is the only boundary conversion between the
// assistant's PlanTask and the task link's Plan; matching and refresh decisions live in inboxlink.
func plannedInbox(t PlanTask) inboxlink.Planned {
	return inboxlink.NewPlanned(inboxPlanOf(t), t.InboxOptOut, t.Continues)
}

// matchPlannedInbox proposes a reversible task link from this manager's snapshot. The opt-out/explicit-source and
// continuation rule, inference and version are the linker's; the to-do read stays with the tasks' owner.
func (s *Service) matchPlannedInbox(ctx context.Context, machine, conversation string, t *PlanTask) error {
	if !plannedInbox(*t).MayInfer() {
		return nil
	}
	if err := s.inboxReady(ctx); err != nil {
		return nil
	}
	cfg, err := s.inboxConfigFresh(ctx)
	if err != nil {
		return nil
	}
	if t.Brief != nil && t.Brief.Request != nil {
		t.InboxMatchText = t.Brief.Request.Text
	}
	if todo, ok := s.book().Now(t.ReuseTodo); ok && todo.InboxItem != "" {
		return nil
	}
	p, err := s.inboxLinks().Match(machine, conversation, plannedInbox(*t), cfg.Visibility, time.Now())
	t.InboxItem, t.InboxHandoff, t.InboxMatch, t.InboxCandidates = p.Item(), p.Handoff(), p.Version(), p.Candidates()
	return err
}

// inboxPlanOf is what task t says of the item it is for.
func inboxPlanOf(t PlanTask) inboxlink.Plan {
	return inboxlink.NewPlan(t.InboxItem, t.InboxHandoff, t.InboxMatch, t.InboxCandidates, t.Title+"\n"+t.Prompt+"\n"+t.InboxMatchText, t.ReuseTodo, t.ReservedTodoID, t.TodoID)
}

// A delayed Start never silently converts a stale soft match into an explicit source or another topic. A task with no
// inferred match (including one that explicitly names its item) needs no configuration read and must not be affected
// by a transient configuration failure.
func (s *Service) refreshSoftInbox(ctx context.Context, t *PlanTask) {
	if !plannedInbox(*t).NeedsRefresh() {
		return
	}
	cfg, err := s.inboxConfigFresh(ctx)
	if err == nil {
		err = s.inboxLinks().RefreshMatch(plannedInbox(*t), cfg.Visibility)
	}
	if err != nil {
		t.InboxItem, t.InboxMatch, t.InboxMatchText = "", "", ""
		t.InboxNotice = "automatic_link_removed"
	}
}

// inboxPlanNotes renders the notes of an automatic link removal or the candidates it found. Notes use the existing
// tool result; no new client view or source action is needed.
func (s *Service) inboxPlanNotes(ctx context.Context, tasks []PlanTask) string {
	var out strings.Builder
	for _, task := range tasks {
		if task.InboxNotice != "" {
			out.WriteString("\n" + i18n.T(s.lang(ctx), "assistant-tasks.inbox_link_removed"))
		}
		if task.InboxItem == "" && len(task.InboxCandidates) > 0 {
			out.WriteString("\n" + i18n.T(s.lang(ctx), "assistant-tasks.inbox_candidates", i18n.Args{"items": strings.Join(task.InboxCandidates, ", ")}))
		}
	}
	return out.String()
}
