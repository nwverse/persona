package agentdelivery_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestObservedAnswerRequiresProofForEachSendPhase(t *testing.T) {
	for _, tc := range []struct {
		phase     string
		echo      proto.SessionEchoState
		confirmed bool
		send      string
	}{
		{"prepared", proto.EchoUnknown, false, assistantwire.DeviceSessionSend},
		{"prepared", proto.EchoKnownUnseen, false, assistantwire.DeviceSessionSend},
		{"submitted", proto.EchoUnknown, false, ""},
		{"submitted", proto.EchoKnownUnseen, false, proto.MethodSessionSendUnseen},
		{"submitted", proto.EchoSeen, true, ""},
		{"accepted", proto.EchoKnownUnseen, false, ""},
		{"accepted", proto.EchoUnknown, false, ""},
		{"accepted", proto.EchoSeen, true, ""},
		{"confirmed", proto.EchoUnknown, true, ""},
		{"", proto.EchoKnownUnseen, false, ""},
	} {
		t.Run(tc.phase+"/"+string(tc.echo), func(t *testing.T) {
			r := agentdelivery.DecisionAnswerReceipt{ProbePhase: tc.phase, ProbeMachine: "server", ProbeSession: "worker", ProbeID: "answer-key", NeedsReconcile: true}
			persisted := r
			sends := 0
			call := func(_ context.Context, machine, method string, params, out any) error {
				if machine != "server" {
					t.Fatalf("wrong host: %q", machine)
				}
				if method == proto.MethodSessionEchoStatus {
					probe := params.(proto.SessionEchoParams)
					if probe.SessionID != "worker" || probe.ClientMsgID != "answer-key" {
						t.Fatalf("probe: %+v", probe)
					}
					out.(*proto.SessionEchoStatus).State = tc.echo
					return nil
				}
				if method != tc.send || persisted.ProbePhase != "submitted" {
					t.Fatalf("unclaimed or wrong send: %s %+v", method, persisted)
				}
				sends++
				return json.Unmarshal([]byte(`{"ok":true,"queued":true}`), out)
			}
			confirmed, retry := r.Observation(t.Context(), call)
			if confirmed != tc.confirmed || retry != (tc.send != "") {
				t.Fatalf("confirmed=%v retry=%v", confirmed, retry)
			}
			if !retry {
				return
			}
			ctx := r.WithProbe(t.Context(), func(prior, next *agentdelivery.DecisionAnswerReceipt) error {
				if prior == nil || prior.ProbePhase != persisted.ProbePhase {
					t.Fatalf("lost send phase: %+v %+v", prior, persisted)
				}
				persisted = *next
				return nil
			})
			if err := agentdelivery.PrepareDecisionProbe(ctx, "server", "other", "answer-key"); err == nil {
				t.Fatal("retargeted the answer")
			}
			if err := agentdelivery.PrepareDecisionProbe(ctx, "server", "worker", "other-key"); err == nil {
				t.Fatal("replaced the original send key")
			}
			if err := agentdelivery.PrepareDecisionProbe(ctx, "server", "worker", "answer-key"); err != nil {
				t.Fatal(err)
			}
			pending := errors.New("pending")
			err := agentdelivery.SendTaskMessage(ctx, "server", assistantwire.DeviceSessionSend, nil, call, func(string, error) error { return pending })
			if !errors.Is(err, pending) || sends != 1 || persisted.ProbePhase != "accepted" {
				t.Fatalf("queued: %v sends=%d receipt=%+v", err, sends, persisted)
			}
			if seen, again := persisted.Observation(t.Context(), call); seen || again {
				t.Fatal("queued send promoted or repeated")
			}
		})
	}
}
