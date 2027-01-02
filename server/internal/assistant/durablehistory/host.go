// Package durablehistory is the manager's durable copy of assistant conversations (docs/assistant/assistant.md
// "Durable assistant history"): the reads it answers from the database instead of the node (pages, single items and
// images, user-input indexes, the handoff), the background stores of what readers fetched from the source, the
// revision-driven sweep that keeps listed conversations stored and copies the quiet ones a computer lists no more
// (quiet.go), the repair of an archived Antigravity generation, and its two routes. It moved out of the assistant root
// package (conversation_history*.go, #7891); kernel/assembly supplies its Host and runs the loop that also drives the
// logical, conversation-switch and machine-fallback sweeps.
//
//persona:layer application
package durablehistory

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

var (
	errConversationAvailabilityUnavailable = errors.New("durablehistory: conversation availability check unavailable")
	errLogicalHistoryUnavailable           = errors.New("durablehistory: logical history collaborator unavailable")
)

// Host is what durable history takes from the rest of the assistant platform: its shared base and routes.
// Conversation availability, fleet session reads, logical-conversation sync, and machine identity are wired at
// construction via explicit Options (failing closed when omitted or nil).
type Host interface {
	platform.Base
	platform.Routes
}

// PendingInteractionsFunc enumerates the live fleet interactions for one session. The root supplies it from its
// in-memory fleet mirror so the background fold's O(1) active-card boundary needs no extra database scan. A nil
// function means the component folds with transcript-intrinsic boundaries only (unpaired calls and terminal signals).
type PendingInteractionsFunc func(machine, sid string) []proto.Interaction

// OpenPlanIDsFunc enumerates the task-plan ids still open and awaiting the owner's Start for one session. The root
// supplies it from its plan store/live tasks so the background fold keeps a waiting plan card visible. A nil function
// means no open-plan protection beyond transcript-intrinsic boundaries.
type OpenPlanIDsFunc func(ctx context.Context, machine, sid string) []string

// AfterHistorySyncFunc runs after durable history persists or confirms a synced conversation page. The root supplies
// it so Space conversations whose first durable page was missing at registration are adopted once synced. A nil
// function skips post-sync hooks.
type AfterHistorySyncFunc func(ctx context.Context, st PageStore, machine string, c proto.Session)

// Option configures a Component at construction.
type Option func(*Component)

// WithAvailability wires conversation availability refusal, eligibility for enrolling unstored conversations, and the
// shadowed-assistant predicate. Omitting it or passing nil callbacks fails closed: availability refuses access with an
// error, eligibility returns false, and shadows conservatively marks conversations shadowed (true).
func WithAvailability(
	available func(ctx context.Context, machine, id string) error,
	eligible func(ctx context.Context, machine, sid string) bool,
	shadows func(ctx context.Context) func(machine, sid string) bool,
) Option {
	return func(c *Component) {
		c.conversationAvailableFn = available
		c.eligibleFn = eligible
		c.shadowsFn = shadows
	}
}

// WithFleetSessions wires the physical session lookups for one session and for a machine's listed sessions.
// Omitting it or passing nil callbacks fails closed by reporting no listed sessions (zero, false).
func WithFleetSessions(
	listedSession func(ctx context.Context, machine, sid string) (proto.Session, bool),
	listedSessions func(ctx context.Context, machine string) ([]proto.Session, bool),
) Option {
	return func(c *Component) {
		c.listedSessionFn = listedSession
		c.listedSessionsFn = listedSessions
	}
}

// WithLogicalHistory wires logical-conversation lookup and post-sync logical observation. Omitting it or passing nil
// callbacks fails closed with an unavailable error so sweeps and delta sync never misclassify or silently desync a
// logical conversation's physical segment.
func WithLogicalHistory(
	logicalConversation func(ctx context.Context, machine, sid string) (*db.LogicalConversation, error),
	observeLogical func(ctx context.Context, machine, sid, previous, history string, end int, revision int64) error,
) Option {
	return func(c *Component) {
		c.logicalConversationFn = logicalConversation
		c.observeLogicalFn = observeLogical
	}
}

// WithMachineIdentity wires physical machine alias expansion and machine equivalence. Omitting it or passing nil
// callbacks degrades safely to the machine's own id (or empty slice for "") and strict non-empty string equality.
func WithMachineIdentity(
	physicalAliases func(machine string) []string,
	sameMachine func(a, b string) bool,
) Option {
	return func(c *Component) {
		c.physicalAliasesFn = physicalAliases
		c.sameMachineFn = sameMachine
	}
}

// WithReconnectGrace identifies machines shown from a retained snapshot while their node reconnects.
func WithReconnectGrace(f func(string) bool) Option {
	return func(c *Component) { c.reconnectGrace = f }
}

// WithConnected tells the machines whose node is connected to this process now, past any reconnect grace, so a read of
// one of them does not ask the hub whether it is offline. A machine it does not vouch for is still looked up there.
func WithConnected(f func(machine string) bool) Option {
	return func(c *Component) { c.connected = f }
}

// WithPendingInteractions supplies the live fleet interactions used to keep active approval/decision/plan rounds
// visible during background folding.
func WithPendingInteractions(f PendingInteractionsFunc) Option {
	return func(c *Component) { c.pendingInteractions = f }
}

// WithOpenPlanIDs supplies the open task-plan ids used to keep a waiting Start card visible during background folding.
func WithOpenPlanIDs(f OpenPlanIDsFunc) Option {
	return func(c *Component) { c.openPlanIDs = f }
}

// WithAfterHistorySync supplies the post-sync callback run after sweep or delta sync confirms a conversation's durable
// page.
func WithAfterHistorySync(f AfterHistorySyncFunc) Option {
	return func(c *Component) { c.afterHistorySync = f }
}

// Component is durable conversation history, with its book: what changed, what was read, the probes, the retries and
// the stores in flight; and the manager's origin book as Booked reads it.
type Component struct {
	reconnectGrace          func(string) bool
	connected               func(string) bool
	host                    Host
	history                 conversationHistoryBook
	booked                  conversationhistory.Book[struct{}]
	pendingInteractions     PendingInteractionsFunc
	openPlanIDs             OpenPlanIDsFunc
	afterHistorySync        AfterHistorySyncFunc
	conversationAvailableFn func(ctx context.Context, machine, id string) error
	eligibleFn              func(ctx context.Context, machine, sid string) bool
	shadowsFn               func(ctx context.Context) func(machine, sid string) bool
	listedSessionFn         func(ctx context.Context, machine, sid string) (proto.Session, bool)
	listedSessionsFn        func(ctx context.Context, machine string) ([]proto.Session, bool)
	logicalConversationFn   func(ctx context.Context, machine, sid string) (*db.LogicalConversation, error)
	observeLogicalFn        func(ctx context.Context, machine, sid, previous, history string, end int, revision int64) error
	physicalAliasesFn       func(machine string) []string
	sameMachineFn           func(a, b string) bool
}

// New is durable history on h, with an empty book.
func New(h Host, opts ...Option) *Component {
	c := &Component{host: h}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

func (c *Component) conversationAvailable(ctx context.Context, machine, id string) error {
	if c == nil || c.conversationAvailableFn == nil {
		return errConversationAvailabilityUnavailable
	}
	return c.conversationAvailableFn(ctx, machine, id)
}

func (c *Component) eligible(ctx context.Context, machine, sid string) bool {
	if c == nil || c.eligibleFn == nil {
		return false
	}
	return c.eligibleFn(ctx, machine, sid)
}

func (c *Component) shadows(ctx context.Context) func(machine, sid string) bool {
	if c == nil || c.shadowsFn == nil {
		return func(string, string) bool { return true }
	}
	if fn := c.shadowsFn(ctx); fn != nil {
		return fn
	}
	return func(string, string) bool { return true }
}

func (c *Component) listedSession(ctx context.Context, machine, sid string) (proto.Session, bool) {
	if c == nil || c.listedSessionFn == nil {
		return proto.Session{}, false
	}
	return c.listedSessionFn(ctx, machine, sid)
}

func (c *Component) listedSessions(ctx context.Context, machine string) ([]proto.Session, bool) {
	if c == nil || c.listedSessionsFn == nil {
		return nil, false
	}
	return c.listedSessionsFn(ctx, machine)
}

func (c *Component) logicalConversation(ctx context.Context, machine, sid string) (*db.LogicalConversation, error) {
	if c == nil || c.logicalConversationFn == nil {
		return nil, errLogicalHistoryUnavailable
	}
	return c.logicalConversationFn(ctx, machine, sid)
}

func (c *Component) observeLogical(ctx context.Context, machine, sid, previous, history string, end int, revision int64) error {
	if c == nil || c.observeLogicalFn == nil {
		return errLogicalHistoryUnavailable
	}
	return c.observeLogicalFn(ctx, machine, sid, previous, history, end, revision)
}

func (c *Component) physicalAliases(machine string) []string {
	if c != nil && c.physicalAliasesFn != nil {
		return c.physicalAliasesFn(machine)
	}
	if machine == "" {
		return nil
	}
	return []string{machine}
}

func (c *Component) sameMachine(a, b string) bool {
	if c != nil && c.sameMachineFn != nil {
		return c.sameMachineFn(a, b)
	}
	return a != "" && a == b
}

func (c *Component) notifyAfterHistorySync(ctx context.Context, st PageStore, machine string, sess proto.Session) {
	if c != nil && c.afterHistorySync != nil {
		c.afterHistorySync(ctx, st, machine, sess)
	}
}
