package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/inboxlink"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/tododir"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

// Turning Inbox rows into to-dos by hand (#6480, docs/assistant/inbox.md "Add to to-dos"). The machine cannot read a
// colleague's deadline out of a message, so the user picks the due time (the client works it out in its own time zone and
// sends due_at, or due_date for a whole day, or neither); a to-do is made at once, titled like the row and pointing back
// at it (todos.inbox_item), and the row counts as handled: done_by=todo, "Added to your to-dos" on its chain, linked to
// the to-do. Undo deletes the to-do and brings the row back.

// doneByTodo is done_by for a row turned into a to-do.
const doneByTodo = "todo"

const inboxTodoTitleMax = 200 // characters of a to-do's title taken from a row

type inboxTodoTarget struct {
	ID      string `json:"id"`
	Version string `json:"version,omitempty"`
	// Title is what the user made of the row's title (the detail page's capsule lets them edit it); empty takes the row's.
	Title string `json:"title,omitempty"`
}

// inboxTodoMade is one to-do made from a row. Item is an object, {"id": …}: the iPhone app decodes it so (#7215), and
// an app installed before #8310 fails the whole answer on a bare string id.
type inboxTodoMade struct {
	Item inboxTodoRow  `json:"item"`
	Todo todobook.Todo `json:"todo"`
}

type inboxTodoRow struct {
	ID string `json:"id"`
}

type inboxTodoReply struct {
	inboxBulkResult
	Todos []inboxTodoMade `json:"todos"`
	// Undo is the request body of POST /api/v1/inbox/todo/undo.
	Undo *inboxTodoUndo `json:"undo,omitempty"`
}

type inboxTodoUndo struct {
	Items []inboxTodoUndoItem `json:"items"`
}

type inboxTodoUndoItem struct {
	ID   string `json:"id"`
	Todo string `json:"todo_id"`
}

// addInboxTodos makes a to-do of each open target (one each, sharing plan) and files the rows. A row that cannot be filed
// (gone, filed already, new messages since the list) gets no to-do: the to-do made for it is deleted again.
func (s *Service) addInboxTodos(ctx context.Context, targets []inboxTodoTarget, plan db.TodoEdit, fields db.PersonalTodoFieldsEdit, now time.Time) (inboxTodoReply, error) {
	linkTargets := make([]inboxlink.TodoTarget, len(targets))
	for i, target := range targets {
		linkTargets[i] = inboxlink.NewTodoTarget(target.ID, target.Version, target.Title)
	}
	file, made, undo, err := s.inboxLinkBridge().AddTodos(ctx, linkTargets, plan, fields, now)
	if err != nil {
		return inboxTodoReply{}, err
	}
	reply := inboxTodoReply{inboxBulkResult: linkFileResult(file), Todos: make([]inboxTodoMade, 0, len(made))}
	for _, item := range made {
		reply.Todos = append(reply.Todos, inboxTodoMade{Item: inboxTodoRow{ID: item.ItemID()}, Todo: item.Todo()})
	}
	if len(undo) > 0 {
		reply.Undo = &inboxTodoUndo{Items: make([]inboxTodoUndoItem, 0, len(undo))}
		for _, item := range undo {
			reply.Undo.Items = append(reply.Undo.Items, inboxTodoUndoItem{ID: item.ItemID(), Todo: item.TodoID()})
		}
	}
	return reply, nil
}

func (s *Service) undoInboxTodos(ctx context.Context, items []inboxTodoUndoItem, now time.Time) inboxBulkResult {
	linkItems := make([]inboxlink.TodoUndo, 0, len(items))
	for _, item := range items {
		linkItems = append(linkItems, inboxlink.NewTodoUndo(item.ID, item.Todo))
	}
	return linkFileResult(s.inboxLinkBridge().UndoTodos(ctx, linkItems, now))
}

func (s *Service) inboxTodoRoutes() {
	// A batch shares a due time and optional section.
	s.handle("POST /api/v1/inbox/todo", func(w http.ResponseWriter, r *http.Request) {
		if !s.inboxUp(w, r) {
			return
		}
		if !todoWriter(r) {
			apierr.Write(w, http.StatusForbidden, i18n.ErrEnglish("inbox-errors.todo_read_only"))
			return
		}
		if !s.todosReadable(r.Context(), w) {
			return
		}
		var in struct {
			Items   []inboxTodoTarget `json:"items"`
			Section *string           `json:"section,omitempty"`
			todoPlanIn
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		switch {
		case len(in.Items) == 0:
			apierr.Write(w, http.StatusBadRequest, i18n.ErrEnglish("inbox-errors.todo_targets"))
			return
		case len(in.Items) > inboxBulkMax:
			apierr.Write(w, http.StatusRequestEntityTooLarge, errBulkTooMany)
			return
		}
		var plan db.TodoEdit
		in.Priority = nil
		if err := tododir.EditPlanInput(in.todoPlanIn, &plan); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		fields, err := inboxTodoFields(in.Section)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		inboxcontext.ServeBulk(s.inboxAccess().Gate(), w, r, false, in.Items,
			func(t inboxTodoTarget) string { return t.ID },
			func(ctx context.Context, kept []inboxTodoTarget) (inboxTodoReply, error) {
				return s.addInboxTodos(ctx, kept, plan, fields, time.Now())
			}, func(out *inboxTodoReply, hidden []string, ord map[string]int) {
				appendMissingSkips(&out.Skipped, hidden, ord)
			})
	})
	s.handle("POST /api/v1/inbox/todo/undo", func(w http.ResponseWriter, r *http.Request) {
		if !s.inboxUp(w, r) {
			return
		}
		if !todoWriter(r) {
			apierr.Write(w, http.StatusForbidden, i18n.ErrEnglish("inbox-errors.todo_read_only"))
			return
		}
		if !s.todosReadable(r.Context(), w) {
			return
		}
		var in inboxTodoUndo
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil || len(in.Items) == 0 {
			apierr.Write(w, http.StatusBadRequest, i18n.ErrEnglish("inbox-errors.todo_targets"))
			return
		}
		if len(in.Items) > inboxBulkMax {
			apierr.Write(w, http.StatusRequestEntityTooLarge, errBulkTooMany)
			return
		}
		inboxcontext.ServeBulk(s.inboxAccess().Gate(), w, r, false, in.Items,
			func(t inboxTodoUndoItem) string { return t.ID },
			func(ctx context.Context, kept []inboxTodoUndoItem) (inboxBulkResult, error) {
				return s.undoInboxTodos(ctx, kept, time.Now()), nil
			}, func(out *inboxBulkResult, hidden []string, ord map[string]int) {
				appendMissingSkips(&out.Skipped, hidden, ord)
			})
	})
}

// confirmTodo adds the confirmed to-do suggestion (title text, due as the user left it) and files the row as turned into
// it, as the manual way does: one tap, nothing more to ask.
func (s *Service) confirmTodo(ctx context.Context, r ledger.Ref, text, due string, fields db.PersonalTodoFieldsEdit, sourceNote *string) (record.InboxItem, error) {
	item, err := s.inboxLinkBridge().ConfirmTodo(ctx, r.ID(), text, due, fields, sourceNote, time.Now())
	if errors.Is(err, inboxlink.ErrTodoSuggestion) {
		return record.InboxItem{}, errTodoSuggestion
	}
	if errors.Is(err, inboxlink.ErrTodosUnavailable) {
		return record.InboxItem{}, errTodosUnavailable
	}
	return item, err
}

// removeUnkeptTodo deletes a personal to-do whose row was not kept, even after the request ended.
func (s *Service) removeUnkeptTodo(ctx context.Context, id string) error {
	return s.deleteTodoIn(context.WithoutCancel(ctx), s.personalStore(), id, nil)
}

// A promise's stable task id makes a repeated tap or a restart after task
// creation retry the filing without creating a second to-do.
func (s *Service) createTodoForInbox(ctx context.Context, source, inboxID, title, notes string, plan db.TodoEdit,
	fields db.PersonalTodoFieldsEdit, promise *connectorwire.OwnerPromise, message string) (todobook.Todo, bool, error) {
	row := newPlannedTodo(title, notes, plan)
	row.InboxItem, row.ItemType = inboxID, db.ItemTypePersonal
	td, created, err := s.book().CreateFromInbox(ctx, todobook.NewCreateFromInboxRequest(todobook.WithCreateFromInboxRequestRow(row), todobook.WithCreateFromInboxRequestFields(&fields), todobook.WithCreateFromInboxRequestPromise(promise), todobook.WithCreateFromInboxRequestMessage(message), todobook.WithCreateFromInboxRequestPersonal(s.personalStore()), todobook.WithCreateFromInboxRequestPrepareRow(s.setCreatedDirection), todobook.WithCreateFromInboxRequestCovered(func() bool {
		requestItems, _ := s.inbox.sources.PromiseRequestItems(source, promise)
		return s.ownerPromiseCovered(requestItems, promise, message, inboxID)
	})),
	)
	if errors.Is(err, todobook.ErrOwnerPromiseCovered) {
		return todobook.Todo{}, false, i18n.Err("assistant-owner_promise.covered")
	}
	if err != nil {
		return todobook.Todo{}, false, err
	}
	if created {
		td = formatOwnedTodo(td)
		s.categoryAfterTodoWrite(ctx, td.ID)
		s.todosChangedImmediate(ctx)
	}
	return td, created, nil
}

var (
	errTodoSuggestion   = i18n.ErrEnglish("inbox-errors.todo_suggestion")
	errInboxTodoSection = i18n.ErrEnglish("inbox-errors.todo_section_invalid")
)

func inboxTodoFields(section *string) (db.PersonalTodoFieldsEdit, error) {
	fields, err := taskapp.PersonalTodoDetailsEdit(modapi.PersonalTodoPlan{Section: section})
	if err != nil {
		return fields, errInboxTodoSection
	}
	return fields, nil
}
