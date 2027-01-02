// Package suggestnext is the hub-made next-message suggestion over an empty composer (docs/assistant/assistant.md
// "Next-message suggestions"): when a turn ends, the next step the agent's final work report offers, or for an
// opted-in chat an app has open, one line the small model proposes; kept per session until a new turn or a message
// takes it away, and shown on the session lists with the same fill-only treatment for a risky suggestion as a
// terminal's own. It moved out of the root package as one component (docs/server/architecture.md "The assistant root
// package"): it reaches the rest of the assistant only through its Host, and the root reaches it only through its
// exported names.
//
//persona:layer application
package suggestnext

import (
	"context"
	"errors"
	"reflect"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

var (
	errHostUnavailable     = errors.New("suggestnext host unavailable")
	errFullItemUnavailable = errors.New("suggestnext full-item lookup unavailable")
)

// Host is what the next-message suggestion takes from the rest of the assistant beyond its construction-time
// collaborators: the platform's base (docs/server/architecture.md "The assistant root package"). Any platform.Base
// satisfies it directly.
type Host interface {
	platform.Base
}

// Option configures construction-time collaborators on a Component.
type Option func(*Component)

// Component is the next-message suggestion: each session's suggestion, or its call still on its way.
type Component struct {
	host    Host
	nextSug nextSuggestBook

	lastTurnFn          func([]proto.Item) []proto.Item
	fullItemFn          func(context.Context, string, string, string) (proto.Item, error)
	deliveryCloseoutFn  func(string) string
	turnFailedFn        func(proto.Session) bool
	sessionWatchedFn    func(machine, sid string) bool
	nextSuggestionsOnFn func(context.Context) bool
	publishSessionsFn   func(string)
	modelsFn            func() *models.Component
}

// New is the next-message suggestion on h with optional construction-time collaborators. Any omitted or nil
// collaborator fails closed.
func New(h Host, opts ...Option) *Component {
	if isNilValue(h) {
		h = nil
	}
	c := &Component{host: h}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

// WithTranscript wires the transcript and turn-outcome collaborators:
//   - lastTurn: extracts the last turn from items (nil returns items unchanged);
//   - fullItem: fetches a whole truncated item from its machine (nil returns a non-nil error);
//   - deliveryCloseout: extracts the agent's final delivery work record (nil returns "");
//   - turnFailed: reports whether the last turn failed (nil fails closed to true).
func WithTranscript(
	lastTurn func([]proto.Item) []proto.Item,
	fullItem func(context.Context, string, string, string) (proto.Item, error),
	deliveryCloseout func(string) string,
	turnFailed func(proto.Session) bool,
) Option {
	return func(c *Component) {
		c.lastTurnFn = lastTurn
		c.fullItemFn = fullItem
		c.deliveryCloseoutFn = deliveryCloseout
		c.turnFailedFn = turnFailed
	}
}

// WithSessionPolicy wires session-watch, setting, and list-publish collaborators:
//   - watched: reports whether an app has the session open (nil fails closed to false);
//   - enabled: reports whether next-message suggestions are enabled (nil fails closed to false);
//   - publish: notifies apps of updated session lists (nil is a safe no-op).
func WithSessionPolicy(
	watched func(machine, sid string) bool,
	enabled func(context.Context) bool,
	publish func(string),
) Option {
	return func(c *Component) {
		c.sessionWatchedFn = watched
		c.nextSuggestionsOnFn = enabled
		c.publishSessionsFn = publish
	}
}

// WithModels wires the models component lookup used for fallback next-message suggestions.
// When omitted, nil, or returning nil, fallback model generation skips safely without panicking.
func WithModels(fn func() *models.Component) Option {
	return func(c *Component) {
		c.modelsFn = fn
	}
}

func (c *Component) hostBase() Host {
	if c == nil || isNilValue(c.host) {
		return nil
	}
	return c.host
}

func (c *Component) hostCall(ctx context.Context, device, method string, params, out any) error {
	h := c.hostBase()
	if h == nil {
		return errHostUnavailable
	}
	return h.Call(ctx, device, method, params, out)
}

func (c *Component) hostLogf(format string, args ...any) {
	if h := c.hostBase(); h != nil {
		h.Logf(format, args...)
	}
}

func (c *Component) hostHello(ctx context.Context) assistantwire.Hello {
	if h := c.hostBase(); h != nil {
		return h.Hello(ctx)
	}
	return assistantwire.Hello{}
}

func (c *Component) deliveryCloseout(text string) string {
	if c == nil || c.deliveryCloseoutFn == nil {
		return ""
	}
	return c.deliveryCloseoutFn(text)
}

func (c *Component) fullItem(ctx context.Context, machine, sid, id string) (proto.Item, error) {
	if c == nil || c.fullItemFn == nil {
		return proto.Item{}, errFullItemUnavailable
	}
	return c.fullItemFn(ctx, machine, sid, id)
}

func (c *Component) lastTurn(items []proto.Item) []proto.Item {
	if c == nil || c.lastTurnFn == nil {
		return items
	}
	return c.lastTurnFn(items)
}

func (c *Component) models() *models.Component {
	if c == nil || c.modelsFn == nil {
		return nil
	}
	return c.modelsFn()
}

func (c *Component) nextSuggestionsOn(ctx context.Context) bool {
	if c == nil || c.nextSuggestionsOnFn == nil {
		return false
	}
	return c.nextSuggestionsOnFn(ctx)
}

func (c *Component) publishSessions(machine string) {
	if c == nil || c.publishSessionsFn == nil {
		return
	}
	c.publishSessionsFn(machine)
}

func (c *Component) sessionWatched(machine, sid string) bool {
	if c == nil || c.sessionWatchedFn == nil {
		return false
	}
	return c.sessionWatchedFn(machine, sid)
}

func (c *Component) turnFailed(sess proto.Session) bool {
	if c == nil || c.turnFailedFn == nil {
		return true
	}
	return c.turnFailedFn(sess)
}

func isNilValue(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan:
		return rv.IsNil()
	}
	return false
}
