package senders

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Surfaces identify what an approved send belongs to.
const (
	SurfaceSuggestion = "inbox_suggestion"
	SurfaceReply      = "inbox_reply"
	SurfaceHandoff    = "handoff_card"
	SurfaceTaskDraft  = "task_draft"
)

// Host prepares outbound options and reads the item's stored destination. All authorization and visibility reads
// happen in the root's fresh configuration and ledger; this package adds no permission of its own.
type Host interface {
	FreshConfig(ctx context.Context) (assistantwire.InboxConfig, error)
	Up(w http.ResponseWriter, r *http.Request) bool
	Logf(format string, args ...any)
	Lang(ctx context.Context) i18n.Lang
	StoredItem(ctx context.Context, id string) (record.InboxItem, bool, error)
	Prepare(ctx context.Context, spec record.ReplyDestination, text string, mentions []connectorwire.OutboundMention, ownerIdentity string) ([]assistantwire.InboxOutboundOption, error)
	SenderChangedError() error
	Identity(ctx context.Context) (string, error)
}

// Senders serves the sender options and verifies a selection before a send.
type Senders struct {
	book *ledger.Book
	host Host
}

// New binds sender selection to the ledger and the outbound preparation port.
func New(book *ledger.Book, host Host) *Senders { return &Senders{book: book, host: host} }

// Selection is the sender carried through one reply or suggestion confirmation.
type Selection struct {
	key      proto.SenderKey
	surface  string
	resolved *assistantwire.InboxOutboundOption
	spec     record.ReplyDestination
}

// Key is the chosen sender key ("" for the default route).
func (s *Selection) Key() proto.SenderKey { return s.key }

// Surface is the approved send's surface.
func (s *Selection) Surface() string { return s.surface }

// Resolved reports the frozen prepared option, if an earlier step resolved it, with its destination.
func (s *Selection) Resolved() (*assistantwire.InboxOutboundOption, record.ReplyDestination, bool) {
	if s == nil || s.resolved == nil {
		return nil, record.ReplyDestination{}, false
	}
	return s.resolved, s.spec, true
}

type selectionKey struct{}

type expectedKey struct{}

// WithExpected carries the sender identity the hub was told to expect for this confirmation.
func WithExpected(ctx context.Context, identity string) context.Context {
	return context.WithValue(ctx, expectedKey{}, identity)
}

// Expected returns the expected sender identity carried by ctx ("" when none).
func Expected(ctx context.Context) string {
	identity, _ := ctx.Value(expectedKey{}).(string)
	return identity
}

// NewSelection is the sender key without a prepared option (an already delivered attempt only needs its key).
func NewSelection(key proto.SenderKey) *Selection { return &Selection{key: key} }

// WithSelection carries an unresolved chosen sender through the confirmation.
func WithSelection(ctx context.Context, key proto.SenderKey, surface string) context.Context {
	return context.WithValue(ctx, selectionKey{}, &Selection{key: key, surface: surface})
}

// NewResolvedSelection is a prepared sender with the destination it was prepared for.
func NewResolvedSelection(key proto.SenderKey, spec record.ReplyDestination, chosen assistantwire.InboxOutboundOption) *Selection {
	copyOpt := chosen
	return &Selection{key: key, resolved: &copyOpt, spec: spec}
}

// WithResolved carries an already prepared sender and the destination it was prepared for.
func WithResolved(ctx context.Context, key proto.SenderKey, surface string, spec record.ReplyDestination, chosen assistantwire.InboxOutboundOption) context.Context {
	copyOpt := chosen
	return context.WithValue(ctx, selectionKey{}, &Selection{key: key, surface: surface, resolved: &copyOpt, spec: spec})
}

// FromContext returns the selection carried by ctx, if any.
func FromContext(ctx context.Context) *Selection {
	sel, _ := ctx.Value(selectionKey{}).(*Selection)
	return sel
}

// ValidKey reports whether raw has the registered sender-key shape.
func ValidKey(raw proto.SenderKey) bool { return outboundvoice.ValidSelectedSenderKey(raw) }

// OwnFullDevice reports whether r was relayed from one of the owner's own registered full devices.
func OwnFullDevice(r *http.Request) bool { return requestrole.OwnFullDevice(r) }

// Routes registers GET /api/v1/inbox/{id}/senders.
func (s *Senders) Routes(handle func(string, http.HandlerFunc), forbidden, unavailable error) {
	handle("GET /api/v1/inbox/{id}/senders", func(w http.ResponseWriter, r *http.Request) {
		if !s.host.Up(w, r) {
			return
		}
		if !OwnFullDevice(r) {
			apierr.Write(w, http.StatusForbidden, forbidden)
			return
		}
		version := 0
		hasVersion := false
		if raw := strings.TrimSpace(r.URL.Query().Get("version")); raw != "" {
			v, err := strconv.Atoi(raw)
			if err != nil || v < 0 {
				apierr.Write(w, http.StatusBadRequest, errors.New("version must be a non-negative integer"))
				return
			}
			version, hasVersion = v, true
		}
		ctx := r.Context()
		inboxCfg, cfgErr := s.host.FreshConfig(ctx)
		if cfgErr != nil {
			// Fail closed when fresh visibility configuration cannot be read.
			apierr.WriteJSON(w, assistantwire.InboxSendersResponse{Options: []proto.SenderOption{}})
			return
		}
		id := r.PathValue("id")
		var asked *int
		if hasVersion {
			asked = &version
		}
		choice, ok := s.book.ReplyChoice(id, asked, inboxCfg.Visibility)
		if !ok {
			_, storedOK, err := s.host.StoredItem(ctx, id)
			if err != nil {
				s.host.Logf("inbox: senders: read a done item: %v", err)
				apierr.WriteCode(w, http.StatusServiceUnavailable, assistantwire.CodeInboxUnavailable, unavailable)
				return
			}
			if !storedOK {
				apierr.Write(w, http.StatusNotFound, ledger.ErrNoItem)
				return
			}
			apierr.WriteJSON(w, assistantwire.InboxSendersResponse{Options: []proto.SenderOption{}})
			return
		}
		spec, eligible := choice.Destination()
		textHint, mentionsHint := choice.Text()
		if !eligible {
			apierr.WriteJSON(w, assistantwire.InboxSendersResponse{Options: []proto.SenderOption{}})
			return
		}
		ownerIdentity, _ := s.host.Identity(ctx)
		lang := i18n.OfWriter(w).Or(s.host.Lang(ctx))
		wireMentions, unmatchedPlain := outboundtext.InboxMentionsForPrepareDetail(textHint, mentionsHint)
		opts, err := s.host.Prepare(i18n.With(ctx, lang), spec, textHint, wireMentions, ownerIdentity)
		if err != nil || len(opts) == 0 {
			apierr.WriteJSON(w, assistantwire.InboxSendersResponse{Options: []proto.SenderOption{}})
			return
		}
		outboundvoice.EnforceCrossChannelThreadGuard(opts, spec.Channel(), spec.InThread(), lang)
		outboundtext.AnnotateMentionHints(lang, opts, unmatchedPlain)
		defaultSender := outboundvoice.ChooseInboxDefaultSender(opts, spec.Channel(), spec.SourceAccount(), ownerIdentity)
		protoOpts := outboundvoice.ToProtoSenderOptions(opts, outboundtext.SanitizeDisplay)
		if protoOpts == nil {
			protoOpts = []proto.SenderOption{}
		}
		apierr.WriteJSON(w, assistantwire.InboxSendersResponse{Options: protoOpts, DefaultSender: defaultSender})
	})
}

// Resolve performs a live server-side prepare for spec and requires selected to match an enabled prepared option
// exactly. Any missing, disabled, malformed, cross-channel-thread or mismatched selection fails closed with
// record.ErrInvalidSender before any send attempt or transport call.
func (s *Senders) Resolve(ctx context.Context, spec record.ReplyDestination, text string, mentions []connectorwire.OutboundMention, selected proto.SenderKey, expected string) (assistantwire.InboxOutboundOption, error) {
	if !ValidKey(selected) {
		return assistantwire.InboxOutboundOption{}, record.ErrInvalidSender
	}
	ownerIdentity, _ := s.host.Identity(ctx)
	opts, err := s.host.Prepare(ctx, spec, text, mentions, ownerIdentity)
	if err != nil || len(opts) == 0 {
		return assistantwire.InboxOutboundOption{}, record.ErrInvalidSender
	}
	outboundvoice.EnforceCrossChannelThreadGuard(opts, spec.Channel(), spec.InThread(), "")
	return inboxreconcile.SelectInboxOutboundOption(opts, selected, expected, record.ErrInvalidSender, s.host.SenderChangedError())
}

// NotifyOverdue sends one overdue-draft push through the hub. It returns nil only when the notification was accepted,
// so CheckApprovals marks it told only then.
type NotifyOverdue interface {
	NotifyOverdue(ctx context.Context, itemID string, version int, title, body, conversation string) error
}

// CheckApprovals makes old drafts urgent in Needs you, with a source-linked explanation, and notifies the owner. It
// never creates a second decision, changes the draft text or sends it to the other person.
func (s *Senders) CheckApprovals(ctx context.Context, now time.Time, notify NotifyOverdue) {
	if !s.book.Loaded() {
		return
	}
	for _, r := range s.book.OverdueReplies(ctx, now) {
		if !r.Current() {
			continue
		}
		// The stable notification id lets the hub deduplicate a repeated receipt.
		if err := notify.NotifyOverdue(ctx, r.ItemID(), r.Version(), "", r.Text()+"\n"+r.URL(), r.Conversation()); err != nil {
			s.host.Logf("overdue Inbox reply notification: %v", err)
			continue
		}
		r.Told(ctx)
	}
}
