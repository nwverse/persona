package agentdelivery_test

import (
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestDecisionPreflightRefusalWritesOnlyOneIntent(t *testing.T) {
	for _, delivery := range []string{"pending", agentdelivery.Verifying} {
		t.Run(delivery, func(t *testing.T) {
			r := agentdelivery.DecisionAnswerReceipt{Delivery: delivery, Choice: "choice", DecisionAskedAt: time.Now().UTC()}
			if delivery == agentdelivery.Verifying {
				r.Observed = &db.TodoDecisionRow{ID: "reply", TodoID: "task", AskID: "ask", Choice: r.Choice}
			}
			writes := 0
			ctx := r.WithProbe(t.Context(), func(prior, next *agentdelivery.DecisionAnswerReceipt) error {
				writes++
				if (prior == nil) != (delivery == agentdelivery.Verifying) || !next.HandbackPending() ||
					!next.DecisionAskedAt.Equal(r.DecisionAskedAt) || next.ProbeMachine != "machine" || next.ProbeSession != "pane" ||
					next.ProbeID != "answer" || next.Resume.Entity != "recipient" || next.Resume.Submitted ||
					next.Observed != r.Observed || !next.Sweepable() {
					t.Fatalf("unexpected write: %+v", next)
				}
				return nil
			})
			for range 2 {
				if err := agentdelivery.RefuseDecisionResume(ctx, "machine", "pane", "recipient", "answer"); err != nil {
					t.Fatal(err)
				}
			}
			if delivered, retry := r.Observation(ctx, nil); writes != 1 || delivered || retry {
				t.Fatalf("writes=%d delivered=%v retry=%v", writes, delivered, retry)
			}
		})
	}
}

func TestDecisionPreflightCannotRefusePriorAmbiguousWake(t *testing.T) {
	r := agentdelivery.DecisionAnswerReceipt{Delivery: "pending", ProbePhase: proto.SessionDeliveryPrepared,
		ProbeMachine: "machine", ProbeSession: "pane", ProbeID: "answer"}
	r.Resume.Required, r.Resume.Entity, r.Resume.Submitted = true, "recipient", true
	ctx := r.WithProbe(t.Context(), func(_, _ *agentdelivery.DecisionAnswerReceipt) error {
		t.Fatal("a new preflight overwrote a submitted wake")
		return nil
	})
	if err := agentdelivery.RefuseDecisionResume(ctx, "machine", "pane", "recipient", "answer"); !errors.Is(err, agentdelivery.ErrDecisionResumePending) || r.Rejected() {
		t.Fatalf("err=%v receipt=%+v", err, r)
	}
}

func TestDecisionHandbackForBlockedAndUnroutableAnswers(t *testing.T) {
	for _, state := range []string{"pending", "blocked"} {
		t.Run(state, func(t *testing.T) {
			r := agentdelivery.DecisionAnswerReceipt{Delivery: state, Choice: "the original answer"}
			write := func(prior, next *agentdelivery.DecisionAnswerReceipt) error {
				if prior == nil || prior.Delivery != state || next.LastError != "unavailable" || !next.HandbackPending() || !next.Sweepable() {
					t.Fatalf("lost handback: prior=%+v next=%+v", prior, next)
				}
				return nil
			}
			if err := r.RequestHandback("unavailable", write); err != nil {
				t.Fatal(err)
			}
			if sent, retry := r.Observation(t.Context(), nil); sent || retry || !r.NeedsReconcile {
				t.Fatalf("unroutable handback could be submitted: %+v", r)
			}
		})
	}
}
