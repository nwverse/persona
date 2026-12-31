package routeowner

import (
	"context"
	"fmt"
	"net/http"

	"github.com/nwverse/persona/server/internal/assistantwire"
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
