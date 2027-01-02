package cardbook

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/codexq"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/screencard"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// NodeList is a node's list of the Codex questions and approvals open on it. Record is read outside Book's lock for
// cards that carry a review floor, so a slow store does not block other sessions, and under it for native questions.
// Callbacks must not call Book.
type NodeList = nodeList

type nodeList struct {
	Machine          string
	Evidence         bool
	Facts            []proto.CodexQuestionFact
	ArchivedSessions []proto.CodexSessionID
	ArchivedThrough  map[proto.CodexSessionID]time.Time
	Cards            map[string]proto.Interaction
	Record           func(id string) (*db.InteractionRecord, error)
	Intent           func(rec *db.InteractionRecord, ix proto.Interaction) (intent *db.CodexQuestionIntent, skip bool)
	Answer           NodeAnswer
	KeepFor          time.Duration // how long an announced card is remembered
	AskAgain         time.Duration // how long one that ended stays quiet when it is listed again
}

type Listed = listed

type listed struct {
	Settled  map[*Card]codexq.Outcome
	Changed  []*Card
	Screens  []*Card // terminal dialogs' cards the added ones stand for
	Gone     []*Card
	Rechecks []chan<- struct{}
	Added    []proto.Interaction
	Quiet    map[string]bool // added ones that rang before
	why      codexq.ReconcileOutcome
}

// GoneReason is why card id left the list, for the history.
func (l listed) GoneReason(id string) string { return l.why.GoneReason(id) }

// SyncListed brings the Codex cards in line with a node's list. SettleReviews then makes the review floors it raised
// durable.
func (b *Book) SyncListed(l NodeList, now time.Time) Listed {
	unconfirmed, unsaved := raiseStoredFloors(l)
	b.mu.Lock()
	defer b.mu.Unlock()
	recs := codexq.ResolveCollisions(l.Machine, l.Cards, func(id string) (string, bool) {
		if c := b.cards[id]; c != nil {
			return c.ix.MachineID, true
		}
		return "", false
	}, l.Record)
	for id, ix := range l.Cards { // before ReconcileExisting, which takes the cards that are already pending out of l.Cards
		if unsaved[id] {
			b.holdReviewLocked(ix) // a pending card that already needed a review, whose floor the store lacks
		}
	}
	existing := make([]codexq.ExistingCard, 0, len(b.cards))
	for id, c := range b.cards {
		// Each snapshot replaces its machine's archive evidence. A receipt in this one
		// takes precedence even if its save has to be retried.
		if c.ix.MachineID == l.Machine {
			c.nativeArchived = false
		}
		existing = append(existing, codexq.NewExistingCard(id, c.displayLocked(), c.codex, c.answerIntent, c.answerDelivery, c.nativeSourceUnknown, c.nativeTerminalOnly))
	}
	diff := codexq.ReconcileExisting(l.Machine, l.Evidence, l.Facts, existing, l.Cards, askround.SameDurableOccurrence)
	out := Listed{Settled: map[*Card]codexq.Outcome{}, why: diff}
	diff.EachSkipChange(func(id string, canSkip bool) {
		b.cards[id].nativeCanSkip = canSkip
		out.Changed = append(out.Changed, b.cards[id])
	})
	diff.EachReviewTightened(func(id string) {
		c := b.cards[id]
		c.ix.RequiresReview, c.reviewPersistPending = true, true
	})
	diff.EachCompleted(func(id string, end codexq.Outcome) { out.Settled[b.cards[id]] = end })
	diff.EachListing(func(id string, unlisted bool) {
		c := b.cards[id]
		c.nativeUnlisted = unlisted
		session := proto.CodexSessionID(c.ix.SessionID)
		// Both timestamps come from the node. A later question can follow an unarchive.
		through, bounded := l.ArchivedThrough[session]
		c.nativeArchived = unlisted && slices.Contains(l.ArchivedSessions, session) &&
			(!bounded || !c.ix.CreatedAt.IsZero() && !c.ix.CreatedAt.After(through))
	})
	diff.EachChanged(func(id string, sourceUnknown, terminalOnly, setTerminal bool) {
		c := b.cards[id]
		if setTerminal {
			c.nativeTerminalOnly = terminalOnly
		}
		c.nativeSourceUnknown = sourceUnknown
		out.Changed = append(out.Changed, c)
	})
	diff.EachRecheck(func(id string) { out.Rechecks = append(out.Rechecks, b.cards[id].answerRecheck) })
	for _, id := range diff.Gone() {
		c := b.cards[id]
		b.removeLocked(c)
		out.Gone = append(out.Gone, c)
	}
	for _, ix := range l.Cards {
		if codexq.ShouldSkipListed(ix, b.cards[ix.ID] != nil, b.codex.answered[ix.ID], func() bool { return b.ownsCallLocked(ix) }) {
			continue
		}
		intent, skip := l.Intent(recs[ix.ID], ix)
		if skip {
			continue
		}
		c := listedCard(ix, intent, l.Answer)
		for _, old := range b.cards {
			if old.ix.Kind == proto.IxScreen && old.ix.MachineID == ix.MachineID && old.ix.SessionID == ix.SessionID &&
				(screencard.CoversScreen(c.ix, true) || b.screens.ClaimQuestion(c.ix, old.ix, now)) {
				b.removeLocked(old)
				out.Screens = append(out.Screens, old)
			}
		}
		c.nativeHeard = codexq.FirstHeard(now, recs[ix.ID], ix, askround.SameDurableOccurrence)
		if c.nativeHeard.IsZero() && c.ix.IsNativeCodexQuestion() {
			c.nativeRestoredAt = now
		}
		b.putLocked(c)
		if unconfirmed[ix.ID] {
			c.reviewPersistPending, c.reviewUnpublished = true, true // SettleReviews publishes it
			continue
		}
		out.Added = append(out.Added, c.displayLocked())
	}
	out.Quiet, b.codex.announced, b.codex.ended = codexq.TrackAnnounced(now, l.KeepFor, l.AskAgain, b.codex.announced, b.codex.ended,
		b.codex.answered, diff, out.Added, recs, askround.SameDurableOccurrence)
	return out
}

// Save has insert store ix, outside Book's lock. When that fails and ix's pending card needs a review, SettleReviews
// saves it later: without a row a restart would forget the review floor, and the same occurrence asked again could pass
// without a review.
func (b *Book) Save(ctx context.Context, insert func(context.Context, proto.Interaction) error, ix proto.Interaction) error {
	err := insert(ctx, ix)
	if err != nil {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.holdReviewLocked(ix)
	}
	return err
}

// holdReviewLocked has SettleReviews make the review floor of ix's pending card durable.
func (b *Book) holdReviewLocked(ix proto.Interaction) {
	if c := b.cards[ix.ID]; c != nil && c.ix.RequiresReview && askround.SameDurableOccurrence(c.ix, ix) {
		c.reviewPersistPending = true
	}
}

// raiseStoredFloors gives the listed cards the review floor their stored rows have. unconfirmed are the cards whose
// floor the store does not hold yet: their row lacks it, or could not be read and the card is held to a review until it
// can. unsaved are those the store was read for and has no floor of: a row without it, or no row of this occurrence.
func raiseStoredFloors(l NodeList) (unconfirmed, unsaved map[string]bool) {
	if l.Record == nil {
		return nil, nil
	}
	unconfirmed, unsaved = map[string]bool{}, map[string]bool{}
	for id, ix := range l.Cards {
		if !codexq.CarriesReviewFloor(ix) {
			continue
		}
		rec, err := l.Record(id)
		recorded := err == nil && rec != nil && askround.SameDurableOccurrence(rec.Interaction, ix)
		stored := recorded && rec.Status == "pending"
		if err != nil || stored && rec.Interaction.RequiresReview {
			ix.RequiresReview = true
			l.Cards[id] = ix
		}
		unconfirmed[id] = err != nil || stored && ix.RequiresReview && !rec.Interaction.RequiresReview
		unsaved[id] = err == nil && !recorded || stored && !rec.Interaction.RequiresReview
	}
	return unconfirmed, unsaved
}

// SettleReviews makes the raised review floors of machine's cards (every machine's for "") durable, and only then shows
// them: show gets a card the apps have, publish one they never saw, as SyncListed's Added and Quiet. A card that fails
// stays for the next call. The manager calls it after each list and on its own tick, because a node does not repeat a
// list that did not change. timeout bounds all of the store's work, which is outside Book's lock.
func (b *Book) SettleReviews(ctx context.Context, timeout time.Duration, machine string, updater codexq.ReviewFloorUpdater, keepFor, askAgain time.Duration,
	show func(proto.Interaction), publish func(added []proto.Interaction, quiet map[string]bool), logf func(string, ...any)) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for _, c := range b.unsettledReviews(machine) {
		if ix, ok := b.Display(c); ok && updater != nil {
			err := codexq.RecordRequiresReview(ctx, updater, ix)
			// A card still listed after its row ended is published as any listed card, which saves it again.
			ended := errors.Is(err, codexq.ErrReviewFloorNotRecorded) && b.unpublished(c)
			if err != nil && !ended {
				logf("persist requires_review %s: %v", ix.ID, err)
				continue
			}
		}
		b.settleReview(c, time.Now(), keepFor, askAgain, show, publish)
	}
}

func (b *Book) unsettledReviews(machine string) []*Card {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []*Card
	for _, c := range b.cards {
		if c.reviewPersistPending && !c.claimed && !c.graceEnded && (machine == "" || c.ix.MachineID == machine) {
			out = append(out, c)
		}
	}
	return out
}

func (b *Book) unpublished(c *Card) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return c.reviewUnpublished
}

// settleReview shows or publishes c, whose floor is durable, unless it ended or was answered meanwhile.
func (b *Book) settleReview(c *Card, now time.Time, keepFor, askAgain time.Duration,
	show func(proto.Interaction), publish func([]proto.Interaction, map[string]bool)) {
	b.mu.Lock()
	settled, first := !c.reviewPersistPending, c.reviewUnpublished // a list and the tick can both settle it
	c.reviewPersistPending, c.reviewUnpublished = false, false
	if settled || !b.isCurrentLocked(c) || c.graceEnded || c.claimed {
		b.mu.Unlock()
		return
	}
	ix := c.displayLocked()
	var quiet map[string]bool
	if first {
		quiet, b.codex.announced, b.codex.ended = codexq.TrackAnnounced(now, keepFor, askAgain, b.codex.announced, b.codex.ended,
			b.codex.answered, codexq.ReconcileOutcome{}, []proto.Interaction{ix}, nil, askround.SameDurableOccurrence)
	}
	b.mu.Unlock()
	if first {
		publish([]proto.Interaction{ix}, quiet)
		return
	}
	show(ix)
}

func (b *Book) ownsCallLocked(ix proto.Interaction) bool {
	for _, c := range b.cards {
		if c.answerIntent != nil && codexq.SameNativeCall(c.ix, ix) {
			return true
		}
	}
	return false
}

func listedCard(ix proto.Interaction, intent *db.CodexQuestionIntent, answer NodeAnswer) *Card {
	c := nodeCard(ix, answer)
	if proto.IsCommandInputCard(ix) {
		c.ix.ToolTitle = ix.ToolTitle // the manager's own words, unlike a title the node sent
		return c
	}
	if intent != nil {
		c.answerIntent, c.answerDelivery = intent, proto.QueueAnswer(intent.At).AfterAttempt(proto.AnswerUnconfirmed)
	}
	c.nativeSourceUnknown, c.ix.QuestionSourceUnavailable = ix.QuestionSourceUnavailable, false
	if ix.IsNativeCodexQuestion() {
		c.nativeTerminalOnly, c.ix.TerminalOnly = ix.TerminalOnly, false
	}
	return c
}

// NodeAnswer delivers answer r to card c at its node. listed is the card as the node asked it: what was decided about
// it since (NoteDecision) is not part of what it asks, by which a repeat of it is known.
type NodeAnswer = func(ctx context.Context, c *Card, listed proto.Interaction, r proto.Resolution) error

func nodeCard(ix proto.Interaction, answer NodeAnswer) *Card {
	ix.AlwaysHonored, ix.ToolTitle, ix.ToolNameTitle, ix.NoHandBack = nil, "", "", false
	c := &Card{ix: ix, codex: true, nativeCanSkip: ix.CanCancel}
	c.local = func(ctx context.Context, r proto.Resolution) error { return answer(ctx, c, ix, r) }
	return c
}

// NewNodeDraft is a card a node lists for a Codex terminal, read back after a restart.
func NewNodeDraft(ix proto.Interaction, answer NodeAnswer) *Draft {
	d := &Draft{}
	c := nodeCard(ix, func(ctx context.Context, _ *Card, listed proto.Interaction, r proto.Resolution) error {
		return answer(ctx, &d.card, listed, r)
	})
	d.card = *c
	return d
}

// NoteEnded records when Codex card c ended at its node, unless another card is pending under its ID.
func (b *Book) NoteEnded(c *Card, at time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if cur := b.cards[c.ix.ID]; cur == nil || askround.SameDurableOccurrence(cur.ix, c.ix) {
		if b.codex.ended == nil {
			b.codex.ended = map[string]time.Time{}
		}
		b.codex.ended[c.ix.ID] = at
	}
}

// Reopen puts c back, whose answer did not reach its node; false when another card is pending under its ID.
func (b *Book) Reopen(c *Card) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cards[c.ix.ID] != nil {
		return false
	}
	b.putLocked(c)
	return true
}

// RecheckIdle has the queued answers of machine's sessions that just stopped tried again, and then keeps the list
// that shows it (keep), under one hold: an answer queued in between would miss the stop, and wait for the next one.
func (b *Book) RecheckIdle(o fleetinventory.Observation, sessions ListWriter) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, c := range b.cards {
		if c.codex && c.answerDelivery.IsQueued() {
			old, raw := o.Statuses(c.ix.SessionID)
			codexq.RecheckOnIdle(c.answerRecheck, &c.ix, o.Machine(), old, raw)
		}
	}
	sessions.KeepObserved(o)
}
