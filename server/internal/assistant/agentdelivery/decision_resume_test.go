package agentdelivery_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestDecisionResumeDowngradeRequiresUnwrittenFirstWake(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		lost bool
	}{
		{"not sent", rpc.NotSent(errors.New("offline before sending")), false},
		{"not written", rpc.ErrNotWritten, false},
		{"lost reply", context.DeadlineExceeded, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const machine, address, entity, answerKey = "box", "placeholder", "session-uuid", "owner-answer"
			r := agentdelivery.DecisionAnswerReceipt{Delivery: "pending"}
			var durable []byte
			persist := func(_, next *agentdelivery.DecisionAnswerReceipt) (err error) {
				durable, err = json.Marshal(next)
				return err
			}
			ctx := r.WithProbe(t.Context(), persist)
			if err := agentdelivery.PrepareDecisionResume(ctx, machine, address, entity, answerKey); err != nil {
				t.Fatal(err)
			}
			var key proto.ResumeIdempotencyKey
			var keyed, opened, answers int
			oldNode := false
			call := func(_ context.Context, computer, method string, params, out any) error {
				p := params.(map[string]any)
				if computer != machine {
					t.Fatalf("unexpected computer %q", computer)
				}
				switch method {
				case devicewire.MethodResumeSessionOnce:
					keyed++
					got, _ := p["resume_key"].(proto.ResumeIdempotencyKey)
					if got == "" || key != "" && key != got || p["resume_session_id"] != entity || p["prompt"] != nil {
						t.Fatalf("wake changed its identity: %#v", p)
					}
					key = got
					if oldNode {
						return &rpc.Error{Message: "unknown method " + method}
					}
					if tc.lost {
						opened++
					}
					return tc.err
				case assistantwire.DeviceSessionStart:
					if p["resume_key"] != nil || p["resume_session_id"] != entity || p["prompt"] != nil {
						t.Fatalf("invalid unkeyed wake: %#v", p)
					}
					opened++
					return json.Unmarshal([]byte(`{"session":{"session_id":"session-uuid"}}`), out)
				case assistantwire.DeviceSessionSend:
					if opened != 1 || p["session_id"] != entity || p["client_msg_id"] != answerKey {
						t.Fatalf("answer lost its original identity: %#v", p)
					}
					answers++
					*out.(*proto.SessionSendReceipt) = proto.SessionSendReceipt{OK: true}
					return nil
				default:
					t.Fatalf("unexpected transport %q", method)
					return nil
				}
			}
			afterWrite := func(_ string, err error) error { return err }
			wake := func(ctx context.Context) error {
				return agentdelivery.StartDecisionSession(ctx, machine, map[string]any{"resume_session_id": address}, false, call,
					func(err error) bool { return errors.Is(err, context.DeadlineExceeded) }, afterWrite)
			}
			if err := wake(ctx); !errors.Is(err, tc.err) {
				t.Fatalf("initial wake returned %v", err)
			}
			oldNode = true
			var restored agentdelivery.DecisionAnswerReceipt
			if err := json.Unmarshal(durable, &restored); err != nil || restored.Resume.Key != key || restored.Resume.Submitted != tc.lost {
				t.Fatalf("durable wake lost its original key or outcome: %+v, %v", restored.Resume, err)
			}
			ctx = restored.WithProbe(t.Context(), persist)
			err := wake(ctx)
			if tc.lost {
				if err == nil || opened != 1 || keyed != 2 || answers != 0 || restored.Resume.Ready || !restored.Resume.Submitted || restored.Resume.Key != key {
					t.Fatalf("ambiguous wake was downgraded: opens=%d keyed=%d answers=%d, %v", opened, keyed, answers, err)
				}
				return
			}
			if err != nil || opened != 1 || keyed != 2 || !restored.Resume.Ready {
				t.Fatalf("the first written probe did not downgrade safely: opens=%d keyed=%d, %v", opened, keyed, err)
			}
			params := map[string]any{"session_id": address, "client_msg_id": answerKey}
			if err := agentdelivery.SendTaskMessage(ctx, machine, assistantwire.DeviceSessionSend, params, call, afterWrite); err != nil || answers != 1 {
				t.Fatalf("delivered answers=%d, error=%v", answers, err)
			}
		})
	}
}
