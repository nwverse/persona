package deliverytest

import (
	"encoding/json"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type AGYDecisionFixture struct {
	OnNode           func(string, func(string, json.RawMessage) (any, error))
	OnWake           func(func(string, json.RawMessage) (any, error))
	List             func(...proto.Session)
	Answer           func() (int, string)
	Receipt          func() *agentdelivery.DecisionAnswerReceipt
	Blocked          func() bool
	Restart          func()
	WakeReceiptLost  func() bool
	SupervisorAnswer func(*testing.T)
	LinkOther        func(*testing.T, string)
	Retry            func() error
}

func CheckAGYDecisionIdentity(t *testing.T, setup func(*testing.T, string) AGYDecisionFixture) {
	t.Helper()
	const machine, pane = "box", "agy-w1-p1"
	const entityA = "agy-188d8b74-0e65-4660-8392-be7c5d414db4"
	const entityB = "agy-a2b3ecc0-39e7-4b55-99f4-63505a7b4cd5"
	row := func(primary, alias string) proto.Session {
		s := proto.Session{MachineID: machine, Agent: "agy", Cwd: "/code/example", SessionID: primary,
			Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: time.Now()}
		if alias != "" {
			s.SetAliases([]string{alias})
		}
		return s
	}
	check := func(t *testing.T, h AGYDecisionFixture, code int, blocked bool) {
		t.Helper()
		if status, body := h.Answer(); status != code || h.Blocked() != blocked {
			t.Fatalf("answer status %d (need %d) blocked=%v (need %v): %s", status, code, h.Blocked(), blocked, body)
		}
		if receipt := h.Receipt(); receipt == nil || receipt.ProbeSession != pane || string(receipt.Resume.Entity) != entityA {
			t.Fatalf("original address or conversation changed: %+v", receipt)
		}
	}
	t.Run("wake-after-primary-alias-flip", func(t *testing.T) {
		h := setup(t, pane)
		stopped := row(entityA, pane)
		stopped.Status, stopped.State = proto.StatusOffline, ""
		stopped.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopIdle}
		live := row(pane, entityA)
		live.Status, live.State = proto.StatusWorking, proto.StateWorking
		h.List(stopped)
		wire := InstallWakeNode(t, machine, live, false, "wake", nil, h.OnWake, h.OnNode, func(s proto.Session) { h.List(s) })
		check(t, h, http.StatusAccepted, true)
		if !h.WakeReceiptLost() || wire.Calls.Load() != 1 || wire.Wakes.Load() != 1 || wire.Sends.Load() != 0 {
			t.Fatalf("before restart: wake RPCs=%d launches=%d sends=%d", wire.Calls.Load(), wire.Wakes.Load(), wire.Sends.Load())
		}
		h.Restart()
		check(t, h, http.StatusAccepted, true)
		wire.Seen.Store(true)
		check(t, h, http.StatusOK, false)
		if wire.Calls.Load() != 1 || wire.Wakes.Load() != 1 || wire.Sends.Load() != 1 || wire.Echoes.Load() != 1 {
			t.Fatalf("primary flip: wake RPCs=%d launches=%d sends=%d probes=%d", wire.Calls.Load(), wire.Wakes.Load(), wire.Sends.Load(), wire.Echoes.Load())
		}
	})
	for _, primary := range []struct {
		name    string
		session proto.Session
	}{{"pane", row(pane, entityA)}, {"native", row(entityA, pane)}} {
		t.Run("direct-answer-pane-rebound/"+primary.name, func(t *testing.T) {
			h := setup(t, pane)
			h.List(primary.session)
			var sends, probes atomic.Int32
			var key atomic.Pointer[string]
			for _, method := range []string{assistantwire.DeviceSessionSend, proto.MethodSessionSendUnseen} {
				h.OnNode(method, func(computer string, raw json.RawMessage) (any, error) {
					var p proto.SessionEchoParams
					attempt := sends.Add(1)
					if err := json.Unmarshal(raw, &p); err != nil || computer != machine || string(p.SessionID) != entityA ||
						p.ClientMsgID == "" || attempt != 1 {
						t.Errorf("direct answer targeted another entity or was resent: %s %s", computer, raw)
					}
					id := string(p.ClientMsgID)
					key.Store(&id)
					return proto.SessionSendReceipt{OK: true, Queued: true}, nil
				})
			}
			h.OnNode(proto.MethodSessionEchoStatus, func(computer string, raw json.RawMessage) (any, error) {
				var p proto.SessionEchoParams
				want := key.Load()
				if err := json.Unmarshal(raw, &p); err != nil || computer != machine || string(p.SessionID) != entityA ||
					want == nil || string(p.ClientMsgID) != *want {
					t.Errorf("direct answer queried another recipient or key: %s %s", computer, raw)
				}
				probes.Add(1)
				return proto.SessionEchoStatus{State: proto.EchoSeen}, nil
			})
			check(t, h, http.StatusAccepted, true)
			h.List(row(pane, entityB), row(entityA, ""))
			h.Restart()
			check(t, h, http.StatusAccepted, true)
			if h.Receipt().Delivery != "pending" || probes.Load() != 0 || sends.Load() != 1 {
				t.Fatalf("rebound pane: probes=%d total sends=%d", probes.Load(), sends.Load())
			}
			original := row(entityA, pane)
			original.Status, original.State = proto.StatusWorking, proto.StateWorking
			h.List(original)
			check(t, h, http.StatusOK, false)
			if probes.Load() != 1 || sends.Load() != 1 {
				t.Fatalf("original entity: probes=%d total sends=%d", probes.Load(), sends.Load())
			}
		})
	}
	t.Run("supervisor-answer-awaits-original-pane-binding", func(t *testing.T) {
		h := setup(t, pane)
		unbound := row(pane, entityA)
		unbound.SetAliases([]string{entityA, entityB})
		h.List(unbound)
		var sends, wakes, probes atomic.Int32
		var expectedKey atomic.Pointer[string]
		for _, method := range []string{assistantwire.DeviceSessionSend, proto.MethodSessionSendUnseen} {
			h.OnNode(method, func(computer string, raw json.RawMessage) (any, error) {
				var msg proto.SessionEchoParams
				if attempt := sends.Add(1); json.Unmarshal(raw, &msg) != nil || computer != machine || string(msg.SessionID) != entityA ||
					expectedKey.Load() == nil || string(msg.ClientMsgID) != *expectedKey.Load() || attempt != 1 {
					t.Errorf("changed original binding or delivery count: %s %s (attempt %d)", computer, raw, attempt)
				}
				return proto.SessionSendReceipt{OK: true}, nil
			})
		}
		h.OnWake(func(string, json.RawMessage) (any, error) {
			wakes.Add(1)
			return nil, errors.New("unexpected wake for live task")
		})
		h.OnNode(proto.MethodSessionEchoStatus, func(string, json.RawMessage) (any, error) {
			probes.Add(1)
			return proto.SessionEchoStatus{State: proto.EchoSeen}, nil
		})
		h.SupervisorAnswer(t)
		r := h.Receipt()
		if r == nil || r.Observed == nil || r.Observed.ID == "" || r.Observed.AskID == "" ||
			r.DecisionAskedAt.IsZero() || r.DecisionBlock == "" || r.ProbeMachine != machine ||
			r.ProbeSession != pane || r.ProbeID == "" || !r.BindingPending || r.Resume.Entity != "" ||
			r.ProbePhase != proto.SessionDeliveryPrepared || r.RelayText == "" || r.Delivery != agentdelivery.Verifying ||
			!h.Blocked() || sends.Load()+wakes.Load()+probes.Load() != 0 {
			t.Fatalf("unresolved answer was not persisted safely: %+v", r)
		}
		original := *r
		h.Restart()
		other := row("agy-w1-p2", entityB)
		h.List(other) // only the other, newly linked seat is visible
		h.LinkOther(t, other.SessionID)
		if err := h.Retry(); err != nil {
			t.Fatal(err)
		}
		if got := h.Receipt(); !got.SameAttempt(&original) || !h.Blocked() || sends.Load()+wakes.Load()+probes.Load() != 0 {
			t.Fatalf("restarted answer changed target, round or blocker: %+v", got)
		}
		expectedKey.Store(&original.ProbeID)
		native := row(entityA, pane)
		native.Status, native.State = proto.StatusWorking, proto.StateWorking
		h.List(native, other)
		if err := h.Retry(); err != nil {
			t.Fatal(err)
		}
		if got := h.Receipt(); got == nil || got.BindingPending || got.Delivery != "sent" || got.ProbeID != original.ProbeID ||
			got.ProbeSession != pane || string(got.Resume.Entity) != entityA || h.Blocked() || sends.Load() != 1 || wakes.Load()+probes.Load() != 0 {
			t.Fatalf("the original pane did not settle once: %+v", got)
		}
	})
}
