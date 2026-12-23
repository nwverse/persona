package deliverytest

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type AGYDecisionFixture struct {
	OnNode             func(string, func(string, json.RawMessage) (any, error))
	OnWake             func(func(string, json.RawMessage) (any, error))
	List               func(...proto.Session)
	Answer             func() (int, string)
	Receipt            func() *agentdelivery.DecisionAnswerReceipt
	Blocked            func() bool
	Restart            func()
	WakeReceiptLost    func() bool
	SupervisorAnswer   func(*testing.T)
	SetLink            func(*testing.T, string, bool)
	SupervisorMessages func() []string
	Retry              func() error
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
		// The chosen pane reports A but a second row also claims its address.
		h.List(row(pane, entityA), row(entityB, pane))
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
			r.ProbeSession != pane || r.ProbeID == "" || !r.BindingPending || r.ProbeLinkedAt.IsZero() || string(r.Resume.Entity) != entityA ||
			r.ProbePhase != proto.SessionDeliveryPrepared || r.RelayText == "" || r.Delivery != agentdelivery.Verifying ||
			!h.Blocked() || sends.Load()+wakes.Load()+probes.Load() != 0 {
			t.Fatalf("unresolved answer was not persisted safely: %+v", r)
		}
		original := *r
		h.Restart()
		other := row("agy-w1-p2", entityB)
		h.List(other) // only the other, newly linked seat is visible
		h.SetLink(t, other.SessionID, true)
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
	for _, scenario := range []string{"released-exact-address", "shared-active-row", "ambiguous-unlisted-address", "relinked-unbound-pane", "relinked-pane-with-candidate"} {
		t.Run(scenario, func(t *testing.T) {
			h := setup(t, pane)
			zero := noAGYEffects(t, h)
			want := pane
			switch scenario {
			case "released-exact-address":
				h.SetLink(t, entityA, true)
				h.SetLink(t, entityA, false)
				companion := row(entityA, pane)
				companion.SetAliases([]string{pane, entityB})
				h.List(companion)
			case "shared-active-row":
				want = "agy-w1-p2"
				h.SetLink(t, want, true)
				ambiguous := row(entityA, pane)
				ambiguous.SetAliases([]string{pane, want, entityB})
				h.List(ambiguous)
			case "ambiguous-unlisted-address":
				h.List(row(entityA, pane), row(entityB, pane))
			case "relinked-unbound-pane":
				h.List(row(pane, ""))
			case "relinked-pane-with-candidate":
				h.List(row(pane, entityA), row(entityB, pane))
			}
			h.SupervisorAnswer(t)
			original := h.Receipt()
			if original == nil || original.ProbeSession != want || original.ProbeMachine != machine ||
				original.ProbeID == "" || original.ProbeLinkedAt.IsZero() || original.DecisionAskedAt.IsZero() ||
				original.DecisionBlock == "" || original.Observed == nil || !original.BindingPending || !h.Blocked() {
				t.Fatalf("selected original membership was not retained: %+v", original)
			}
			h.Restart()
			if scenario == "relinked-unbound-pane" {
				h.List(row(pane, entityB)) // A unique name alone is no proof, even before membership changes.
				if err := h.Retry(); err != nil {
					t.Fatal(err)
				}
			}
			if strings.HasPrefix(scenario, "relinked-") {
				h.SetLink(t, pane, false)
				h.SetLink(t, pane, true)
				h.Restart()
			}
			if scenario == "relinked-pane-with-candidate" {
				h.List(row(entityA, pane)) // Even matching evidence cannot revive a released link generation.
			}
			if err := h.Retry(); err != nil {
				t.Fatal(err)
			}
			if got := h.Receipt(); !got.SameAttempt(original) || !h.Blocked() || zero.Load() != 0 {
				t.Fatalf("restart changed or used the original link: %+v, node effects=%d", got, zero.Load())
			}
		})
	}
	for _, check := range []struct{ name, entity string }{{"unbound", ""}, {"original-candidate", entityA}} {
		t.Run("stopped-pane-local-refusal-hands-back/"+check.name, func(t *testing.T) {
			h := setup(t, pane)
			effects := noAGYEffects(t, h)
			stopped := row(pane, "")
			stopped.Status, stopped.State = proto.StatusOffline, ""
			stopped.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopIdle}
			if check.entity != "" {
				stopped.SetAliases([]string{entityA})
				ambiguous := row(entityB, pane)
				ambiguous.Status, ambiguous.State, ambiguous.Capabilities = stopped.Status, stopped.State, stopped.Capabilities
				h.List(stopped, ambiguous)
			} else {
				h.List(stopped)
			}
			if code, body := h.Answer(); code != http.StatusAccepted {
				t.Fatalf("unbound wake: HTTP %d %s", code, body)
			}
			original := h.Receipt()
			if original == nil || !original.BindingPending || string(original.Resume.Entity) != check.entity || !original.Resume.Required ||
				original.ProbeLinkedAt.IsZero() || original.ProbeID == "" || effects.Load() != 0 {
				t.Fatalf("unbound recall did not reserve the original ask: %+v", original)
			}
			h.Restart()
			refused := row(entityA, pane)
			refused.Status, refused.State = proto.StatusOffline, ""
			refused.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopUser}
			h.List(refused)
			for range 2 {
				if err := h.Retry(); err != nil {
					t.Fatal(err)
				}
			}
			r := h.Receipt()
			if r == nil || r.Delivery != "none" || r.ProbeID != original.ProbeID || r.ProbeSession != pane ||
				string(r.Resume.Entity) != check.entity || !r.ProbeLinkedAt.Equal(original.ProbeLinkedAt) || r.BindingPending || effects.Load() != 0 {
				t.Fatalf("local refusal did not settle the original answer without waking it: %+v, node effects=%d", r, effects.Load())
			}
			for range 2 {
				messages := h.SupervisorMessages()
				if len(messages) != 1 || !strings.Contains(messages[0], r.Answer) {
					t.Fatalf("supervisor didn't receive the original decision exactly once: %v", messages)
				}
			}
		})
	}

}

func noAGYEffects(t *testing.T, h AGYDecisionFixture) *atomic.Int32 {
	t.Helper()
	effects := new(atomic.Int32)
	unexpected := func(string, json.RawMessage) (any, error) {
		effects.Add(1)
		return nil, errors.New("unproven decision recipient was contacted")
	}
	h.OnWake(unexpected)
	for _, method := range []string{assistantwire.DeviceSessionStart,
		assistantwire.DeviceSessionSend, proto.MethodSessionSendUnseen, proto.MethodSessionEchoStatus} {
		h.OnNode(method, unexpected)
	}
	return effects
}
