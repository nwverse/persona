package kbtools

import (
	"context"
	"fmt"
	"maps"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kbwire"
)

// TaskTitles is the ids of tasks, and the titles of those that may be shown.
func TaskTitles[T any](tasks []T, read func(T) (id, title string)) ([]string, func(show func(id string) bool) map[string]string) {
	ids, titles := make([]string, 0, len(tasks)), make(map[string]string, len(tasks))
	for _, task := range tasks {
		id, title := read(task)
		ids = append(ids, id)
		titles[id] = title
	}
	return ids, func(show func(string) bool) map[string]string {
		maps.DeleteFunc(titles, func(id, _ string) bool { return !show(id) })
		return titles
	}
}

// The decision's source session is the recipient, often a worker. Route by
// supervisor and task project. An unassigned personal task has no grant.
func ConversationTask(id, itemType, bound, owner, origin, session, project string) bool {
	if id == "" || itemType == "personal" || bound != project || askround.IsAskTodo(id) {
		return false
	}
	if owner == "" {
		owner = origin
	}
	return owner == session
}

// RecordAnswer commits the matching card and decision row together. Both
// must identify the same round, actor and choice. An option label alone
// cannot distinguish the owner from a default or supervisor decision.
func taskCardLine(id, title string, ask acceptance.Ask, row db.TodoDecisionRow) (kbwire.ConversationLine, bool) {
	var empty kbwire.ConversationLine
	if !ask.IsDecision() || ask.Superseded || ask.ByDefault || ask.ByAssistant || ask.BySupervisor || ask.OutsideID != "" ||
		ask.AskedAt.IsZero() || ask.AcceptedAt.Before(ask.AskedAt) || !ask.OptionTaken || ask.Answer == nil ||
		row.Source != db.DecisionCard || row.TodoID != id || row.SupersededBy != "" ||
		row.AskID != agentdelivery.ReceiptKey(ask.AskedAt, time.RFC3339Nano) || row.SourceMessage != projection.DecisionAskID(ask.AskedAt) ||
		!ask.Answer.DecisionAskedAt.Equal(ask.AskedAt) || ask.Answer.Observed != nil ||
		!row.CreatedAt.Equal(ask.AcceptedAt.Truncate(time.Microsecond)) && !row.CreatedAt.Equal(ask.AcceptedAt) ||
		ask.Chosen != row.Choice || ask.Answer.Answer != row.Choice || ask.Answer.Choice != row.Choice {
		return empty, false
	}
	switch cardpolicy.DecisionCardSource(ask.WhyOwner) {
	case "decision_direction", "decision_owner_knows", "decision_outward", "decision_irreversible":
	default:
		return empty, false
	}
	if !safeConversationText(title) || !safeConversationText(row.Question) || !safeConversationText(row.Choice) {
		return empty, false
	}
	text := fmt.Sprintf("Owner answered at %s. Matter: %s\nQuestion: %s\nSelected: %s", ask.AcceptedAt.UTC().Format(time.RFC3339Nano), title, row.Question, row.Choice)
	if !safeConversationText(text) {
		return empty, false
	}
	return kbwire.ConversationLine{ID: kbwire.ConversationLineID("decision:" + id + ":" + row.AskID), At: ask.AcceptedAt, Text: text, Card: true, User: true}, true
}

func conversationTaskCards(ctx context.Context, store any, book *acceptance.Book, titles func(map[string]bool) (map[string]string, error), since time.Time) ([]kbwire.ConversationLine, error) {
	st, ok := store.(interface {
		ListTodoDecisionsByTodos(context.Context, []string) (map[string][]db.TodoDecisionRow, error)
	})
	if !ok || !book.Ready(ctx) {
		return nil, kbwire.ConversationRefused("task_cards", "not_ready")
	}
	asks := book.Decided(ctx, since)
	ids := make(map[string]bool)
	for id, ask := range asks {
		if ask.Answer != nil && !ask.ByDefault && !ask.AskedAt.Before(since) {
			ids[id] = true
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	tasks, err := titles(ids)
	if err != nil || len(tasks) == 0 {
		return nil, err
	}
	var keys []string
	for id := range tasks {
		keys = append(keys, id)
	}
	rows, err := st.ListTodoDecisionsByTodos(ctx, keys)
	if err != nil {
		return nil, err
	}
	var lines []kbwire.ConversationLine
	for id := range tasks {
		for _, row := range rows[id] {
			if line, ok := taskCardLine(id, tasks[id], asks[id], row); ok {
				lines = append(lines, line)
				break
			}
		}
	}
	return lines, nil
}
