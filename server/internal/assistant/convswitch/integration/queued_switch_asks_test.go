package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// toldDevices is a devices layer whose rows are what the computer said last, which can be older than its turn.
type toldDevices struct {
	queuedSwitchDevices
	unlisted atomic.Bool // the present connection has not told its sessions
	old      atomic.Bool // its node cannot be asked
}

func (d *toldDevices) CurrentConnectionListed(string) bool { return !d.unlisted.Load() }

func (d *toldDevices) NodeAnnounced(_, capability string) bool {
	return capability == nodeproto.AssistantSegmentClear && !d.old.Load()
}

func (d *toldDevices) tell(rows []proto.Session) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.rows["server"] = slices.Clone(rows)
	for i := range d.rows["server"] {
		d.rows["server"][i].Cwd = "/home/user/.persona/assistant" // where a conversation of the assistant's runs
	}
}

// newToldRig is a rig on such a layer. answer is the computer's own word on the turn.
func newToldRig(t *testing.T, answer func(context.Context) (json.RawMessage, error)) *queuedSwitchRig {
	r := newStillQueuedSwitchRig(t)
	r.devs = &toldDevices{queuedSwitchDevices: queuedSwitchDevices{&lookupTestDevices{Devices: devices.New(devices.Options{}), rows: map[string][]proto.Session{}}, r.hub}}
	r.answer(answer)
	r.wake()
	r.restart(r.devs)
	return r
}

func (r *queuedSwitchRig) answer(answer func(context.Context) (json.RawMessage, error)) {
	r.hub.callMu.Lock()
	defer r.hub.callMu.Unlock()
	r.hub.turn = answer
}

func (r *queuedSwitchRig) asked() (n int) {
	r.hub.callMu.Lock()
	defer r.hub.callMu.Unlock()
	for _, method := range r.hub.methods {
		if method == "assistant.segment.turn" {
			n++
		}
	}
	return n
}

func says(raw string) func(context.Context) (json.RawMessage, error) {
	return func(context.Context) (json.RawMessage, error) { return json.RawMessage(raw), nil }
}

// The manager's row of a conversation can be from before a restart or a lost link, or have come in the wrong order. A
// queued switch goes by it only once the conversation's computer has told its sessions on this connection and says itself
// that the turn is over.
func TestQueuedSwitchAsksTheComputer(t *testing.T) {
	silent := func(ctx context.Context) (json.RawMessage, error) { <-ctx.Done(); return nil, ctx.Err() }
	failed := func(context.Context) (json.RawMessage, error) { return nil, errors.New("the link was lost") }
	for name, answer := range map[string]func(context.Context) (json.RawMessage, error){
		"it runs":            says(`{"status":"working","reason":"segment_turn_unverified"}`),
		"it asks":            says(`{"status":"blocked","reason":"` + string(assistantwire.SegmentInteraction) + `"}`),
		"background work":    says(`{"status":"idle","reason":"` + string(assistantwire.SegmentBackground) + `"}`),
		"it is busy":         says(`{"status":"idle","reason":"` + string(assistantwire.SegmentBusy) + `"}`),
		"the question fails": failed,
		"no answer":          silent,
	} {
		t.Run(name, func(t *testing.T) {
			r := newToldRig(t, answer)
			r.queue("op-1", "fallback", "new-model")
			r.send("m1")
			r.setTurn(proto.StatusIdle)
			r.wantWaiting("began on the row alone")
			if r.asked() == 0 {
				t.Fatal("the computer was not asked")
			}
			r.answer(says(`{"status":"idle"}`))
			r.wantSent("m1>prepared-chat-1")
			if n := len(r.preparations()); n != 1 {
				t.Fatalf("prepared %d times", n)
			}
		})
	}
	for name, rests := range map[string]string{"at rest": `{"status":"idle"}`, "its process has gone": `{"status":"unknown","reason":"segment_turn_unverified"}`} {
		t.Run(name, func(t *testing.T) {
			r := newToldRig(t, says(rests))
			r.queue("op-1", "fallback", "new-model")
			r.send("m1")
			r.setTurn(proto.StatusIdle)
			r.wantSent("m1>prepared-chat-1")
		})
	}
	t.Run("a node that cannot be asked", func(t *testing.T) {
		r := newToldRig(t, failed)
		r.devs.old.Store(true)
		r.queue("op-1", "fallback", "new-model")
		r.send("m1")
		r.setTurn(proto.StatusIdle)
		r.wantSent("m1>prepared-chat-1")
		if n := r.asked(); n != 0 {
			t.Fatalf("asked %d times", n)
		}
	})
	t.Run("a connection that has told nothing yet", func(t *testing.T) {
		r := newToldRig(t, says(`{"status":"idle"}`))
		r.devs.unlisted.Store(true)
		r.queue("op-1", "fallback", "new-model")
		r.send("m1")
		r.setTurn(proto.StatusIdle)
		r.wantWaiting("began on a row of an earlier connection")
		if n := r.asked(); n != 0 {
			t.Fatalf("asked %d times", n)
		}
		r.devs.unlisted.Store(false)
		r.wantSent("m1>prepared-chat-1")
	})
	t.Run("chosen on a row that only looks idle", func(t *testing.T) {
		r := newToldRig(t, says(`{"status":"working"}`))
		r.setTurn(proto.StatusIdle)
		r.wake()
		r.queue("op-1", "fallback", "new-model") // it answers that the switch waits
		r.send("m1")
		r.wantWaiting("switched at once")
		r.answer(says(`{"status":"done"}`))
		r.wantSent("m1>prepared-chat-1")
	})
}

// While the computer owes its answer, a cancel and another choice are taken at once.
func TestQueuedSwitchSilentComputerHoldsUpNobody(t *testing.T) {
	asked := make(chan struct{}, 100)
	r := newToldRig(t, func(ctx context.Context) (json.RawMessage, error) {
		asked <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	})
	arrives := func() { // a question that is open now
		for len(asked) > 0 {
			<-asked
		}
		r.until("a question", func() bool { return len(asked) > 0 })
	}
	r.queue("op-1", "fallback", "first-model")
	r.send("m1")
	r.setTurn(proto.StatusIdle)
	arrives()
	r.queue("op-2", "other", "second-model")
	if st := r.state(); st.Waiting == nil || st.Waiting.OperationID != "op-2" {
		t.Fatalf("the later choice is not taken: %+v", st.Waiting)
	}
	arrives()
	if code, raw := r.call(http.MethodDelete, "switch/op-2?machine_id=server", ""); code != http.StatusOK || !strings.Contains(raw, `"cancelled"`) {
		t.Fatalf("cancel: %d %s", code, raw)
	}
	r.wantSent("m1>busy-chat")
	if st := r.state(); st.Waiting != nil || st.Epoch != 1 || len(r.preparations()) != 0 {
		t.Fatalf("after the cancel: %+v", st)
	}
}
