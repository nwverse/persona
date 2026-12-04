package inboxview

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Item snapshots the inputs needed to project one Inbox response.
type Item struct {
	id      string
	path    []assistantwire.ExternalRef
	forward string
	agent   string
}

func NewItem(id string, path []assistantwire.ExternalRef, forward, agent string) Item {
	return Item{id: id, path: path, forward: forward, agent: agent}
}

// Project resolves one batch of item links, one batch of external bindings, and one batch of task summaries.
func Project(ctx context.Context, lang i18n.Lang, items []Item,
	links func(context.Context, []string) ([]db.InboxTodoLink, error),
	bindings func(context.Context, []assistantwire.ExternalRef) ([]assistantwire.ExternalBindingMatch, error),
	summaries func(context.Context, map[string]bool, map[string]bool) (map[string]assistantwire.TaskSummary, map[string]assistantwire.InboxLinkedPersonalTodo, error),
) ([]assistantwire.InboxItemProjection, error) {
	if len(items) == 0 {
		return nil, nil
	}
	ids := make([]string, len(items))
	refs := make(map[assistantwire.ExternalRef]struct{})
	todoIDs := make(map[string]bool)
	for i, item := range items {
		ids[i] = item.id
		for _, ref := range item.path {
			refs[ref] = struct{}{}
		}
		for _, id := range [...]string{item.forward, item.agent} {
			if id != "" {
				todoIDs[id] = true
			}
		}
	}
	rows, err := links(ctx, ids)
	if err != nil {
		return nil, err
	}
	byInbox := make(map[string][]db.InboxTodoLink)
	backlinks := make(map[string]bool)
	for _, row := range rows {
		todoIDs[row.Todo] = true
		byInbox[row.InboxItem] = append(byInbox[row.InboxItem], row)
		if row.Backlink {
			backlinks[row.Todo] = row.Captured
		}
	}
	byRef := make(map[assistantwire.ExternalRef][]assistantwire.ExternalBindingMatch)
	if bindings != nil && len(refs) > 0 {
		matches, err := bindings(ctx, slices.Collect(maps.Keys(refs)))
		if err != nil {
			return nil, err
		}
		for _, match := range matches {
			todoIDs[string(match.TargetID)] = true
			byRef[match.ExternalRef] = append(byRef[match.ExternalRef], match)
		}
	}
	var tasks map[string]assistantwire.TaskSummary
	var personal map[string]assistantwire.InboxLinkedPersonalTodo
	if len(todoIDs) > 0 {
		tasks, personal, err = summaries(ctx, todoIDs, backlinks)
		if err != nil {
			return nil, err
		}
	}
	result := make([]assistantwire.InboxItemProjection, len(items))
	for i, item := range items {
		result[i] = projectItem(lang, item, byInbox[item.id], byRef, tasks, personal)
	}
	return result, nil
}

func projectItem(lang i18n.Lang, item Item, links []db.InboxTodoLink,
	bindings map[assistantwire.ExternalRef][]assistantwire.ExternalBindingMatch,
	tasks map[string]assistantwire.TaskSummary, personal map[string]assistantwire.InboxLinkedPersonalTodo,
) assistantwire.InboxItemProjection {
	out := assistantwire.InboxItemProjection{ExternalEntities: entities(lang, item.path)}
	var seen map[string]bool
	add := func(id string, via assistantwire.InboxTaskVia, binding assistantwire.ExternalBindingID) {
		task, ok := tasks[id]
		if !ok || seen[id] || via == assistantwire.InboxTaskViaEntity &&
			(task.Phase == assistantwire.CoreTaskPhaseDone || task.Phase == assistantwire.CoreTaskPhaseCancelled) {
			return
		}
		if seen == nil {
			seen = make(map[string]bool)
		}
		seen[id] = true
		out.LinkedTasks = append(out.LinkedTasks, assistantwire.InboxLinkedTask{
			ID: task.ID, Title: task.Title, Phase: task.Phase, Via: via, BindingID: binding, Following: binding != "",
		})
	}
	// Prefer the most specific live binding, then a saved link, then the historical pointers.
	for _, ref := range item.path {
		for _, match := range bindings[ref] {
			add(string(match.TargetID), assistantwire.InboxTaskViaEntity, match.BindingID)
		}
	}
	for _, link := range links {
		if !link.Backlink {
			add(link.Todo, assistantwire.InboxTaskViaLink, "")
		}
	}
	add(item.forward, assistantwire.InboxTaskViaForward, "")
	add(item.agent, assistantwire.InboxTaskViaAgent, "")
	for _, link := range links {
		if link.Backlink {
			add(link.Todo, assistantwire.InboxTaskViaLink, "")
			if entry, ok := personal[link.Todo]; ok {
				out.LinkedPersonalTodos = append(out.LinkedPersonalTodos, entry)
			}
		}
	}
	slices.SortFunc(out.LinkedTasks, func(a, b assistantwire.InboxLinkedTask) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(out.LinkedPersonalTodos, func(a, b assistantwire.InboxLinkedPersonalTodo) int { return cmp.Compare(a.ID, b.ID) })
	return out
}

// AppendJSON attaches the projection to a freshly written or memoized Inbox JSON object.
func AppendJSON(raw []byte, projection assistantwire.InboxItemProjection) []byte {
	if len(projection.LinkedTasks) == 0 && len(projection.LinkedPersonalTodos) == 0 && len(projection.ExternalEntities) == 0 {
		return raw
	}
	fields, _ := json.Marshal(projection) // The projection contains only strings, bools, and their records and slices.
	return slices.Concat(raw[:len(raw)-1], []byte{','}, fields[1:])
}
