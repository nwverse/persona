package codexdialog

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
)

// deliverCodexQuestion runs with the session's typing lock. Only a preflight
// Refusal can be retried. After submitting, wait for this reply in the rollout.
func (n Questions) deliverCodexQuestion(ctx context.Context, session string, card *Card, r proto.Resolution, allowNative bool) error {
	msg, err := ReplyText(card, r)
	if err != nil {
		return err
	}
	a, live := n.Rows.Agent(session)
	if !live {
		return sessionexec.Refusal(proto.CodexAnswerGone, "The Agent has ended.", nil)
	}
	joined := n.Pool.Joined(session)
	var s screen.CodexScreen
	if !joined {
		s, err = n.Screen(ctx, card.Pane)
		if err != nil {
			return err
		}
	}
	busy := a.AgentStatus == proto.StatusWorking
	if joined {
		busy, _ = n.Rows.CompactBusy(session)
	}
	tail := n.Book.tail(session, n.Rows.Path(session))
	if tail == nil {
		return sessionexec.Refusal(proto.CodexAnswerGone, "The question's conversation record is no longer available.", nil)
	}
	tail.mu.Lock()
	read := tail.read()
	open := hasCodexQuestion(tail.asks.Open(), card)
	working := tail.asks.TurnWorking()
	openCount := len(tail.asks.Open())
	protocol := allowNative && joined
	native := protocol || codexask.CanDeliverNative(allowNative, busy || s.Working || working, openCount, s)
	interrupt := r.Action == "interrupt_and_deliver"
	if read && open && (!working || native || interrupt) {
		tail.asks.ExpectReply(msg)
	}
	tail.mu.Unlock()
	if !read {
		return codexask.AnswerWaiting("The conversation record is temporarily unavailable.", "transcript_unavailable")
	}
	if !open {
		return sessionexec.Refusal(proto.CodexAnswerGone, "The question is no longer open.", nil)
	}
	defer func() {
		tail.mu.Lock()
		tail.asks.ExpectReply("")
		tail.mu.Unlock()
	}()
	if interrupt {
		if err := n.interruptCodexAnswer(ctx, session, card.Pane, joined); err != nil {
			return err
		}
		busy, working, native = false, false, false
		if !joined {
			s, err = n.Screen(ctx, card.Pane)
			if err != nil {
				return codexask.InterruptedAnswerUnconfirmed()
			}
		}
	}
	if !native {
		if err := codexask.BusyDeliveryWait(allowNative, working, busy, openCount, s); err != nil {
			if interrupt {
				return codexask.InterruptedAnswerUnconfirmed()
			}
			return err
		}
		if !joined {
			if err := n.Ready(ctx, card.Pane, true); err != nil {
				if interrupt {
					return codexask.InterruptedAnswerUnconfirmed()
				}
				return err
			}
		}
	}
	if interrupt {
		if seen, err := awaitInterruptedQuestion(ctx, tail, *card.Ask); err != nil || seen {
			return err
		}
	}
	// An owner may have changed the directory rules while this answer was
	// waiting for the terminal or for an interrupted turn to finish.
	row, known := n.nativeQuestionRow(ctx, session)
	if !known || row.PaneID != card.Pane || !n.Rows.Visibility()(row) {
		if interrupt {
			return codexask.InterruptedAnswerUnconfirmed()
		}
		return sessionexec.Refusal(proto.CodexAnswerGone, "This session is no longer available.", nil)
	}
	if protocol {
		err = n.Pool.SendInterjection(ctx, session, msg)
	} else if native {
		err = n.deliverNativeCodexQuestion(ctx, card, r)
	} else if joined {
		err = n.Pool.Send(ctx, session, msg, nil)
	} else {
		err = n.submitCodexQuestionReply(ctx, card.Pane, msg)
	}
	if err != nil {
		if interrupt {
			return codexask.InterruptedAnswerUnconfirmed()
		}
		var re *rpc.Error
		if protocol && errors.As(err, &re) && re.Code == "codex_refused" {
			return codexask.AnswerWaiting("This Codex does not support in-turn answers.", "protocol_unsupported")
		}
		if protocol && errors.As(err, &re) && (re.Code == "codex_busy" || re.Code == "codex_read_only") {
			return codexask.AnswerWaiting("The Codex connection is not ready for in-turn answers.", "protocol_unavailable")
		}
		return err
	}

	tick := time.NewTicker(Poll)
	defer tick.Stop()
	for {
		tail.mu.Lock()
		read := tail.read()
		seen := tail.asks.ReplySeen()
		open := hasCodexQuestion(tail.asks.Open(), card)
		tail.mu.Unlock()
		if read && seen {
			return nil
		}
		if read && !open && !interrupt {
			return sessionexec.Refusal(proto.CodexAnswerGone, "The question closed before Codex confirmed the answer.", nil)
		}
		if _, live := n.Rows.Agent(session); !live {
			return sessionexec.Refusal(proto.CodexAnswerGone, "The Agent ended before confirming the answer.", nil)
		}
		select {
		case <-ctx.Done():
			return sessionexec.Refusal(proto.AnswerUnconfirmed, "Codex did not confirm delivery. Check the conversation before answering again.", nil)
		case <-tick.C:
		}
	}
}

// The turn status and its rollout may arrive in either order. Recheck the
// original indices before sending anything into the newly idle session.
func awaitInterruptedQuestion(ctx context.Context, tail *codexTail, original transcript.CodexAsk) (alreadyAnswered bool, err error) {
	for {
		tail.mu.Lock()
		read := tail.read()
		seen := tail.asks.ReplySeen()
		eligible := tail.asks.CanAnswerAfterInterrupt(original)
		working := tail.asks.TurnWorking()
		tail.mu.Unlock()
		switch {
		case read && seen:
			return true, nil
		case read && !eligible:
			return false, codexask.InterruptedAnswerUnconfirmed()
		case read && !working:
			return false, nil
		}
		if codexPause(ctx) != nil {
			return false, codexask.InterruptedAnswerUnconfirmed()
		}
	}
}

// The queued delivery worker is the only caller: the first answer stays owned
// by it while an explicit owner action interrupts, settles and sends that answer.
func (n Questions) interruptCodexAnswer(ctx context.Context, session, pane string, joined bool) error {
	if joined {
		c, t, err := n.Pool.OwnerCtx(ctx, session)
		if err != nil {
			return err
		}
		err = c.InterruptThread(ctx, t.ID())
		if err != nil && !errors.Is(err, codexdaemon.ErrNoTurn) {
			return sessionexec.Refusal(proto.AnswerUnconfirmed, "The interrupt was not confirmed. Check the Agent before trying again.", nil)
		}
	} else {
		s, err := n.Screen(ctx, pane)
		if err != nil {
			return err
		}
		if s.Draft != "" {
			return sessionexec.Refusal(screen.InputDraft, codexask.DraftMessage(s.Draft), nil)
		}
		if s.View == screen.CodexAsyncPane || s.View == screen.CodexTranscript {
			if err := n.Ready(ctx, pane, true); err != nil {
				return err
			}
		}
		if err := n.IO.SendKeys(ctx, pane, "esc"); err != nil {
			return sessionexec.Refusal(proto.AnswerUnconfirmed, "The interrupt was not confirmed. Check the Agent before trying again.", nil)
		}
	}
	for {
		busy := false
		if joined {
			busy, _ = n.Rows.CompactBusy(session)
		} else {
			s, err := n.Screen(ctx, pane)
			if err != nil {
				return err
			}
			busy = s.Working || s.Compacting
			if a, live := n.Rows.Agent(session); live && a.AgentStatus == proto.StatusWorking {
				busy = true
			}
			if tail := n.Book.tail(session, n.Rows.Path(session)); tail != nil {
				tail.mu.Lock()
				if !tail.read() || tail.asks.TurnWorking() {
					busy = true
				}
				tail.mu.Unlock()
			}
		}
		if !busy {
			return nil
		}
		if err := codexPause(ctx); err != nil {
			return sessionexec.Refusal(proto.AnswerUnconfirmed, "The Agent has not confirmed that its turn stopped.", nil)
		}
	}
}

func hasCodexQuestion(open []transcript.CodexAsk, card *Card) bool {
	occurrences := make([]codexask.QuestionOccurrence, len(open))
	for i, ask := range open {
		occurrences[i] = codexask.QuestionOccurrence{CallID: ask.CallID, At: ask.At}
	}
	return codexask.HasQuestion(occurrences, card.Ask.CallID, card.Ask.At)
}

// deliverNativeCodexQuestion never types an answer into the main composer. Safe
// preflight failures may retry; after Enter any failure is delivery-uncertain.
func (n Questions) deliverNativeCodexQuestion(ctx context.Context, card *Card, r proto.Resolution) error {
	if len(card.Ask.Questions) != 1 {
		return codexask.AnswerWaiting("The native question layout is not supported.", "native_layout")
	}
	s, err := n.Screen(ctx, card.Pane)
	if err != nil {
		return codexask.AnswerWaiting("The native question is unavailable.", "native_unavailable")
	}
	if s.View == screen.CodexComposer && s.AsyncReady && s.Draft == "" {
		if err := n.IO.SendKeys(ctx, card.Pane, "shift+left"); err != nil {
			return err
		}
		if err := codexPause(ctx); err != nil {
			return err
		}
		s, err = n.Screen(ctx, card.Pane)
	}
	q := card.Ask.Questions[0]
	displayed := textfmt.InlineCodeParagraph(q.Question)
	matchesQuestion := func(o *screen.CodexQuestionDialog) bool {
		return o != nil && (codexask.SameText(o.Question, q.Question) || codexask.SameText(o.Question, displayed))
	}
	if err != nil {
		return codexask.AnswerWaiting("The native question could not be identified safely.", "native_unavailable")
	}
	answer := strings.TrimSpace(r.Answers[q.Question])
	target, custom, err := codexask.MatchNativePicker(s, q.Question, displayed, q.Options, answer)
	if err != nil {
		return err
	}
	o := s.Question
	for step := 0; step < len(o.Options); step++ {
		// Re-read before every key: another local user can move the cursor.
		s, err = n.Screen(ctx, card.Pane)
		if err != nil || s.View != screen.CodexAsyncPane || !matchesQuestion(s.Question) || s.Question.Selected() == nil {
			return codexask.AnswerWaiting("The native question changed before submission.", "native_changed")
		}
		selected := s.Question.Selected()
		if selected.Key == target.Key && codexask.SameText(selected.Label, target.Label) {
			if custom {
				if err := n.IO.SendText(ctx, card.Pane, pasteStart+n.Text.Inert(answer)+pasteEnd); err != nil {
					return sessionexec.Refusal(proto.AnswerUnconfirmed, "The native answer editor write was not confirmed.", nil)
				}
				if err := codexPause(ctx); err != nil {
					return sessionexec.Refusal(proto.AnswerUnconfirmed, "The native answer editor write was not confirmed.", nil)
				}
				s, err = n.Screen(ctx, card.Pane)
				if err != nil || s.View != screen.CodexAsyncPane || !matchesQuestion(s.Question) || s.Question.Selected() == nil || s.Question.Selected().Key != target.Key || !codexask.SameText(s.Question.Selected().Label, n.Text.Inert(answer)) {
					return sessionexec.Refusal(proto.AnswerUnconfirmed, "The native answer editor did not show the exact answer.", nil)
				}
			}
			if err := n.IO.SendKeys(ctx, card.Pane, "enter"); err != nil {
				return sessionexec.Refusal(proto.AnswerUnconfirmed, "Native answer submission was not confirmed.", nil)
			}
			return nil
		}
		key := "down"
		if codexask.AtoiKey(selected.Key) > codexask.AtoiKey(target.Key) {
			key = "up"
		}
		if err := n.IO.SendKeys(ctx, card.Pane, key); err != nil {
			return err
		}
		if err := codexPause(ctx); err != nil {
			return err
		}
	}
	return codexask.AnswerWaiting("The native choice could not be selected safely.", "native_changed")
}

func codexPause(ctx context.Context) error {
	timer := time.NewTimer(Step)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
