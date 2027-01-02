// Package externalsources is the assistant's external sources (docs/protocol/protocol.md "External source
// bindings"): bindings, policies, watch rules, routes, tools, durable approval and watch auto-reply.
//
//persona:layer application
package externalsources

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Option configures direct collaborators and immutable settings on Component at construction.
type Option func(*Component)

// Host is what external sources ask of the root Service beyond platform.Base and platform.Request. Independent
// collaborators (directions, owner-turn verifier, guest book, page routines, prepared cards, to-do book, saved-leader
// / main-conversation / track-title readers, change notifiers, card wait duration) are wired at construction via Options.
type Host interface {
	platform.Base
	platform.Request

	AuditFleetAutonomy(ctx context.Context, machine, session, toolName, op, setting, summary string, before, after json.RawMessage, restoreTool string, restoreArgs json.RawMessage, class proto.DecisionClass, save func(context.Context) error) error
	DispatchScheduleGuard(ctx context.Context, machine, self string) error
	EnsureTodosLoaded(ctx context.Context) error
	InternalFleetAutonomyCallerOK(ctx context.Context, machine, session string) bool
	KnownSpace(ctx context.Context, self string) (string, error)
}

// Component is the external sources on a Host. It holds no state of its own: bindings, policies and watch rules live in
// the store.
type Component struct {
	host                       Host
	cardWait                   func() time.Duration
	directionsOf               func() DirectionSnapshotter
	ownerTurnsOf               func() OwnerTurnVerifier
	guestsOf                   func() *meetingbook.Port
	pageRoutineOf              func() PageRoutineChecker
	preparedCardOf             func() PreparedCardWaiter
	todoBookOf                 func() *todobook.Book
	trackTitleOf               func(context.Context, string) (string, bool)
	mainOn                     func(context.Context, string, string) bool
	savedLeaders               func(context.Context) ([]string, bool)
	onTodosChanged             func(context.Context)
	onWatchesChanged           func(context.Context)
	onSendFact                 func(connectorwire.SentAsUser, int64)
	isLeaderCaller             func(context.Context, string, string) bool
	sourceRequiresChosenSender func(source string) bool
}

// New is the external sources on h, configured with opts.
func New(h Host, opts ...Option) *Component {
	c := &Component{host: h}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

// WithCardWait configures approval card expiry; nil or non-positive falls back to schedule.DefaultSettingCardWait.
func WithCardWait(fn func() time.Duration) Option { return func(c *Component) { c.cardWait = fn } }

// WithDirections wires the direction owner; nil fails closed (loaded=false).
func WithDirections(fn func() DirectionSnapshotter) Option {
	return func(c *Component) { c.directionsOf = fn }
}

// WithOwnerTurns wires the owner-turn verifier; nil fails closed (ok=false).
func WithOwnerTurns(fn func() OwnerTurnVerifier) Option {
	return func(c *Component) { c.ownerTurnsOf = fn }
}

// WithGuests wires the guest book; nil fails closed (treated as guest / watch denied).
func WithGuests(fn func() *meetingbook.Port) Option { return func(c *Component) { c.guestsOf = fn } }

// WithPageRoutine wires the page-routine checker; nil fails closed (treated as page routine / watch denied).
func WithPageRoutine(fn func() PageRoutineChecker) Option {
	return func(c *Component) { c.pageRoutineOf = fn }
}

// WithPreparedCard wires the prepared approval card waiter; nil fails closed with approval.ErrNotApplied.
func WithPreparedCard(fn func() PreparedCardWaiter) Option {
	return func(c *Component) { c.preparedCardOf = fn }
}

// WithTodoBook wires the to-do book used to check existence and resolve titles; nil or returning nil fails closed ("", false).
func WithTodoBook(fn func() *todobook.Book) Option {
	return func(c *Component) { c.todoBookOf = fn }
}

// WithTrackTitle wires the registered-track title reader; nil fails closed ("", false).
func WithTrackTitle(fn func(context.Context, string) (string, bool)) Option {
	return func(c *Component) { c.trackTitleOf = fn }
}

// WithMainOn wires the predicate identifying the owner's main conversation on its configured machine; nil fails closed (false).
func WithMainOn(fn func(context.Context, string, string) bool) Option {
	return func(c *Component) { c.mainOn = fn }
}

// WithSavedLeaders wires the saved-settings leader list reader used before the direction book reconciles; nil fails closed (nil, false).
func WithSavedLeaders(fn func(context.Context) ([]string, bool)) Option {
	return func(c *Component) { c.savedLeaders = fn }
}

// WithTodosChanged registers the notifier invoked when a binding deletion affects to-dos; nil is a safe no-op.
func WithTodosChanged(fn func(context.Context)) Option {
	return func(c *Component) { c.onTodosChanged = fn }
}

// WithWatchesChanged registers the typed-event broadcaster invoked when watch rules change.
func WithWatchesChanged(fn func(context.Context)) Option {
	return func(c *Component) { c.onWatchesChanged = fn }
}

// WithSendFactNotifier registers an async post-settlement send fact observer.
func (c *Component) WithSendFactNotifier(fn func(connectorwire.SentAsUser, int64)) *Component {
	c.onSendFact = fn
	return c
}

// WithLeaderCaller registers a predicate identifying direction leaders permitted to call external_sources_read.
func (c *Component) WithLeaderCaller(fn func(context.Context, string, string) bool) *Component {
	c.isLeaderCaller = fn
	return c
}

// WithSourceSenderIdentity registers the source rule that says automatic replies must wait for a chosen sender.
func (c *Component) WithSourceSenderIdentity(fn func(source string) bool) *Component {
	c.sourceRequiresChosenSender = fn
	return c
}
