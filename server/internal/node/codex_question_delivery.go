package node

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/transcript"
)

// deliverCodexQuestion runs with the session's typing lock. Only a preflight
// refusal can be retried. After submitting, wait for this reply in the rollout.
func (n *Node) deliverCodexQuestion(ctx context.Context, session string, card *codexCard, r proto.Resolution, allowNative bool) error {
	msg, err := codexReplyText(card, r)
	if err != nil {
		return err
	}
	a, live := n.agent(session)
	if !live {
		return refusal(proto.CodexAnswerGone, "The Agent has ended.", nil)
	}
	s, err := n.codexScreen(ctx, card.pane)
	if err != nil {
		return err
	}
	joined := n.codexJoined(session)
	busy := a.AgentStatus == proto.StatusWorking
	if joined {
		busy, _ = n.compactBusy(session)
	}
	tail := n.cx.tail(session, n.codexPath(session))
	if tail == nil {
		return refusal(proto.CodexAnswerGone, "The question's conversation record is no longer available.", nil)
	}
	tail.mu.Lock()
	read := tail.read()
	open := hasCodexQuestion(tail.asks.Open(), card)
	working := tail.asks.TurnWorking()
	native := allowNative && !joined && !s.Compacting && (busy || s.Working || working) && len(tail.asks.Open()) == 1 && (s.AsyncReady || s.View == screen.CodexAsyncPane)
	if read && open && (!working || native) {
		tail.asks.ExpectReply(msg)
	}
	tail.mu.Unlock()
	if !read {
		return refusal(proto.CodexAnswerBusy, "The conversation record is temporarily unavailable.", nil)
	}
	if !open {
		return refusal(proto.CodexAnswerGone, "The question is no longer open.", nil)
	}
	if working && !native {
		return refusal(proto.CodexAnswerBusy, "The Agent's turn is still running.", nil)
	}
	defer func() {
		tail.mu.Lock()
		tail.asks.ExpectReply("")
		tail.mu.Unlock()
	}()
	if !native {
		if busy || s.Working || s.Compacting || s.View == screen.CodexApproval || s.View == screen.CodexQuestion {
			return refusal(proto.CodexAnswerBusy, "The Agent is busy.", nil)
		}
		if !joined {
			if err := n.codexReady(ctx, card.pane, true); err != nil {
				return err
			}
		}
	}
	if native {
		err = n.deliverNativeCodexQuestion(ctx, card, r)
	} else if joined {
		err = n.sendCodex(ctx, session, msg, nil)
	} else {
		err = n.codexType(ctx, card.pane, msg, func(draft string) bool {
			return strings.HasSuffix(strings.Join(strings.Fields(draft), ""), "</send_user_message_question_reply>") || codexPasted(draft, msg)
		})
	}
	if err != nil {
		return err
	}

	tick := time.NewTicker(codexPoll)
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
		if read && !open {
			return refusal(proto.CodexAnswerGone, "The question closed before Codex confirmed the answer.", nil)
		}
		if _, live := n.agent(session); !live {
			return refusal(proto.CodexAnswerGone, "The Agent ended before confirming the answer.", nil)
		}
		select {
		case <-ctx.Done():
			return refusal(proto.AnswerUnconfirmed, "Codex did not confirm delivery. Check the conversation before answering again.", nil)
		case <-tick.C:
		}
	}
}

func hasCodexQuestion(open []transcript.CodexAsk, card *codexCard) bool {
	return slices.ContainsFunc(open, func(ask transcript.CodexAsk) bool {
		return ask.CallID == card.ask.CallID && (ask.At.IsZero() || ask.At.Equal(card.ask.At))
	})
}

// deliverNativeCodexQuestion never types an answer into the main composer. Safe
// preflight failures may retry; after Enter any failure is delivery-uncertain.
func (n *Node) deliverNativeCodexQuestion(ctx context.Context, card *codexCard, r proto.Resolution) error {
	if len(card.ask.Questions) != 1 {
		return refusal(proto.CodexAnswerBusy, "The native question layout is not supported.", nil)
	}
	s, err := n.codexScreen(ctx, card.pane)
	if err != nil {
		return refusal(proto.CodexAnswerBusy, "The native question is unavailable.", nil)
	}
	if s.View == screen.CodexComposer && s.AsyncReady && s.Draft == "" {
		if err := n.sendKeys(ctx, card.pane, "shift+left"); err != nil {
			return err
		}
		if err := codexPause(ctx); err != nil {
			return err
		}
		s, err = n.codexScreen(ctx, card.pane)
	}
	q := card.ask.Questions[0]
	o := s.Question
	if err != nil || s.View != screen.CodexAsyncPane || o == nil || !sameText(o.Question, q.Question) || len(o.Options) != len(q.Options)+1 {
		return refusal(proto.CodexAnswerBusy, "The native question could not be identified safely.", nil)
	}
	for i, opt := range q.Options {
		if !sameText(o.Options[i].Label, opt.Label) {
			return refusal(proto.CodexAnswerBusy, "The native options changed.", nil)
		}
	}
	if o.Options[len(o.Options)-1].Label != "Other" {
		return refusal(proto.CodexAnswerBusy, "The native answer editor already has a draft.", nil)
	}
	answer := strings.TrimSpace(r.Answers[q.Question])
	target := matchOption(o.Options[:len(q.Options)], answer)
	custom := target == nil
	if custom {
		last := &o.Options[len(o.Options)-1]
		target = last
	}
	if o.Selected() == nil {
		return refusal(proto.CodexAnswerBusy, "The native answer editor is not supported.", nil)
	}
	for step := 0; step < len(o.Options); step++ {
		// Re-read before every key: another local user can move the cursor.
		s, err = n.codexScreen(ctx, card.pane)
		if err != nil || s.View != screen.CodexAsyncPane || s.Question == nil || !sameText(s.Question.Question, q.Question) || s.Question.Selected() == nil {
			return refusal(proto.CodexAnswerBusy, "The native question changed before submission.", nil)
		}
		selected := s.Question.Selected()
		if selected.Key == target.Key && sameText(selected.Label, target.Label) {
			if custom {
				if err := n.sendText(ctx, card.pane, pasteStart+inertControls(answer)+pasteEnd); err != nil {
					return refusal(proto.AnswerUnconfirmed, "The native answer editor write was not confirmed.", nil)
				}
				if err := codexPause(ctx); err != nil {
					return refusal(proto.AnswerUnconfirmed, "The native answer editor write was not confirmed.", nil)
				}
				s, err = n.codexScreen(ctx, card.pane)
				if err != nil || s.View != screen.CodexAsyncPane || s.Question == nil || !sameText(s.Question.Question, q.Question) || s.Question.Selected() == nil || s.Question.Selected().Key != target.Key || !sameText(s.Question.Selected().Label, inertControls(answer)) {
					return refusal(proto.AnswerUnconfirmed, "The native answer editor did not show the exact answer.", nil)
				}
			}
			if err := n.sendKeys(ctx, card.pane, "enter"); err != nil {
				return refusal(proto.AnswerUnconfirmed, "Native answer submission was not confirmed.", nil)
			}
			return nil
		}
		key := "down"
		if atoiKey(selected.Key) > atoiKey(target.Key) {
			key = "up"
		}
		if err := n.sendKeys(ctx, card.pane, key); err != nil {
			return err
		}
		if err := codexPause(ctx); err != nil {
			return err
		}
	}
	return refusal(proto.CodexAnswerBusy, "The native choice could not be selected safely.", nil)
}

func codexPause(ctx context.Context) error {
	timer := time.NewTimer(codexStep)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
