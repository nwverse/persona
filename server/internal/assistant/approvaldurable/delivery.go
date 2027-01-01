// Persona: layer application

package approvaldurable

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// deliveryBase is the platform base the JournalPort surface promotes from the
// injected recovery port. Its name is unexported so this application record
// exposes no exported field.
type deliveryBase interface {
	platform.Base
}

// deliveryRestore promotes the restore entry point from the injected root
// capability under an unexported field.
type deliveryRestore interface {
	RestoreInteractions(ctx context.Context)
}

// Delivery is the production JournalPort: it owns the result handoff between the
// journal flow, the writer lease and the durable relay ledger. The root only
// supplies real resources and cross-module facts; the delivery decisions are
// made here.
type Delivery struct {
	deliveryBase
	deliveryRestore
	cardHistory
	p       RecoveryPort
	f       *JournalFlow
	lease   Lease
	q       *relay.Ledger
	dest    Destination
	attempt Attempt
}

// cardHistory is the named part of RecoveryPort the delivery engine uses for
// live card state and the bounded history read.
type cardHistory interface {
	Cards() *cardbook.Book
	HistoryTimeout() time.Duration
}

// Restore rehydrates waiting cards after a recovered batch is final.
type Restore interface {
	RestoreInteractions(ctx context.Context)
}

// Lease binds a delivery pass to the manager writer lease and reports whether
// the lease is still held.
type Lease interface {
	Held() context.Context
	Bind(ctx context.Context) (bound context.Context, done func())
}

// Destination is the conversation-level facts delivery needs.
type Destination interface {
	OriginDeleted(ctx context.Context, machine, session string) (bool, error)
	ReleaseHeldAsks(session string)
	WakeResult(ctx context.Context, machine, session string)
}

// Attempt performs one actual send attempt of a queued relay message through
// the conversation relay owner.
type Attempt interface {
	TryQueuedRelayText(ctx context.Context, machine, to string, head *relay.Message, msg relay.Message) (relay.Message, time.Duration, error)
}

// ResultNotice builds the owner notice when an approval result cannot be
// confirmed.
type ResultNotice interface {
	MainSession(ctx context.Context) string
	PushRelayRefusal(ctx context.Context, n assistantwire.Notification)
}

// NewDelivery assembles the production journal port. Construction only stores
// references; it starts no timer and performs no I/O.
func NewDelivery(f *JournalFlow, p RecoveryPort, restore Restore, lease Lease, q *relay.Ledger, dest Destination, send Attempt) *Delivery {
	return &Delivery{
		deliveryBase:    p,
		deliveryRestore: restore,
		cardHistory:     p,
		p:               p,
		f:               f,
		lease:           lease,
		q:               q,
		dest:            dest,
		attempt:         send,
	}
}

// LeaseContext ends when the manager can no longer be sure it alone holds the
// writer lease.
func (d *Delivery) LeaseContext() context.Context { return d.lease.Held() }

// abortJournal is the component journal abort bound to this flow and port.
func (d *Delivery) abortJournal(ctx context.Context, ix proto.Interaction) {
	d.f.Aborted(d, ctx, ix)
}

// FinishRecovered closes one journal occurrence against history and fleet.
func (d *Delivery) FinishRecovered(entry JournalEntry) error {
	return d.f.FinishRecoveredEntry(d.p, entry)
}

// RevokeDetachedGrant persists revocation of a continuation grant.
func (d *Delivery) RevokeDetachedGrant(ctx context.Context, entry JournalEntry) error {
	return d.f.detached.Revoke(ctx, d.p.Store(), entry.ID, func(fingerprint string, createdAt time.Time) bool {
		return DetachedGrantMatchesJournal(fingerprint, createdAt, entry.Fingerprint, entry.UpdatedAt, entry.Status)
	})
}

// RetainDurableWaiting classifies a durable prepared candidate against the
// live card and the prepared-approval row.
func (d *Delivery) RetainDurableWaiting(ctx context.Context, entry JournalEntry) (bool, error) {
	owns := func() bool { return ownsDurableWaiting(d, entry) }
	return d.p.Durable().retainWaitingWithAbort(ctx, entry, owns, d.abortJournal)
}

// ReconcileInterrupted fail-closes a prepared execution interrupted by a restart.
func (d *Delivery) ReconcileInterrupted(ctx context.Context) {
	d.p.Durable().reconcileInterruptedWithAbort(ctx, d.abortJournal)
}

// DeliverResult hands one finalized entry to its conversation or the durable
// relay queue within the writer lease fence.
func (d *Delivery) DeliverResult(ctx context.Context, a JournalEntry) error {
	ctx, unfence := d.lease.Bind(ctx)
	defer unfence()
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	if a.Continuation {
		// Serialize with grant consumption through the actual handoff. If another
		// call consumed first, the late result must not tell the model to run it again.
		d.f.detached.mu.Lock()
		defer d.f.detached.mu.Unlock()
		if _, found, err := d.f.find(d, ctx, a.SameResult); err != nil || !found {
			return err
		}
		pending, err := d.f.detached.continuationPendingLocked(ctx, d.p.Store(), a.ID, a.Fingerprint, a.UpdatedAt)
		if err != nil {
			return fmt.Errorf("check detached continuation before delivery: %w", err)
		}
		if !pending {
			a.Result = ConsumedContinuationText(a.ID)
			a.Status = "consumed"
		}
	}
	if deleted, err := d.dest.OriginDeleted(ctx, a.MachineID, a.SessionID); err != nil {
		return fmt.Errorf("check the originating conversation's deletion record: %w", err)
	} else if deleted {
		return ErrConversationGone
	}
	var res struct {
		OK bool `json:"ok"`
	}
	if err := d.p.Call(ctx, a.MachineID, assistantwire.DeviceSessionGet, map[string]any{"session_id": a.SessionID}, &res); err != nil {
		return err
	}
	if !res.OK {
		// session.get reads the manager's current cache. A restart, an offline
		// node, or a list that has not arrived yet says nothing about deletion.
		return errors.New("the originating conversation is not currently listed")
	}
	title := "Approval result"
	if a.Kind == proto.IxQuestion {
		title = "Question result"
	}
	msg := relay.Message{From: relay.ApprovalResultFrom + a.ID, FromTitle: title, Tool: relay.AskAnswerTool,
		Text: a.Result, ApprovalResultMarker: a.ResultMarker(), At: a.UpdatedAt, Private: a.Private,
		Continuation: a.Continuation, ContinuationDigest: a.Fingerprint}
	if msg.At.IsZero() {
		msg.At = time.Now().UTC()
	}
	if msg.Continuation && msg.OnceID == "" {
		msg.OnceID = relay.MessageID(a.SessionID, msg)
	}
	if lost := context.Cause(ctx); errors.Is(lost, errWriterLeaseLost) {
		return lost // the journal keeps it for the next pass or manager, nothing is queued
	}
	saved, added := d.q.EnqueueOnce(a.SessionID, msg)
	if !saved {
		return errors.New("the relay queue could not be saved") // the journal still owns the result and tries again
	}
	if added {
		go d.dest.ReleaseHeldAsks(a.SessionID)
	}
	d.dest.WakeResult(ctx, a.MachineID, a.SessionID)
	return nil
}

// TryQueued words an approval result at the last possible boundary: a repeat of
// a send in doubt carries no retry instruction, and there is only one
// (result_repeat.go). Grant consumption stays excluded through the actual send.
func (d *Delivery) TryQueued(ctx context.Context, machine, to string, original *relay.Message) (relay.Message, time.Duration, error) {
	id, approval := strings.CutPrefix(original.From, relay.ApprovalResultFrom)
	if !approval {
		return d.attempt.TryQueuedRelayText(ctx, machine, to, original, *original)
	}
	if SentTwice(original.TriedAt, original.DoubtedAt) {
		return *original, 0, ErrResultUnconfirmed
	}
	msg := *original
	if !msg.TriedAt.IsZero() {
		msg.OnceID = relay.MessageID(to, msg) // the text no longer identifies it
		msg.Text = RepeatedResultText(id, msg.Text, msg.Continuation)
	}
	if msg.Continuation {
		d.f.detached.mu.Lock()
		defer d.f.detached.mu.Unlock()
		pending, err := d.f.detached.continuationPendingLocked(ctx, d.p.Store(), id, msg.ContinuationDigest, msg.At)
		if err != nil {
			return *original, time.Minute, fmt.Errorf("recheck queued detached continuation: %w", err)
		}
		if !pending {
			msg.Text = ConsumedContinuationText(id)
			msg.ApprovalResultMarker = prompts.ApprovalResultMarker(id, "consumed", "approval", detachedApprovalResultSummary)
		}
	}
	return d.attempt.TryQueuedRelayText(ctx, machine, to, original, msg)
}

// NotifyUnconfirmed tells the owner that nobody knows whether an approval
// result arrived. waits: it is still looked for.
func NotifyUnconfirmed(ctx context.Context, p platform.Base, notice ResultNotice, machine, to string, msg relay.Message, waits bool) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	lang := p.Lang(ctx)
	noticeText := UnconfirmedNotice
	if waits {
		noticeText = UnreadableNotice
	}
	c, listed := p.Session(ctx, machine, to)
	name := supervisequeue.OwnerConversationName(lang, to, notice.MainSession(ctx), textfmt.Short(to), c, listed)
	notice.PushRelayRefusal(ctx, noticeText(lang, machine, to, name, strings.TrimPrefix(msg.From, relay.ApprovalResultFrom)))
}

// Consume runs the detached grant book's ordered matching and single-consume
// persistence against this flow's journal and inline retirement.
func (d *Delivery) Consume(ctx context.Context, ix proto.Interaction) (proto.Resolution, bool, error) {
	var journal JournalEntry
	return d.f.detached.Consume(ctx, d.p.Store(), ix,
		func(ctx context.Context, id, fingerprint string, createdAt time.Time) (string, string, bool, bool, error) {
			entry, found, err := d.f.grantRecord(d, ctx, id, fingerprint, createdAt)
			journal = entry
			return entry.Status, entry.Result, entry.Finalized, found, err
		},
		func(ctx context.Context, sessionID, id string, matchContinuation func(digest string, cutoff time.Time) bool) {
			d.retireInline(ctx, sessionID, id, matchContinuation, journal)
		},
	)
}

// retireInline holds the grant lock across both removals. The journal and relay
// locks are acquired separately; a drain that read the queued head checks that
// head again before sending it.
func (d *Delivery) retireInline(ctx context.Context, to, id string, matchesContinuation func(digest string, cutoff time.Time) bool, a JournalEntry) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), d.p.HistoryTimeout())
	defer cancel()
	if a.ID != "" {
		d.f.retireResult(d, ctx, a)
	}
	d.q.DropInlineApproval(ctx, to, func(from string, continuation bool, digest string, at time.Time) bool {
		return IsConsumedInline(relay.ApprovalResultFrom, id, from, continuation, digest, at, matchesContinuation)
	})
}

// ownsDetachedWaiting reports a live detached card the fleet holds.
func ownsDetachedWaiting(p JournalPort, entry JournalEntry) bool {
	v, ok := p.Cards().View(entry.ID)
	return ok && v.HasPrepared() && v.PreparedWaiting() && entry.MatchesStored(v.Ix())
}

// retainDetachedWaiting classifies a detached candidate against the record and
// the live fleet.
func retainDetachedWaiting(p JournalPort, ctx context.Context, entry JournalEntry) (bool, error) {
	if ownsDetachedWaiting(p, entry) {
		return true, nil
	}
	recorder, ok := p.Store().(interactionRecorder)
	if !ok {
		return false, nil
	}
	readCtx, cancel := context.WithTimeout(ctx, p.HistoryTimeout())
	defer cancel()
	rec, err := recorder.InteractionRecord(readCtx, entry.ID)
	if err != nil {
		return false, err
	}
	if rec != nil && rec.Status == "pending" && entry.CanResumeDetached(rec.Interaction) && entry.WaitingUntil.After(time.Now()) {
		return true, nil
	}
	// A reconnect can install the card and claim a timely Allow during the read.
	return ownsDetachedWaiting(p, entry), nil
}

// ownsDurableWaiting reports a live durable prepared card the fleet holds.
func ownsDurableWaiting(p JournalPort, entry JournalEntry) bool {
	v, ok := p.Cards().View(entry.ID)
	return ok && v.PreparedDurable() && v.PreparedWaiting() && entry.MatchesStored(v.Ix())
}

const detachedApprovalResultSummary = "Terminal"

// errWriterLeaseLost is the sentinel the writer lease returns; the root package
// aliases db.ErrWriterLeaseLost for the old delivery code.
var errWriterLeaseLost = db.ErrWriterLeaseLost
