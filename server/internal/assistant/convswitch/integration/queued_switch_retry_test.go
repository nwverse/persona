package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

var errRefused = &rpc.Error{Code: "bad_request", Message: "model is not available", Data: json.RawMessage(`{"delivered":"none"}`)}

func (s *queuedSwitchStore) ResolveExpiredConversationInput(ctx context.Context, machine, session, id, actor string, retry bool) (bool, error) {
	if err := s.resolving.Load().pass(ctx); err != nil {
		return false, err
	}
	return s.DB.ResolveExpiredConversationInput(ctx, machine, session, id, actor, retry)
}

func (s *queuedSwitchStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == convswitch.SwitchesKey && s.noBook.Load() {
		return false, errors.New("the switch book cannot be read")
	}
	return s.DB.Setting(ctx, key, out)
}

func (s *queuedSwitchStore) UpdateSetting(ctx context.Context, key string, edit func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	if key == convswitch.SwitchesKey && s.bookWrites.Add(-1) >= 0 {
		return nil, errors.New("the switch book cannot be written")
	}
	return s.DB.UpdateSetting(ctx, key, edit)
}

// gate puts a new gate in slot, open at the end of the test at the latest.
func (r *queuedSwitchRig) gate(slot *atomic.Pointer[gate]) *gate {
	g := newGate()
	slot.Store(g)
	r.t.Cleanup(g.release)
	return g
}

// again has the conversation work, and the manager see it, before the next choice.
func (r *queuedSwitchRig) again() {
	r.setTurn(proto.StatusWorking)
	r.wake()
}

func (r *queuedSwitchRig) queueAt(epoch int, operation string) {
	r.t.Helper()
	code, raw := r.call(http.MethodPost, "switch", fmt.Sprintf(`{"source_machine_id":"server","operation_id":%q,"expected_epoch":%d,"machine_id":"server","launcher":"other","model":"newer-model","effort":"max","queue":true}`, operation, epoch))
	if code != http.StatusOK || !strings.Contains(raw, `"phase":"queued"`) {
		r.t.Fatalf("queue %s: %d %s", operation, code, raw)
	}
}

func (r *queuedSwitchRig) refusePreparations(on bool) {
	r.hub.callMu.Lock()
	defer r.hub.callMu.Unlock()
	if delete(r.hub.fail, "assistant.segment.prepare"); on {
		r.hub.fail["assistant.segment.prepare"] = errRefused
	}
}

func (r *queuedSwitchRig) untilFailed(operation string) {
	r.t.Helper()
	r.until(operation+" to fail", func() bool {
		st := r.state()
		return st.Waiting != nil && st.Waiting.OperationID == operation && st.Waiting.Phase == "failed"
	})
}

// The owner sends an unsent message again for the choice of that moment. When that choice fails too, however close to
// the retry, no other connection gets the message until the owner sends it once more.
func TestQueuedSwitchRetryKeepsToTheChoice(t *testing.T) {
	type answer struct {
		code int
		raw  string
	}
	setUp := func(t *testing.T) *queuedSwitchRig { // m1 is unsent, and op-2 waits
		r := newQueuedSwitchRig(t)
		r.queue("op-1", "fallback", "new-model")
		r.send("m1")
		r.refusePreparations(true)
		r.setTurn(proto.StatusIdle)
		r.untilFailed("op-1")
		r.wantUnsent("m1")
		r.refusePreparations(false)
		r.again()
		r.queueAt(1, "op-2")
		return r
	}
	stopped := func(r *queuedSwitchRig) (*gate, chan answer) { // a retry that was asked for and is not saved
		g, done := r.gate(&r.d.resolving), make(chan answer, 1)
		go func() {
			code, raw := r.http(http.MethodPost, "conversations/busy-chat/undelivered/m1/retry?machine_id=server", "")
			done <- answer{code, raw}
		}()
		r.until("the retry", g.arrived)
		return g, done
	}
	unsent := func(r *queuedSwitchRig, ids ...string) {
		r.t.Helper()
		r.wantSent() // first: a delivery is the finding, whatever was answered
		r.wantUnsent(ids...)
	}
	// asideAgain sees that the retry was taken for the choice it was made for, which failed: nothing goes in.
	asideAgain := func(r *queuedSwitchRig, a answer, ids ...string) {
		r.t.Helper()
		if a.code != http.StatusOK {
			r.t.Fatalf("retry: %d %s", a.code, a.raw)
		}
		r.wantSent()
		r.until("m1 to be set aside again", func() bool { return r.undelivered()["m1"].State == proto.UndeliveredFailed })
		unsent(r, ids...)
	}
	once := func(r *queuedSwitchRig, to string) {
		r.t.Helper()
		if r.retry("m1") {
			r.t.Fatal("the message was already sent again")
		}
		if !r.retry("m1") {
			r.t.Fatal("a second press is taken for a new retry")
		}
		r.wantSent("m1>" + to)
		if !r.retry("m1") {
			r.t.Fatal("a press after the delivery is taken for a new retry")
		}
		r.wantSent("m1>" + to)
		r.wantTexts()
	}
	t.Run("after the others were set aside, before the failure is saved", func(t *testing.T) {
		r := setUp(t)
		aside := r.gate(&r.d.aside)
		r.refusePreparations(true)
		r.setTurn(proto.StatusIdle)
		r.until("the messages of op-2 to be set aside", aside.arrived)
		r.retry("m1")
		aside.release()
		r.untilFailed("op-2")
		r.wantSent()
		r.until("m1 to be set aside again", func() bool { return r.undelivered()["m1"].State == proto.UndeliveredFailed })
		unsent(r, "m1")
		r.refusePreparations(false)
		once(r, "busy-chat")
	})
	t.Run("asked before the failure, saved after it", func(t *testing.T) {
		r := setUp(t)
		g, done := stopped(r)
		r.refusePreparations(true)
		r.setTurn(proto.StatusIdle)
		r.untilFailed("op-2")
		g.release()
		asideAgain(r, <-done, "m1")
		once(r, "busy-chat")
	})
	t.Run("asked on a connection that then refuses", func(t *testing.T) {
		r := setUp(t)
		r.send("m2")
		r.d.noClaims.Store(true)
		r.hub.callMu.Lock()
		r.hub.refuse["prepared-chat"] = errRefused
		r.hub.callMu.Unlock()
		r.setTurn(proto.StatusIdle)
		r.until("the new connection", func() bool { return r.state().Epoch == 2 })
		g, done := stopped(r)
		r.d.noClaims.Store(false)
		r.untilFailed("op-2")
		r.putAway("op-2")
		g.release()
		asideAgain(r, <-done, "m1", "m2")
		once(r, "busy-chat")
	})
	t.Run("put away and chosen again meanwhile, over a restart", func(t *testing.T) {
		r := setUp(t)
		g, done := stopped(r)
		r.refusePreparations(true)
		r.setTurn(proto.StatusIdle)
		r.untilFailed("op-2")
		r.refusePreparations(false)
		r.putAway("op-2")
		r.again()
		r.queueAt(1, "op-3")
		g.release()
		if a := <-done; a.code != http.StatusOK {
			t.Fatalf("retry: %d %s", a.code, a.raw)
		}
		r.restart(nil)
		r.wantSent() // it was for op-2, and waits behind op-3
		r.setTurn(proto.StatusIdle)
		r.until("the new connection", func() bool { return r.state().Epoch == 2 })
		r.wantSent()
		r.until("m1 to be set aside again", func() bool { return r.undelivered()["m1"].State == proto.UndeliveredFailed })
		r.retry("m1")
		r.wantSent("m1>prepared-chat-1")
		r.wantTexts()
	})
	t.Run("the choice is cancelled", func(t *testing.T) {
		r := setUp(t)
		r.retry("m1")
		r.wantSent()
		r.putAway("op-2")
		r.wantSent("m1>busy-chat")
		r.wantTexts()
	})
	t.Run("nobody can tell the choice", func(t *testing.T) {
		r := setUp(t)
		r.putAway("op-2")
		r.d.noBook.Store(true)
		code, raw := r.call(http.MethodPost, "undelivered/m1/retry?machine_id=server", "")
		r.d.noBook.Store(false)
		asideAgain(r, answer{code, raw}, "m1")
		once(r, "busy-chat")
	})
}
