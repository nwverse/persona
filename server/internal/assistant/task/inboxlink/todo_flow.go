package inboxlink

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const TodoTitleMax = 200

// File actions used by the task bridge.
const (
	FileDone    = "done"
	FileDismiss = "dismiss"
	FileReopen  = "reopen"
	FileTodo    = "todo"
	FileTask    = "task"
)

var ErrTodoSuggestion = i18n.ErrEnglish("inbox-errors.todo_suggestion")

// ErrTodosUnavailable reports that the to-do book could not be loaded.
var ErrTodosUnavailable = errors.New("todos service unavailable")

// TodoTarget is one inbox row the user turns into a todo.
type TodoTarget struct {
	id      string
	version string
	title   string
}

// NewTodoTarget builds a todo target.
func NewTodoTarget(id, version, title string) TodoTarget {
	return TodoTarget{id: id, version: version, title: title}
}

func (t TodoTarget) ID() string      { return t.id }
func (t TodoTarget) Version() string { return t.version }
func (t TodoTarget) Title() string   { return t.title }

// TodoFlowResult is a created todo that was successfully filed.
type TodoFlowResult struct {
	itemID string
	todo   todobook.Todo
}

func (r TodoFlowResult) ItemID() string      { return r.itemID }
func (r TodoFlowResult) Todo() todobook.Todo { return r.todo }

// TodoUndo identifies one item/todo pair to undo, in response order.
type TodoUndo struct {
	itemID string
	todoID string
}

func NewTodoUndo(itemID, todoID string) TodoUndo {
	return TodoUndo{itemID: itemID, todoID: todoID}
}

func (u TodoUndo) ItemID() string { return u.itemID }
func (u TodoUndo) TodoID() string { return u.todoID }

// TodoFromItem derives the title and notes for a todo made from an item.
func TodoFromItem(it *record.InboxItem, title string) (string, string) {
	openURL := ""
	if it.Connector != nil && it.Connector.OwnerPromise != nil {
		openURL = it.Connector.OpenURL
	}
	return inboxreconcile.TodoFromItem(title, it.Title, it.Summary, it.Preview, openURL, TodoTitleMax)
}

// AddTodos creates one todo for each open target and files the rows. It returns only the todos that remain after
// filing, in the order the file result lists changed items, plus matching undo items in that same order.
func (b *Bridge) AddTodos(ctx context.Context, targets []TodoTarget, plan db.TodoEdit, fields db.PersonalTodoFieldsEdit, now time.Time) (FileResult, []TodoFlowResult, []TodoUndo, error) {
	made := map[string]todobook.Todo{}
	created := map[string]todobook.Todo{}
	var fileTargets []ledger.BulkTarget
	seen := map[string]bool{}
	todoOf := map[string]string{}
	for _, target := range targets {
		id := target.ID()
		if seen[id] {
			continue
		}
		seen[id] = true
		it, ok := b.links.Copy(id)
		var title, notes string
		var promise *connectorwire.OwnerPromise
		var message string
		if ok && it.Open() {
			title, notes = TodoFromItem(&it, target.Title())
			if it.Connector != nil {
				promise, message = it.Connector.OwnerPromise, it.Last
			}
		}
		if title == "" {
			fileTargets = append(fileTargets, ledger.NewBulkTarget(id, target.Version()))
			continue
		}
		td, newTodo, err := b.host.CreateFromInbox(ctx, it.Source, id, title, notes, message, plan, fields, promise)
		if err != nil {
			b.rollbackTodos(ctx, created)
			return FileResult{}, nil, nil, err
		}
		made[id] = td
		if newTodo && promise == nil {
			created[id] = td
		}
		todoOf[id] = td.ID
		fileTargets = append(fileTargets, ledger.NewBulkTarget(id, target.Version()))
	}
	file := b.host.FileItems(ctx, FileTodo, fileTargets, nil, time.Time{}, now, todoOf)
	var results []TodoFlowResult
	var undo []TodoUndo
	for _, changed := range file.Changed() {
		td, ok := made[changed.ID]
		if !ok {
			continue
		}
		results = append(results, TodoFlowResult{itemID: changed.ID, todo: td})
		undo = append(undo, TodoUndo{itemID: changed.ID, todoID: td.ID})
		delete(created, changed.ID)
	}
	// Any created todo absent from Changed was deleted by filing, failed or was not kept; roll it back.
	b.rollbackTodos(ctx, created)
	return file, results, undo, nil
}

func (b *Bridge) rollbackTodos(ctx context.Context, made map[string]todobook.Todo) {
	for _, td := range made {
		if err := b.host.RemoveTodo(ctx, td.ID, RemoveUnkept()); err != nil {
			b.host.Logf("inbox: to-do %s made for a row not kept, not deleted: %v", td.ID, err)
		}
	}
}

// UndoTodos deletes the todos made from rows and reopens the rows, preserving request order.
func (b *Bridge) UndoTodos(ctx context.Context, items []TodoUndo, now time.Time) FileResult {
	var back []ledger.BulkTarget
	failed := map[string]bool{}
	for _, item := range items {
		id, todoID := item.ItemID(), item.TodoID()
		if td, ok := b.book.Now(todoID); ok && td.InboxItem == id {
			if err := b.host.RemoveTodo(ctx, todoID, RemoveUndone()); err != nil && !errors.Is(err, db.ErrTodoNotFound) {
				b.host.Logf("inbox: to-do %s not deleted by Undo: %v", todoID, err)
				failed[id] = true
			}
		}
		if !failed[id] {
			back = append(back, ledger.NewBulkTarget(id, ""))
		}
	}
	res := b.host.FileItems(ctx, FileReopen, back, nil, time.Time{}, now, nil)
	res.failed = inboxreconcile.MergeSortedFailed(res.failed, failed)
	return res
}

// ConfirmTodo creates the todo of the suggestion answered on r and files its row. The todo is made from the item the
// user answered, not from one that took its id since.
func (b *Bridge) ConfirmTodo(ctx context.Context, r ledger.Ref, title, due string, fields db.PersonalTodoFieldsEdit, sourceNote *string, now time.Time) (record.InboxItem, error) {
	title = textfmt.ClipRunes(strings.TrimSpace(title), TodoTitleMax)
	if err := inboxreconcile.CheckSuggestedDue(due); err != nil || title == "" {
		return record.InboxItem{}, ErrTodoSuggestion
	}
	id, item := r.ID(), b.links.CopyOf(r)
	var notes string
	if sourceNote != nil {
		notes = *sourceNote
	} else {
		_, notes = TodoFromItem(&item, "")
	}
	var promise *connectorwire.OwnerPromise
	message := item.Last
	if item.Connector != nil {
		promise = item.Connector.OwnerPromise
	}
	td, newTodo, err := b.host.CreateFromInbox(ctx, item.Source, id, title, notes, message, inboxreconcile.PlanOfDue(due), fields, promise)
	if err != nil {
		return record.InboxItem{}, err
	}
	res := b.host.FileItems(ctx, FileTodo, []ledger.BulkTarget{ledger.NewBulkTarget(id, "")}, nil, time.Time{}, now, map[string]string{id: td.ID})
	if len(res.Changed()) == 0 {
		if newTodo && promise == nil {
			b.rollbackTodos(ctx, map[string]todobook.Todo{id: td})
		}
		return record.InboxItem{}, ledger.ErrNotPersisted
	}
	return res.Changed()[0], nil
}
