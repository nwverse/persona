// Package kbtools is the assistant's tools on its own knowledge base (prompts/mcp/kb): kb_search, kb_list, kb_get and
// kb_update, their arguments, their rules and what the model reads of them. The knowledge base itself is the knowledge
// component's (internal/assistant/knowledge); this package only reads and writes it the way the tools do. It moved out
// of the root package as one component (docs/server/architecture.md "The assistant root package"): it reaches the rest
// of the assistant only through its Host and explicit construction-time collaborator options, and the root reaches it
// only through its exported entry points. The component holds no state, so the root makes it at each call.
//
//persona:layer application
package kbtools

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
)

var (
	errKnowledgeUnavailable  = errors.New("knowledge base collaborator unavailable")
	errWriteCheckUnavailable = errors.New("knowledge base write check unavailable")
)

// Host is what the kb tools take from the rest of the assistant beyond their construction-time collaborators: the
// platform's base (docs/server/architecture.md "The assistant root package"). The root *Service satisfies it directly.
type Host interface {
	platform.Base
}

// Option configures explicit collaborator ports on a Component.
type Option func(*Component)

// WithKnowledge wires the knowledge base opener. When omitted, nil, or returning a nil engine without an error,
// knowledge calls fail closed with an error.
func WithKnowledge(fn func(context.Context) (*kb.Engine, error)) Option {
	return func(c *Component) { c.knowledgeFn = fn }
}

// WithAccessPolicy wires the outward-reader gate and write-content check:
//   - outwardReader: whether ctx is from a conversation that writes to other people (omitted or nil fails closed to
//     true, refusing sensitive documents and private profile lines);
//   - checkWrite: validates words written by kb_update, kb_relations and memory_remember (omitted or nil fails closed
//     with an error, never bypassing write checks).
func WithAccessPolicy(
	outwardReader func(context.Context) bool,
	checkWrite func(context.Context, json.RawMessage) error,
) Option {
	return func(c *Component) {
		c.outwardReaderFn = outwardReader
		c.checkWriteFn = checkWrite
	}
}

// WithFormatting wires optional display callbacks for kb_get and kb_list:
//   - minutesActionLines: follow-up lines appended to a recording's minutes;
//   - recapActionLines: follow-up lines appended to a day recording's recap;
//   - listRank: bracketed importance/relevance badge shown by kb_list.
//
// Any omitted or nil callback safely returns "".
func WithFormatting(
	minutesActionLines func(context.Context, string, *kb.Minutes) string,
	recapActionLines func(context.Context, string, *kb.DayRecap) string,
	listRank func(importance string, relevance int) string,
) Option {
	return func(c *Component) {
		c.minutesActionLinesFn = minutesActionLines
		c.recapActionLinesFn = recapActionLines
		c.listRankFn = listRank
	}
}

// WithCallerAuthority wires the caller-authority fact reader used by retire_memory authorization.
func WithCallerAuthority(authority CallerAuthority) Option {
	return func(c *Component) {
		if isNilValue(authority) {
			authority = nil
		}
		c.callerAuthority = authority
	}
}

// WithLogger wires the assistant root's log sink for automatic-injection
// reason lines. Without it those lines fall back to the standard logger.
func WithLogger(logf func(string, ...any)) Option {
	return func(c *Component) { c.logf = logf }
}

// WithTodoState enables semantic search tri-state to-do filtering using
// todoState. Passing a nil callback still enforces fail-closed filtering.
func WithTodoState(todoState func(context.Context, string) int) Option {
	return func(c *Component) {
		c.todoCheck = true
		c.todoState = todoState
	}
}

// WithTodoStateIf enables semantic search tri-state to-do filtering only when
// enabled is true (matching the assistant.memory_applicability one-step
// rollback contract).
func WithTodoStateIf(enabled bool, todoState func(context.Context, string) int) Option {
	if !enabled {
		return nil
	}
	return WithTodoState(todoState)
}

// WithTodoStore enables semantic search tri-state to-do filtering against
// store in the host's time zone.
func WithTodoStore(store any) Option {
	return func(c *Component) {
		c.todoCheck = true
		c.todoState = memoryapp.TodoStateLookup(store, c.location)
	}
}

// WithTodoStoreIf enables semantic search tri-state to-do filtering against
// store only when enabled is true (assistant.memory_applicability).
func WithTodoStoreIf(enabled bool, store any) Option {
	if !enabled {
		return nil
	}
	return WithTodoStore(store)
}

// Component is the kb tools on a Host. It holds no state.
type Component struct {
	host                 Host
	knowledgeFn          func(context.Context) (*kb.Engine, error)
	outwardReaderFn      func(context.Context) bool
	checkWriteFn         func(context.Context, json.RawMessage) error
	minutesActionLinesFn func(context.Context, string, *kb.Minutes) string
	recapActionLinesFn   func(context.Context, string, *kb.DayRecap) string
	listRankFn           func(importance string, relevance int) string
	sessionPlaces        sessionPlaceLookup
	workerCrossProject   func(context.Context) bool
	syncSource           syncReader
	memorySource         any
	callerAuthority      CallerAuthority
	todoCheck            bool
	todoState            func(context.Context, string) int
	logf                 func(string, ...any)
}

// New is the kb tools on h with any explicit collaborator options.
// Omitted or nil security/engine collaborators fail closed.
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

func (c *Component) lang(ctx context.Context) i18n.Lang {
	if c == nil || isNilValue(c.host) {
		return i18n.Default
	}
	if l := c.host.Lang(ctx); l != "" {
		return l
	}
	return i18n.Default
}

func (c *Component) location(ctx context.Context) *time.Location {
	if c == nil || isNilValue(c.host) {
		return time.UTC
	}
	if loc := c.host.Location(ctx); loc != nil {
		return loc
	}
	return time.UTC
}

func (c *Component) knowledge(ctx context.Context) (*kb.Engine, error) {
	if c == nil || c.knowledgeFn == nil {
		return nil, errKnowledgeUnavailable
	}
	e, err := c.knowledgeFn(ctx)
	if err != nil {
		return nil, err
	}
	if e == nil {
		return nil, errKnowledgeUnavailable
	}
	return e, nil
}

func (c *Component) outwardReader(ctx context.Context) bool {
	if c == nil || c.outwardReaderFn == nil {
		return true
	}
	return c.outwardReaderFn(ctx)
}

func (c *Component) checkWrite(ctx context.Context, args json.RawMessage) error {
	if c == nil || c.checkWriteFn == nil {
		return errWriteCheckUnavailable
	}
	return c.checkWriteFn(ctx, args)
}

func (c *Component) minutesActionLines(ctx context.Context, id string, m *kb.Minutes) string {
	if c == nil || c.minutesActionLinesFn == nil {
		return ""
	}
	return c.minutesActionLinesFn(ctx, id, m)
}

func (c *Component) recapActionLines(ctx context.Context, id string, rc *kb.DayRecap) string {
	if c == nil || c.recapActionLinesFn == nil {
		return ""
	}
	return c.recapActionLinesFn(ctx, id, rc)
}

func (c *Component) listRank(importance string, relevance int) string {
	if c == nil || c.listRankFn == nil {
		return ""
	}
	return c.listRankFn(importance, relevance)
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
