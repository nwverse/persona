package replyflow

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/assist"
	"github.com/nwverse/persona/server/internal/assistant/inbox/assist/senders"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxsend"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Flow holds the ledger, reply gates and lease registry for the shared send sequence.
type Flow struct {
	book          *ledger.Book
	gates         *assist.ReplyGates
	leases        *Leases
	senders       *senders.Senders
	failures      map[string]inboxsend.Failure
	senderChanged error
	host          Host
}

// New binds the flow to the ledger, policy gates and lease registry.
func New(book *ledger.Book, gates *assist.ReplyGates, leases *Leases, senders *senders.Senders,
	failures map[string]inboxsend.Failure, senderChanged error, host Host) *Flow {
	return &Flow{book: book, gates: gates, leases: leases, senders: senders,
		failures: failures, senderChanged: senderChanged, host: host}
}

// Guard rechecks the reply guard against fresh visibility before an outward send.
func (f *Flow) Guard(ctx context.Context, g *inboxcontext.ReplyGuard, id string) (record.InboxItem, error) {
	cfg, err := f.host.FreshConfig(ctx)
	if err != nil {
		return record.InboxItem{}, &rpc.Error{Code: assistantwire.CodeInboxSendFailed, Message: "reply policy configuration unavailable"}
	}
	return f.book.GuardReply(id, g, cfg.Visibility, f.host.Providers(cfg.Visibility))
}

// routeLegacyReplyConfirmation recognizes a visible old-App AI mirror and a current suggestion whose durable attempt
// survived a restart. It runs before collection or per-item send locks, so the nested suggestion send cannot self-deadlock
// or lose its AI identity while waiting.

// SaveReplied persists the item after its reply went out and remembers a failed write for the retry.
func (f *Flow) SaveReplied(ctx context.Context, r ledger.Ref, once *inboxsend.Lease) {
	failed := f.book.Save(ctx, []ledger.Ref{r})
	once.SetUnsaved(failed[r.ID()])
	if once.Unsaved() {
		f.host.Logf("inbox: %s was replied to but its resulting state could not be saved", r.ID())
	}
}

// repeatedReply reports whether a direct reply named name already went out for the item as it is.

// Repeated reports whether a direct reply named name already went out for the item as it is.
func (f *Flow) Repeated(ctx context.Context, r Request, name string) bool {
	replied, open := f.book.ReplyState(r.live)
	return !SendOnly(ctx) && r.once.Repeated(name, replied, open)
}

// replyMail answers the newest mail of the thread from the account that received it (the hub sends it).

func (f *Flow) Do(ctx context.Context, id, text, clientID string, fromCard, file, followDirect bool, expectedVersion int, mentions []connector.InboxMention, changes ...assistantwire.DocChange) (record.InboxItem, error) {
	b := f.book
	confirmation, _ := ctx.Value(confirmationKey{}).(*ledger.Confirmation)
	var attempt *record.InboxSuggestionAttempt
	if confirmation != nil {
		attempt = confirmation.Attempt()
	}
	reply, err := b.BeginReply(id, confirmation, fromCard, confirmation == nil && fromCard && strings.HasPrefix(clientID, "feishu-workbench-"), expectedVersion)
	if err != nil {
		return record.InboxItem{}, err
	}
	c := reply.Source()
	ref := reply.Ref()
	var before *ledger.ReplyRules
	if attempt != nil {
		if policy, known := ctx.Value(policyBeforeSendKey{}).(*assistantwire.InboxReplyPolicyConfig); known {
			rules := ledger.NewReplyRules(policy, nil)
			before = &rules
		}
	} else if (followDirect || fromCard) && reply.Judged() {
		// Keep the authorization seen before the per-item wait.
		cfg, err := f.host.FreshConfig(ctx)
		if err != nil {
			return record.InboxItem{}, &rpc.Error{Code: assistantwire.CodeInboxSendFailed, Message: "reply policy configuration unavailable"}
		}
		rules := ledger.NewReplyRules(cfg.ReplyPolicy, nil)
		before = &rules
	}
	// Phone and watch can both press send, and a timed-out request gets retried: one reply of an item at a time,
	// held until the item is filed (the check for "already sent" relies on it). The coordinator (mutex + repeat
	// ledger) is inboxsend.Lease; the registry stays on the book.
	once, _ := f.leases.LoadOrStore(id, inboxsend.NewLease(nil))
	once.Acquire()
	defer once.Release()
	guard := inboxcontext.ReplyGuardFrom(ctx)
	if attempt == nil && guard.Delivered(once, clientID, text, changes) {
		if once.Unsaved() {
			f.SaveReplied(ctx, ref, once)
		}
		return b.ListedFor(ref), nil
	}
	if reply.Judged() {
		// The per-item send mutex and an edit veto may both wait. Reauthorize both schemas and visibility against fresh
		// configuration immediately before the outward call; a display-cache or pre-wait snapshot is not sufficient.
		asked, err := f.host.FreshConfig(ctx)
		if err != nil {
			return record.InboxItem{}, &rpc.Error{Code: assistantwire.CodeInboxSendFailed, Message: "reply policy configuration unavailable"}
		}
		if _, hidden := b.Excluded(id, asked.Visibility); hidden {
			return record.InboxItem{}, record.ErrCannotReply
		}
		if inboxsend.IsLegacyReplyPolicyConfig(asked.ReplyPolicy) {
			words, version := reply.Words(text)
			if err := f.gates.VetoEdited(ctx, id, assist.NewEdit(version, "confirm", &words), asked.ReplyPolicy); err != nil {
				return record.InboxItem{}, err
			}
		}
		fresh, err := f.host.FreshConfig(ctx)
		if err != nil {
			return record.InboxItem{}, &rpc.Error{Code: assistantwire.CodeInboxSendFailed, Message: "reply policy configuration unavailable"}
		}
		out, err := reply.Allowed(before, ledger.NewReplyRules(asked.ReplyPolicy, asked.Visibility), ledger.NewReplyRules(fresh.ReplyPolicy, fresh.Visibility))
		if err != nil {
			return out, err
		}
		if attempt != nil {
			var selKey proto.SenderKey
			if sel := senders.FromContext(ctx); sel != nil {
				selKey = sel.Key()
			}
			approved, _ := attempt.Approved()
			if err := outboundvoice.VerifyApprovedPayloadHash(approved, record.DispatchPayloadHash(&c, selKey, text, mentions, changes)); err != nil {
				return out, err
			}
		}
	}
	if fromCard {
		// Another reply of the item may have been out (the phone's, a repeat): filed while this one waited for it, the
		// item is not answered again from a card either (#5117).
		if !reply.Open() {
			return record.InboxItem{}, record.ErrItemDone
		}
	}
	if guard != nil {
		// Last, under the send lock: a rejection, a new version, a filing, a new message or a visibility change may have
		// landed while this send waited.
		if out, refused := f.Guard(ctx, guard, id); refused != nil {
			return out, guard.ForAttempt(attempt != nil, refused)
		}
	}
	req := NewRequest(id, ref, c, text, clientID, slices.Clone(mentions), changes, once, ReplySendID(id, text, clientID, changes, mentions...))
	var already bool
	if sel := senders.FromContext(ctx); sel != nil {
		already, err = f.host.SendSelected(ctx, req, sel)
	} else {
		switch {
		case c.Connector == nil && record.MigratedThread(&c) != "": // a plugin took Feishu over (inbox_migrate.go)
			already, err = f.host.SendMigrated(ctx, req)
		case len(changes) > 0:
			err = i18n.ErrEnglish("inbox-errors.document_only")
		case c.Connector != nil:
			already, err = f.host.SendConnector(ctx, req)
		case c.Mail != nil:
			already, err = f.host.SendMail(ctx, req)
		default:
			err = record.ErrCannotReply
		}
	}
	if err != nil {
		return record.InboxItem{}, err
	}
	if SendOnly(ctx) {
		// A confirmed suggestion commits under its version/attempt/source fence after this send returns. The
		// direct reply path must not file, mark cards sent or move a replacement suggestion in the meantime.
		return b.ListedFor(ref), nil
	}
	guard.Remember(once, clientID, text, changes)
	now := time.Now()
	if already {
		if once.Unsaved() { // the reply's item was not written: a repeat writes it (#4627)
			f.SaveReplied(ctx, ref, once)
		}
		out := b.ListedFor(ref)
		f.host.MarkCardsSent(ctx, id, now, text)
		f.host.SettleTodos(ctx, id)
		return out, nil
	}
	var loc *time.Location
	if followDirect {
		loc = f.host.Location(ctx)
	}
	// Old-App card sends keep filing.
	sent := reply.Sent(text, file, followDirect && !fromCard, now, loc)
	once.SetKeptOpen(sent.KeptOpen())
	if c.Mail != nil {
		once.SetClientID(text)
	}
	if !sent.KeptOpen() || sent.Waits() {
		f.SaveReplied(ctx, ref, once)
	} else if !file {
		b.Save(ctx, []ledger.Ref{ref})
	}
	if sent.Tell() {
		f.host.TellSoon(ctx, ref)
	}
	// The item's cards in the assistant's conversations show it sent, wherever it was sent from.
	f.host.MarkCardsSent(ctx, id, now, text)
	f.host.SettleTodos(ctx, id)
	return sent.Item(), nil
}

// saveReplied writes the item after its reply, filed or waiting. The reply went out, so a failed write keeps the item's
// resulting state in memory (rolling it back would let a repeat send the reply again) and is remembered on the item's
// replies: a repeat writes it then, instead of the item returning to its pre-reply state after a restart. With once.mu held.

// ReplySendID names one reply: the app's id for the send when it gave one, else the item, text and the status moves
// (the same reply asked again is the same send). Not the message it answers: a retry after new messages came into
// the item would go out again, as the derived Feishu clientId is.
func ReplySendID(id, text, clientID string, changes []assistantwire.DocChange, mentions ...connector.InboxMention) string {
	var moves, ms []byte
	if !validClientID(clientID) {
		moves, _ = json.Marshal(changes)
		if len(mentions) > 0 {
			ms, _ = json.Marshal(mentions)
		}
	}
	return NamedClientID(inboxcontext.ReplySendIDSeed(id, text, clientID, validClientID(clientID), moves, ms))
}
