package undelivered

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// slowWakes is a node whose kept sends each take until they are released, as a runtime's cold start does.
type slowWakes struct {
	mu      sync.Mutex
	started []string                 // the sends that reached the node, by client_msg_id
	hold    map[string]chan struct{} // a send answers once its channel closes; without one it answers at once
	answer  func(id string) error
}

func (w *slowWakes) call(ctx context.Context, _, method string, params any) (any, error) {
	if method != assistantwire.DeviceSessionSend {
		return nil, nil
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	var p struct {
		ID string `json:"client_msg_id"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	w.mu.Lock()
	w.started = append(w.started, p.ID)
	hold, answer := w.hold[p.ID], w.answer
	w.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if answer != nil {
		return nil, answer(p.ID)
	}
	return nil, nil
}

func (w *slowWakes) sent() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.started)
}

func runLoop(t *testing.T, c *Component) {
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { c.Loop(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	synctest.Wait()
}

func keepRefused(t *testing.T, c *Component, sid, id, code string, reason assistantwire.BusyReason) proto.UndeliveredMessage {
	t.Helper()
	m, err := c.KeepUndelivered(t.Context(), assistantwire.KeepUndeliveredParams{
		MachineID: "server", SessionID: sid, Params: map[string]any{"text": "hello " + id, "client_msg_id": id},
		Human: true, Lang: "en", Code: code, Reason: reason,
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func shown(t *testing.T, c *Component, sid string) []proto.UndeliveredMessage {
	t.Helper()
	views, ok := c.Views(t.Context())
	if !ok {
		t.Fatal("the kept messages could not be read")
	}
	var out []proto.UndeliveredMessage
	for _, k := range views[sid] {
		out = append(out, k.Shown())
	}
	return out
}

// An idle conversation being woken has no work that could end, so its message goes at once, without the busy backoff
// (#53222). It reads as waking, never as waiting for work or as undelivered, for as long as the wake takes. Later
// messages and a repeat of the same one stay behind it, in order, each sent once.
func TestWakingConversationGetsItsMessageAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, h := newBook(t)
		node := &slowWakes{hold: map[string]chan struct{}{"first": make(chan struct{})}}
		h.HandleCalls(node.call)
		runLoop(t, c)
		start := time.Now()
		kept := keepRefused(t, c, "conv1", "first", assistantwire.CodeConversationBusy, assistantwire.BusyReasonWaking)
		synctest.Wait()
		if got := node.sent(); !slices.Equal(got, []string{"first"}) || time.Since(start) != 0 {
			t.Fatalf("sent %q after %v, want the message sent at once", got, time.Since(start))
		}
		keepRefused(t, c, "conv1", "second", assistantwire.CodeUndeliveredAhead, "")
		keepRefused(t, c, "conv1", "first", assistantwire.CodeConversationBusy, assistantwire.BusyReasonWaking)
		<-time.After(20 * time.Second) // ticks and wakes pass while the runtime still starts
		synctest.Wait()
		if got := node.sent(); !slices.Equal(got, []string{"first"}) {
			t.Fatalf("sent %q while the first is still on its way", got)
		}
		list := shown(t, c, "conv1")
		if len(list) != 2 || list[1].ID != "second" {
			t.Fatalf("kept %+v, want the two messages in order", list)
		}
		want := i18n.T(i18n.En, "assistant-undelivered.waking")
		for when, m := range map[string]proto.UndeliveredMessage{"kept": kept, "during the wake": list[0]} {
			if m.State != proto.UndeliveredWaiting || !m.Queued || m.Blocker != proto.UndeliveredBlockerWaking || m.Error != want {
				t.Errorf("%s: %+v, want it queued as waking with %q", when, m, want)
			}
		}
		close(node.hold["first"])
		synctest.Wait()
		if got := node.sent(); !slices.Equal(got, []string{"first", "second"}) || c.HasWaiting("conv1") {
			t.Fatalf("sent %q (still waiting: %v), want both, in order", got, c.HasWaiting("conv1"))
		}
	})
}

// A conversation at work keeps its own words and its wait.
func TestBusyConversationStillWaitsForItsWork(t *testing.T) {
	for _, reason := range []assistantwire.BusyReason{"", assistantwire.BusyReasonTurn, "from_a_newer_node"} {
		synctest.Test(t, func(t *testing.T) {
			c, h := newBook(t)
			node := &slowWakes{}
			h.HandleCalls(node.call)
			runLoop(t, c)
			m := keepRefused(t, c, "conv1", "busy", assistantwire.CodeConversationBusy, reason)
			if !m.Queued || m.Blocker != "" || m.Error != i18n.T(i18n.En, "assistant-undelivered.busy") {
				t.Fatalf("reason %q: %+v, want the line for current work", reason, m)
			}
			<-time.After(undeliveredBackoff[0] - time.Second)
			synctest.Wait()
			if got := node.sent(); len(got) != 0 {
				t.Fatalf("reason %q: sent %q before the backoff ended", reason, got)
			}
		})
	}
}

// Another conversation's slow wake does not hold up a message kept meanwhile.
func TestSlowWakeHoldsNoOtherConversation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, h := newBook(t)
		node := &slowWakes{hold: map[string]chan struct{}{"slow": make(chan struct{})}}
		h.HandleCalls(node.call)
		runLoop(t, c)
		keepRefused(t, c, "conv1", "slow", assistantwire.CodeConversationBusy, assistantwire.BusyReasonWaking)
		synctest.Wait()
		keepRefused(t, c, "conv2", "other", assistantwire.CodeConversationBusy, assistantwire.BusyReasonWaking)
		synctest.Wait()
		if got := node.sent(); !slices.Equal(got, []string{"slow", "other"}) || c.HasWaiting("conv2") || !c.HasWaiting("conv1") {
			t.Fatalf("sent %q, want the other conversation's message delivered during the slow wake", got)
		}
		close(node.hold["slow"])
		synctest.Wait()
		if c.HasWaiting("conv1") {
			t.Fatal("the slow conversation's message is still kept")
		}
	})
}

// A wake that does not work out falls back to the usual handling: backoff after a refusal, a look after a try in doubt.
func TestWakeThatFailsIsNotRepeatedAtOnce(t *testing.T) {
	refused := func(code, data string) error { return &rpc.Error{Code: code, Data: json.RawMessage(data)} }
	for name, tc := range map[string]struct {
		err    error
		shown  string
		queued bool
	}{
		"refused as waking again": {refused(assistantwire.CodeConversationBusy, `{"delivered":"none","reason":"waking"}`), "waking", true},
		"now at work":             {refused(assistantwire.CodeConversationBusy, `{"delivered":"none","reason":"turn"}`), "busy", true},
		"could not start":         {refused("start_failed", `{"delivered":"none"}`), "not_started", false},
		"no answer":               {context.DeadlineExceeded, "not_started", false},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, h := newBook(t)
				node := &slowWakes{answer: func(string) error { return tc.err }}
				h.HandleCalls(node.call)
				runLoop(t, c)
				keepRefused(t, c, "conv1", "m1", assistantwire.CodeConversationBusy, assistantwire.BusyReasonWaking)
				<-time.After(undeliveredBackoff[0] - time.Second)
				synctest.Wait()
				if got := node.sent(); len(got) != 1 {
					t.Fatalf("sent %d times within the first backoff step, want once", len(got))
				}
				list := shown(t, c, "conv1")
				if len(list) != 1 || list[0].Error != i18n.T(i18n.En, "assistant-undelivered."+tc.shown) || list[0].Queued != tc.queued {
					t.Fatalf("shown %+v, want %q, queued %v", list, tc.shown, tc.queued)
				}
				if waking := list[0].Blocker == proto.UndeliveredBlockerWaking; waking != (tc.shown == "waking") {
					t.Fatalf("blocker %q with %q", list[0].Blocker, tc.shown)
				}
			})
		})
	}
}

// A wake that comes as the manager stops starts no further pass.
func TestCanceledLoopServesNoMoreWakes(t *testing.T) {
	for range 20 { // the loop may see the cancellation or the wake first
		synctest.Test(t, func(t *testing.T) {
			c, h := newBook(t)
			keepRefused(t, c, "conv1", "m1", assistantwire.CodeConversationBusy, assistantwire.BusyReasonWaking)
			h.setConversationDisabled(true) // each pass asks once about the due message and leaves it
			before := h.conversationDisabledChecks()
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			c.Loop(ctx)
			if got := h.conversationDisabledChecks() - before; got != 1 {
				t.Fatalf("%d passes on a canceled loop, want only the one it began with", got)
			}
		})
	}
}

// Every language tells a wake from a wait for current work.
func TestWakingLineInEveryLanguage(t *testing.T) {
	lines := map[string]bool{}
	for _, l := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		waking := i18n.T(l, "assistant-undelivered.waking")
		if waking == "assistant-undelivered.waking" || waking == i18n.T(l, "assistant-undelivered.busy") {
			t.Errorf("%s: %q", l, waking)
		}
		lines[waking] = true
	}
	if len(lines) != 3 {
		t.Errorf("lines are not translated: %q", slices.Sorted(maps.Keys(lines)))
	}
}
