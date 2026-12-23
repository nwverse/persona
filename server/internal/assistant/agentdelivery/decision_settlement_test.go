package agentdelivery_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestLocalDecisionSettlementRequiresDurableConfirmation(t *testing.T) {
	partial := agentdelivery.DecisionAnswerReceipt{Delivery: "pending", ProbePhase: proto.SessionDeliveryDelivered}
	if _, ok := partial.LocalConfirmation(t.Context()); ok {
		t.Fatal("an incomplete receipt cannot confirm an answer")
	}
	for _, phase := range []proto.SessionDeliveryState{"", "accepted", proto.SessionDeliveryPrepared,
		proto.SessionDeliverySubmitted, proto.SessionDeliveryQueued, proto.SessionDeliveryUnknown,
		proto.SessionDeliveryNotSent, proto.SessionDeliveryRejected, "confirmed", proto.SessionDeliveryDelivered} {
		for _, delivery := range []string{"pending", agentdelivery.Verifying, "sent", "none"} {
			r := agentdelivery.DecisionAnswerReceipt{Delivery: delivery, ProbePhase: phase, ProbeMachine: "box", ProbeSession: "worker", ProbeID: "message"}
			_, local := r.LocalConfirmation(t.Context())
			want := (phase == "confirmed" || phase == proto.SessionDeliveryDelivered) && (delivery == "pending" || delivery == agentdelivery.Verifying)
			if local != want {
				t.Fatalf("phase %q delivery %q: local settlement = %t, want %t", phase, delivery, local, want)
			}
		}
	}
}

func TestLocalDecisionSettlementPreservesBoundAndUnresolvedContinuations(t *testing.T) {
	for block, want := range map[string]bool{"": true, "none": false, "inactive/document": false, "unavailable": true, "document/current-block": true} {
		r := agentdelivery.DecisionAnswerReceipt{Delivery: agentdelivery.Verifying, ProbePhase: proto.SessionDeliveryDelivered, DecisionBlock: block, ProbeMachine: "box", ProbeSession: "worker", ProbeID: "message"}
		ctx, ok := r.LocalConfirmation(t.Context())
		result := r
		result.Delivery = "sent"
		observed := result.Settled(time.Now())
		agentdelivery.RecordedDelivery(&r, &result, time.Now(), "agent", "recorded")
		for _, settled := range []*agentdelivery.DecisionAnswerReceipt{observed, &result} {
			if !ok || settled.MayResume(ctx) || settled.PipelineResumePending != want || settled.MayResume(t.Context()) != want {
				t.Fatalf("local receipt for %q: %+v", block, settled)
			}
		}
	}
}
