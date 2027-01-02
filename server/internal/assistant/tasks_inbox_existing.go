package assistant

import (
	"context"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
)

func (s *Service) planExistingTaskInbox(ctx context.Context, machine, conversation string, source *PlanTask, todo todobook.Todo) error {
	if err := s.planInboxSource(ctx, machine, conversation, source); err != nil {
		return err
	}
	if source.InboxItem == "" {
		return nil
	}
	return s.checkExistingTaskInbox(conversation, *source, todo)
}

func (s *Service) checkExistingTaskInbox(conversation string, source PlanTask, todo todobook.Todo) error {
	return s.inboxLinkBridge().CheckExisting(conversation, inboxPlanOf(source), todo)
}

// An explicitly selected handoff keeps the backlink on the origin and names an Agent on the receiving task.
