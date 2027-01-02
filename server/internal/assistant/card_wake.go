package assistant

import (
	"cmp"
	"context"
	"errors"
	"path"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook"
	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/missingreply"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

const cardWakeTitleQuestionRunes = 120

// routedWake carries the manager's route proof to both ordinary and deferred sends.
type routedWake struct {
	To     string    `json:"to"`
	Card   string    `json:"card"`
	At     time.Time `json:"at"`
	Routed bool      `json:"routed,omitempty"`
}
type routedWakeKey struct{}

func (s *Service) checkRoutedWake(ctx context.Context, method string) error {
	w, ok := ctx.Value(routedWakeKey{}).(routedWake)
	if method != DeviceAssistantSend || !ok {
		return nil
	}
	msg := relay.Message{Card: w.Card, At: w.At, CardRouted: w.Routed}
	if _, pending := s.fleet.cards.Woken(cardWakeOf(msg, w.To), time.Now()); !pending {
		return errStandalonePermissionStale
	}
	return nil
}

// cardSourceOfKind is the source a card a supervision message carries is relayed under; other kinds are not.
var cardSourceOfKind = map[string]string{proto.IxQuestion: cardAgentQuestion, proto.IxPermission: cardAgentPermission, proto.IxPlan: cardAgentPlan}

// cardWakesForRelay also takes the exact cards included in a supervision
func (s *Service) cardWakesForRelay(to, delivery string, msg relay.Message) map[string]relay.CardWake {
	if msg.WatchesCardWake() {
		return map[string]relay.CardWake{delivery: {To: to, Msg: msg}}
	}
	if msg.Tool != relay.SuperviseTool {
		return nil
	}
	signals, _ := supervisequeue.DecodeSignals[supervisequeue.Signal](msg.Signals)
	wakes := make(map[string]relay.CardWake)
	for _, signal := range signals {
		if signal.Kind != supervisequeue.SigAsk {
			continue
		}
		for _, card := range signal.Cards {
			ix, held, ok := s.fleet.cards.HeldFor(card.ID, to, signal.Todo)
			src, carried := cardSourceOfKind[ix.Kind]
			if ok && carried {
				wakes[delivery+"-"+card.ID] = relay.CardWake{Delivery: delivery, To: to, Msg: routedCardRelay(ix, src, held, prompts.RoutedCard{Supervisory: true})}
			}
		}
	}
	return wakes
}

func (s *Service) keepCardWakes(ctx context.Context, wakes map[string]relay.CardWake) error {
	if err := s.relays.RegisterCardWakes(ctx, wakes, relayCards{s}); errors.Is(err, relay.ErrUnreadable) {
		return errors.New("the card wake could not be read")
	} else {
		return err
	}
}

// queuedRoutedWake recovers the route proof of a wake queued by an older manager.
func (s *Service) queuedRoutedWake(ctx context.Context, to string, params map[string]any) (*routedWake, error) {
	id, _ := params["once_id"].(string)
	if id == "" {
		return nil, nil
	}
	w, ok, err := s.relays.RoutedWake(ctx, to, id)
	if err != nil {
		return nil, errors.New("the card wake could not be read")
	}
	if !ok {
		return nil, nil
	}
	return &routedWake{To: to, Card: w.Msg.Card, At: w.Msg.At, Routed: w.Msg.CardRouted}, nil
}

func usableChatTitle(c proto.Session) string {
	t := strings.TrimSpace(transcript.Title(c.Title))
	if t == "" || t == "Claude Code" {
		return ""
	}
	if c.Cwd != "" && t == path.Base(c.Cwd) {
		return ""
	}
	return t
}
func (s *Service) cardWakeChatName(ctx context.Context, lang i18n.Lang, machine string, sess proto.Session, wake relay.CardWake) string {
	if s.isMain(ctx, wake.To) {
		return i18n.T(lang, "assistant-pages.reserved_main_chat")
	}
	if wake.To == sess.SessionID {
		if t := usableChatTitle(sess); t != "" {
			return t
		}
	}
	if dec, ok := s.decoratedSession(machine, wake.To); ok {
		if t := usableChatTitle(dec); t != "" {
			return t
		}
	}
	if titles, ok := s.titles.Snapshot(); ok {
		if t := strings.TrimSpace(titles[wake.To].Title()); t != "" && t != "Claude Code" {
			return t
		}
	}
	if c, ok := s.session(ctx, machine, wake.To); ok {
		if t := usableChatTitle(c); t != "" {
			return t
		}
	}
	return i18n.T(lang, "assistant-ask_todo.followup_chat_unnamed")
}
func (s *Service) cardWakeFollowupCopy(ctx context.Context, lang i18n.Lang, machine string, sess proto.Session, wake relay.CardWake, reason int) (title, details string) {
	question, answer := cardpolicy.WakeQA(wake.Msg.CardQuestion, wake.Msg.CardAnswer, wake.Msg.Text)
	if question != "" {
		title = i18n.T(lang, "assistant-ask_todo.followup_title_question", i18n.Args{"question": i18n.Verbatim(clip(oneLine(question), cardWakeTitleQuestionRunes))})
	} else {
		title = i18n.T(lang, "assistant-ask_todo.followup_title")
	}
	chat := s.cardWakeChatName(ctx, lang, machine, sess, wake)
	lines := []string{i18n.T(lang, "assistant-ask_todo.followup_chat", i18n.Args{"chat": i18n.Verbatim(chat)})}
	if question != "" {
		lines = append(lines, i18n.T(lang, "assistant-ask_todo.followup_question", i18n.Args{"question": i18n.Verbatim(question)}))
	}
	if answer != "" {
		lines = append(lines, i18n.T(lang, "assistant-ask_todo.followup_answer", i18n.Args{"answer": i18n.Verbatim(answer)}))
	}
	var reasonText string
	switch reason {
	case turnread.CardAnswerReadOnly:
		reasonText = i18n.T(lang, "assistant-ask_todo.followup_reason_read_only")
	case turnread.CardAnswerReplyError:
		reasonText = i18n.T(lang, "assistant-ask_todo.followup_reason_reply_error")
	default:
		reasonText = i18n.T(lang, "assistant-ask_todo.followup_reason_no_reply")
	}
	action := []string{reasonText, i18n.T(lang, "assistant-ask_todo.followup_details")}
	if link := sessionLink(s.webBase(ctx), machine, wake.To, true); link != "" {
		action = append(action, link)
	}
	return title, strings.Join(lines, "\n") + "\n\n" + strings.Join(action, "\n")
}

// cardWakeCanCheck reports whether sess is settled enough for wake recovery: not stopped, working, starting, running
// background work, with no queued input and no recoverable blocked failure.
func cardWakeCanCheck(sess proto.Session) bool {
	failed := sess.TurnError != "" && sess.TurnErrorKind != proto.TurnErrorNoOutput
	if missingreply.Stopped(sess) || sess.Status == proto.StatusWorking || sess.Starting || todoruntime.BackgroundRunning(sess) ||
		proto.HasQueuedInput(sess) || failed && (sess.TurnErrorResumes || sess.Status == proto.StatusBlocked) {
		return false
	}
	return true
}

// recoverCardWakes finishes card wakes whose turn ended without the requested action. ownerOnly is the post-retirement
// recheck for an owner answer that was still queued when its turn settled: it selects only owner answers and resolves a
// fresh settled session instead of trusting the session captured at drain time.
func (s *Service) recoverCardWakes(ctx context.Context, machine string, sess proto.Session, ownerOnly bool) {
	if !ownerOnly && !cardWakeCanCheck(sess) {
		return
	}
	to := sess.SessionID
	if base, ok := s.backgroundForkBase(ctx, machine, to); ok {
		to = base
	}
	// A fast retry can itself settle while the first reconciliation still reads the history.
	wakes, done := s.relays.ObserveCardWakes(ctx, to, sess.SessionID, ownerOnly)
	defer done()
	if len(wakes) == 0 {
		return
	}
	if ownerOnly {
		// The session at retirement time may have started a new turn meanwhile. Resolve the current settled row
		// outside the relay lock and only act when it is checkable.
		fresh, _, ok := missingReplyOf(s).SettledSession(ctx, machine, sess.SessionID)
		if !ok || !cardWakeCanCheck(fresh) {
			return
		}
		sess = fresh
	}
	failed := sess.TurnError != "" && sess.TurnErrorKind != proto.TurnErrorNoOutput
	ctx, cancel := context.WithTimeout(ctx, relayCheckWait)
	defer cancel()
	var page struct{ Items []proto.Item }
	if err := s.historySource(ctx, machine, DeviceSessionItems, map[string]any{
		"session_id": sess.SessionID, "turns": 3, "lazy_images": true}, &page); err != nil || len(page.Items) >= handoffTurnMost {
		return
	}
	turns, latest := cardpolicy.CardWakeTurns(page.Items)
	for _, seen := range wakes {
		id, wake := seen.ID(), seen.Wake()
		delivery, msg := cmp.Or(wake.Delivery, id), wake.Msg
		turn, delivered := turns[delivery]
		if !delivered || failed && (delivery != latest || msg.Owner || msg.CardRouted || msg.Tool != cardAgentPermission) {
			continue
		}
		if len(turn) == 0 && !failed && sess.TurnErrorKind != proto.TurnErrorNoOutput {
			continue
		}
		if !failed && channel.Stopped(turn) != "" {
			s.relays.FinishCardWake(ctx, seen, nil)
			continue
		}
		unhandledReason := turnread.CardAnswerNoReply
		if msg.Owner {
			unhandledReason = turnread.ClassifyCardAnswerTurn(turn)
			if unhandledReason == turnread.CardAnswerHandled {
				s.relays.FinishCardWake(ctx, seen, nil)
				continue
			}
		}
		var todo string
		if !msg.Owner {
			var pending, release bool
			todo, pending, release = s.fleet.cards.AfterWake(cardWakeOf(msg, to), failed, time.Now())
			if !pending || release {
				s.relays.FinishCardWake(ctx, seen, nil)
			}
			if !pending || failed {
				continue
			}
		}
		if !msg.CardRetried {
			retryID := id + "-retry"
			if msg.CardRouted {
				retryID = relay.MessageID(to, msg) + "-retry"
			}
			retry := relay.Message{From: msg.From, FromTitle: msg.FromTitle, Tool: msg.Tool, At: msg.At, Owner: msg.Owner, Internal: msg.Internal, Card: msg.Card, CardQuestion: msg.CardQuestion, CardAnswer: msg.CardAnswer, OnceID: retryID, CardRetried: true, CardRouted: msg.CardRouted, Text: prompts.RenderCardWakeRetry(prompts.CardWakeRetry{
				Language: s.lang(ctx).Name(), Original: msg.Text, OwnerAnswer: msg.Owner, TodoID: todo})}
			if s.relays.FinishCardWake(ctx, seen, &retry) {
				s.logf("card wake %s in %s: retrying after a turn without action", id, short(to))
				s.relays.ArmDrain(machine, to, 0)
				s.publish(ctx)
			}
			continue
		}
		if s.escalateCardWakeWithContext(ctx, machine, sess, wake, unhandledReason) && s.relays.FinishCardWake(ctx, seen, nil) {
			s.logf("card wake %s in %s: escalated after the retry ended without action", id, short(to))
		}
	}
}

func (s *Service) escalateCardWake(ctx context.Context, machine string, wake relay.CardWake) bool {
	return s.escalateCardWakeWithContext(ctx, machine, proto.Session{}, wake, turnread.CardAnswerNoReply)
}
func (s *Service) escalateCardWakeWithContext(ctx context.Context, machine string, sess proto.Session, wake relay.CardWake, reason int) bool {
	msg := wake.Msg
	if msg.Owner {
		// The original question is already answered. Surface a distinct review
		lang := s.lang(ctx)
		title, details := s.cardWakeFollowupCopy(ctx, lang, machine, sess, wake, reason)
		ix := proto.Interaction{
			ID: "ix_followup_" + msg.From, MachineID: machine, SessionID: wake.To, CreatedAt: msg.At, Kind: proto.IxQuestion, Questions: []proto.Question{{
				Question: title, Options: []proto.QuestionOption{{
					Label: i18n.T(lang, "assistant-ask_todo.followup_reviewed"), Description: details}}}}}
		if _, err := s.questionTodo(ctx, ix, details); err != nil {
			s.logf("card answer %s: could not record the unhandled follow-up: %v", msg.From, err)
			return false
		}
		s.askChanged(ctx)
		return true
	}
	end, m, onChain := s.fleet.cards.EndWakeUndecided(cardWakeOf(msg, wake.To), askRemindMax, time.Now(), s.lang(ctx))
	ix := m.Ix
	switch end {
	case cardbook.WakeParked:
		s.workEvent(ix.MachineID, ix.SessionID, "ask_chain_parked", map[string]any{"id": ix.ID, "at": wake.To})
	case cardbook.WakeClimbed:
		if onChain { // up the custody chain, stopping at main; never the owner
			s.climbChainCards([]cardbook.RouteMove{m})
			return true
		}
		s.signalAsk(m.Todo, m.To, ix, m.Step)
		s.workEvent(ix.MachineID, ix.SessionID, "ask_internal_escalated", map[string]any{"id": ix.ID, "from": wake.To, "to": m.To})
	case cardbook.WakeReleased:
		s.tellApps(ix)
		s.workEvent(ix.MachineID, ix.SessionID, "ask_internal_escalated", map[string]any{"id": ix.ID, "from": wake.To, "to": "owner"})
	}
	return true
}
