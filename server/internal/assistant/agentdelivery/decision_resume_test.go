package agentdelivery_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node/startreceipt"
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
				return agentdelivery.StartDecisionSession(ctx, machine, assistantwire.DeviceSessionStart, map[string]any{"resume_session_id": address}, false, call,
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

func TestExpiredDecisionWakeRefreshesOnlyWithNoUncertainDispatch(t *testing.T) {
	for _, tc := range []struct {
		name                                 string
		submitted, interrupt, nodeClockAhead bool
	}{
		{name: "proved-unwritten"},
		{name: "previously-submitted", submitted: true},
		{name: "restart-after-key-rotation-commit", interrupt: true},
		{name: "node-reaches-expiry-first", nodeClockAhead: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const machine, recipient, answerKey = "box", "session-a", "owner-answer"
			oldKey := proto.ResumeIdempotencyKey(proto.NewStartIdempotencyKey(time.Now().Add(-49 * time.Hour)))
			if tc.nodeClockAhead {
				oldKey = proto.ResumeIdempotencyKey(proto.NewStartIdempotencyKey(time.Now().Add(-47 * time.Hour)))
			}
			r := agentdelivery.DecisionAnswerReceipt{Delivery: "pending"}
			var persisted []byte
			cut, interrupted := errors.New("commit reply was lost"), false
			persist := func(_, next *agentdelivery.DecisionAnswerReceipt) (err error) {
				persisted, err = json.Marshal(next)
				if err == nil && tc.interrupt && !interrupted && next.Resume.Submitted && next.Resume.Key != oldKey {
					interrupted = true
					return cut
				}
				return err
			}
			if err := agentdelivery.PrepareDecisionResume(r.WithProbe(t.Context(), persist), machine, recipient, recipient, answerKey); err != nil {
				t.Fatal(err)
			}
			r.Resume.Key, r.Resume.Submitted = oldKey, tc.submitted
			if err := persist(nil, &r); err != nil {
				t.Fatal(err)
			}
			var restored agentdelivery.DecisionAnswerReceipt
			if err := json.Unmarshal(persisted, &restored); err != nil {
				t.Fatal(err)
			}
			ctx := restored.WithProbe(t.Context(), persist)
			nodeDir := t.TempDir()
			var keys []proto.ResumeIdempotencyKey
			wakes, answers := 0, 0
			call := func(ctx context.Context, computer, method string, args, out any) error {
				p := args.(map[string]any)
				if computer != machine {
					t.Fatalf("changed computer: %q", computer)
				}
				switch method {
				case devicewire.MethodResumeSessionOnce:
					keys = append(keys, p["resume_key"].(proto.ResumeIdempotencyKey))
					if p["resume_session_id"] != recipient || p["prompt"] != nil {
						t.Fatalf("changed wake: %+v", p)
					}
					if tc.nodeClockAhead && len(keys) == 1 {
						return &rpc.Error{Code: proto.CodeStartIdempotencyExpired}
					}
					raw, _ := json.Marshal(p)
					reply, err := (&startreceipt.Store{}).Resume(ctx, nodeDir, raw, func(json.RawMessage) (any, error) {
						wakes++
						return map[string]any{"session": proto.Session{SessionID: recipient}}, nil
					})
					if err != nil {
						return err
					}
					encoded, _ := json.Marshal(reply)
					return json.Unmarshal(encoded, out)
				case assistantwire.DeviceSessionSend:
					if p["client_msg_id"] != answerKey || p["session_id"] != recipient || wakes != 1 {
						t.Fatalf("changed answer: %+v (wakes=%d)", p, wakes)
					}
					answers++
					*out.(*proto.SessionSendReceipt) = proto.SessionSendReceipt{OK: true}
					return nil
				}
				t.Fatalf("unexpected node method %q", method)
				return nil
			}
			afterWrite := func(_ string, err error) error { return err }
			wake := func(ctx context.Context) error {
				return agentdelivery.StartDecisionSession(ctx, machine, assistantwire.DeviceSessionStart, map[string]any{"resume_session_id": recipient, "resume_automatic": true},
					false, call, func(error) bool { return false }, afterWrite)
			}
			err := wake(ctx)
			if tc.interrupt {
				if !errors.Is(err, cut) || !interrupted || len(keys) != 0 || wakes != 0 {
					t.Fatalf("failed commit issued a wake: keys=%v wakes=%d err=%v", keys, wakes, err)
				}
				if err := json.Unmarshal(persisted, &restored); err != nil || !restored.Resume.Submitted || restored.Resume.Key == oldKey {
					t.Fatalf("did not commit the fresh key before dispatch: %+v %v", restored.Resume, err)
				}
				ctx = restored.WithProbe(t.Context(), persist)
				err = wake(ctx)
			}
			if tc.submitted {
				if expired, ok := errors.AsType[*rpc.Error](err); !ok || expired.Code != proto.CodeStartIdempotencyExpired ||
					len(keys) != 1 || keys[0] != oldKey || wakes != 0 || answers != 0 || restored.Resume.Key != oldKey || !restored.Resume.Submitted {
					t.Fatalf("uncertain old key was refreshed: keys=%v wakes=%d answers=%d err=%v", keys, wakes, answers, err)
				}
				return
			}
			wantCalls := 1
			if tc.nodeClockAhead {
				wantCalls++
			}
			if err != nil || len(keys) != wantCalls || keys[wantCalls-1] == oldKey || restored.Resume.Key != keys[wantCalls-1] ||
				!restored.Resume.Ready || wakes != 1 {
				t.Fatalf("proved unwritten wake did not refresh: keys=%v wakes=%d err=%v", keys, wakes, err)
			}
			args := map[string]any{"session_id": recipient, "client_msg_id": answerKey}
			if err := agentdelivery.SendTaskMessage(ctx, machine, assistantwire.DeviceSessionSend, args, call, afterWrite); err != nil || answers != 1 {
				t.Fatalf("original answer delivery: answers=%d err=%v", answers, err)
			}
		})
	}
}
