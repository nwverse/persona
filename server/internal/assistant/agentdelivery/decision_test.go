package agentdelivery

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestInitialBindMatches(t *testing.T) {
	asked := time.Date(2026, 12, 25, 1, 2, 3, 0, time.UTC)
	row := &db.TodoDecisionRow{ID: "dec_1", AskID: "todo:decision@1", TodoID: "todo", Choice: "A"}
	base := decisionAnswerReceipt{Delivery: Verifying, Choice: "A", Answer: "A", RelayText: "relay", Observed: row, DecisionAskedAt: asked}
	withRow := func(r decisionAnswerReceipt, id, askID string) *decisionAnswerReceipt {
		obs := *r.Observed
		obs.ID, obs.AskID = id, askID
		r.Observed = &obs
		return &r
	}
	cases := []struct {
		name string
		cur  *decisionAnswerReceipt
		next *decisionAnswerReceipt
		want bool
	}{
		{"nil current receipt", nil, &base, true},
		{"matching unbound verifying receipt", &base, &base, true},
		{"bound probe id", func() *decisionAnswerReceipt { r := base; r.ProbeID = "msg-1"; return &r }(), &base, false},
		{"pending delivery", func() *decisionAnswerReceipt { r := base; r.Delivery = "pending"; return &r }(), &base, false},
		{"sent delivery", func() *decisionAnswerReceipt { r := base; r.Delivery = "sent"; return &r }(), &base, false},
		{"handback pending", func() *decisionAnswerReceipt {
			r := base
			r.ProbePhase, r.HandbackReason = proto.SessionDeliveryRejected, proto.CodeAgentStopped
			return &r
		}(), &base, false},
		{"missing observed", func() *decisionAnswerReceipt { r := base; r.Observed = nil; return &r }(), &base, false},
		{"missing next observed", &base, func() *decisionAnswerReceipt { r := base; r.Observed = nil; return &r }(), false},
		{"empty observed id", withRow(base, "", row.AskID), &base, false},
		{"empty observed ask id", withRow(base, row.ID, ""), &base, false},
		{"observed id mismatch", &base, withRow(base, "dec_2", row.AskID), false},
		{"observed ask id mismatch", &base, withRow(base, row.ID, "todo:decision@2"), false},
		{"choice mismatch", &base, func() *decisionAnswerReceipt { r := base; r.Choice = "B"; return &r }(), false},
		{"answer mismatch", &base, func() *decisionAnswerReceipt { r := base; r.Answer = "B"; return &r }(), false},
		{"relay text mismatch", &base, func() *decisionAnswerReceipt { r := base; r.RelayText = "other"; return &r }(), false},
		{"asked at mismatch", &base, func() *decisionAnswerReceipt { r := base; r.DecisionAskedAt = asked.Add(time.Second); return &r }(), false},
		{"next delivery not verifying", &base, func() *decisionAnswerReceipt { r := base; r.Delivery = "pending"; return &r }(), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.cur.InitialBindMatches(tc.next); got != tc.want {
				t.Fatalf("InitialBindMatches() = %v, want %v", got, tc.want)
			}
		})
	}
}

// plainDecisionStore keeps a decision as it is. lateDecisionStore records it an hour later, as Postgres can.
type plainDecisionStore struct{ rows []db.TodoDecisionRow }

func (s *plainDecisionStore) InsertTodoDecision(_ context.Context, r db.TodoDecisionRow) (bool, error) {
	s.rows = append(s.rows, r)
	return true, nil
}

func (s *plainDecisionStore) ListTodoDecisions(context.Context, string, bool) ([]db.TodoDecisionRow, error) {
	return s.rows, nil
}

type lateDecisionStore struct{ plainDecisionStore }

func (s *lateDecisionStore) SaveTodoDecision(ctx context.Context, r db.TodoDecisionRow) (db.TodoDecisionRow, bool, error) {
	r.CreatedAt = r.CreatedAt.Add(time.Hour)
	ok, err := s.InsertTodoDecision(ctx, r)
	return r, ok, err
}

func TestAnswersPassOnTheRecordedDecision(t *testing.T) {
	type decisionStore interface {
		InsertTodoDecision(context.Context, db.TodoDecisionRow) (bool, error)
		ListTodoDecisions(context.Context, string, bool) ([]db.TodoDecisionRow, error)
	}
	at := time.Date(2026, 12, 30, 1, 2, 3, 0, time.UTC)
	row := db.TodoDecisionRow{ID: "dec_1", AskID: "todo:decision@1", TodoID: "todo", Choice: "A", CreatedAt: at}
	for _, tc := range []struct {
		name string
		st   func() decisionStore
		want time.Time
	}{
		{"recorded as it is", func() decisionStore { return &plainDecisionStore{} }, at},
		{"recorded later", func() decisionStore { return &lateDecisionStore{} }, at.Add(time.Hour)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, first, err := CommitAnswer(t.Context(), tc.st(), row, nil, func() error { return nil }, nil)
			if err != nil || !first || !got.CreatedAt.Equal(tc.want) {
				t.Fatalf("committed answer: %+v %v %v, want created_at %v", got, first, err, tc.want)
			}
			var told db.TodoDecisionRow
			if _, err := FinishObserved(t.Context(), tc.st(), DecisionAnswerReceipt{Observed: &row, Choice: "A"}, "", "", "", nil,
				func(r db.TodoDecisionRow) { told = r },
				func(string, error) (bool, string, error) { return false, "", nil },
				func() error { return nil },
				func(string, string, *DecisionAnswerReceipt) error { return nil },
				func() bool { return true }); err != nil || !told.CreatedAt.Equal(tc.want) {
				t.Fatalf("observed answer: %+v %v, want created_at %v", told, err, tc.want)
			}
		})
	}
}
