package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const lateID = "late"

// gate stops the first call that comes to it until open.
type gate struct {
	once, opened sync.Once
	came, open   chan struct{}
}

func newGate() *gate { return &gate{came: make(chan struct{}), open: make(chan struct{})} }

func (g *gate) pass(ctx context.Context) error {
	if g == nil {
		return nil
	}
	g.once.Do(func() { close(g.came) })
	select {
	case <-g.open:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (g *gate) release() { g.opened.Do(func() { close(g.open) }) }

func (g *gate) arrived() bool {
	select {
	case <-g.came:
		return true
	default:
		return false
	}
}

func (s *queuedSwitchStore) ResolveConversationPreparation(ctx context.Context, machine, session, operation, outcome, reason string) error {
	if outcome == "rejected" {
		if err := s.rejecting.Load().pass(ctx); err != nil {
			return err
		}
	}
	return s.DB.ResolveConversationPreparation(ctx, machine, session, operation, outcome, reason)
}

func (s *queuedSwitchStore) EnqueueConversationInput(ctx context.Context, machine, session, id string, epoch int64, payload json.RawMessage) error {
	if id == lateID {
		if err := s.sending.Load().pass(ctx); err != nil {
			return err
		}
	}
	return s.DB.EnqueueConversationInput(ctx, machine, session, id, epoch, payload)
}

func (s *queuedSwitchStore) ClaimConversationInput(ctx context.Context, machine, session string, epoch int64) (*db.ConversationInput, error) {
	one := false
	if s.noClaims.Load() {
		if one = s.oneClaim.CompareAndSwap(true, false); !one {
			return nil, nil
		}
	}
	input, err := s.DB.ClaimConversationInput(ctx, machine, session, epoch)
	if one && (input == nil || err != nil) {
		s.oneClaim.Store(true) // it got none, so the next one may
	}
	return input, err
}

// AcquireConversationLease stops a send between its read of the conversation and its lease. The caller gives the lease a
// few seconds, so the wait is not under that limit. While a lease is live no epoch can change (migration
// 20261130180000), so this is the only place where a send can fall behind one.
func (s *queuedSwitchStore) AcquireConversationLease(ctx context.Context, req db.ConversationLeaseRequest) (*db.ConversationLease, *db.LogicalConversation, error) {
	g := s.leasing.Load()
	if g == nil || req.Kind != db.LeaseSend || req.Epoch != 2 {
		return s.DB.AcquireConversationLease(ctx, req)
	}
	wait, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Minute)
	defer cancel()
	if err := g.pass(wait); err != nil {
		return nil, nil, err
	}
	fresh, done := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer done()
	return s.DB.AcquireConversationLease(fresh, req)
}

func (r *queuedSwitchRig) putAway(operation string) {
	r.t.Helper()
	if code, raw := r.call(http.MethodDelete, "switch/"+operation+"?machine_id=server", ""); code != http.StatusOK {
		r.t.Fatalf("put away %s: %d %s", operation, code, raw)
	}
}

// retry is the owner sending message id again. A pass that holds the conversation for a moment answers so, and is asked
// again a few times; any other refusal ends the test. repeated is the hub's word that this was done before.
func (r *queuedSwitchRig) retry(id string) (repeated bool) {
	r.t.Helper()
	for try := 0; ; try++ {
		code, raw := r.call(http.MethodPost, "undelivered/"+id+"/retry?machine_id=server", "")
		if code == http.StatusOK {
			var reply struct{ Repeated bool }
			must(r.t, json.Unmarshal([]byte(raw), &reply))
			return reply.Repeated
		}
		var refusal struct{ Error string }
		_ = json.Unmarshal([]byte(raw), &refusal)
		busy := code == http.StatusConflict && slices.ContainsFunc([]i18n.Lang{"en", "zh-Hans", "ja"}, func(l i18n.Lang) bool {
			return refusal.Error == i18n.T(l, "assistant-undelivered.sending_now")
		})
		if !busy || try == 20 {
			r.t.Fatalf("retry %s, try %d: %d %s", id, try+1, code, raw)
		}
		r.t.Logf("retry %s, try %d: held for a moment: %s", id, try+1, raw)
		<-time.After(50 * time.Millisecond) // between two requests; nothing is decided by it
	}
}

// wantTexts sees that each delivery to the earlier connection carried its message word for word, and that each other
// one holds it (the first message of a new connection comes with what was said before).
func (r *queuedSwitchRig) wantTexts() {
	r.t.Helper()
	r.hub.callMu.Lock()
	defer r.hub.callMu.Unlock()
	for i, sent := range r.hub.sent {
		id, to, _ := strings.Cut(sent, ">")
		want := id + " words"
		if got := r.hub.texts[i]; got != want && (to == "busy-chat" || !strings.Contains(got, want)) {
			r.t.Errorf("%s arrived as %q", sent, got)
		}
	}
}

func (r *queuedSwitchRig) wantUnsent(ids ...string) {
	r.t.Helper()
	m := r.undelivered()
	for _, id := range ids {
		if m[id].State != proto.UndeliveredFailed || m[id].Error == "" || m[id].Text != id+" words" {
			r.t.Fatalf("%s is not kept as unsent: %+v", id, m[id])
		}
	}
}

// A send read that op-1 waits, and writes its message only after op-1 failed and the others were set aside. Whatever the
// person did in between, no connection gets that message until its owner sends it again.
func TestQueuedSwitchLateMessageNeedsItsOwner(t *testing.T) {
	refused := &rpc.Error{Code: "bad_request", Message: "model is not available", Data: json.RawMessage(`{"delivered":"none"}`)}
	again := func(r *queuedSwitchRig, operations ...string) {
		r.setTurn(proto.StatusWorking)
		r.wake() // the manager sees it work before the next choice
		for _, operation := range operations {
			r.queue(operation, "other", "newer-model")
		}
	}
	for name, tc := range map[string]struct {
		before, after func(*queuedSwitchRig) // the message being queued
		sent          []string
		on            string // where the conversation runs in the end
	}{
		"failure shown":    {on: "busy-chat"},
		"failure put away": {before: func(r *queuedSwitchRig) { r.putAway("op-1") }, on: "busy-chat"},
		"queued again and switched": {
			before: func(r *queuedSwitchRig) { r.putAway("op-1"); again(r, "op-2"); r.send("m2") },
			after:  func(r *queuedSwitchRig) { r.setTurn(proto.StatusIdle) },
			sent:   []string{"m2>prepared-chat-1"}, on: "prepared-chat-1",
		},
		"chosen three times more": {
			before: func(r *queuedSwitchRig) { again(r, "op-2", "op-3", "op-4"); r.send("m2") },
			after:  func(r *queuedSwitchRig) { r.setTurn(proto.StatusIdle) },
			sent:   []string{"m2>prepared-chat-1"}, on: "prepared-chat-1",
		},
		"queued again and cancelled": {
			before: func(r *queuedSwitchRig) { r.putAway("op-1"); again(r, "op-2"); r.send("m2") },
			after:  func(r *queuedSwitchRig) { r.putAway("op-2") },
			sent:   []string{"m2>busy-chat"}, on: "busy-chat",
		},
		"restarted": {
			before: func(r *queuedSwitchRig) { r.putAway("op-1"); stop := r.stop; r.stop = nil; stop() },
			after:  func(r *queuedSwitchRig) { r.restart(nil) }, on: "busy-chat",
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newQueuedSwitchRig(t)
			rejecting, sending := newGate(), newGate()
			r.d.rejecting.Store(rejecting)
			r.d.sending.Store(sending)
			var once sync.Once
			release := func() { once.Do(func() { close(sending.open) }) }
			t.Cleanup(release)
			r.queue("op-1", "fallback", "new-model")
			r.send("m1")
			r.hub.callMu.Lock()
			r.hub.fail["assistant.segment.prepare"] = refused
			r.hub.callMu.Unlock()
			r.setTurn(proto.StatusIdle)
			r.until("the refused preparation", rejecting.arrived)
			r.hear("busy-chat", lateID)
			done := make(chan error, 1)
			go func(s *assistant.Service) {
				done <- s.Call(t.Context(), "server", assistant.DeviceAssistantSend, map[string]any{"session_id": "busy-chat", "text": lateID + " words", "client_msg_id": lateID}, nil)
			}(r.s)
			r.until("the late send to have read the switch", sending.arrived)
			r.hub.callMu.Lock()
			delete(r.hub.fail, "assistant.segment.prepare")
			r.hub.callMu.Unlock()
			close(rejecting.open)
			r.until("the switch to fail", func() bool {
				st := r.state()
				return st.Waiting != nil && st.Waiting.Phase == "failed"
			})
			r.wantUnsent("m1")
			if tc.before != nil {
				tc.before(r)
			}
			release()
			if err := <-done; err != nil {
				t.Fatalf("the late send: %v", err)
			}
			if tc.after != nil {
				tc.after(r)
			}
			r.wantSent(tc.sent...)
			r.until("the late message to be set aside", func() bool { return r.undelivered()[lateID].State == proto.UndeliveredFailed })
			r.wantSent(tc.sent...)
			r.wantUnsent("m1", lateID)

			sent := append(slices.Clone(tc.sent), lateID+">"+tc.on)
			r.retry(lateID)
			r.wantSent(sent...)
			if !r.retry(lateID) { // pressed again after it arrived
				t.Fatal("a retry after the delivery is taken for a new one")
			}
			r.wantSent(sent...)
			r.wantUnsent("m1")
			r.wantTexts()
		})
	}
}

// The new connection has the conversation and refuses the first message. A send that read the conversation in
// between was for that connection: it does not go to the earlier one when it goes once more in the epoch the
// conversation went back to, whatever happened since.
func TestQueuedSwitchSendBegunOnTheRefusedConnection(t *testing.T) {
	for name, tc := range map[string]struct {
		saves int64 // failed writes of the switch book as the switch fails
		since func(*queuedSwitchRig)
		also  []string // other messages that stay unsent
	}{
		"put away":                  {since: func(r *queuedSwitchRig) { r.putAway("op-1") }},
		"saved after failed writes": {saves: 3, since: func(r *queuedSwitchRig) { r.putAway("op-1") }},
		"a second one refuses too": {since: func(r *queuedSwitchRig) {
			r.putAway("op-1")
			r.again()
			r.queueAt(3, "op-2")
			r.send("m2")
			r.setTurn(proto.StatusIdle)
			r.untilFailed("op-2")
			r.putAway("op-2")
		}, also: []string{"m2"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newQueuedSwitchRig(t)
			leasing := r.gate(&r.d.leasing)
			r.queue("op-1", "fallback", "new-model")
			r.send("m1")
			r.d.noClaims.Store(true)
			r.hub.callMu.Lock()
			r.hub.refuse["prepared-chat"] = errRefused
			r.hub.callMu.Unlock()
			r.setTurn(proto.StatusIdle)
			r.until("the new connection", func() bool { return r.state().Epoch == 2 })
			r.hear("busy-chat", lateID)
			done := make(chan error, 1)
			go func() {
				done <- r.s.Call(t.Context(), "server", assistant.DeviceAssistantSend, map[string]any{"session_id": "busy-chat", "text": lateID + " words", "client_msg_id": lateID}, nil)
			}()
			r.until("the send on the new connection", leasing.arrived)
			r.d.bookWrites.Store(tc.saves)
			r.d.noClaims.Store(false)
			r.untilFailed("op-1")
			if st := r.state(); st.Epoch != 3 {
				t.Fatalf("the conversation did not go back: %+v", st)
			}
			tc.since(r)
			leasing.release()
			if err := <-done; err != nil {
				t.Fatalf("the send: %v", err)
			}
			r.wantSent()
			r.until("the late message to be set aside", func() bool { return r.undelivered()[lateID].State == proto.UndeliveredFailed })
			r.wantUnsent(append([]string{"m1", lateID}, tc.also...)...)
			r.retry(lateID)
			r.wantSent(lateID + ">busy-chat")
			r.send("m9") // a send of now is an ordinary one
			r.wantSent(lateID+">busy-chat", "m9>busy-chat")
			r.wantTexts()
		})
	}
}

// The computer can begin a turn of its own while the switch is prepared. When the switch then fails, the owner sees at
// once that what they typed did not go in, and need not wait for that turn to end.
func TestQueuedSwitchFailureShownDuringTheNextTurn(t *testing.T) {
	r := newQueuedSwitchRig(t)
	rejecting := r.gate(&r.d.rejecting)
	r.queue("op-1", "fallback", "new-model")
	r.send("m1")
	r.send("m2")
	r.refusePreparations(true)
	r.setTurn(proto.StatusIdle)
	r.until("the refused preparation", rejecting.arrived)
	r.setTurn(proto.StatusWorking)
	r.wake()
	rejecting.release()
	r.untilFailed("op-1")
	r.wantUnsent("m1", "m2") // the turn still runs
	r.wantSent()
	r.setTurn(proto.StatusIdle)
	r.wantSent()
	r.retry("m1")
	r.wantSent("m1>busy-chat")
	r.wantUnsent("m2")
}
