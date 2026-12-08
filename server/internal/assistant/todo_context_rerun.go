package assistant

import (
	"context"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func (s *Service) todoRerunPrompt(ctx context.Context, todo Todo) (string, error) {
	if todo.PlanID != "" {
		plan, err := s.loadPlan(ctx, todo.PlanID)
		if err != nil && !errors.Is(err, errPlanNotFound) {
			return "", err
		}
		if plan != nil && plan.State == planStarted {
			var original string
			for _, task := range plan.Tasks {
				// A later takeover can retire TodoID. The original reservation still names the same to-do.
				if task.Continues == "" && task.ReuseTodo == "" && (task.TodoID == todo.ID || task.ReservedTodoID == todo.ID) &&
					strings.TrimSpace(task.Prompt) != "" {
					if original != "" {
						return "", nil
					}
					original = task.Prompt
				}
			}
			if original != "" {
				return original, nil
			}
		}
	}
	return s.archivedTodoRerunPrompt(ctx, todo), nil
}

// A linked session can predate its to-do or have been reused. Its first input qualifies only when
// task-scoped words independently match the exact, complete opening. Never substitute a later turn.
func (s *Service) archivedTodoRerunPrompt(ctx context.Context, todo Todo) string {
	var first TodoAgent
	ambiguous := false
	for _, agent := range todo.Agents {
		if agent.MachineID == "" || agent.SessionID == "" || agent.StartError != "" || agent.LinkedAt.IsZero() {
			continue
		}
		switch {
		case first.SessionID == "" || agent.LinkedAt.Before(first.LinkedAt):
			first, ambiguous = agent, false
		case agent.LinkedAt.Equal(first.LinkedAt):
			ambiguous = true
		}
	}
	if first.SessionID == "" || ambiguous {
		return ""
	}
	read, cancel := context.WithTimeout(ctx, todoHandoffTranscriptTimeout)
	defer cancel()
	var opening historyPage
	if err := s.physicalHistoryCall(read, first.MachineID, DeviceSessionItems, map[string]any{
		"session_id": first.SessionID, "from_seq": 1, "through_seq": 2, "lazy_images": true,
	}, &opening); err != nil || len(opening.Items) == 0 || intValue(opening.ClearFloorSeq) > 1 {
		return ""
	}
	item := opening.Items[0]
	if item.Seq != 1 || item.Role != "user" || item.Kind != proto.KindText || item.Queued || item.Withdrawn ||
		item.FullSize != 0 || item.Stored != nil || item.From != "" || item.Injected != nil || prompts.ItemSource(item) != nil {
		return ""
	}
	if len(opening.Items) > 1 {
		next := opening.Items[1]
		if next.Seq == 2 && next.Role == "user" && (next.Kind == proto.KindText || next.Kind == proto.KindImage) {
			return "" // the opening may contain more than one input item
		}
	}
	text := strings.TrimSpace(item.Text)
	if text == "" {
		return ""
	}
	if text == strings.TrimSpace(todo.Notes) {
		return item.Text
	}
	if brief, ok := s.briefOfTodo(todo.ID); ok && brief.StartedBy == briefByOwner && brief.Request != nil {
		req := brief.Request
		if !req.Truncated && !req.Part && req.MessageID != "" && req.Conversation != "" && text == strings.TrimSpace(req.Text) {
			return item.Text
		}
	}
	return ""
}
