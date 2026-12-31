package integration_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

const withdrawTodo = "todo_withdraw_guard"

// withdrawRaceStore runs a concurrent writer: afterList once the decisions were read, onCommit when the write that ends
// the review begins. Like the database, it runs the write's CheckTx first.
type withdrawRaceStore struct {
	*dispositionTestStore
	afterList, onCommit func()
}

func (s *withdrawRaceStore) ListTodoDecisions(ctx context.Context, id string, all bool) ([]db.TodoDecisionRow, error) {
	rows, err := s.dispositionTestStore.ListTodoDecisions(ctx, id, all)
	if s.afterList != nil {
		s.afterList()
	}
	return rows, err
}

func (s *withdrawRaceStore) ReviewTodo(ctx context.Context, id, reason string, accepted bool, at time.Time, review *db.TodoSupervisionRow,
	notice *db.FeedRow, expected db.TodoReviewGuard, guard func() error,
) (*db.TodoRow, bool, error) {
	if s.onCommit != nil {
		s.onCommit()
	}
	return s.dispositionTestStore.ReviewTodo(ctx, id, reason, accepted, at, review, notice, expected, guard)
}

func (s *withdrawRaceStore) PutTodoSupervision(ctx context.Context, row db.TodoSupervisionRow) error {
	if s.onCommit != nil {
		s.onCommit()
	}
	if g := row.StateGuard.Delivery; g != nil && g.CheckTx != nil {
		if err := g.CheckTx(ctx, dispositionReviewTxReads{s.dispositionTestStore}); err != nil {
			return err
		}
	}
	return s.dispositionTestStore.PutTodoSupervision(ctx, row)
}

func newWithdrawFixture(t *testing.T, row db.TodoRow, waits string) *dispositionFixture {
	t.Helper()
	fx := newDispositionFixture(t)
	row.ID, row.Title, row.Origin = withdrawTodo, "Clean up storage", "conv1"
	sup := &db.TodoSupervisionRow{TodoID: withdrawTodo, Supervisor: "conv1", State: "pending_review"}
	if waits != "" {
		sup.State, sup.Waits = "", json.RawMessage(waits)
	}
	fx.seedTodo(row, sup)
	return fx
}

func raiseOwnerReview(t *testing.T, fx *dispositionFixture, why string, extra map[string]any) {
	t.Helper()
	args := ownerReview(withdrawTodo)
	args["why_owner"] = why
	for k, v := range extra {
		args[k] = v
	}
	if res := fx.tool("conv1", "task_review", args); res.IsError {
		t.Fatal(toolResultText(res))
	}
}

func withdraw(fx *dispositionFixture, decision string) (string, bool) {
	args := map[string]any{"todo_id": withdrawTodo, "verdict": "accepted", "withdraw_needs_user": true, "note": "The supervisor settled it."}
	if decision != "" {
		args["owner_withdraw_decision_id"] = decision
	}
	res := fx.tool("conv1", "task_review", args)
	return toolResultText(res), !res.IsError
}

func requireWithdrawal(t *testing.T, fx *dispositionFixture, decision, refusal string) {
	t.Helper()
	text, ok := withdraw(fx, decision)
	row, err := fx.store.GetTodo(t.Context(), withdrawTodo)
	if err != nil {
		t.Fatal(err)
	}
	if refusal == "" {
		if !ok || row.DoneAt == nil {
			t.Fatalf("withdrawal with %q: ok=%v done=%v: %s", decision, ok, row.DoneAt, text)
		}
		return
	}
	if ok || row.DoneAt != nil || !strings.Contains(text, refusal) {
		t.Fatalf("withdrawal with %q: ok=%v done=%v, want a refusal saying %q: %s", decision, ok, row.DoneAt, refusal, text)
	}
}

// askedRound is the instant the open round was asked, as the hub stored it.
func askedRound(t *testing.T, fx *dispositionFixture) time.Time {
	t.Helper()
	raw, _, _ := fx.readAsk(withdrawTodo)
	at, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

// recordDecision records the owner's press on the card of the round asked at asked, a second later.
func recordDecision(t *testing.T, fx *dispositionFixture, id string, asked time.Time, change func(*db.TodoDecisionRow)) {
	t.Helper()
	round := "todo:decision@" + asked.Format(time.RFC3339Nano)
	d := db.TodoDecisionRow{ID: id, TodoID: withdrawTodo, Question: "Pick approach", Choice: "Option B", Source: db.DecisionCard,
		SourceMachine: "box", SourceSession: "worker", SourceMessage: round, AskID: round, CreatedAt: asked.Add(time.Second)}
	if change != nil {
		change(&d)
	}
	if _, err := fx.store.InsertTodoDecision(t.Context(), d); err != nil {
		t.Fatal(err)
	}
}

func TestOwnerOnlyReviewIsNotWithdrawnWithoutTheOwner(t *testing.T) {
	for why, class := range map[string]string{"irreversible": "(irreversible)", "visible_to_others": "(outward)"} {
		t.Run(why, func(t *testing.T) {
			fx := newWithdrawFixture(t, db.TodoRow{}, "")
			raiseOwnerReview(t, fx, why, nil)
			asked := askedRound(t, fx)
			requireWithdrawal(t, fx, "", class)
			requireWithdrawal(t, fx, "", "needs owner_withdraw_decision_id")

			recordDecision(t, fx, "dec_before", asked, func(d *db.TodoDecisionRow) { d.CreatedAt = asked.Add(-time.Second) })
			recordDecision(t, fx, "dec_earlier_round", asked.Add(-time.Minute), func(d *db.TodoDecisionRow) { d.CreatedAt = asked.Add(time.Second) })
			recordDecision(t, fx, "dec_other_card", asked, func(d *db.TodoDecisionRow) { d.SourceMessage, d.AskID = "ix_other", "" })
			recordDecision(t, fx, "dec_note", asked, func(d *db.TodoDecisionRow) { d.Source = db.DecisionAgent })
			recordDecision(t, fx, "dec_other_task", asked, func(d *db.TodoDecisionRow) { d.TodoID = "todo_other" })
			for _, id := range []string{"dec_forged", "dec_before", "dec_earlier_round", "dec_other_card", "dec_note", "dec_other_task"} {
				requireWithdrawal(t, fx, id, "does not name a current owner answer")
			}
			if _, _, open := fx.readAsk(withdrawTodo); !open {
				t.Fatal("a refused withdrawal ended the owner's card")
			}

			recordDecision(t, fx, "dec_owner", asked, nil)
			requireWithdrawal(t, fx, "dec_owner", "")
		})
	}
}

func TestAnswerBoundToTheAskRoundAllowsWithdrawal(t *testing.T) {
	fx := newWithdrawFixture(t, db.TodoRow{}, "")
	raiseOwnerReview(t, fx, "irreversible", nil)
	recordDecision(t, fx, "dec_round", askedRound(t, fx), func(d *db.TodoDecisionRow) {
		d.Source, d.SourceMachine, d.SourceSession, d.SourceMessage, d.Question = db.DecisionManual, "", "", "", "shortened"
	})
	requireWithdrawal(t, fx, "dec_round", "")
}

const keptWithOwner = "wait for the owner's answer first"

// lowRestatement is another question, which the supervisor could settle alone.
func lowRestatement() map[string]any {
	return map[string]any{"headline": "Choose the cleanup order", "new_context": "The order matters now", "recommend": "Old first",
		"options": []map[string]string{{"label": "Old first", "leads_to": "Starts with the oldest"}, {"label": "Large first", "leads_to": "Starts with the largest"}}}
}

func requireReviewRefused(t *testing.T, fx *dispositionFixture, why string, extra map[string]any) {
	t.Helper()
	requireReviewRefusedWith(t, fx, why, keptWithOwner, extra)
}

func requireReviewRefusedWith(t *testing.T, fx *dispositionFixture, why, refusal string, extra map[string]any) {
	t.Helper()
	args := ownerReview(withdrawTodo)
	args["why_owner"] = why
	maps.Copy(args, extra)
	before := fx.store.sups[withdrawTodo]
	if res := fx.tool("conv1", "task_review", args); !res.IsError || !strings.Contains(toolResultText(res), refusal) {
		t.Fatalf("a needs_user in place of an owner-only ask: %s", toolResultText(res))
	}
	if after := fx.store.sups[withdrawTodo]; after.State != before.State || string(after.Reviews) != string(before.Reviews) || string(after.Waits) != string(before.Waits) {
		t.Fatalf("a refused needs_user changed the ledger: %+v, was %+v", after, before)
	}
}

func answerRound(t *testing.T, fx *dispositionFixture, option string) {
	t.Helper()
	asked, _, _ := fx.readAsk(withdrawTodo)
	if code, raw := fx.httpJSON(http.MethodPost, "/api/v1/tasks/"+withdrawTodo+"/accept", map[string]any{"asked_at": asked, "option": option}); code != http.StatusOK {
		t.Fatalf("answer: %d %s", code, raw)
	}
}

func TestOwnerOnlyAskIsNotReplacedUnanswered(t *testing.T) {
	fx := newWithdrawFixture(t, db.TodoRow{}, "")
	raiseOwnerReview(t, fx, "irreversible", nil)
	first := askedRound(t, fx)
	requireReviewRefused(t, fx, "priority", lowRestatement())
	requireReviewRefused(t, fx, "irreversible", lowRestatement()) // the same class, another decision
	if _, _, open := fx.readAsk(withdrawTodo); !open || !askedRound(t, fx).Equal(first) {
		t.Fatal("the first round is no longer the one the owner answers")
	}
	requireWithdrawal(t, fx, "", "(irreversible)")

	// The owner answers the first round itself; only then does the low question go out, and it is free to withdraw.
	answerRound(t, fx, "Option B")
	rows, err := fx.store.ListTodoDecisions(t.Context(), withdrawTodo, false)
	if err != nil || len(rows) != 1 || rows[0].Choice != "Option B" {
		t.Fatalf("the owner's answer = %+v, %v", rows, err)
	}
	raiseOwnerReview(t, fx, "priority", lowRestatement())
	requireWithdrawal(t, fx, "", "")

	// Low asks replace each other as before.
	fx = newWithdrawFixture(t, db.TodoRow{}, "")
	raiseOwnerReview(t, fx, "acceptance", nil)
	raiseOwnerReview(t, fx, "priority", lowRestatement())
	requireWithdrawal(t, fx, "", "")
}

func TestReviewDoesNotReplaceACardWait(t *testing.T) {
	at := time.Now().UTC()
	fx := newWithdrawFixture(t, db.TodoRow{}, `{"at":"`+at.Format(time.RFC3339Nano)+`","reason":"Buy it?","interaction_id":"ix_gone","decision_class":"money"}`)
	requireReviewRefused(t, fx, "priority", nil)
	requireWithdrawal(t, fx, "", "(money)")
	// The card is gone, so the same question may go out again. The answer to the new round settles it.
	raiseOwnerReview(t, fx, "irreversible", map[string]any{"headline": "Buy it?"})
	requireWithdrawal(t, fx, "", "(irreversible)")
	recordDecision(t, fx, "dec_again", askedRound(t, fx), nil)
	requireWithdrawal(t, fx, "dec_again", "")
}

type heldAsk struct {
	Card string `json:"interaction_id"`
}

// ownerWait is the task's wait as the ledger stores it.
type ownerWait struct {
	Card string    `json:"interaction_id"`
	Held []heldAsk `json:"held_asks"`
}

func storedWait(t *testing.T, fx *dispositionFixture) ownerWait {
	t.Helper()
	var w ownerWait
	if raw := fx.store.sups[withdrawTodo].Waits; len(raw) > 0 {
		if err := json.Unmarshal(raw, &w); err != nil {
			t.Fatal(err)
		}
	}
	return w
}

// askCards sends the owner two owner-only cards of the task, in one ledger, and returns their ids.
func askCards(t *testing.T, fx *dispositionFixture) (first, second string) {
	t.Helper()
	if err := fx.store.PutTodoSupervision(t.Context(), db.TodoSupervisionRow{TodoID: withdrawTodo, Supervisor: "conv1"}); err != nil {
		t.Fatal(err)
	}
	for _, question := range []string{"Send the summary to the team?", "Publish the release page?"} {
		ask := ownerAsk(withdrawTodo)
		ask["why_owner"], ask["new_context"] = "visible_to_others", "New facts: "+question
		ask["questions"] = []map[string]any{{"question": question, "recommend": "Yes", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}}}}
		if res := fx.tool("conv1", "ask_user", ask); res.IsError {
			t.Fatal(toolResultText(res))
		}
	}
	w := storedWait(t, fx)
	if w.Card == "" || len(w.Held) != 1 || w.Held[0].Card == "" {
		t.Fatalf("two cards out, the ledger has %+v", w)
	}
	return w.Card, w.Held[0].Card
}

// pressCard is the owner answering a card that is still out. It returns the decision recorded for it.
func pressCard(t *testing.T, fx *dispositionFixture, card, question string) string {
	t.Helper()
	answer, _ := json.Marshal(proto.Resolution{Answers: map[string]string{question: "No"}})
	if res, err := fx.s.Action(t.Context(), assistant.Action{Op: "answer", InteractionID: card, Answer: answer}); err != nil || !res.OK {
		t.Fatalf("answer %s: %+v, %v", card, res, err)
	}
	rows, err := fx.store.ListTodoDecisions(t.Context(), withdrawTodo, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range rows {
		if d.SourceMessage == card {
			return d.ID
		}
	}
	t.Fatalf("no decision was recorded for %s: %+v", card, rows)
	return ""
}

func TestAnsweredCardLeavesTheOtherWithTheOwner(t *testing.T) {
	const sendIt, publish = "Send the summary to the team?", "Publish the release page?"
	t.Run("the main card first, the other gone unanswered", func(t *testing.T) {
		fx := newWithdrawFixture(t, db.TodoRow{}, "")
		first, second := askCards(t, fx)
		answered := pressCard(t, fx, first, sendIt)
		if w := storedWait(t, fx); w.Card != second || len(w.Held) != 0 {
			t.Fatalf("after the first answer the task waits for %+v, want %s", w, second)
		}
		// A server that starts again without the card, as after it expired, has only the ledger to go by.
		fx.s = newService(assistant.Options{Hub: fx.hub, Store: func() assistant.Store { return fx.store }, Logf: func(string, ...any) {}})
		requireWithdrawal(t, fx, "", "(outward)")
		requireWithdrawal(t, fx, answered, "does not name a current owner answer")
		requireReviewRefused(t, fx, "priority", lowRestatement())
		recordDecision(t, fx, "dec_second", time.Now().UTC(), func(d *db.TodoDecisionRow) { d.Question, d.SourceMessage, d.AskID = publish, second, "" })
		requireWithdrawal(t, fx, "dec_second", "")
	})
	t.Run("the other card first", func(t *testing.T) {
		fx := newWithdrawFixture(t, db.TodoRow{}, "")
		first, second := askCards(t, fx)
		pressCard(t, fx, second, publish)
		if w := storedWait(t, fx); w.Card != first || len(w.Held) != 0 {
			t.Fatalf("after the other answer the task waits for %+v, want %s", w, first)
		}
		requireWithdrawal(t, fx, "", "(outward)")
		pressCard(t, fx, first, sendIt)
		if raw := fx.store.sups[withdrawTodo].Waits; len(raw) != 0 && string(raw) != "null" {
			t.Fatalf("every card is answered, yet the task waits: %s", raw)
		}
	})
}

// A low round and an owner-only card can be open together: ending the round, by the owner's choice or by its default,
// settles nothing about the card.
func TestSettledRoundLeavesItsHeldCardWithTheOwner(t *testing.T) {
	fx := newWithdrawFixture(t, db.TodoRow{}, "")
	raiseOwnerReview(t, fx, "priority", nil)
	row := fx.store.sups[withdrawTodo]
	var reviews []map[string]any
	if err := json.Unmarshal(row.Reviews, &reviews); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	reviews[len(reviews)-1]["held_asks"] = []map[string]any{{"decision_class": "money", "at": at, "round": at, "interaction_id": "ix_buy", "questions": []string{"Buy it?"}}}
	row.Reviews, _ = json.Marshal(reviews)
	if err := fx.store.PutTodoSupervision(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	fx.s = newService(assistant.Options{Hub: fx.hub, Store: func() assistant.Store { return fx.store }, Logf: func(string, ...any) {}})
	answerRound(t, fx, "")
	if w := storedWait(t, fx); w.Card != "ix_buy" {
		t.Fatalf("after the round the task waits for %+v", w)
	}
	requireWithdrawal(t, fx, "", "(money)")
	recordDecision(t, fx, "dec_buy", at, func(d *db.TodoDecisionRow) { d.Question, d.SourceMessage, d.AskID = "Buy it?", "ix_buy", "" })
	requireWithdrawal(t, fx, "dec_buy", "")
}

func TestOneReviewPutsOneOwnerOnlyAskAgain(t *testing.T) {
	const merged = "one answer cannot settle them all"
	at := time.Now().UTC()
	stamp := at.Format(time.RFC3339Nano)
	waits := func(second string) string {
		return `{"at":"` + stamp + `","round":"` + stamp + `","reason":"Buy it?","interaction_id":"ix_a","decision_class":"money",` +
			`"held_asks":[{"decision_class":"outward","at":"` + stamp + `","round":"` + stamp + `","interaction_id":"ix_b","questions":["` + second + `"]}]}`
	}
	// Two cards that ask the same with other options: no words tell which of them a review means.
	fx := newWithdrawFixture(t, db.TodoRow{}, waits("Buy it?"))
	requireReviewRefusedWith(t, fx, "irreversible", merged, map[string]any{"headline": "Buy it?"})

	fx = newWithdrawFixture(t, db.TodoRow{}, waits("Send it?"))
	requireReviewRefusedWith(t, fx, "irreversible", merged, map[string]any{"headline": "Buy it?", "reason": "Send it?"})
	requireReviewRefusedWith(t, fx, "irreversible", merged, map[string]any{"headline": "Send it?", "reason": "Buy it?"})

	// One of them alone may go out again, and its answer settles it alone.
	raiseOwnerReview(t, fx, "irreversible", map[string]any{"headline": "Buy it?"})
	answerRound(t, fx, "Option B")
	if w := storedWait(t, fx); w.Card != "ix_b" || len(w.Held) != 0 {
		t.Fatalf("after the answer the task waits for %+v, want ix_b", w)
	}
	rows, err := fx.store.ListTodoDecisions(t.Context(), withdrawTodo, false)
	if err != nil || len(rows) != 1 {
		t.Fatalf("the owner's answer = %+v, %v", rows, err)
	}
	requireWithdrawal(t, fx, rows[0].ID, "does not name a current owner answer")
	recordDecision(t, fx, "dec_b", time.Now().UTC(), func(d *db.TodoDecisionRow) { d.Question, d.SourceMessage, d.AskID = "Send it?", "ix_b", "" })
	requireWithdrawal(t, fx, "dec_b", "")
}

func TestEachOwnerCardNeedsItsAnswer(t *testing.T) {
	at := time.Now().UTC()
	stamp := at.Format(time.RFC3339Nano)
	fx := newWithdrawFixture(t, db.TodoRow{}, `{"at":"`+stamp+`","reason":"Buy it?","interaction_id":"ix_a","decision_class":"money",`+
		`"held_asks":[{"decision_class":"outward","at":"`+stamp+`","interaction_id":"ix_b","questions":["Send it?"]}]}`)
	recordDecision(t, fx, "dec_a", at, func(d *db.TodoDecisionRow) { d.Question, d.SourceMessage, d.AskID = "Buy it?", "ix_a", "" })
	requireWithdrawal(t, fx, "dec_a", "has not answered another")
	recordDecision(t, fx, "dec_b", at, func(d *db.TodoDecisionRow) { d.Question, d.SourceMessage, d.AskID = "Send it?", "ix_b", "" })
	requireWithdrawal(t, fx, "dec_b", "")
}

func TestLowRiskReviewIsStillWithdrawnFreely(t *testing.T) {
	for _, why := range []string{"priority", "acceptance", "only_owner_knows"} {
		t.Run(why, func(t *testing.T) {
			fx := newWithdrawFixture(t, db.TodoRow{}, "")
			raiseOwnerReview(t, fx, why, nil)
			requireWithdrawal(t, fx, "", "")
		})
	}
	t.Run("reversible false", func(t *testing.T) {
		fx := newWithdrawFixture(t, db.TodoRow{}, "")
		raiseOwnerReview(t, fx, "priority", map[string]any{"deadline": "4h", "reversible": false})
		requireWithdrawal(t, fx, "", "(irreversible)")
	})
}

func TestOwnerCardWaitKeepsItsClass(t *testing.T) {
	for _, tc := range []struct{ name, key, value, refusal string }{
		{"spending", "owner_action", "spending", "(money)"},
		{"sign-in", "owner_action", "login", "(in_person)"},
		{"priority", "why_owner", "priority", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newWithdrawFixture(t, db.TodoRow{}, "")
			if err := fx.store.PutTodoSupervision(t.Context(), db.TodoSupervisionRow{TodoID: withdrawTodo, Supervisor: "conv1"}); err != nil {
				t.Fatal(err)
			}
			ask := ownerAsk(withdrawTodo)
			delete(ask, "why_owner")
			ask[tc.key] = tc.value
			if res := fx.tool("conv1", "ask_user", ask); res.IsError {
				t.Fatal(toolResultText(res))
			}
			requireWithdrawal(t, fx, "", tc.refusal)
		})
	}
	// The card can be gone while its wait still holds.
	at := time.Now().UTC()
	fx := newWithdrawFixture(t, db.TodoRow{}, `{"at":"`+at.Format(time.RFC3339Nano)+`","reason":"Buy it?","interaction_id":"ix_gone","decision_class":"money"}`)
	requireWithdrawal(t, fx, "", "(money)")
	recordDecision(t, fx, "dec_gone", at, func(d *db.TodoDecisionRow) { d.SourceMessage, d.AskID = "ix_gone", "" })
	requireWithdrawal(t, fx, "dec_gone", "")
}

func TestUnclassedWaitTakesThePlannedOwnerStep(t *testing.T) {
	for step, refusal := range map[string]string{"": "", "money": "(money)", "outward": "(outward)", "irreversible": "(irreversible)"} {
		t.Run("step "+step, func(t *testing.T) {
			now := time.Now().UTC()
			fx := newWithdrawFixture(t, db.TodoRow{PlanID: "plan_1"}, `{"at":"`+now.Format(time.RFC3339Nano)+`","reason":"The owner has to say"}`)
			tasks, _ := json.Marshal([]map[string]any{{"title": "Clean up storage", "todo_id": withdrawTodo, "owner_step": step, "owner_started": true}})
			if err := fx.store.CreateTaskPlan(t.Context(), db.TaskPlanRow{ID: "plan_1", Conversation: "conv1", State: "started", Tasks: tasks, CreatedAt: now, UpdatedAt: now}); err != nil {
				t.Fatal(err)
			}
			requireWithdrawal(t, fx, "", refusal)
		})
	}
}

func TestAnswerTakenBackMeanwhileStopsTheWithdrawal(t *testing.T) {
	for _, when := range []string{"after the first read", "after the last read", "after the last read, the owner still to pass the task"} {
		t.Run(when, func(t *testing.T) {
			fx := newWithdrawFixture(t, db.TodoRow{}, "")
			store := &withdrawRaceStore{dispositionTestStore: fx.store}
			if strings.Contains(when, "still to pass") {
				if err := fx.store.PutSetting(t.Context(), "assistant", json.RawMessage(`{"machine_id":"server","main":"conv1","tasks_kernel":true,"require_owner_acceptance":true}`)); err != nil {
					t.Fatal(err)
				}
			}
			fx.s = newService(assistant.Options{Hub: fx.hub, Store: func() assistant.Store { return store }, Logf: func(string, ...any) {}})
			raiseOwnerReview(t, fx, "irreversible", nil)
			recordDecision(t, fx, "dec_owner", askedRound(t, fx), nil)
			takeBack := func() {
				store.mu.Lock()
				defer store.mu.Unlock()
				for i := range store.decisions {
					store.decisions[i].SupersededBy = "dec_changed_mind"
				}
			}
			if when == "after the first read" {
				store.afterList = takeBack
			} else {
				store.onCommit = takeBack
			}
			requireWithdrawal(t, fx, "dec_owner", "does not name a current owner answer")
			if state := fx.store.sups[withdrawTodo].State; state != "needs_user" {
				t.Fatalf("the refused withdrawal left the ledger %q", state)
			}
		})
	}
}

func TestCardSentOutMeanwhileStopsTheWithdrawal(t *testing.T) {
	at := time.Now().UTC()
	fx := newWithdrawFixture(t, db.TodoRow{}, `{"at":"`+at.Format(time.RFC3339Nano)+`","reason":"Buy it?","interaction_id":"ix_a","decision_class":"money"}`)
	recordDecision(t, fx, "dec_a", at, func(d *db.TodoDecisionRow) { d.SourceMessage, d.AskID = "ix_a", "" })
	store := &withdrawRaceStore{dispositionTestStore: fx.store}
	fx.s = newService(assistant.Options{Hub: fx.hub, Store: func() assistant.Store { return store }, Logf: func(string, ...any) {}})
	store.afterList = func() {
		store.afterList = nil
		ask := ownerAsk(withdrawTodo)
		ask["why_owner"] = "visible_to_others"
		if res := fx.tool("conv1", "ask_user", ask); res.IsError {
			t.Error(toolResultText(res))
		}
	}
	requireWithdrawal(t, fx, "dec_a", "has not answered another")
}

func TestWithdrawalDecisionNeedsAWithdrawal(t *testing.T) {
	fx := newWithdrawFixture(t, db.TodoRow{}, "")
	res := fx.tool("conv1", "task_review", map[string]any{"todo_id": withdrawTodo, "verdict": "accepted", "note": "Done.", "owner_withdraw_decision_id": "dec_owner"})
	if !res.IsError || !strings.Contains(toolResultText(res), "requires accepted with withdraw_needs_user") {
		t.Fatal(toolResultText(res))
	}
}
