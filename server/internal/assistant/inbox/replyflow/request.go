// Package replyflow owns the shared direct-reply/suggestion-send sequence: per-item lease, repeat suppression,
// fresh visibility and edit-veto checks, the legacy-confirmation reroute boundary and the post-send archival
// ordering. Transport-specific sends and card/to-do side effects are supplied by the assistant through Host.
//
//persona:layer application
package replyflow

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/inbox/assist/senders"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxsend"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/proto"
)

// Request is one reply: the item as it is in the inbox (live, under the book's lock) and a copy taken for the reply,
// the text, the documents' status moves, and the item's reply lease held for the whole send.
type Request struct {
	id       string
	live     ledger.Ref
	item     record.InboxItem
	text     string
	clientID string
	mentions []connector.InboxMention
	changes  []assistantwire.DocChange
	once     *inboxsend.Lease
	sendID   string
}

// NewRequest binds the transport-independent facts of one reply. sendID is the hub idempotency id already derived by
// the root's existing naming rule.
func NewRequest(id string, live ledger.Ref, item record.InboxItem, text, clientID string,
	mentions []connector.InboxMention, changes []assistantwire.DocChange, once *inboxsend.Lease, sendID string) Request {
	return Request{id: id, live: live, item: item, text: text, clientID: clientID, mentions: mentions,
		changes: changes, once: once, sendID: sendID}
}

func (r Request) ID() string                         { return r.id }
func (r Request) Live() ledger.Ref                   { return r.live }
func (r Request) Item() record.InboxItem             { return r.item }
func (r Request) Text() string                       { return r.text }
func (r Request) ClientID() string                   { return r.clientID }
func (r Request) Mentions() []connector.InboxMention { return r.mentions }
func (r Request) Changes() []assistantwire.DocChange { return r.changes }
func (r Request) SendID() string                     { return r.sendID }

// Once is the item's send lease, held for the duration of the send.
func (r Request) Once() *inboxsend.Lease { return r.once }

type confirmationKey struct{}
type policyBeforeSendKey struct{}

// WithConfirmation marks a confirmed suggestion's shared send path with its durable confirmation.
func WithConfirmation(ctx context.Context, c *ledger.Confirmation) context.Context {
	return context.WithValue(ctx, confirmationKey{}, c)
}

// ConfirmationFrom returns the durable confirmation carried by ctx, if this is a suggestion send.
func ConfirmationFrom(ctx context.Context) (*ledger.Confirmation, bool) {
	c, ok := ctx.Value(confirmationKey{}).(*ledger.Confirmation)
	return c, ok
}

// WithPolicyBeforeSend carries the exact authorization under which the attempt was reserved.
func WithPolicyBeforeSend(ctx context.Context, cfg *assistantwire.InboxReplyPolicyConfig) context.Context {
	return context.WithValue(ctx, policyBeforeSendKey{}, cfg)
}

// PolicyBeforeSend returns the reserved policy snapshot carried by ctx.
func PolicyBeforeSend(ctx context.Context) (*assistantwire.InboxReplyPolicyConfig, bool) {
	cfg, ok := ctx.Value(policyBeforeSendKey{}).(*assistantwire.InboxReplyPolicyConfig)
	return cfg, ok
}

// Leases is the item-id -> per-item send lease registry held beside the ledger.
type Leases struct{ m sync.Map }

// LoadOrStore returns the existing lease for id or stores lease.
func (l *Leases) LoadOrStore(id string, lease *inboxsend.Lease) (*inboxsend.Lease, bool) {
	v, loaded := l.m.LoadOrStore(id, lease)
	return v.(*inboxsend.Lease), loaded
}

// Load returns the lease stored for id.
func (l *Leases) Load(id string) (*inboxsend.Lease, bool) {
	v, ok := l.m.Load(id)
	if !ok {
		return nil, false
	}
	return v.(*inboxsend.Lease), true
}

// Store installs lease for id (tests and restart simulation).
func (l *Leases) Store(id string, lease *inboxsend.Lease) { l.m.Store(id, lease) }

// Delete forgets the lease for id.
func (l *Leases) Delete(id string) { l.m.Delete(id) }

// Host supplies configuration, visibility provider resolution, transport sends and the side effects after a send.
type Host interface {
	platform.Base

	FreshConfig(ctx context.Context) (assistantwire.InboxConfig, error)
	Providers(cfg *assistantwire.InboxVisibilityConfig) map[string]bool
	Location(ctx context.Context) *time.Location
	TellSoon(ctx context.Context, r ledger.Ref)
	MarkCardsSent(ctx context.Context, id string, at time.Time, text string)
	SettleTodos(ctx context.Context, id string)
	SendSelected(ctx context.Context, r Request, sel *senders.Selection) (bool, error)
	SendMigrated(ctx context.Context, r Request) (bool, error)
	SendConnector(ctx context.Context, r Request) (bool, error)
	SendMail(ctx context.Context, r Request) (bool, error)
	// DirectSendState returns the durable send state for a derived send id.
	DirectSendState(ctx context.Context, sendID string) (string, error)
	// SendFacts returns recent sends in the confirmation conversation.
	SendFacts(ctx context.Context, chat approvaldurable.TargetKey, since int64) (facts []approvaldurable.SendFact, peers []approvaldurable.TargetKey)
	// SendConfirmedMail and SendConfirmedMentions perform the confirmed reply through the shared direct path.
	SendConfirmedMail(ctx context.Context, id, text, clientID string, changes []assistantwire.DocChange, uid *uint32, version *string) (record.InboxItem, error)
	SendConfirmedMentions(ctx context.Context, id, text, clientID string, mentions []connector.InboxMention, changes []assistantwire.DocChange) (record.InboxItem, error)
	// HandoffNote tells the handed-off conversation about a settled reply.
	HandoffNote(ctx context.Context, id, title string, to assistantwire.SessionRef, note record.InboxNote)
	ToneCardFor(text string, card proto.ToneCardRef) proto.ToneCardRef
	SentDraft(ctx context.Context) *outboundvoice.SentDraft
	ActSuggestion(ctx context.Context, id string, version int, text, clientID string, changes []assistantwire.DocChange, sender proto.SenderKey, full bool) (record.InboxItem, error)
}

// SendOnly reports whether a confirmed suggestion's attempt-fenced completion, rather than the direct /reply helper,
// commits the local effects.
func SendOnly(ctx context.Context) bool {
	_, only := ConfirmationFrom(ctx)
	return only
}
