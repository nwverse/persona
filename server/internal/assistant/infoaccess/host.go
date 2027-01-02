// Package infoaccess is who may read the assistant's sensitive information, as the user sets it in the app (#13246,
// scene 6 of docs/assistant/health.md "Using information by scene"): the extensions' trust and category grants (GET,
// PUT and PATCH /api/v1/assistant/extension-trust), which only the user's own full-access client lists or changes; the
// extensions the user marked as their own, which the profile carries and the hub reads, kept between writes; what a
// removed extension was let read, forgotten (assistant.extension_trust_forget); and a conversation's information
// categories (GET and PUT /api/v1/assistant/conversations/{id}/categories). It moved out of the root package as one
// component (docs/server/architecture.md "The assistant root package"): it reaches the rest of the assistant only
// through its Host, and the root reaches it only through its exported names. The read gate itself, what the extension
// reading a request or an RPC is shown, stays in the root (extension_trust.go).
//
//persona:layer application
package infoaccess

import (
	"context"
	"errors"
	"net/http"
	"reflect"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/extwire"
)

// Host is what the extension trust's routes take from the rest of the assistant (docs/server/architecture.md "The
// assistant root package"): the shared platform base and HTTP route mux. The root *Service satisfies Host directly;
// space, category, and access-gate callbacks are wired at construction time via Options.
type Host interface {
	platform.Base
	platform.Routes
}

// Option configures construction-time collaborators on a Component.
type Option func(*Component)

// WithSpaceLookup wires the conversation-space and track-floor lookup callbacks.
// Omitting it or passing nil callbacks fails closed: ConversationSpace returns ("", false)
// and TrackFloor returns (nil, false), and category routes treat an unwired space/floor lookup
// as hidden from extension readers (404) and refuse category removals (409).
func WithSpaceLookup(
	conversationSpace func(ctx context.Context, id string) (string, bool),
	trackFloor func(ctx context.Context, space string) ([]string, bool),
) Option {
	return func(c *Component) {
		c.conversationSpaceFn = conversationSpace
		c.trackFloorFn = trackFloor
	}
}

// WithCategories wires the category-catalog normalizer callback.
// Omitting it or passing a nil callback fails closed: NormalCategories returns (nil, false).
func WithCategories(normalCategories func(cats []string) ([]string, bool)) Option {
	return func(c *Component) {
		c.normalCategoriesFn = normalCategories
	}
}

// WithAccessGates wires the extension read-gate and spaces-writer authorization callbacks.
// Omitting it or passing nil callbacks fails closed: ExtensionHides returns true (conservatively hiding
// track information) and SpacesWriter writes 403 Forbidden (when w != nil) and returns false.
func WithAccessGates(
	extensionHides func(ctx context.Context, space string) bool,
	spacesWriter func(w http.ResponseWriter, r *http.Request) bool,
) Option {
	return func(c *Component) {
		c.extensionHidesFn = extensionHides
		c.spacesWriterFn = spacesWriter
	}
}

// Component is the extension trust's routes on a Host. Its only durable state is the owners cache, which the Service
// holds, so the root makes one on each use.
type Component struct {
	host                Host
	owners              *OwnerCache
	conversationSpaceFn func(ctx context.Context, id string) (string, bool)
	trackFloorFn        func(ctx context.Context, space string) ([]string, bool)
	normalCategoriesFn  func(cats []string) ([]string, bool)
	extensionHidesFn    func(ctx context.Context, space string) bool
	spacesWriterFn      func(w http.ResponseWriter, r *http.Request) bool
}

// New is the extension trust's routes on h, the owners kept between writes in owners.
func New(h Host, owners *OwnerCache, opts ...Option) *Component {
	if isNilHost(h) {
		h = nil
	}
	c := &Component{host: h, owners: owners}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

func isNilHost(h Host) bool {
	if h == nil {
		return true
	}
	v := reflect.ValueOf(h)
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Slice, reflect.Map, reflect.Func, reflect.Chan:
		return v.IsNil()
	default:
		return false
	}
}

func (c *Component) readyHost() Host {
	if c == nil || isNilHost(c.host) {
		return nil
	}
	return c.host
}

func (c *Component) conversationSpace(ctx context.Context, id string) (string, bool) {
	if c == nil || c.conversationSpaceFn == nil {
		return "", false
	}
	return c.conversationSpaceFn(ctx, id)
}

func (c *Component) trackFloor(ctx context.Context, space string) ([]string, bool) {
	if c == nil || c.trackFloorFn == nil {
		return nil, false
	}
	return c.trackFloorFn(ctx, space)
}

func (c *Component) normalCategories(cats []string) ([]string, bool) {
	if c == nil || c.normalCategoriesFn == nil {
		return nil, false
	}
	return c.normalCategoriesFn(cats)
}

func (c *Component) extensionHides(ctx context.Context, space string) bool {
	if c == nil || c.extensionHidesFn == nil {
		return true
	}
	return c.extensionHidesFn(ctx, space)
}

func (c *Component) spacesWriter(w http.ResponseWriter, r *http.Request) bool {
	if c == nil || c.spacesWriterFn == nil {
		if w != nil {
			apierr.Write(w, http.StatusForbidden, errors.New("only the user or an extension granted "+extwire.ScopeSpaces+" changes this"))
		}
		return false
	}
	return c.spacesWriterFn(w, r)
}
