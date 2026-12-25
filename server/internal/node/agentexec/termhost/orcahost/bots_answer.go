package orcahost

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/textlang"
)

// How the owner's answer to an item's card reaches the bot (docs/integrations/orca.md "Items as cards", #41191). An
// Orca that takes the owner's comment gets it (bots.items.owner.comment). Since 1.4.272 Orca takes one only from its
// own apps, and the local socket is not one: the answer then goes into the bot's chat as the owner's message, which
// Orca tells every bot to record on the item. It goes there once, whatever happens in between, and an answer that did
// not get there is never dropped: the question comes back as a new card that says why.

const (
	// orcaItemTries is how often an answer is sent while Orca does not say whether it took it, each time as the same
	// operation; after that the owner is asked again and told so.
	orcaItemTries = 3
	// orcaItemQuestionMax bounds the question's line in the message, in bytes: an ask without decisions can open with a
	// paragraph.
	orcaItemQuestionMax = 300
)

// orcaItemMessage is an answer on its way into a bot's chat.
type orcaItemMessage struct {
	card  string // the id of the card it answers, which its operation id is made from
	chat  string // the Orca session it goes to; a later try goes to the same one, so it is the same operation
	words string
	lang  i18n.Lang // the item's language, for what the owner is told when it did not arrive
	tries int       // how often it was sent without Orca saying whether it took it
}

// answerItem gives the owner's answer to card to the bot, and settles a, the question's entry under key, with what
// became of it.
func (b *Bridge) answerItem(ctx context.Context, key string, a *orcaItemAsk, it proto.OrcaBotItem, card, answer string) {
	m := orcaItemMessage{card: card, lang: orcaItemLang(it, answer)}
	if !b.takesNoComment() {
		// The card's id is the request's: an answer the manager hands again (the bridge asked again after a restart)
		// lands once in Orca.
		err := b.c.AnswerBotItem(ctx, it.ItemID, it.Question.EventID, answer, card)
		switch {
		case err == nil:
			b.itemAnswered(key, a)
			return
		case !orcaOwnerItemWriteRefused(err):
			if ctx.Err() == nil {
				b.logf("orca bridge: answering item %s: %v (offered again while it waits on the question)", it.ItemID, err)
			}
			b.settleItem(key, a, orcaItemFailure(m.lang, err))
			return
		}
		b.noteNoComment()
	}
	chat, err := b.itemChat(ctx, a.bot, it)
	switch {
	case errors.Is(err, orcart.ErrNotRunning):
		b.settleItem(key, a, orcaItemFailure(m.lang, err))
		return
	case err != nil || chat == "":
		b.logf("orca bridge: answering item %s: no open chat of its bot (%v)", it.ItemID, err)
		b.settleItem(key, a, i18n.T(m.lang, "node-orca-items.no_chat"))
		return
	}
	m.chat, m.words = chat, orcaItemWords(m.lang, it, answer)
	b.sendItemMessage(ctx, key, a, m)
}

// sendItemMessage sends m and settles a with what became of it. While Orca does not say whether it took it, the next
// read of the items sends the same operation again (offerItem) instead of asking the owner again.
func (b *Bridge) sendItemMessage(ctx context.Context, key string, a *orcaItemAsk, m orcaItemMessage) {
	err := b.postItemMessage(ctx, m)
	if err != nil && ctx.Err() == nil {
		b.logf("orca bridge: sending the answer to card %s into %s: %v", m.card, m.chat, err)
	}
	switch {
	case err == nil:
		b.itemAnswered(key, a)
	case orcart.IsCode(err, "agent_session_operation_conflict"):
		// An earlier life of the bridge sent this card's answer, into another chat or in other words: whether that one
		// arrived is not known, and this one was not sent.
		b.settleItem(key, a, i18n.T(m.lang, "node-orca-items.unknown"))
	case orcart.Refused(err), m.tries == 0 && errors.Is(err, orcart.ErrNotRunning):
		b.settleItem(key, a, orcaItemFailure(m.lang, err))
	default:
		if !errors.Is(err, orcart.ErrNotRunning) {
			m.tries++
		}
		if m.tries >= orcaItemTries {
			b.settleItem(key, a, i18n.T(m.lang, "node-orca-items.unknown"))
			return
		}
		b.holdItem(key, a, m)
	}
}

// postItemMessage sends m as the owner's message (agentSession.send, queued behind a running turn), at most once for
// its card: the operation id is made from the card's id alone, so a retry, a bridge started again and another day all
// send the same operation, and Orca does nothing for one it has taken, in whichever chat. The id's time says nothing:
// Orca keeps what it took of the messages for as long as the chat, and does not ask how old their ids are.
func (b *Bridge) postItemMessage(ctx context.Context, m orcaItemMessage) error {
	w := b.write(m.chat, "")
	w.OperationID = orcart.OperationID(time.UnixMilli(0), m.card)
	return b.c.SendSession(ctx, w, m.words, nil)
}

// itemChat is the chat an answer goes to: the one the item was raised in while it is open in Orca, else its bot's open
// Home Chat, "" when it has none.
func (b *Bridge) itemChat(ctx context.Context, bot string, it proto.OrcaBotItem) (string, error) {
	raised := string(it.ChatSessionID)
	b.mu.Lock()
	open := false
	for persona, orca := range b.orcaOf {
		open = open || orca == raised && !b.closed[persona]
	}
	b.mu.Unlock()
	if open {
		return raised, nil
	}
	home, _, _, err := b.c.BotHome(ctx, proto.OrcaRef(bot))
	return string(home), err
}

// takesNoComment reports that the Orca running now has refused an owner's comment from this socket. It is known for as
// long as that runtime runs: one started again, after an update too, is tried again.
func (b *Bridge) takesNoComment() bool {
	id := b.c.RuntimeID()
	b.bots.mu.Lock()
	defer b.bots.mu.Unlock()
	return id != "" && id == b.bots.noComment
}

// noteNoComment remembers that the Orca running now takes no owner's comment from this socket.
func (b *Bridge) noteNoComment() {
	id := b.c.RuntimeID()
	b.logf("orca bridge: this Orca takes no comment on a bot's item from here: answers go into the bot's chat")
	b.bots.mu.Lock()
	defer b.bots.mu.Unlock()
	b.bots.noComment = id
}

// itemAnswered settles a, whose answer reached the bot. Orca lists the question until the bot has recorded the answer on
// its item, a turn later or never; for the owner it is answered, on the bot's row too (BotRoster.Answered).
func (b *Bridge) itemAnswered(key string, a *orcaItemAsk) {
	b.local.Roster().Answered(proto.OrcaRef(a.bot), key)
	b.settleItem(key, a, "")
	b.local.BotsChanged()
}

// settleItem ends the answer to a: delivered (failed ""), its question is not offered again while the item waits on it;
// else the next read offers it as a new card that starts with failed, why the bot did not get the last answer.
func (b *Bridge) settleItem(key string, a *orcaItemAsk, failed string) {
	b.bots.mu.Lock()
	defer b.bots.mu.Unlock()
	if b.bots.asks[key] != a {
		return // taken down meanwhile (another card may stand for the question now)
	}
	a.unsure = nil
	if failed == "" {
		a.done = true
		return
	}
	a.failed, a.attempt, a.retryAt = failed, a.attempt+1, time.Now()
}

// holdItem keeps m, which Orca may or may not have taken, for the next read to send again.
func (b *Bridge) holdItem(key string, a *orcaItemAsk, m orcaItemMessage) {
	b.bots.mu.Lock()
	defer b.bots.mu.Unlock()
	if b.bots.asks[key] == a {
		a.unsure, a.retryAt = &m, time.Now()
	}
}

// orcaItemFailure is why an answer did not reach the bot, in lang; "" for no error.
func orcaItemFailure(lang i18n.Lang, err error) string {
	var e *orcart.Error
	switch {
	case err == nil:
		return ""
	case errors.Is(err, orcart.ErrNotRunning):
		return i18n.T(lang, "node-orca-items.not_running")
	case orcart.Refused(err) && errors.As(err, &e):
		return i18n.T(lang, "node-orca-items.refused", i18n.Args{"detail": cmp.Or(strings.TrimSpace(e.Message), e.Code)})
	}
	return i18n.T(lang, "node-orca-items.unknown")
}

// orcaItemLang is the language an item is written in, as far as its question, title and the owner's answer tell; else
// English.
func orcaItemLang(it proto.OrcaBotItem, answer string) i18n.Lang {
	return i18n.Resolve(textlang.Of(joinParagraphs(answer, it.Title, it.Question.Text))).Or(i18n.En)
}

// orcaItemWords is an item's answer as the owner's message in the bot's chat: which item, by number and title, then a
// line for each question answered, "<its first line> → <answer>" (Orca's own form for several). Words typed for an ask
// with several decisions go as they are. It is no prompt (docs/assistant/prompts.md): it tells the bot nothing but what
// the owner answered, and the owner reads it in the chat as their own words.
func orcaItemWords(lang i18n.Lang, it proto.OrcaBotItem, answer string) string {
	q := it.Question
	question := ""
	switch len(q.Decisions) {
	case 0:
		question = cmp.Or(orcaQuestionLine(q.Text), orcaQuestionLine(q.Gist))
	case 1:
		question = orcaQuestionLine(q.Decisions[0].Question)
	}
	if question != "" {
		answer = textfmt.Cut(question, orcaItemQuestionMax) + " → " + answer
	}
	return i18n.T(lang, "node-orca-items.message", i18n.Args{"number": it.Number, "title": i18n.Verbatim(strings.TrimSpace(it.Title))}) +
		"\n" + answer
}
