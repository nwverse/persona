// Package searchindex is the assistant's chat search (#6282, docs/protocol/protocol.md "Assistant chat search"): the
// index of every assistant conversation's messages in the manager's database, the sweep that keeps it current, a
// deleted conversation's way out of it, and GET /api/v1/assistant/search, which answers from it. It moved out of the
// root package as one component (docs/server/architecture.md "The assistant root package"): it reaches the rest of the
// assistant only through its Host and construction-time Options, and the root reaches it only through its exported
// methods. Emptying the index from the command line (`personad assistant search-reindex`) is the root's
// SearchReindexCommand (owndb_wire.go, which reads hub.json) over internal/assistant/owndb's ResetChatSearch.
//
//persona:layer application
package searchindex

import (
	"context"
	"errors"
	"reflect"
	"sync"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

var (
	errConversationAvailabilityUnavailable = errors.New("searchindex: conversation availability collaborator unavailable")
	errConversationDeletionUnavailable     = errors.New("searchindex: conversation deletion collaborator unavailable")
	errHostUnavailable                     = errors.New("searchindex: host unavailable")
	nilComponentFence                      sync.Mutex
)

// Host is what the chat search index takes from the assistant platform: its shared base and routes
// (docs/server/architecture.md "The assistant root package"). Deletion gating, conversation listing, and index policy
// are wired at construction via explicit Options (failing closed when omitted or nil).
type Host interface {
	platform.Base
	platform.Routes
}

// Option configures explicit collaborator hooks on a Component.
type Option func(*Component)

// WithDeletionGate wires the conversation deletion/availability guards:
//   - available: returns non-nil when a conversation is deleted or refused (omitted/nil fails closed with an error);
//   - deleted: reports whether the deletion ledger holds a conversation (omitted/nil fails closed as (true, error));
//   - fence: returns the read side of the deletion fence (omitted/nil or returning nil/typed-nil falls back to an
//     internal lock on the Component);
//   - ledger: returns a cached deletion-ledger lookup function (omitted/nil fails closed to a predicate that reports
//     every conversation as deleted; a wired callback returning nil preserves the "nothing deleted / unreadable"
//     snapshot contract).
func WithDeletionGate(
	available func(ctx context.Context, machine, id string) error,
	deleted func(ctx context.Context, machine, id string) (bool, error),
	fence func() sync.Locker,
	ledger func(ctx context.Context) func(machine, session string) bool,
) Option {
	return func(c *Component) {
		c.conversationAvailableFn = available
		c.conversationDeletedFn = deleted
		c.deletionFenceFn = fence
		c.deletionLedgerFn = ledger
	}
}

// WithConversations wires the conversation inventory ("All chats", including archived ones, plus the main
// conversation id) and the assistant's own machine id for conversations listed without one.
// Omitting it or passing nil callbacks safely yields (nil, "") and "".
func WithConversations(
	list func(ctx context.Context) ([]proto.Session, string),
	machineID func(ctx context.Context) string,
) Option {
	return func(c *Component) {
		c.conversationsFn = list
		c.machineIDFn = machineID
	}
}

// WithIndexPolicy wires whether the store is durable enough to keep the search index and the owner-lines hook invoked
// under the deletion fence after writing indexed rows. Omitting it or passing nil callbacks defaults to false and a
// no-op.
func WithIndexPolicy(
	storeDurable func() bool,
	ownerLines func(ctx context.Context, c proto.Session, rows []db.SearchItemRow, items []proto.Item),
) Option {
	return func(c *Component) {
		c.storeDurableFn = storeDurable
		c.ownerLinesFn = ownerLines
	}
}

// WithPressureCheck wires an explicit database-pressure signal: while it returns true, background indexing yields
// before its next unit of work.
func WithPressureCheck(fn func(context.Context) bool) Option {
	return func(c *Component) {
		c.search.pressureCheck = fn
	}
}

// Component is the chat search index: its Host, its construction-time collaborators, and the index's state. The zero
// search is empty and ready.
type Component struct {
	host   Host
	search searchIndex

	fallbackFence sync.Mutex

	conversationAvailableFn func(ctx context.Context, machine, id string) error
	conversationDeletedFn   func(ctx context.Context, machine, id string) (bool, error)
	deletionFenceFn         func() sync.Locker
	deletionLedgerFn        func(ctx context.Context) func(machine, session string) bool
	conversationsFn         func(ctx context.Context) ([]proto.Session, string)
	machineIDFn             func(ctx context.Context) string
	storeDurableFn          func() bool
	ownerLinesFn            func(ctx context.Context, c proto.Session, rows []db.SearchItemRow, items []proto.Item)
}

// New is the chat search index on h, with nothing read yet: the first sweep reads the cursors from the database.
// Typed-nil Hosts are normalized to nil, and any omitted or nil collaborator fails closed.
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

func (c *Component) hostStore() platform.Store {
	if c == nil || c.host == nil {
		return nil
	}
	return c.host.Store()
}

func (c *Component) hostLogf(format string, args ...any) {
	if c == nil || c.host == nil {
		return
	}
	c.host.Logf(format, args...)
}

func (c *Component) hostHello(ctx context.Context) assistantwire.Hello {
	if c == nil || c.host == nil {
		return assistantwire.Hello{}
	}
	return c.host.Hello(ctx)
}

func (c *Component) hostCall(ctx context.Context, device, method string, params, out any) error {
	if c == nil || c.host == nil {
		return errHostUnavailable
	}
	return c.host.Call(ctx, device, method, params, out)
}

func (c *Component) conversationAvailable(ctx context.Context, machine, id string) error {
	if c == nil || c.conversationAvailableFn == nil {
		return errConversationAvailabilityUnavailable
	}
	return c.conversationAvailableFn(ctx, machine, id)
}

func (c *Component) conversationDeleted(ctx context.Context, machine, id string) (bool, error) {
	if c == nil || c.conversationDeletedFn == nil {
		return true, errConversationDeletionUnavailable
	}
	return c.conversationDeletedFn(ctx, machine, id)
}

func (c *Component) deletionFence() sync.Locker {
	if c == nil {
		return &nilComponentFence
	}
	if c.deletionFenceFn != nil {
		if l := c.deletionFenceFn(); !isNilValue(l) {
			return l
		}
	}
	return &c.fallbackFence
}

func (c *Component) deletionLedger(ctx context.Context) func(machine, session string) bool {
	if c == nil || c.deletionLedgerFn == nil {
		return func(string, string) bool { return true }
	}
	return c.deletionLedgerFn(ctx)
}

func (c *Component) conversations(ctx context.Context) ([]proto.Session, string) {
	if c == nil || c.conversationsFn == nil {
		return nil, ""
	}
	return c.conversationsFn(ctx)
}

func (c *Component) machineID(ctx context.Context) string {
	if c == nil || c.machineIDFn == nil {
		return ""
	}
	return c.machineIDFn(ctx)
}

func (c *Component) storeDurable() bool {
	if c == nil || c.storeDurableFn == nil {
		return false
	}
	return c.storeDurableFn()
}

func (c *Component) ownerLines(ctx context.Context, sess proto.Session, rows []db.SearchItemRow, items []proto.Item) {
	if c == nil || c.ownerLinesFn == nil {
		return
	}
	c.ownerLinesFn(ctx, sess, rows, items)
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
