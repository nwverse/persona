package book

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type withdrawRows struct {
	rows []db.TodoDecisionRow
	err  error
}

func (r withdrawRows) ListTodoDecisions(context.Context, string, bool) ([]db.TodoDecisionRow, error) {
	return r.rows, r.err
}

func (r withdrawRows) TodoDecisionsForReview(context.Context, string) ([]db.TodoDecisionRow, error) {
	return r.rows, r.err
}

func (withdrawRows) TodoRowForReview(context.Context, string) (db.TodoRow, bool, error) {
	return db.TodoRow{}, false, nil
}

func (withdrawRows) TodoSupervisionForReview(context.Context, string) (db.TodoSupervisionRow, bool, error) {
	return db.TodoSupervisionRow{}, false, nil
}

func withdrawFacts(rows withdrawRows, readable bool) WithdrawalFacts {
	return NewWithdrawalFacts(func(context.Context, Todo) (string, error) { return "", nil },
		func(string) (acceptance.Ask, bool, bool) { return acceptance.Ask{}, readable, false },
		func() []proto.Interaction { return nil }, rows)
}

func TestWithdrawalReadsTheDecisionAgainInTheWrite(t *testing.T) {
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	todo := Todo{ID: "t1", CreatedAt: at, Supervision: &Supervision{Supervisor: "conv1", Waits: &OwnerWait{At: at, Reason: "Buy it?", InteractionID: "ix_1", DecisionClass: proto.DecisionMoney}}}
	answer := db.TodoDecisionRow{ID: "dec", TodoID: "t1", Question: "Buy it?", Choice: "No", Source: db.DecisionCard, SourceMachine: "box", SourceSession: "w", SourceMessage: "ix_1", CreatedAt: at.Add(time.Second)}
	w, err := BeginWithdrawal(t.Context(), true, todo, "conv1", false, " dec ", withdrawFacts(withdrawRows{rows: []db.TodoDecisionRow{answer}}, true))
	if err != nil {
		t.Fatal(err)
	}
	taken := answer
	taken.SupersededBy = "dec2"
	unread, earlier := errors.New("connection lost"), errors.New("the review changed")
	for _, check := range []func(context.Context, db.TodoReviewReads) error{w.TxCheck(nil), w.Guard(nil).CheckTx, w.Guard(&db.TodoReviewGuard{}).CheckTx} {
		if err := check(t.Context(), withdrawRows{rows: []db.TodoDecisionRow{answer}}); err != nil {
			t.Fatal(err)
		}
		if err := check(t.Context(), withdrawRows{rows: []db.TodoDecisionRow{taken}}); err == nil || !strings.Contains(err.Error(), "does not name a current owner answer") {
			t.Fatalf("superseded before the write: %v", err)
		}
		if err := check(t.Context(), withdrawRows{err: unread}); !errors.Is(err, unread) {
			t.Fatalf("unreadable decisions: %v", err)
		}
	}
	if err := w.TxCheck(func(context.Context, db.TodoReviewReads) error { return earlier })(t.Context(), withdrawRows{rows: []db.TodoDecisionRow{answer}}); !errors.Is(err, earlier) {
		t.Fatalf("the check before it was dropped: %v", err)
	}
}

func TestReviewWithoutAWithdrawalIsNotChecked(t *testing.T) {
	w, err := BeginWithdrawal(t.Context(), false, Todo{}, "", false, "", WithdrawalFacts{})
	if w != nil || err != nil || w.Recheck(t.Context(), Todo{}) != nil || w.TxCheck(nil) != nil || w.Guard(nil) != nil {
		t.Fatalf("withdrawal = %v, %v", w, err)
	}
}

func TestUnreadableAsksAreNotTakenForNone(t *testing.T) {
	todo := Todo{ID: "t1", Supervision: &Supervision{Supervisor: "conv1", State: ReviewNeedsUser, Reviews: []TaskReview{{Verdict: ReviewNeedsUser, WhyOwner: "priority"}}}}
	if _, err := BeginWithdrawal(t.Context(), true, todo, "conv1", false, "", withdrawFacts(withdrawRows{}, true)); err != nil {
		t.Fatal(err)
	}
	if _, err := BeginWithdrawal(t.Context(), true, todo, "conv1", false, "", withdrawFacts(withdrawRows{}, false)); err == nil || !strings.Contains(err.Error(), "could not be read") {
		t.Fatalf("unreadable asks: %v", err)
	}
}

func TestRegisterOwnerCard(t *testing.T) {
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	card := func(id string, class proto.DecisionClass) proto.Interaction {
		return proto.Interaction{ID: id, ToolName: "ask_user", DecisionClass: class}
	}
	v := &Supervision{}
	for _, step := range []struct {
		card    proto.Interaction
		changed bool
		held    int
	}{
		{card("ix_1", proto.DecisionDirection), true, 0},
		{card("ix_2", proto.DecisionMoney), true, 1},
		{card("ix_3", proto.DecisionOwnerKnows), false, 1},
		{card("ix_4", proto.DecisionOutward), true, 2},
	} {
		if got := v.RegisterOwnerCard(step.card, "Which?", now); got != step.changed || v.Waits.InteractionID != "ix_1" || len(v.Waits.HeldAsks) != step.held {
			t.Fatalf("%s: changed=%v wait=%+v", step.card.ID, got, v.Waits)
		}
	}
	asked := &Supervision{State: ReviewNeedsUser, Reviews: []TaskReview{{Verdict: ReviewNeedsUser, WhyOwner: "priority"}}}
	if !asked.RegisterOwnerCard(card("ix_5", proto.DecisionMoney), "Buy it?", now) || asked.Waits != nil || len(asked.Reviews[0].HeldAsks) != 1 {
		t.Fatalf("a card sent out during a needs_user: %+v", asked)
	}
	if (&OwnerWait{DecisionClass: proto.DecisionDirection}).OwnerOnly() != nil || v.Waits.OwnerOnly() != v.Waits {
		t.Fatal("only a wait with an owner-only ask outlasts a write that ends waits")
	}
}

func TestAnsweredCardLeavesTheOthersWithTheOwner(t *testing.T) {
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	card := func(id, question string, class proto.DecisionClass) proto.Interaction {
		return proto.Interaction{ID: id, ToolName: "ask_user", DecisionClass: class, CreatedAt: now, Questions: []proto.Question{{Question: question}}}
	}
	main, send, erase := card("ix_main", "Buy it?", proto.DecisionMoney), card("ix_send", "Send it?", proto.DecisionOutward), card("ix_erase", "Erase it?", proto.DecisionIrreversible)
	yes := proto.Resolution{Answers: map[string]string{"q": "Yes"}}
	waiting := func() *Supervision {
		v := &Supervision{}
		for _, ix := range []proto.Interaction{main, send, erase} {
			v.RegisterOwnerCard(ix, ix.Questions[0].Question, now)
		}
		return v
	}

	v := waiting()
	if v.AnswerOwnerCard(main, proto.Resolution{Dismiss: true}) || v.AnswerOwnerCard(card("ix_other", "Buy it?", proto.DecisionMoney), yes) {
		t.Fatalf("a dismissal or another card ended the wait: %+v", v.Waits)
	}
	if !v.AnswerOwnerCard(main, yes) || v.Waits == nil || v.Waits.InteractionID != "ix_send" || v.Waits.DecisionClass != proto.DecisionOutward ||
		v.Waits.Reason != "Send it?" || !v.Waits.Round.Equal(now) || len(v.Waits.HeldAsks) != 1 || v.Waits.HeldAsks[0].Card != "ix_erase" {
		t.Fatalf("after the main card: %+v", v.Waits)
	}
	if !v.AnswerOwnerCard(send, yes) || v.Waits == nil || v.Waits.InteractionID != "ix_erase" || len(v.Waits.HeldAsks) != 0 {
		t.Fatalf("after the second card: %+v", v.Waits)
	}
	if !v.AnswerOwnerCard(erase, yes) || v.Waits != nil {
		t.Fatalf("after the last card: %+v", v.Waits)
	}

	v = waiting()
	if !v.AnswerOwnerCard(send, yes) || v.Waits.InteractionID != "ix_main" || len(v.Waits.HeldAsks) != 1 || v.Waits.HeldAsks[0].Card != "ix_erase" {
		t.Fatalf("a held card answered first: %+v", v.Waits)
	}

	v = &Supervision{State: ReviewNeedsUser, Reviews: []TaskReview{{At: now, Verdict: ReviewNeedsUser, WhyOwner: "priority"}}}
	v.RegisterOwnerCard(send, "Send it?", now)
	v.RegisterOwnerCard(erase, "Erase it?", now)
	if !v.AnswerOwnerCard(send, yes) || v.Waits != nil || len(v.Reviews[0].HeldAsks) != 1 {
		t.Fatalf("a card held by a review: %+v", v)
	}
	v.KeepHeldAsks()
	if v.Waits == nil || v.Waits.InteractionID != "ix_erase" || len(v.Reviews[0].HeldAsks) != 0 {
		t.Fatalf("once the review's own ask is settled: %+v", v)
	}
	v.Reviews[0].HeldAsks = []assistantwire.PendingOwnerAsk{{Class: proto.DecisionOutward, Card: "ix_send"}}
	v.KeepHeldAsks()
	if v.Waits.InteractionID != "ix_erase" || len(v.Waits.HeldAsks) != 1 || len(v.Reviews[0].HeldAsks) != 0 {
		t.Fatalf("beside another wait: %+v", v)
	}
	v.Reviews[0].HeldAsks = slices.Clone(v.Waits.HeldAsks) // a leader's review copies what the wait still has
	if !v.AnswerOwnerCard(send, yes) || v.Waits.InteractionID != "ix_erase" || len(v.Waits.HeldAsks) != 0 || len(v.Reviews[0].HeldAsks) != 0 {
		t.Fatalf("a card held twice: %+v", v)
	}
}

func TestRaisedAskLeavesUnsettledAsksAlone(t *testing.T) {
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	asked := at.Add(time.Hour)
	outward := assistantwire.PendingOwnerAsk{Class: proto.DecisionOutward, At: asked, Round: asked, Card: "ix_send", Questions: []string{"Send it?"}}
	review := func(change func(*TaskReview)) *Supervision {
		r := TaskReview{At: asked, Verdict: ReviewNeedsUser, WhyOwner: "irreversible", Headline: "Erase it?"}
		if change != nil {
			change(&r)
		}
		return &Supervision{State: ReviewNeedsUser, Reviews: []TaskReview{r}}
	}
	gone := func() *Supervision {
		return &Supervision{Waits: &OwnerWait{At: asked, Round: asked, Reason: "Buy it?", InteractionID: "ix_buy", DecisionClass: proto.DecisionMoney, HeldAsks: []assistantwire.PendingOwnerAsk{outward}}}
	}
	answer := func(card string) db.TodoDecisionRow {
		return db.TodoDecisionRow{ID: "dec_" + card, TodoID: "t1", Question: "Q", Choice: "No", Source: db.DecisionCard, SourceMachine: "box", SourceSession: "w", SourceMessage: card, CreatedAt: asked.Add(time.Second)}
	}
	refusals := map[string]string{"refused": "wait for the owner's answer first", "merged": "one answer cannot settle them all"}
	for _, tc := range []struct {
		name  string
		v     *Supervision
		why   string
		title string
		words string
		rows  []db.TodoDecisionRow
		held  string // the cards still held, or a key of refusals
	}{
		{name: "a low question", v: review(nil), why: "priority", words: "Which first?", held: "refused"},
		{name: "the same question called low", v: review(nil), why: "priority", words: "Erase it?", held: "refused"},
		{name: "another owner-only question", v: review(nil), why: "irreversible", words: "Erase the backup?", held: "refused"},
		{name: "the same question", v: review(nil), why: "irreversible", words: "Erase it?"},
		{name: "an answered round", v: review(nil), why: "priority", words: "Which first?", rows: []db.TodoDecisionRow{answer("todo:decision@" + asked.Format(time.RFC3339Nano))}},
		{name: "a low round", v: review(func(r *TaskReview) { r.WhyOwner = "priority" }), why: "acceptance", words: "Good enough?"},
		{name: "a round sent back, asked in other words", v: review(func(r *TaskReview) { r.OwnerResponse = "explain_first" }), why: "irreversible", words: "Erase the old copy?"},
		{name: "a round sent back, now called low", v: review(func(r *TaskReview) { r.OwnerResponse = "explain_first" }), why: "priority", words: "Which first?", held: "refused"},
		{name: "a round to restate keeps its held card", v: review(func(r *TaskReview) { r.RestateAt = asked; r.HeldAsks = []assistantwire.PendingOwnerAsk{outward} }),
			why: "irreversible", words: "Erase the old copy?", held: "ix_send"},
		{name: "a recurring check's round", v: review(func(r *TaskReview) { r.By = roundbind.ReviewByScheduleCheck }), why: "priority", words: "Which first?"},
		{name: "a recurring check's round keeps its held card", v: review(func(r *TaskReview) {
			r.By, r.HeldAsks = roundbind.ReviewByScheduleCheck, []assistantwire.PendingOwnerAsk{outward}
		}), why: "priority", words: "Which first?", held: "ix_send"},
		{name: "a low question beside held cards", v: gone(), why: "priority", words: "Which first?", held: "refused"},
		{name: "one card's question put again holds the other", v: gone(), why: "visible_to_others", words: "Send it?", held: "ix_buy"},
		{name: "one card answered, the other put again", v: gone(), why: "irreversible", words: "Buy it?", rows: []db.TodoDecisionRow{answer("ix_send")}},
		{name: "one card answered, a low question", v: gone(), why: "priority", words: "Which first?", rows: []db.TodoDecisionRow{answer("ix_send")}, held: "refused"},
		{name: "both cards answered", v: gone(), why: "priority", words: "Which first?", rows: []db.TodoDecisionRow{answer("ix_send"), answer("ix_buy")}},
		{name: "both cards' questions at once", v: gone(), why: "irreversible", title: "Buy it?", words: "Send it?", held: "merged"},
		{name: "both questions, one card answered", v: gone(), why: "irreversible", title: "Buy it?", words: "Send it?", rows: []db.TodoDecisionRow{answer("ix_send")}},
		{name: "one question on two cards", v: &Supervision{Waits: &OwnerWait{At: asked, Round: asked, Reason: "Send it?", InteractionID: "ix_mail", DecisionClass: proto.DecisionOutward,
			HeldAsks: []assistantwire.PendingOwnerAsk{outward}}}, why: "visible_to_others", words: "Send it?", held: "merged"},
		{name: "the round's question and its held card's", v: review(func(r *TaskReview) { r.HeldAsks = []assistantwire.PendingOwnerAsk{outward} }),
			why: "irreversible", title: "Erase it?", words: "Send it?", held: "merged"},
		{name: "a round sent back, asked in its held card's words", v: review(func(r *TaskReview) { r.RestateAt = asked; r.HeldAsks = []assistantwire.PendingOwnerAsk{outward} }),
			why: "irreversible", words: "Send it?", held: "merged"},
		{name: "nothing waits", v: &Supervision{}, why: "priority", words: "Which first?"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			todo := Todo{ID: "t1", CreatedAt: at, Supervision: tc.v}
			facts := withdrawFacts(withdrawRows{rows: tc.rows}, true)
			refusal, refuses := refusals[tc.held]
			refused := func(err error) bool { return err != nil && strings.Contains(err.Error(), refusal) }
			if _, err := RaiseOwnerAsk(t.Context(), todo, ReviewNeedsUser, tc.why, nil, facts, tc.title, tc.words); (err != nil) != refuses || refuses && !refused(err) {
				t.Fatalf("raised: %v, want %q", err, tc.held)
			}
			// A rework past its rounds only turns into a needs_user in the write.
			rework, err := RaiseOwnerAsk(t.Context(), todo, ReviewRework, tc.why, nil, facts, tc.title, tc.words)
			if err != nil {
				t.Fatal(err)
			}
			held, err := rework.Held(todo, tc.v)
			var cards []string
			for _, a := range held {
				cards = append(cards, a.Card)
			}
			if got := strings.Join(cards, ","); refuses && !refused(err) || !refuses && (err != nil || got != tc.held) {
				t.Fatalf("held %q (%v), want %q", got, err, tc.held)
			}
		})
	}
	unread := errors.New("connection lost")
	if _, err := RaiseOwnerAsk(t.Context(), Todo{ID: "t1", Supervision: review(nil)}, ReviewNeedsUser, "priority", nil, withdrawFacts(withdrawRows{err: unread}, true)); !errors.Is(err, unread) {
		t.Fatalf("decisions that cannot be read: %v", err)
	}
}
