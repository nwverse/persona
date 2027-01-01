package routeowner

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Selector resolves the manager named by a request, its credential or its to-do.
type Selector struct {
	extension      func(*http.Request) string
	defaultOwner   func(context.Context) string
	knownManager   func(context.Context, string) bool
	todoOwner      func(string) string
	unknown, other error
}

func NewSelector(extension func(*http.Request) string, def func(context.Context) string, known func(context.Context, string) bool,
	todo func(string) string, unknown, other error) Selector {
	return Selector{extension, def, known, todo, unknown, other}
}

// Implied is the manager r is for, "" for none: an extension's token acts as its manager (the one that knew
// the token: authorizeExtension) and only as it, so naming another (header or query) is h.other; any other
// credential, the manager it names.
func (h Selector) Implied(r *http.Request) (string, error) {
	named := assistantwire.NamedManager(r)
	if ext := h.extension(r); ext != "" {
		if named != "" && named != ext {
			return "", h.other
		}
		return ext, nil
	}
	return named, nil
}

// Request is the manager an unscoped request addresses. Validate the implied manager
// against the roster and use the default only when none was named.
func (h Selector) Request(r *http.Request) (string, error) {
	id, err := h.Implied(r)
	if err != nil {
		return "", err
	}
	return h.ManagerOrDefault(r.Context(), id)
}

func (h Selector) ManagerOrDefault(ctx context.Context, id string) (string, error) {
	if id == "" {
		return h.defaultOwner(ctx), nil
	}
	if !h.knownManager(ctx, id) {
		return "", fmt.Errorf("%w: %q", h.unknown, textfmt.Clip(id, 64))
	}
	return id, nil
}

// ByTodo gives an explicit manager precedence over a learned owner. Extension
// tokens can never address another manager, even via a learned to-do ID.
func (h Selector) ByTodo(r *http.Request) (string, error) {
	if ext := h.extension(r); ext != "" {
		if owner := h.todoOwner(r.PathValue("id")); owner != "" && owner != ext {
			return "", h.other
		}
	} else if assistantwire.NamedManager(r) == "" {
		if id := h.todoOwner(r.PathValue("id")); id != "" {
			return id, nil
		}
	}
	return h.Request(r)
}

// Own returns owner, the manager of the thing r is about; h.other when r carries an extension's token
// of another manager (an extension acts on its own manager's things only, as its manager does).
func (h Selector) Own(r *http.Request, owner string) (string, error) {
	if id := h.extension(r); id != "" && owner != id {
		return "", h.other
	}
	return owner, nil
}

// Reach checks, before the request is served, that an extension's token p is about its own manager's
// things only: a route of a machine ({mid}, machines/{id}), a session ({mid}/{sid}), a pending card
// (interactions/{id}) or a conversation (assistant/conversations/{id}) of another manager's is h.other. What a
// route takes in its query or body is the route's to check (TestEveryExtensionRouteIsBounded). This covers the routes the hub serves itself as much
// as the ones it forwards by owner (byMachine, bySession, byInteraction check the same).
func (h Selector) Reach(r *http.Request, manager string, mux *http.ServeMux, machine, interaction, conversation func(string) string) error {
	if manager == "" || mux == nil {
		return nil
	}
	_, pattern := mux.Handler(r)
	route, values := PathValues(pattern, r)
	mid := values["mid"]
	if mid == "" && strings.HasPrefix(route, "/api/v1/machines/{id}") {
		mid = values["id"]
	}
	if mid != "" && machine(mid) != manager {
		return h.other
	}
	if strings.HasPrefix(route, "/api/v1/interactions/{id}") {
		if o := interaction(values["id"]); o != "" && o != manager {
			return h.other
		}
	}
	if strings.HasPrefix(route, "/api/v1/assistant/conversations/{id}") {
		if o := conversation(values["id"]); o != "" && o != manager {
			return h.other
		}
	}
	return nil
}

// byConversation: the manager whose conversation {id} is; one no snapshot lists goes by the request.
// An extension's token reaches only its own manager's conversations.
func (h Selector) ByConversation(r *http.Request, owner func(string) string) (string, error) {
	if h.extension(r) != "" {
		if id := owner(r.PathValue("id")); id != "" {
			if _, err := h.Own(r, id); err != nil {
				return "", err
			}
		}
		return h.Request(r)
	}
	if named := assistantwire.NamedManager(r); named == "" {
		if id := owner(r.PathValue("id")); id != "" {
			return id, nil
		}
	}
	return h.Request(r)
}

type RosterStore interface {
	BusIdentityByID(context.Context, string) (*db.BusIdentity, error)
}

func RosterHas(ctx context.Context, id string, live func(string) (string, bool), store func() RosterStore) (has, sure bool) {
	if id == assistantwire.AssistantID {
		return true, true
	}
	if role, ok := live(id); ok {
		return role != bus.RoleComponent, true
	}
	s := store()
	if s == nil {
		return false, true
	}
	b, err := s.BusIdentityByID(ctx, id)
	if err != nil {
		return false, false
	}
	return b != nil && b.Role == bus.RoleManager, true
}
