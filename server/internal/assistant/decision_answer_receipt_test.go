//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func recordedDecisionFixture(t *testing.T) (*Service, *fakeHub, Todo, *db.DB, acceptAsk) {
	t.Helper()
	database := todoTestDB(t)
	s, f, todo := newDecisionAnswerServiceOn(t, database)
	waitsForReview(t, s, f, todo.ID, "Three ryokan fit the dates.")
	if _, err := reviewErr(s, todo.ID, ryokanDecision()); err != nil {
		t.Fatal(err)
	}
	a := askOf(s, todo.ID)
	if a == nil {
		t.Fatal("no decision ask")
	}
	return s, f, todo, database, *a
}

func decisionRowsForRound(t *testing.T, database *db.DB, id string, a acceptAsk) []db.TodoDecisionRow {
	t.Helper()
	rows, err := database.ListTodoDecisions(context.Background(), id, true)
	if err != nil {
		t.Fatal(err)
	}
	askID := decisionReceiptKey(a.AskedAt)
	var matched []db.TodoDecisionRow
	for _, row := range rows {
		if row.AskID == askID {
			matched = append(matched, row)
		}
	}
	return matched
}

func assertDecisionRecorded(t *testing.T, s *Service, database *db.DB, todoID string, a acceptAsk) {
	t.Helper()
	rows := decisionRowsForRound(t, database, todoID, a)
	if len(rows) != 1 {
		t.Fatalf("round decisions: %+v", rows)
	}
	if got := askOf(s, todoID); got == nil || got.AcceptedAt.IsZero() || got.Answer == nil {
		t.Fatalf("ask receipt not settled: %+v", got)
	}
	if state := todoNow(s, todoID).Supervision.State; state == reviewNeedsUser {
		t.Fatalf("supervision still needs_user")
	}
	if listedAsk(t, s, todoID) != nil {
		t.Fatal("answered ask still listed")
	}
}

func TestRecordedDecisionDeliverySuccess(t *testing.T) {
	s, f, todo, database, a := recordedDecisionFixture(t)
	rec := answerAsk(s, todo.ID, map[string]string{})
	if rec.Code != http.StatusOK {
		t.Fatalf("accept: %d %s", rec.Code, rec.Body)
	}
	assertDecisionRecorded(t, s, database, todo.ID, a)
	if got := askOf(s, todo.ID).Answer; got.Delivery != decisionAnswerSent || got.FeedItemID == "" {
		t.Fatalf("delivery receipt: %+v", got)
	}
	if sends := len(sentToAgent(f)); sends != 1 {
		t.Fatalf("agent sends: %d, want 1", sends)
	}
}

func TestRecordedDecisionUnknownKeepsReceiptAndRetryIsIdempotent(t *testing.T) {
	s, f, todo, database, a := recordedDecisionFixture(t)
	failSends(f, context.DeadlineExceeded)
	rec := answerAsk(s, todo.ID, map[string]string{})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("unknown accept: %d %s", rec.Code, rec.Body)
	}
	var reply map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil || reply["delivered"] != "pending" {
		t.Fatalf("pending reply: %s", rec.Body)
	}
	assertDecisionRecorded(t, s, database, todo.ID, a)
	if got := askOf(s, todo.ID).Answer; got.Delivery != decisionAnswerPending {
		t.Fatalf("delivery receipt: %+v", got)
	}

	// A repeated click returns the same durable receipt and never inserts a second decision or starts another send.
	before := len(sentToAgent(f))
	again := answerAsk(s, todo.ID, map[string]string{})
	if again.Code != http.StatusAccepted {
		t.Fatalf("repeat accept: %d %s", again.Code, again.Body)
	}
	if rows := decisionRowsForRound(t, database, todo.ID, a); len(rows) != 1 {
		t.Fatalf("duplicate decisions: %+v", rows)
	}
	if sends := len(sentToAgent(f)); sends != before {
		t.Fatalf("repeat caused a send: %d -> %d", before, sends)
	}

	failSends(f, nil)
	f.answerNode(proto.MethodSessionEchoStatus, func(string, json.RawMessage) (any, error) {
		return proto.SessionEchoStatus{State: proto.EchoKnownUnseen}, nil
	})
	s.scheduleDecisionAnswer(todo.ID, a.AskedAt)
	waitFor(t, "recorded decision delivery", func() bool {
		got := askOf(s, todo.ID)
		return got != nil && got.Answer != nil && got.Answer.Delivery == decisionAnswerSent
	})
	if sends := len(sentToAgent(f)); sends != before+1 {
		t.Fatalf("retry sends: %d -> %d", before, sends)
	}
	third := answerAsk(s, todo.ID, map[string]string{})
	if third.Code != http.StatusOK {
		t.Fatalf("sent replay: %d %s", third.Code, third.Body)
	}
	if rows := decisionRowsForRound(t, database, todo.ID, a); len(rows) != 1 {
		t.Fatalf("third click duplicated decision: %+v", rows)
	}
}

func TestRecordedDecisionRecoveryAfterRestart(t *testing.T) {
	s, f, todo, database, a := recordedDecisionFixture(t)
	failSends(f, context.DeadlineExceeded)
	if rec := answerAsk(s, todo.ID, map[string]string{}); rec.Code != http.StatusAccepted {
		t.Fatalf("accept: %d %s", rec.Code, rec.Body)
	}
	failSends(f, nil)
	restarted := newServiceOn(t, f, database)
	restarted.replayPendingDecisionAnswers(context.Background())
	waitFor(t, "restarted decision delivery", func() bool {
		got := askOf(restarted, todo.ID)
		return got != nil && got.Answer != nil && got.Answer.Delivery == decisionAnswerSent
	})
	assertDecisionRecorded(t, restarted, database, todo.ID, a)
}

var _ = time.Second
