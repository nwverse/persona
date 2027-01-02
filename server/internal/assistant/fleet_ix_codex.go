package assistant

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"

	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/codexq"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/assistant/screencard"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

var codexAnswerTimeout, codexAskedAgain = time.Minute, time.Minute

const codexAnnouncedFor = 24 * time.Hour

func (s *Service) syncCodexInteractions(machine string, params json.RawMessage) {
	p, ok := codexq.ParseSyncPayload(params)
	if !ok {
		return
	}
	store := s.store()
	lang := s.commandInputLang(p.Interactions)
	listed := codexq.BuildListed(machine, p, store, approvaldurable.ReservedCard,
		func(ix proto.Interaction) { s.logf("[%s] codex card %s: %v", machine, ix.ID, errReservedCard) },
		func(ix proto.Interaction, input bool) proto.Interaction {
			ix = screencard.CleanTitle(ix)
			if input {
				ix = commandInputCard(lang, ix)
			}
			ix.DecisionClass, ix.ReadOnlyCommand = permissionClass(ix), readOnlyCommand(ix)
			ix.Private = ix.Private || s.meetingHooks().JustMeNow(ix.MachineID, ix.SessionID)
			ix = s.resolveInteractionSessionTitle(context.Background(), ix)
			if restored, found := mirrorsFor(s).RestoreListed(context.Background(), ix); found {
				ix = restored
			} else if _, ok := mirrorsFor(s).Main(context.Background(), ix); ok {
				ix.MirrorMain = true
			}
			codexq.ApplyOutwardReviewFloor(&ix, quietOn(s.settings(context.Background()).ApprovalInlinePreview))
			return s.BindInteractionTodo(context.Background(), ix)
		})
	got := s.fleet.cards.SyncListed(cardbook.NodeList{
		Machine: machine, Evidence: p.NativeEvidence, Facts: p.Facts, Cards: listed, Record: codexq.RecordLoader(store, s.runCtx, historyTimeout),
		ArchivedSessions: p.ArchivedSessions, ArchivedThrough: p.ArchivedThrough,
		Intent: func(rec *db.InteractionRecord, ix proto.Interaction) (*db.CodexQuestionIntent, bool) {
			intent, skip, err := codexq.RestoreListedIntent(s.runCtx(), store, rec, ix, askround.SameDurableOccurrence, historyTimeout)
			if err != nil {
				s.logf("check skipped Codex call: %v", err)
			}
			return intent, skip
		},
		Answer: s.answerNodeCard, KeepFor: codexAnnouncedFor, AskAgain: codexAskedAgain,
	}, time.Now())
	codexq.ApplyListedUpdates(got.Settled, func() { s.endDepartedCodexQuestions(machine) }, got.Rechecks, got.Changed, got.Screens, got.Gone, s.fleet.cards.Interaction, s.settleNativeQuestion, func() { s.settleReviews(machine) }, s.showCodexAnswer, func(ix proto.Interaction) { s.RecordEndBy(ix.ID, "cancelled", db.EndedByCleared, nil) }, func(ix proto.Interaction) error {
		return s.RecordEndOccurrenceStrictBy(ix, "cancelled", got.GoneReason(ix.ID), nil)
	}, s.finished, s.logf)
	s.publishListed(got.Added, got.Quiet)
}

// settleReviews makes the review floors raised on machine's cards (every machine's for "") durable and shows those cards.
func (s *Service) settleReviews(machine string) {
	s.fleet.cards.SettleReviews(s.runCtx(), historyTimeout, machine, s.reviewFloorUpdater(), codexAnnouncedFor, codexAskedAgain, s.ShowCard, s.publishListed, s.logf)
}

// publishListed saves and publishes cards a node listed that no app was told of yet.
func (s *Service) publishListed(added []proto.Interaction, quiet map[string]bool) {
	codexq.PublishAdded(added, quiet, s.fleet.codexTurn.Take, s.pendingIx, s.Record, func(ix proto.Interaction) { s.tellApps(ix) }, s.ShowCard, func(ix proto.Interaction) { go s.channelInteractionBack(ix) }, s.Announce)
}

// endDepartedCodexQuestions ends machine's native Codex questions whose session is over (codexq.Departed), every machine's for "". One whose answer is at the node stays for that attempt's result, and is asked about again after it.
func (s *Service) endDepartedCodexQuestions(machine string) {
	release := s.fleet.codexTurn.Take() // no first save of a card is being written; the evidence is read after it
	over := codexq.Weigh(machine, s.fleet.cards.Views(), s.agentArchives.Published().ArchivedAtSession, s.logicalHistory().NodeSessionNoDB, screencard.Ended)
	ended := s.fleet.cards.EndDeparted(machine, over, nativeCardStore{s})
	release()
	for _, card := range ended {
		s.finished(card)
	}
}

// answerNodeCard sends the answer to a card a node listed for a Codex terminal, or for a command that waits for a line,
// whose refusals are said in the answering app's language.
func (s *Service) answerNodeCard(ctx context.Context, card *cardbook.Card, ix proto.Interaction, r proto.Resolution) error {
	err := codexq.AnswerLocal(ctx, ix, r, codexAnswerTimeout, codexAskedAgain, codexCard{s, card, ix, ix.MachineID})
	if proto.IsCommandInputCard(ix) {
		return commandInputError(err)
	}
	return err
}

func (c codexCard) OnDismiss(ctx context.Context) {
	c.s.fleet.cards.ForgetAnnounced(c.ix.ID)
	c.s.cardBurstTracker().ResetPattern(c.s.cardBurstScope(ctx, c.ix), c.ix)
}

func (c codexCard) MarkEnded(ended time.Time) { c.s.fleet.cards.NoteEnded(c.p, ended) }

func (c codexCard) Reopen() {
	if c.s.fleet.cards.Reopen(c.p) {
		c.s.ShowCard(c.ix)
	}
}
