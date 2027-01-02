package inboxlink

import (
	"context"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/links"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// LinkPlanned persists an explicit or inferred plan link and the task's inbox source.
func (b *Bridge) LinkPlanned(ctx context.Context, conversation string, p Plan, todo todobook.Todo) (bool, error) {
	if p.Item() == "" {
		return false, nil
	}
	if todo.InboxItem != "" && todo.InboxItem != p.Item() {
		return false, fmt.Errorf("todo %s already belongs to another Inbox item", todo.ID)
	}
	ref, err := b.links.Checked(conversation, p)
	if err != nil {
		return false, err
	}
	if err := b.storePlanLink(ctx, p, ref, todo.ID); err != nil {
		return false, err
	}
	changed := todo.InboxItem != p.Item()
	if changed {
		if err := b.host.EditSource(ctx, todo.ID, p.Item()); err != nil {
			return false, err
		}
	}
	writes, err := b.links.Link(conversation, p, todo.ID)
	if err == nil {
		for _, bad := range b.links.book.SaveWrites(ctx, writes, "its planned task link") {
			if bad {
				err = ledger.ErrNotPersisted
			}
		}
		if err != nil && b.links.Holds(p.Item(), todo.ID) {
			return true, err
		}
	}
	if err != nil && changed {
		if undoErr := b.host.EditSource(ctx, todo.ID, todo.InboxItem); undoErr != nil {
			return false, fmt.Errorf("%w (restoring the task source also failed: %v)", err, undoErr)
		}
	}
	return false, err
}

// storePlanLink stores the link of the plan's item to the task, unless the user rejected that link before.
func (b *Bridge) storePlanLink(ctx context.Context, p Plan, ref Ref, todoID string) error {
	src, title, rawURL, prov := ref.Parts()
	auth := links.AuthorityExplicit()
	if p.Version() != "" {
		auth = links.AuthorityAutomatic()
	}
	_, blocked, _, err := taskapp.PersistGovernedInboxLink(ctx, b.store, todoID, p.Item(), src, title, rawURL, prov,
		links.SourceKindPlan(), auth, links.ConfidenceNone(), time.Now().UTC())
	if err == nil && blocked {
		err = fmt.Errorf("inbox_item %q was previously rejected from task %s", p.Item(), todoID)
	}
	return err
}

// LinkExisting binds an existing task and its active Agents to an inbox item.
func (b *Bridge) LinkExisting(ctx context.Context, conversation string, p Plan, todoID, agentTodoID string, agents []assistantwire.SessionRef) error {
	todo, ok := b.book.Now(todoID)
	if !ok {
		return fmt.Errorf("task %s no longer exists", todoID)
	}
	if err := b.CheckExisting(conversation, p, todo); err != nil {
		return err
	}
	agentTodo := todo
	if agentTodoID != todoID {
		agentTodo, ok = b.book.Now(agentTodoID)
		if !ok || !taskOpen(agentTodo) {
			return fmt.Errorf("the receiving task %s is no longer open; its Agent was not linked", agentTodoID)
		}
	}
	activeAgents := make([]assistantwire.SessionRef, 0, len(agents))
	for _, ref := range agents {
		for _, a := range agentTodo.Agents {
			if a.MachineID == ref.MachineID && a.SessionID == ref.SessionID && a.ReleasedAt == nil && a.DismissedAt == nil {
				activeAgents = append(activeAgents, ref)
				break
			}
		}
	}
	if len(agents) > 0 && len(activeAgents) == 0 {
		return fmt.Errorf("the Agent no longer works on task %s; its Inbox item was not linked", agentTodoID)
	}
	ref, err := b.links.Free(conversation, p, todo.ID, true)
	if err != nil {
		return err
	}
	if err := b.storePlanLink(ctx, p, ref, todo.ID); err != nil {
		return err
	}
	w, err := b.links.Join(conversation, p, todo.ID, todo.Title, activeAgents)
	if w == nil || err != nil {
		return err
	}
	if b.links.book.SaveWrites(ctx, []*ledger.Write{w}, "its existing task and Agent links")[p.Item()] {
		return ledger.ErrNotPersisted
	}
	return nil
}

// CheckExisting reports why an inbox item cannot join an existing task. A follow-up may belong to a task with a different
// original item: that one stays the source, and this item only gets its backlink.
func (b *Bridge) CheckExisting(conversation string, p Plan, todo todobook.Todo) error {
	if todo.ID != "" && !taskOpen(todo) {
		return fmt.Errorf("task %s is not open; its Inbox item was not linked", todo.ID)
	}
	_, err := b.links.Free(conversation, p, todo.ID, false)
	return err
}
