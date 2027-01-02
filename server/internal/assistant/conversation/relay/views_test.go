package relay

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/relayfold/quoteverify"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type quietHost struct{}

func (quietHost) InTurnBusy(string) bool    { return false }
func (quietHost) PendingSwitch(string) bool { return false }
func (quietHost) WakeSwitch()               {}

// pick reports whether a round has a message go into idle conversation to.
func pick(t *testing.T, b *Ledger, to string) bool {
	t.Helper()
	c := proto.Session{SessionID: to, Status: proto.StatusIdle}
	return slices.ContainsFunc(b.Round(t.Context(), []proto.Session{c}, []ListedSession{{Session: c}}, quietHost{}), Turn.Due)
}

func TestLedgerViewsAndRecovery(t *testing.T) {
	t.Run("a view is a copy, but for what a message points to", func(t *testing.T) {
		b := ledgerOf(t, &ledgerHost{}, state{})
		msg := sendFrom("a", "one")
		msg.Quote = &quoteverify.Request{BriefRequest: briefs.BriefRequest{Text: "quoted", Via: []string{"a"}}}
		msg.Chat = &ChatReply{IDs: []string{"1"}}
		signal := supervisequeue.Signal{Todo: "one", Kind: supervisequeue.SigReview, Key: "k"}
		b.st.Queue.put("side", []Message{msg, sendFrom("a", "two")})
		b.st.SupervisePending[signal.ID()] = signal
		v, ok := b.ReadSignals(t.Context())
		got := v.Queues["side"]
		failIf(t, !ok || got[0] != b.st.Queue.of("side")[0] || got[0].Quote != msg.Quote || got[0].Chat != msg.Chat, "the message is another value than the queue's")
		got[0], got[1] = got[1], Message{}
		signal.Key = "changed"
		v.Pending[signal.ID()] = signal
		delete(v.Queues, "side")
		wantTexts(t, "the queue", b.st.Queue.of("side"), "one", "two")
		failIf(t, b.st.SupervisePending[signal.ID()].Key != "k", "a reader changed the signals")
	})
	t.Run("what is on its way", func(t *testing.T) {
		b := ledgerOf(t, &ledgerHost{}, state{Queue: linesOf(map[string][]Message{"side": {sendFrom("a", "one")}})})
		failIf(t, !pick(t, b, "side") || pick(t, b, "side"), "one message goes at a time")
		v, _ := b.ReadSignals(t.Context())
		failIf(t, !v.Sending("side") || !v.Held("side") || !b.ExecutionView(t.Context(), "side", false).Sending || !b.BlocksPreemption("side"), "nobody sees that it is on its way")
		b.GiveUpPicked("server", "side")
		b.EndPicked()
		v, _ = b.ReadSignals(t.Context())
		failIf(t, v.Sending("side") || b.QueueCount("side") != 1 || b.InflightCount() != 0, "given up, it goes on")
	})
	t.Run("a state that cannot be read", func(t *testing.T) {
		b := newLedger(&ledgerHost{unread: errors.New("corrupt")})
		_, signals := b.ReadSignals(t.Context())
		_, senders := b.WaitingSenders(t.Context())
		_, patrol := b.PatrolView(t.Context())
		_, waiting := b.WaitingFor("side")
		failIf(t, signals || senders || patrol || waiting || !b.Unresolved("side"), "an unread state passes for an empty one")
	})
	t.Run("a setup that is missing", func(t *testing.T) {
		b := ledgerOf(t, &ledgerHost{}, state{Queue: linesOf(map[string][]Message{"side": {sendFrom("a", "one")}})})
		b.PaceFailure("server", "server", "side", &rpc.Error{Code: "launcher_missing"})
		failIf(t, len(b.SetupTargets()) != 1 || pick(t, b, "side"), "it goes on trying")
		b.ResumeSetup(t.Context(), "server", "", func(a, b string) bool { return a == b })
		failIf(t, len(b.SetupTargets()) != 0 || !pick(t, b, "side"), "the setup changed, and it still waits")
		b.EndPicked()
	})
	t.Run("the owner asks for what a setup holds", func(t *testing.T) {
		for code, timed := range map[string]bool{"launcher_missing": true, assistantwire.CodeCodexHomeMismatch: false} {
			b := ledgerOf(t, &ledgerHost{}, state{Queue: linesOf(map[string][]Message{"side": {sendFrom("a", "one")}})})
			b.PaceFailure("server", "server", "side", &rpc.Error{Code: code})
			failIf(t, b.timed("side") != timed || pick(t, b, "side"), "%s: timer %v, or it goes on trying", code, b.timed("side"))
			failIf(t, b.RetryNow(t.Context(), "other") || pick(t, b, "side"), "%s: asking for another conversation ends the hold", code)
			failIf(t, !b.RetryNow(t.Context(), "side") || b.timed("side") || !pick(t, b, "side"), "%s: the owner asked, and it still waits", code)
			b.EndPicked()
		}
	})
	t.Run("a conversation that takes nothing", func(t *testing.T) {
		b := ledgerOf(t, &ledgerHost{}, state{})
		b.NoteUnreachable("side", proto.CodeAgyChannelRequired)
		failIf(t, !b.IsUnreachable("side") || b.IsUnreachable("other"), "unreachable is not kept apart")
		b.Reached("side")
		failIf(t, b.IsUnreachable("side"), "it took a message")
	})
	t.Run("no timer outlives a stop", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := &ledgerHost{}
			b := ledgerOf(t, h, state{})
			b.ArmDrain("server", "side", time.Hour)
			b.ArmDrain("server", "side", time.Minute) // the last one counts
			time.Sleep(time.Minute + time.Second)     // sleep-ok: on the bubble's clock, past the armed drain timer
			synctest.Wait()
			failIf(t, len(h.drained) != 1 || <-h.drained != "side", "the last timer did not fire, or the first did")
			var arming sync.WaitGroup
			for range 8 {
				arming.Go(func() { b.ArmDrain("server", "side", time.Minute) })
			}
			arming.Wait()
			h.stopping = true
			b.StopHolds()
			b.ArmDrain("server", "other", time.Minute)
			time.Sleep(time.Hour + time.Minute) // sleep-ok: on the bubble's clock, past any stopped timer to prove none fires
			synctest.Wait()
			failIf(t, len(h.drained) != 0 || len(b.holds) != 0, "%d drains after the stop", len(h.drained))
		})
	})
	t.Run("a message that went in", func(t *testing.T) {
		b := ledgerOf(t, &ledgerHost{}, state{Queue: linesOf(map[string][]Message{"side": {sendFrom("a", "one")}})})
		failIf(t, !pick(t, b, "side"), "nothing went")
		head, _, _ := b.PickedHead("side")
		sent := Sent{Row: ListedSession{Session: proto.Session{SessionID: "side"}}, Machine: "server", Msg: head, Outcome: Tried(head, head).Accepted().Leaves(), Accepted: true, Leaves: true}
		settled, _, ok := b.SettlePicked(sent)
		b.EndPicked()
		failIf(t, !ok || !settled.Left() || b.QueueCount("side") != 0 || b.timed("side"), "left %v, a timer waits: %v", settled.Left(), b.timed("side"))
	})
	t.Run("a removal that is not saved", func(t *testing.T) {
		h := &ledgerHost{}
		b := ledgerOf(t, h, state{Queue: linesOf(map[string][]Message{"side": {sendFrom("a", "one")}})})
		pick(t, b, "side")
		head, _, _ := b.PickedHead("side")
		h.onWrite(func(state) (bool, error) { return false, context.DeadlineExceeded })
		settled, _, _ := b.SettlePicked(Sent{Row: ListedSession{Session: proto.Session{SessionID: "side"}}, Machine: "server", Msg: head, Outcome: Tried(head, head).Accepted().Leaves().Told(), Accepted: true, Leaves: true})
		b.EndPicked()
		h.onWrite(nil)
		failIf(t, settled.Left() || b.QueueCount("side") != 1 || !b.Stuck("side", head) || !b.timed("side"), "left %v, %d wait", settled.Left(), b.QueueCount("side"))
	})
}
