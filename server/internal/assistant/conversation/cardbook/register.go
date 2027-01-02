package cardbook

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/codexq"
	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/assistant/screencard"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Draft is a card to be registered. It becomes a Card, and out of reach, once it is.
type Draft struct {
	card  Card
	keeps *Windows // it is registered for the owner only, and waits in these windows from then on
	again bool     // it did before a restart too
}

// NewDraft is a card for ix that a hook, or a tool of the manager, waits on.
func NewDraft(ix proto.Interaction, received time.Time) *Draft {
	return &Draft{card: Card{ix: ix, receivedAt: received}}
}

// Prepared makes the card a's: the owner's answer carries a out.
func (d *Draft) Prepared(a *Prepared) *Draft { d.card.prepared = a; return d }

// Native binds the authenticated node request the card came by.
func (d *Draft) Native(n *NativeRequest) *Draft { d.card.native = n; return d }

// Kept has the approval wait for the owner in w from the moment it is registered; again says it did before a restart.
func (d *Draft) Kept(w Windows, again bool) *Draft { d.keeps, d.again = &w, again; return d }

// SeenFor starts the card's short countdown once the user saw it.
func (d *Draft) SeenFor(ttl time.Duration) *Draft { d.card.seenTTL = ttl; return d }

// HandedOver gives the card back what was stored of its handoff to the owner, and its to-do.
func (d *Draft) HandedOver(stored proto.Interaction) *Draft {
	c := &d.card
	c.ix.TodoID = stored.TodoID
	if stored.Delegate != nil && stored.PushLevel != "" {
		c.handedToOwner = true
		c.ix.Delegating, c.ix.Delegate, c.ix.PushLevel = false, stored.Delegate, stored.PushLevel
	}
	if stored.RequiresReview {
		c.ix.RequiresReview = true
	}
	return d
}

// Local has answer act on the card's own dialog instead of a waiting hook.
func (d *Draft) Local(answer func(context.Context, *Card, proto.Resolution) error) *Draft {
	c := &d.card
	c.local = func(ctx context.Context, r proto.Resolution) error { return answer(ctx, c, r) }
	return d
}

// Interaction is the card as drafted, and Owners whether it was handed to the owner.
func (d *Draft) Interaction() proto.Interaction { return d.card.ix }
func (d *Draft) Owners() bool                   { return d.card.handedToOwner }

// ErrReused: the ID names another card, which must not take this one's answer.
var ErrReused = askround.ErrInteractionIDReused

// Joining is what a hook that asks for a card again finds.
type Joining = int

const (
	JoinNone      Joining = iota // no card is pending under the ID
	JoinWaits                    // the hook waits on the card again
	JoinRecovered                // the card's approval was journaled by a manager that restarted: it is closed first
	JoinEnding                   // the card's grace period ended first: the hook hands over
)

// JoinSettled reports whether c already reached an answered or ending state (grace/expiry or
// EndSession) while external review-floor persistence was in flight and failed (for instance,
// because the durable row transitioned out of pending before SetInteractionRequiresReview ran).
// When neither holds, callers must preserve reviewPersistPending and propagate the write error.
func (b *Book) JoinSettled(c *Card) (answered, ending, expired bool) {
	if c == nil {
		return false, false, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if c.resolution != nil || c.persisting != nil {
		if c.orphaned != nil {
			c.orphaned.Stop()
			c.orphaned = nil
		}
		return true, false, false
	}
	if c.graceEnded || c.claimed {
		return false, true, c.expired
	}
	return false, false, false
}

// ConfirmJoinReviewPersisted clears reviewPersistPending once durable storage confirms
// requires_review=true for a joined card, then takes over the deferred orphan grace timer and
// prepared waiter under Book's lock. When the card was answered while persistence was in flight,
// show=false and pending=true so callers skip re-broadcasting and waiter restarts while still
// delivering the answer through await. When the card was claimed without an answer (grace end or
// EndSession) or removed, pending=false so callers fail closed without re-broadcasting.
func (b *Book) ConfirmJoinReviewPersisted(c *Card, caller context.Context, ix proto.Interaction, a *Prepared) (shown proto.Interaction, show, pending, ending, expired, restart bool) {
	if c == nil {
		return proto.Interaction{}, false, false, false, false, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	c.reviewPersistPending = false
	if c.resolution != nil || c.persisting != nil {
		if c.orphaned != nil {
			c.orphaned.Stop()
			c.orphaned = nil
		}
		return proto.Interaction{}, false, true, false, false, false
	}
	if !b.isCurrentLocked(c) {
		return proto.Interaction{}, false, false, c.graceEnded, c.expired, false
	}
	if c.graceEnded || c.claimed {
		return proto.Interaction{}, false, false, true, c.expired, false
	}
	if c.prepared != nil {
		c.prepared.caller = caller
	} else if a != nil {
		c.prepared, c.ix.CanClarify = a, !a.oneShot
		if a.decisionDeadline.IsZero() {
			a.decisionDeadline = c.ix.ExpiresAt
		}
	}
	if c.orphaned != nil {
		c.orphaned.Stop()
		c.orphaned = nil
	}
	if p := c.prepared; ix.Resumable && p != nil && !p.clarified && !p.terminal {
		if p.decisionTimer != nil {
			p.decisionTimer.Stop()
		}
		restart = true
	}
	return fleetstate.CloneInteraction(c.ix), true, true, false, false, restart
}

// FinishJoinReview completes a joined card's review-floor confirmation via codexq.FinishJoinedReview,
// keeping Book's settlement and confirmation callbacks inside cardbook.
func (b *Book) FinishJoinReview(
	ctx context.Context,
	joined Joined,
	ix proto.Interaction,
	prepared *Prepared,
	updater codexq.ReviewFloorUpdater,
	timeout time.Duration,
	errNotPending error,
	dismissedReason func(string) string,
	release func(),
	show func(proto.Interaction),
	await func() (proto.Resolution, error),
) (restarts, done bool, res proto.Resolution, err error) {
	shown, changed := joined.Changed()
	return codexq.FinishJoinedReview(ctx, shown, changed, joined.ReviewRaised(), joined.Restarts(),
		updater, timeout, errNotPending, dismissedReason,
		func() (bool, bool, bool) { return b.JoinSettled(joined.Card()) },
		func() (proto.Interaction, bool, bool, bool, bool, bool) {
			return b.ConfirmJoinReviewPersisted(joined.Card(), ctx, ix, prepared)
		},
		release, show, await)
}

// Joined is the card a hook found, with what to do about it.
type Joined struct {
	joining      Joining
	card         *Card
	expired      bool
	changed      *proto.Interaction
	reviewRaised bool
	restart      bool
}

func (j Joined) Joining() Joining { return j.joining }
func (j Joined) Card() *Card      { return j.card }

// ReviewRaised reports whether Join monotonically tightened RequiresReview from false to true.
func (j Joined) ReviewRaised() bool { return j.reviewRaised }

// Expired reports, for JoinEnding, that the card's time ran out rather than its hook going away.
func (j Joined) Expired() bool { return j.expired }

// Changed is the card to show again, when the hook changed what may be done with it.
func (j Joined) Changed() (proto.Interaction, bool) {
	if j.changed == nil {
		return proto.Interaction{}, false
	}
	return *j.changed, true
}

// Restarts reports that the approval's first wait starts over.
func (j Joined) Restarts() bool { return j.restart }

// Join has the hook of ix, called by caller, wait on the card it raised before. A card of another occurrence, or one
// with a dialog of its own, is not it. journaled says a restarted manager left the approval in its journal.
func (b *Book) Join(caller context.Context, ix proto.Interaction, a *Prepared, journaled bool) (Joined, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.cards[ix.ID]
	if c == nil {
		return Joined{}, nil
	}
	// A persistent owner proposal may rejoin the same durable item after a restart changed its timestamp; the answer
	// stays bound to the occurrence.
	sameProposal := persistentProposal(ix) && persistentProposal(c.ix) && ix.MachineID == c.ix.MachineID && ix.SessionID == c.ix.SessionID &&
		ix.ApprovalBatchID == c.ix.ApprovalBatchID && ix.ApprovalItemID == c.ix.ApprovalItemID
	if c.local != nil || (ix.Detachable || !ix.CreatedAt.IsZero()) && !askround.SameOccurrence(ix, c.ix) && !sameProposal {
		return Joined{}, ErrReused
	}
	if c.prepared == nil && journaled {
		// A restarted process has no operation to execute: close the journaled occurrence before a waiter attaches, and
		// before an owner's answer could turn the recovery into an execution.
		return Joined{joining: JoinRecovered, card: c}, nil
	}
	out := Joined{joining: JoinWaits, card: c}
	if !c.claimed && len(c.ix.AlwaysKeys) > 0 && len(ix.AlwaysKeys) == 0 && ix.AlwaysHonored != nil && !*ix.AlwaysHonored {
		c.ix.AlwaysKeys, c.ix.AlwaysHonored = nil, ix.AlwaysHonored // an Always taken away stays away (#15267)
	}
	raised := !c.claimed && ix.NoHandBack && !c.ix.NoHandBack
	if raised {
		c.ix.NoHandBack = true
	}
	reviewRaised := !c.claimed && ix.RequiresReview && !c.ix.RequiresReview
	if reviewRaised {
		c.ix.RequiresReview = true
		c.reviewPersistPending = true
	}
	needsReviewPersist := !c.claimed && c.reviewPersistPending
	if c.graceEnded {
		return Joined{joining: JoinEnding, card: c, expired: c.expired}, nil
	}
	// When external review-floor persistence is still pending, defer taking over the orphan grace
	// timer and prepared waiter until ConfirmJoinReviewPersisted succeeds so a failed write cannot
	// strand an orphaned card without its original grace timer.
	if !reviewRaised && !needsReviewPersist {
		if c.prepared != nil {
			c.prepared.caller = caller // the hook that came back governs the first wait
		} else if a != nil && !c.claimed {
			c.prepared, c.ix.CanClarify = a, !a.oneShot // restored without its operation, which the hook brings (#12918)
			if a.decisionDeadline.IsZero() {
				a.decisionDeadline = c.ix.ExpiresAt
			}
		}
		if c.orphaned != nil {
			c.orphaned.Stop() // fired but not decided yet: it finds orphaned nil and leaves the card to the hook
			c.orphaned = nil
		}
		if a := c.prepared; ix.Resumable && a != nil && !a.clarified && !a.terminal {
			if a.decisionTimer != nil {
				a.decisionTimer.Stop()
			}
			out.restart = true
		}
	}
	if raised || reviewRaised || needsReviewPersist {
		shown := fleetstate.CloneInteraction(c.ix)
		out.changed = &shown
		out.reviewRaised = reviewRaised || needsReviewPersist
	}
	return out, nil
}

// Registered is what a new card took the place of.
type Registered struct {
	card     *Card
	replaced *Card
	dropped  []*Card
}

func (r Registered) Card() *Card { return r.card }

// Replaced is the older proposal the card supersedes, claimed for the caller to finish; nil when there is none.
func (r Registered) Replaced() *Card { return r.replaced }

// Dropped are the terminal dialogs' cards the card covers, for the caller to tell.
func (r Registered) Dropped() []*Card { return r.dropped }

// Register puts d in the book. A proposal supersedes an older one that was asked about, once no question about that is
// on its way. covers says which terminal dialogs' cards the card stands for; it must not call Book.
func (b *Book) Register(d *Draft, covers func(screen proto.Interaction) bool) Registered {
	for {
		out, wait := b.register(d, covers)
		if wait == nil {
			return out
		}
		<-wait
	}
}

func (b *Book) register(d *Draft, covers func(proto.Interaction) bool) (Registered, <-chan struct{}) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := &d.card
	replaced, wait := b.supersedeLocked(c)
	if wait != nil {
		return Registered{}, wait
	}
	out := Registered{card: c, replaced: replaced}
	for _, old := range b.cards {
		if covers != nil && old.ix.Kind == proto.IxScreen && old.ix.MachineID == c.ix.MachineID && covers(old.ix) {
			b.removeLocked(old)
			out.dropped = append(out.dropped, old)
		}
	}
	b.putDraftLocked(d)
	return out, nil
}

func (b *Book) putDraftLocked(d *Draft) {
	c := &d.card
	c.done = make(chan proto.Resolution, 1)
	b.putLocked(c)
	if d.keeps != nil {
		b.waitRetainedLocked(c, *d.keeps, d.again)
	}
}

// RegisterOutlasting puts d in the book for no hook to wait on: g ends it.
func (b *Book) RegisterOutlasting(d *Draft, g Grace) *Card {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := &d.card
	b.putDraftLocked(d)
	b.orphanLocked(c, g)
	return c
}

// Admissions let one caller at a time look an ID up, read its history and register a card for it. They are held over
// database reads, so they are not Book's lock; Book's is taken inside them.
type Admissions struct {
	mu   sync.Mutex
	gate map[string]*admission
}

type admission struct {
	mu   sync.Mutex
	refs int // the holder and those waiting, so an idle gate can go
}

// Lock admits the caller for id, waiting its turn.
func (a *Admissions) Lock(id string) (release func()) {
	g := a.enter(id)
	g.mu.Lock()
	return a.leave(id, g)
}

// TryLock is Lock for a caller that cannot wait; nil when someone is admitted.
func (a *Admissions) TryLock(id string) (release func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.gate == nil {
		a.gate = map[string]*admission{}
	}
	g := a.gate[id]
	if g == nil {
		g = &admission{}
	}
	if !g.mu.TryLock() {
		return nil
	}
	g.refs++
	a.gate[id] = g
	return a.leave(id, g)
}

func (a *Admissions) enter(id string) *admission {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.gate == nil {
		a.gate = map[string]*admission{}
	}
	g := a.gate[id]
	if g == nil {
		g = &admission{}
		a.gate[id] = g
	}
	g.refs++
	return g
}

func (a *Admissions) leave(id string, g *admission) func() {
	return func() {
		g.mu.Unlock()
		a.mu.Lock()
		defer a.mu.Unlock()
		if g.refs--; g.refs == 0 && a.gate[id] == g {
			delete(a.gate, id)
		}
	}
}

// Restoring reads one card's stored row again under Book's lock, so it and the journal's recovery cannot both have it.
// It must not call Book.
type Restoring interface {
	// Pending is the stored card while it is still the pending occurrence that is being restored.
	Pending() (rec *db.InteractionRecord, ok bool, err error)
	// Skipped reports whether the owner skipped this Codex question in the meantime.
	Skipped() (bool, error)
	// Native drafts a Codex question's card, Hook any other's. Without a draft the card stays out, and closes says its
	// record is to be closed.
	Native(rec *db.InteractionRecord) *Draft
	Hook(rec *db.InteractionRecord) (d *Draft, closes bool)
}

// Restored is the card Restore put back.
type Restored struct {
	card   *Card
	ix     proto.Interaction
	native bool
	closes bool
}

func (r Restored) Card() *Card                    { return r.card }
func (r Restored) Interaction() proto.Interaction { return r.ix }
func (r Restored) Native() bool                   { return r.native }

// Closes reports that the stored card cannot come back and is to be closed.
func (r Restored) Closes() bool { return r.closes }

// ErrRestoreSkipped wraps a failure to tell whether a Codex question was skipped.
var ErrRestoreSkipped = errors.New("check skipped restored Codex call")

// Restore puts ix back after a restart, unless a card is pending under its ID already. A card without an operation
// waits g for its hook.
func (b *Book) Restore(ix proto.Interaction, from Restoring, g Grace) (Restored, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cards[ix.ID] != nil {
		return Restored{}, nil
	}
	rec, ok, err := from.Pending()
	if err != nil || !ok {
		return Restored{}, err
	}
	if ix.IsNativeCodexQuestion() {
		skipped, err := from.Skipped()
		if err != nil {
			return Restored{}, errors.Join(ErrRestoreSkipped, err)
		}
		if skipped {
			return Restored{}, nil
		}
		c := &from.Native(rec).card
		c.nativeRestoredAt = time.Now()
		c.nativeTerminalOnly, c.ix.TerminalOnly, c.nativeSourceUnknown = ix.TerminalOnly, false, true
		if c.answerIntent = rec.CodexIntent; rec.CodexIntent != nil {
			c.answerDelivery = proto.QueueAnswer(rec.CodexIntent.At).AfterAttempt(proto.AnswerUnconfirmed)
		}
		b.putLocked(c)
		return Restored{card: c, ix: c.ix, native: true}, nil
	}
	d, closes := from.Hook(rec)
	if d == nil {
		return Restored{closes: closes}, nil
	}
	c := &d.card
	b.putDraftLocked(d)
	if c.prepared == nil {
		b.orphanLocked(c, g)
	}
	return Restored{card: c, ix: fleetstate.CloneInteraction(c.ix)}, nil
}

// Owners reports whether c was handed to the owner, so no conversation answers it.
func (b *Book) Owners(c *Card) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return c.handedToOwner
}

// coversScreen: c asks what a terminal dialog of its session would.
func (c *Card) coversScreen() bool {
	return screencard.CoversScreen(c.ix, c.codex) && !screencard.NativePermission(c.ix)
}
