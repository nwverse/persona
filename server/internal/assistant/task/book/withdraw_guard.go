package book

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/ownerwait"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistant/task/lifecycleapi"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// WithdrawalFacts is where a review reads what its task waits for.
type WithdrawalFacts struct {
	ownerStep func(context.Context, Todo) (string, error)
	ask       func(todoID string) (ask acceptance.Ask, readable, ok bool)
	pending   func() []proto.Interaction
	decisions taskapp.DeliveryDecisionLister
}

// NewWithdrawalFacts reads the owner_step a planned task declared, the stored round (acceptance.Book.Read), the cards
// still out and the owner's decisions; decisions is nil without a store.
func NewWithdrawalFacts(ownerStep func(context.Context, Todo) (string, error), ask func(string) (acceptance.Ask, bool, bool),
	pending func() []proto.Interaction, decisions taskapp.DeliveryDecisionLister,
) WithdrawalFacts {
	return WithdrawalFacts{ownerStep: ownerStep, ask: ask, pending: pending, decisions: decisions}
}

// Withdrawal is a task_review withdraw_needs_user under way. Nil: the review withdraws nothing, and every method lets
// it through.
type Withdrawal struct {
	facts    WithdrawalFacts
	decision string
	task     Todo
	asks     []assistantwire.PendingOwnerAsk // the owner-only ones, as last read
}

// BeginWithdrawal checks who withdraws t's ask and that the owner answered what only they can settle
// (taskapp.OwnerOnlyAsks), decision being the answer the caller names.
func BeginWithdrawal(ctx context.Context, withdraw bool, t Todo, self string, isMain bool, decision string, facts WithdrawalFacts) (*Withdrawal, error) {
	if !withdraw {
		if decision != "" {
			return nil, errors.New("owner_withdraw_decision_id requires accepted with withdraw_needs_user")
		}
		return nil, nil
	}
	if err := WithdrawNeedsUserError(t, self, isMain); err != nil {
		return nil, err
	}
	w := &Withdrawal{facts: facts, decision: strings.TrimSpace(decision)}
	return w, w.Recheck(ctx, t)
}

// WithdrawNeedsUserError refuses a withdrawal by anyone but t's supervisor or the main conversation, and one of a task
// that waits for nothing.
func WithdrawNeedsUserError(t Todo, self string, isMain bool) error {
	v := t.Supervision
	return taskapp.WithdrawNeedsUserError(t.ID, v != nil, isMain, v.supervisor(), self, t.DoneAt != nil, v.StateOf(t), v != nil && v.Waits != nil)
}

// Recheck checks t as it is now: its ask may have been replaced since the last check. What cannot be read refuses.
func (w *Withdrawal) Recheck(ctx context.Context, t Todo) error {
	if w == nil {
		return nil
	}
	ask, readable, _ := w.facts.ask(t.ID)
	if !readable {
		return fmt.Errorf("task %s: the owner's asks could not be read, so they stay with the owner; retry", t.ID)
	}
	step, err := w.facts.ownerStep(ctx, t)
	if err != nil {
		return err
	}
	w.task, w.asks = t, taskapp.OwnerOnlyAsks(append(t.Supervision.ownerAsks(t, ask), taskapp.PendingCardAsks(t.ID, w.facts.pending())...), step)
	if len(w.asks) == 0 {
		return nil
	}
	if w.facts.decisions == nil || w.decision == "" {
		return w.check(nil, nil)
	}
	return w.check(w.facts.decisions.ListTodoDecisions(ctx, t.ID, false))
}

// TxCheck adds the last check to prev. It reads the decisions in the transaction that writes the review and holds the
// to-do's row, which superseding a decision needs too, so an answer the owner took back cannot slip in between.
func (w *Withdrawal) TxCheck(prev func(context.Context, db.TodoReviewReads) error) func(context.Context, db.TodoReviewReads) error {
	if w == nil {
		return prev
	}
	return lifecycleapi.ChainReviewTxCheck(prev, func(ctx context.Context, reads db.TodoReviewReads) error {
		if len(w.asks) == 0 {
			return nil
		}
		return w.check(reads.TodoDecisionsForReview(ctx, w.task.ID))
	})
}

// Guard is guard with TxCheck, for a withdrawal that leaves the task open for the owner's Pass.
func (w *Withdrawal) Guard(guard *db.TodoReviewGuard) *db.TodoReviewGuard {
	if w == nil {
		return guard
	}
	var g db.TodoReviewGuard
	if guard != nil {
		g = *guard
	}
	g.CheckTx = w.TxCheck(g.CheckTx)
	return &g
}

func (w *Withdrawal) check(rows []db.TodoDecisionRow, err error) error {
	if err != nil {
		return fmt.Errorf("task %s: the owner's decisions could not be read, so its ask stays with them; retry: %w", w.task.ID, err)
	}
	return taskapp.WithdrawalDecisionError(rows, w.task.ID, w.decision, w.task.CreatedAt, w.task.ReopenedAt, w.asks)
}

// RegisterOwnerCard makes an ask_user card the task's owner wait and reports whether the ledger changed. When another
// wait or a needs_user came first, an owner-only card is held with it, because the card can expire unanswered.
func (v *Supervision) RegisterOwnerCard(ix proto.Interaction, reason string, now time.Time) bool {
	card := taskapp.CardAsk(ix)
	card.At = now
	if work, ok := ownerwait.RegisterDecision(v.Waits != nil, v.State, v.UpdatedAt, now, ix.ID); ok {
		v.Waits = &OwnerWait{Work: work, At: now, Reason: ownerwait.ClipReason(reason), InteractionID: ix.ID, DecisionClass: card.Class, Round: card.Round}
		return true
	}
	if ix.ID == "" || !taskapp.OwnerOnly(card.Class) {
		return false
	}
	if v.Waits != nil {
		if v.Waits.InteractionID == ix.ID {
			return false
		}
		v.Waits.HeldAsks = append(slices.Clone(v.Waits.HeldAsks), card)
		return true
	}
	if n := len(v.Reviews); n > 0 && v.State == ReviewNeedsUser && v.Reviews[n-1].Verdict == ReviewNeedsUser {
		v.Reviews[n-1].HeldAsks = append(slices.Clone(v.Reviews[n-1].HeldAsks), card)
		return true
	}
	return false
}

// AnswerOwnerCard ends what card ix asked once r answers it, and reports whether it did. The other owner-only asks
// stay: the next of them becomes the task's wait. A card can be held by the latest review and by the wait at once.
func (v *Supervision) AnswerOwnerCard(ix proto.Interaction, r proto.Resolution) bool {
	answered := func(a assistantwire.PendingOwnerAsk) bool { return ownerwait.MatchesAnswer(a.Card, ix, r) }
	ended := false
	if n := len(v.Reviews); n > 0 && slices.ContainsFunc(v.Reviews[n-1].HeldAsks, answered) {
		v.Reviews[n-1].HeldAsks, ended = slices.DeleteFunc(slices.Clone(v.Reviews[n-1].HeldAsks), answered), true
	}
	w := v.Waits
	switch {
	case w == nil:
	case ownerwait.MatchesAnswer(w.InteractionID, ix, r):
		v.Waits, ended = waitFor(slices.DeleteFunc(slices.Clone(w.HeldAsks), answered), w.Work), true
	case slices.ContainsFunc(w.HeldAsks, answered):
		w.HeldAsks, ended = slices.DeleteFunc(slices.Clone(w.HeldAsks), answered), true
	}
	return ended
}

// KeepHeldAsks makes what the latest needs_user review held the task's wait, for a write that ends the review's own ask
// because it was settled.
func (v *Supervision) KeepHeldAsks() {
	n := len(v.Reviews)
	if n == 0 || v.Reviews[n-1].Verdict != ReviewNeedsUser || len(v.Reviews[n-1].HeldAsks) == 0 {
		return
	}
	r := &v.Reviews[n-1]
	if v.Waits == nil {
		v.Waits = waitFor(r.HeldAsks, r.At)
	} else {
		v.Waits.HeldAsks = append(slices.Clone(v.Waits.HeldAsks), r.HeldAsks...)
	}
	r.HeldAsks = nil
}

// waitFor is the wait for asks: a card first, since its answer ends the wait. Nil without any.
func waitFor(asks []assistantwire.PendingOwnerAsk, work time.Time) *OwnerWait {
	if len(asks) == 0 {
		return nil
	}
	i := max(slices.IndexFunc(asks, func(a assistantwire.PendingOwnerAsk) bool { return a.Card != "" }), 0)
	a := asks[i]
	return &OwnerWait{Work: work, At: a.At, Round: a.Round, Reason: ownerwait.ClipReason(taskapp.AskWords(a)), InteractionID: a.Card,
		DecisionClass: a.Class, HeldAsks: slices.Delete(slices.Clone(asks), i, i+1)}
}

// RaisedAsk is the ask a review puts to the owner, checked against the ones it would replace.
type RaisedAsk struct {
	class proto.DecisionClass
	words []string
	step  string
	rows  []db.TodoDecisionRow
}

// RaiseOwnerAsk checks that a needs_user review of t leaves the owner's unsettled asks alone (Held). A rework is only
// prepared, because one past its rounds is written as a needs_user. words are how the review puts its question.
func RaiseOwnerAsk(ctx context.Context, t Todo, verdict, why string, reversible *bool, facts WithdrawalFacts, words ...string) (*RaisedAsk, error) {
	a := &RaisedAsk{class: taskapp.AskClass(why, reversible), words: words}
	v := t.Supervision
	if verdict != ReviewNeedsUser && verdict != ReviewRework || len(v.ownerAsks(t, acceptance.Ask{})) == 0 {
		return a, nil
	}
	var err error
	if a.step, err = facts.ownerStep(ctx, t); err != nil {
		return nil, err
	}
	if facts.decisions != nil {
		if a.rows, err = facts.decisions.ListTodoDecisions(ctx, t.ID, false); err != nil {
			return nil, fmt.Errorf("task %s: the owner's decisions could not be read, so its ask stays with them; retry: %w", t.ID, err)
		}
	}
	if verdict == ReviewNeedsUser {
		_, err = a.Held(t, v)
	}
	return a, err
}

// Held are the owner-only asks of t that a keeps on the ledger v. It refuses to replace a round the owner can still
// answer, and to replace any owner-only ask with one that settles none of them: the replaced card is dead, and the
// answer to the new one would close the task's wait. A card that is gone can only be asked again, so one ask may
// take up one of several and hold the rest. It takes up one at most: a single answer cannot settle two.
func (a *RaisedAsk) Held(t Todo, v *Supervision) ([]assistantwire.PendingOwnerAsk, error) {
	asks := slices.DeleteFunc(v.ownerAsks(t, acceptance.Ask{}), func(o assistantwire.PendingOwnerAsk) bool { return taskapp.AskWords(o) == "" })
	open := taskapp.OpenAsks(a.rows, t.ID, t.CreatedAt, t.ReopenedAt, taskapp.OwnerOnlyAsks(asks, a.step))
	held, givesWay := taskapp.HoldAsks(open, a.class, a.words, false), false
	ownRound := func(assistantwire.PendingOwnerAsk) bool { return false }
	if n := len(v.Reviews); n > 0 && v.StateOf(t) == ReviewNeedsUser && v.Reviews[n-1].Verdict == ReviewNeedsUser {
		r := v.Reviews[n-1]
		ownRound = func(o assistantwire.PendingOwnerAsk) bool { return o.Card == "" && o.Round.Equal(r.At) }
		sentBack := r.OwnerResponse != "" || !r.RecheckAt.IsZero() || !r.RestateAt.IsZero()
		// A recurring check only asks whether to change the supervisor's approach, so the supervisor's own question
		// may follow it. A round sent back by the owner or the hub is to be put again, in better words.
		if givesWay = r.By == roundbind.ReviewByScheduleCheck || sentBack && taskapp.OwnerOnly(a.class); givesWay {
			held = slices.DeleteFunc(held, ownRound)
		}
	}
	replaced := len(open) - len(held)
	if replaced > 1 {
		return nil, taskapp.MergedAsksError(t.ID, replaced)
	}
	for _, o := range held {
		if replaced == 0 && !givesWay || ownRound(o) {
			return nil, taskapp.ReplacedAskError(t.ID, o)
		}
	}
	return held, nil
}

// HoldOwnerAsks are the asks t's next needs_user review keeps with the owner when it is a task leader's, which goes to
// the leader's own supervisor and says no class.
func (v *Supervision) HoldOwnerAsks(t Todo) []assistantwire.PendingOwnerAsk {
	return taskapp.HoldAsks(v.ownerAsks(t, acceptance.Ask{}), "", nil, t.PlanID != "")
}

// Held are the asks a judge's wait keeps with the owner when it replaces w.
func (w *OwnerWait) Held(t Todo) []assistantwire.PendingOwnerAsk {
	return taskapp.HoldAsks(w.ownerAsks(), "", nil, t.PlanID != "")
}

// OwnerOnly is w while it holds an ask only the owner can settle, for a write that would end any other wait.
func (w *OwnerWait) OwnerOnly() *OwnerWait {
	if len(taskapp.OwnerOnlyAsks(w.ownerAsks(), "")) == 0 {
		return nil
	}
	return w
}

// ownerAsks is everything the ledger has t waiting for the owner to settle. ask is the stored round: one at or after
// the review is that review's, asked when the round says.
func (v *Supervision) ownerAsks(t Todo, ask acceptance.Ask) []assistantwire.PendingOwnerAsk {
	if v == nil {
		return nil
	}
	var out []assistantwire.PendingOwnerAsk
	open := ask.IsDecision() && ask.AcceptedAt.IsZero() && ask.WithdrawnAt.IsZero()
	if n := len(v.Reviews); n > 0 && v.Reviews[n-1].Verdict == ReviewNeedsUser {
		out = append(out, v.Reviews[n-1].HeldAsks...) // they outlast the review's own ask (KeepHeldAsks)
	}
	round := assistantwire.PendingOwnerAsk{Class: taskapp.AskClass(ask.WhyOwner, nil), At: ask.AskedAt, Round: ask.AskedAt, Questions: []string{ask.Headline, ask.Reason}}
	if v.StateOf(t) == ReviewNeedsUser {
		var own assistantwire.PendingOwnerAsk
		if n := len(v.Reviews); n > 0 {
			r := v.Reviews[n-1]
			own = assistantwire.PendingOwnerAsk{At: r.At, Round: r.At}
			if r.Verdict == ReviewNeedsUser {
				own.Class, own.Questions = taskapp.AskClass(r.WhyOwner, r.Reversible), []string{r.Headline, r.Reason}
			}
		}
		if open && !ask.AskedAt.Before(own.At) {
			if !taskapp.OwnerOnly(own.Class) && round.Class.Valid() {
				own.Class = round.Class
			}
			own.At, own.Round, own.Questions, open = round.At, round.Round, append(own.Questions, round.Questions...), false
		}
		out = append(out, own)
	} else if open {
		out = append(out, round)
	}
	return append(out, v.Waits.ownerAsks()...)
}

func (w *OwnerWait) ownerAsks() []assistantwire.PendingOwnerAsk {
	if w == nil {
		return nil
	}
	return append([]assistantwire.PendingOwnerAsk{{Class: w.DecisionClass, At: w.At, Round: w.Round, Card: w.InteractionID, Questions: []string{w.Reason}}}, w.HeldAsks...)
}

func (v *Supervision) supervisor() string {
	if v == nil {
		return ""
	}
	return v.Supervisor
}
