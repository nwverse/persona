package entrysources

import (
	"cmp"
	"context"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/convproject"
	"github.com/nwverse/persona/server/internal/assistant/entries"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/supervisors/supervisionstore"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/proto"
)

var (
	errGuestBookUnavailable = errors.New("guest book unavailable")
	errEntriesUnavailable   = errors.New("entries ledger unavailable")
)

type hostDeps struct {
	Host
	guestsOf       func() *meetingbook.Port
	entriesOf      func() *entries.Component
	todosOf        func() *todobook.Book
	loadTodos      func(context.Context) error
	supervisorsOf  func(context.Context) *supervisionstore.Directory
	directionsOf   func() *direction.Owner
	convProjectsOf func() *convproject.Book
}

// WithCollaborators wires independent Core collaborators directly onto Component without routing them through Host.
// Every omitted or nil-returning collaborator fails closed without panicking:
//   - guests: nil or returning nil returns a non-nil error so Tool refuses and CardDecisions logs;
//   - entries: nil or returning nil returns a non-nil error;
//   - todos / loadTodos: nil leaves CardTodoScope empty (preserving any explicit todo id only);
//   - supervisors: nil or returning nil reports non-leader;
//   - directions / convProjects: nil or returning nil reports no bound project slug.
func WithCollaborators(
	guests func() *meetingbook.Port,
	entriesComp func() *entries.Component,
	todos func() *todobook.Book,
	loadTodos func(context.Context) error,
	supervisors func(context.Context) *supervisionstore.Directory,
	directions func() *direction.Owner,
	convProjects func() *convproject.Book,
) Option {
	return func(c *Component) {
		c.host.guestsOf = guests
		c.host.entriesOf = entriesComp
		c.host.todosOf = todos
		c.host.loadTodos = loadTodos
		c.host.supervisorsOf = supervisors
		c.host.directionsOf = directions
		c.host.convProjectsOf = convProjects
	}
}

func (c *Component) isGuest(ctx context.Context, machine, session string) (bool, error) {
	if c.host.guestsOf == nil {
		return false, errGuestBookUnavailable
	}
	g := c.host.guestsOf()
	if g == nil {
		return false, errGuestBookUnavailable
	}
	_, guest, err := g.GuestOf(ctx, machine, session)
	return guest, err
}

func (c *Component) listEntries(ctx context.Context, p proto.AssistantEntriesParams, personal bool) (proto.AssistantEntriesResult, error) {
	if c.host.entriesOf == nil {
		return proto.AssistantEntriesResult{}, errEntriesUnavailable
	}
	e := c.host.entriesOf()
	if e == nil {
		return proto.AssistantEntriesResult{}, errEntriesUnavailable
	}
	return e.List(ctx, p, personal)
}

func (c *Component) cardTodoScope(ctx context.Context, todo, machine, session string) (id, project, supervisor, directionID string) {
	var book *todobook.Book
	if c.host.todosOf != nil {
		book = c.host.todosOf()
	}
	if todo == "" && machine != "" && session != "" && book != nil {
		todo = strings.TrimSpace(book.ActiveTodoID([2]string{machine, session}))
	}
	if todo == "" {
		return "", "", "", ""
	}
	if c.host.loadTodos != nil {
		_ = c.host.loadTodos(ctx)
	}
	if book == nil {
		return todo, "", "", ""
	}
	t, ok := book.Now(todo)
	if !ok {
		return todo, "", "", ""
	}
	if t.Supervision != nil {
		supervisor = t.Supervision.Supervisor
	}
	return todo, t.Project, supervisor, t.DirectionID
}

func (c *Component) isLeader(ctx context.Context, conversation string) bool {
	if c.host.supervisorsOf == nil {
		return false
	}
	d := c.host.supervisorsOf(ctx)
	if d == nil {
		return false
	}
	return d.SupervisionRoleOf(ctx, conversation).IsLeader()
}

func (c *Component) leaderBoundProjectSlug(ctx context.Context, session string) string {
	if c.host.directionsOf == nil {
		return ""
	}
	owner := c.host.directionsOf()
	if owner == nil {
		return ""
	}
	d := owner.Of(session)
	if d == nil || d.EndedAt != nil {
		return ""
	}
	var convProject string
	if c.host.convProjectsOf != nil {
		if book := c.host.convProjectsOf(); book != nil {
			convProject = book.Project(ctx, c.host.Store(), session)
		}
	}
	return cmp.Or(d.Project, convProject)
}
