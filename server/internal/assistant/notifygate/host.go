// Package notifygate is the assistant's decision-rights gate for notify_user and phone_notify: which of those calls
// may ring the phone when push grading is off (an owner decision, an owner-subscribed scheduled or watch task, a
// verified scheduled briefing, a one-time owner_quote verified against the owner's own recent words), the same gate under push
// grading and attention mode for phone_notify, the conversations whose scheduled tasks are internal, the gate
// arguments the phone's phone_notify schema gains and the answer a held phone_notify gives. It also holds what the
// gate reads of the owner's quiet: the hub's low-distraction switch (push_quiet.go) and a track's push_cap
// (track_attention.go), which the root applies to every push. It moved out of the root package as one component
// (docs/server/architecture.md "The assistant root package"): it reaches the rest of the assistant only through its
// Host, and the root reaches it only through its exported names.
//
//persona:layer application
package notifygate

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/origins"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Host is what the gate takes from the rest of the assistant beyond platform.Base and its direct collaborators
// (docs/server/architecture.md "The assistant root package"). The kernel/assembly notify-gate adapter implements it.
type Host interface {
	platform.Base

	// AttentionNow is the owner's attention mode now.
	AttentionNow(ctx context.Context) assistantwire.Attention
	// ConversationSpace is the space conversation id runs in ("" the assistant's own), and whether it could be told.
	ConversationSpace(ctx context.Context, id string) (space string, known bool)
	// MainAndSupervisor are the owner's main conversation and the dedicated background supervisor's conversation
	// ("" when there is none), as the settings name them.
	MainAndSupervisor(ctx context.Context) (main, supervisor string)
	// OwnerSubscribedExternalWatch says whether session on machine is running a live wake of an owner-created
	// external watch at now.
	OwnerSubscribedExternalWatch(ctx context.Context, machine, session string, now time.Time) bool
	// Tracks are the registered tracks, archived ones included.
	Tracks(ctx context.Context) []Track
}

// Option configures direct construction-time collaborators on Component.
type Option func(*Component)

// WithCollaborators wires independent Core collaborators directly onto Component without routing them through Host:
//   - quotes: the one book of owner requests that rang or are about to (&s.notifs.quotes); nil fails closed (no quote
//     can be reserved or consumed);
//   - scheduleOf: the assistant's schedule (*schedule.Component); nil or returning nil fails closed (no scheduled
//     briefing, no live round, no owner-subscribed scheduled task);
//   - originsOf: the conversations' origins book (*origins.Book); nil or returning nil fails closed (inbox=false,
//     known=false; task origin="").
func WithCollaborators(
	quotes *Quotes,
	scheduleOf func() *schedule.Component,
	originsOf func() *origins.Book,
) Option {
	return func(c *Component) {
		c.quotes = quotes
		c.scheduleOf = scheduleOf
		c.originsOf = originsOf
	}
}

// Component is the gate. It holds no state of its own (Quotes and Quiet outlive it), so the root makes one on each use.
type Component struct {
	host Host
	// quiet is the low-distraction switch's override for tests, which the root's Service holds.
	quiet *Quiet
	// quotes is the one book of owner requests that rang or are about to; nil fails closed.
	quotes *Quotes
	// scheduleOf resolves the assistant's schedule component; nil or returning nil fails closed.
	scheduleOf func() *schedule.Component
	// originsOf resolves the conversations' origins book; nil or returning nil fails closed.
	originsOf func() *origins.Book
	// scheduledCard and ownerAskedCard are the card sources of a notice that rings as owner-subscribed: from a
	// scheduled or watch task, and verified by an owner quote (the root's card_layers.go).
	scheduledCard, ownerAskedCard string
	// runLead is how far a scheduled run may start after now and still count as under way in its conversation.
	runLead time.Duration
	// reserving, set by Reserving, is where this gate's one decision holds the owner quote it rings on.
	reserving *Reservation
}

// Reserving is the gate for one call about to notify: the owner quote its decision rings on is held in the same step
// that checks it. The caller defers Decision.Quote.Release and calls Use once the notice went out.
func (c *Component) Reserving() *Component {
	r := *c
	r.reserving = &Reservation{c: c}
	return &r
}

// New is the gate on h configured with opts. quiet is the low-distraction switch's override for tests (nil overrides
// nothing). scheduledCard and ownerAskedCard are the card sources a notice the gate lets ring as owner-subscribed
// carries, from a scheduled or watch task and from a verified owner quote; runLead is how far a recorded scheduled run
// may start after now and still count as the conversation's current round.
func New(h Host, quiet *Quiet, scheduledCard, ownerAskedCard string, runLead time.Duration, opts ...Option) *Component {
	c := &Component{host: h, quiet: quiet, scheduledCard: scheduledCard, ownerAskedCard: ownerAskedCard, runLead: runLead}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

func (c *Component) schedule() *schedule.Component {
	if c == nil || c.scheduleOf == nil {
		return nil
	}
	return c.scheduleOf()
}

func (c *Component) origins() *origins.Book {
	if c == nil || c.originsOf == nil {
		return nil
	}
	return c.originsOf()
}

func (c *Component) inboxOrigin(ctx context.Context, machine, id string) (inbox, known bool) {
	b := c.origins()
	if b == nil {
		return false, false
	}
	return b.Inbox(ctx, machine, id)
}

func (c *Component) taskOrigin(machine, session string) string {
	b := c.origins()
	if b == nil {
		return ""
	}
	if o, _ := b.Of(context.Background(), session); o.Is(conversationhistory.OriginTask) && (machine == "" || o.Names(machine)) {
		return o.Ref()
	}
	return ""
}

func (c *Component) isMain(ctx context.Context, id string) bool {
	if id == "" {
		return false
	}
	main, _ := c.host.MainAndSupervisor(ctx)
	return main == id
}
