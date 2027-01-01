//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/a2ahop"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook/cardbooktest"
	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/inturn"
	"github.com/nwverse/persona/server/internal/assistant/outboundonce"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A child's report held behind its parent's owner turn reaches the parent in that turn, at its
// next Persona tool call, without the turn ending first; it is shown once, and not sent again after the turn.
func TestChildReportReachesTheParentAtItsNextToolCallInTheTurn(t *testing.T) {
	s, h, st, cfg, child, parent := a2aAssistantWakeFixture(t)
	ctx := t.Context()
	task, seq := seedChildReport(t, s, st, parent, child.Ref, "inturn-req-1", a2ahop.Input, "Which airport, the city or the coast?")

	s.relays.OwnerSpoke(parent.Session) // the owner is in a turn with the parent: no message can deliver the report now
	sent := len(h.sentCalls())
	task = processMemA2A(t, s, st, cfg, task.ID)
	if got := task.Events[a2ahop.EventIndex(task, seq)].Delivery; got != relaypriority.A2AQueued || len(h.sentCalls()) != sent {
		t.Fatalf("the report went out during the owner's turn: delivery %q, calls %d", got, len(h.sentCalls())-sent)
	}
	if !s.a2aHop.A2AOwnerTurnActive(parent.Session, time.Now()) {
		t.Fatal("the owner's turn ended: the test must show the report inside it")
	}

	large := proto.TextResult(strings.Repeat("x", inturn.MaxInlineToolResultBytes+1), false)
	if out := s.a2aHop.A2AAttachInTurn(ctx, parent.Session, large); len(out.Content) != 1 || a2aDeliveryNow(st, task.ID, seq) != relaypriority.A2AQueued {
		t.Fatal("oversized result changed or claimed a pending report")
	}
	out := s.a2aHop.A2AAttachInTurn(ctx, parent.Session, proto.TextResult("listed", false)) // its next tool call carries it
	if len(out.Content) != 2 || out.Content[0].Text != "listed" || !strings.Contains(out.Content[1].Text, "Which airport") {
		t.Fatalf("the tool call did not carry the child's report: %+v", out.Content)
	}
	if got := a2aDeliveryNow(st, task.ID, seq); got != relaypriority.A2ADelivered {
		t.Fatalf("report delivery %q after the tool call showed it, want delivered", got)
	}
	requireNoneHeld(t, s, parent, "already shown report")
	h.mu.Lock()
	h.sessions[parent.Machine][0].Status = proto.StatusDone
	h.mu.Unlock()
	s.relays.ObserveOwners([]proto.Session{{SessionID: parent.Session, Assistant: true, Status: proto.StatusDone, Agent: "claude"}})
	processMemA2A(t, s, st, cfg, task.ID)
	for _, c := range h.sentCalls()[sent:] {
		if strings.Contains(string(c.Params), "Which airport") {
			t.Fatalf("the report was delivered again after the turn: %s", c.Params)
		}
	}
}

// A report the delivery already sent is not shown again by a tool call.
func TestDeliveredReportIsNotAttachedAgain(t *testing.T) {
	s, _, st, _, child, parent := a2aAssistantWakeFixture(t)
	task, seq := seedChildReport(t, s, st, parent, child.Ref, "inturn-req-2", a2ahop.Input, "Two rooms or one?")
	ctx := t.Context()
	i := a2ahop.EventIndex(task, seq)
	s.a2aHop.A2AHoldInTurn(ctx, task, i, parent, child.Ref, proto.Session{Assistant: true})
	task.Events[i].Delivery = relaypriority.A2ADelivered // the ordinary delivery won the race
	if err := s.a2aHop.A2ASave(ctx, st, task); err != nil {
		t.Fatal(err)
	}
	requireNoneHeld(t, s, parent, "delivered report")
}

// Both senders use the normal authorization path. Only the receiver can consume the persisted queue.
func TestConversationRelayReachesRunningTurnInTurn(t *testing.T) {
	st := &spaceA2AStore{memA2AStore: newMemA2AStore(), rows: []db.Track{{Slug: "qa-notes", Kind: trackKindSpace, Title: "Notes", Template: trackTemplateSpace, Revision: 1}}}
	s, f := newQuietServiceOn(t, st)
	ctx := outboundonce.WithOwnerConfirmed(t.Context())
	target := proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Agent: "claude", Space: "qa-notes", Status: proto.StatusWorking}
	lead := target
	lead.SessionID, lead.Status = "lead", proto.StatusIdle
	f.setSessions("server", target, lead, proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	for _, from := range []string{"conv1", "lead"} {
		text := "Alert from " + from
		if from == "conv1" {
			text += strings.Repeat("x", 5000)
		}
		args, _ := json.Marshal(map[string]string{"id": "conv2", "text": text})
		if receipt, err := s.toolConversationSend(ctx, from, args); err != nil || !strings.Contains(receipt, "is running") {
			t.Fatalf("send from %s: %q, %v", from, receipt, err)
		}
	}
	if s.relays.QueueCount("conv2") != 2 || f.sentTo("conv2") != 0 {
		t.Fatal("busy receiver should have two pending messages and no new turn")
	}
	// A new manager has no in-memory notes. A failed claim must leave both messages available.
	r, h := newQuietServiceOn(t, st)
	h.mu.Lock()
	h.known[target.SessionID] = true // the turn-end fallback must successfully resume the receiver
	h.mu.Unlock()
	h.setSessions("server", target)
	small := proto.TextResult("ok", false)
	large := proto.TextResult(strings.Repeat("x", inturn.MaxInlineToolResultBytes+1), false)
	if len(r.a2aHop.A2AAttachInTurn(ctx, "lead", small).Content) != 1 || len(r.a2aHop.A2AAttachInTurn(ctx, "conv2", large).Content) != 1 {
		t.Fatal("wrong recipient or oversized result took the messages")
	}
	for _, result := range []proto.ToolResult{proto.TextResult("failed", true), proto.TextResult(strings.Repeat("x", 4096), false)} {
		if len(r.a2aHop.A2AAttachInTurn(ctx, "conv2", result).Content) != 1 || r.relays.QueueCount("conv2") != 2 {
			t.Fatal("error or partial budget let the shorter second message pass the first")
		}
	}
	markSending(t, r, "conv2")
	during := r.a2aHop.A2AAttachInTurn(ctx, "conv2", small)
	unmarkSending(r, "conv2")
	if len(during.Content) != 1 || r.relays.QueueCount("conv2") != 2 {
		t.Fatal("ordinary message overtook the draining head")
	}
	st.FailPuts(errors.New("write unavailable"))
	if len(r.a2aHop.A2AAttachInTurn(ctx, "conv2", small).Content) != 1 || r.relays.QueueCount("conv2") != 2 {
		t.Fatal("failed save consumed a message")
	}
	st.FailPuts(nil)
	out := r.a2aHop.A2AAttachInTurn(ctx, "conv2", small)
	if len(out.Content) != 2 || out.Content[0].Text != "ok" || strings.Count(out.Content[1].Text, "Alert from conv1") != 1 ||
		strings.Index(out.Content[1].Text, "Alert from conv1") >= strings.Index(out.Content[1].Text, "Alert from lead") ||
		strings.Count(out.Content[1].Text, "Alert from lead") != 1 || strings.Contains(out.Content[1].Text, inturn.OwnerNoticePrefix) {
		t.Fatalf("expected each ordinary message once after the result: %+v", out.Content)
	}
	if r.relays.QueueCount("conv2") != 0 || len(r.a2aHop.A2AAttachInTurn(ctx, "conv2", small).Content) != 1 {
		t.Fatal("claimed messages still pending")
	}
	target.Status = proto.StatusDone
	h.setSessions("server", target)
	r.relays.ObserveOwners([]proto.Session{target})
	r.drainRelays("server", []proto.Session{target})
	if h.sentTo("conv2") != 0 {
		t.Fatal("claimed relay redelivered by drain")
	}
	r.queueRelay("conv2", relay.Message{From: "lead", Tool: "conversation_send", Text: "Deliver at turn end.", At: time.Now().UTC()})
	if len(r.a2aHop.A2AAttachInTurn(ctx, "conv2", large).Content) != 1 || r.relays.QueueCount("conv2") != 1 {
		t.Fatal("oversized result consumed the fallback relay")
	}
	r.drainRelays("server", []proto.Session{target})
	waitFor(t, "turn-end delivery", func() bool { return h.sentTo("conv2") == 1 && r.relays.QueueCount("conv2") == 0 })
	r.drainRelays("server", []proto.Session{target})
	if h.sentTo("conv2") != 1 {
		t.Fatal("turn-end relay delivered twice")
	}
}

func TestConversationRelayEligibility(t *testing.T) {
	s, _ := newQuietService(t)
	ctx, now := t.Context(), time.Now().UTC()
	for _, m := range []relay.Message{
		{Text: "held for rate", Due: now.Add(time.Minute)},
		{Text: "held for receipt", TriedAt: now},
		{Text: "held downstream", DeliveryQueued: true},
		{Text: "held in doubt", DoubtedAt: now},
		{Text: "held after withdrawal", Withdrawn: true},
		{Text: "released", Due: now.Add(-time.Minute)},
	} {
		m.From, m.Tool, m.At = "lead", "conversation_send", now
		s.queueRelay("conv1", m)
	}
	if got := s.a2aHop.InTurnBlock(ctx, "conv1", true, inturn.MaxInlineToolResultBytes); !strings.Contains(got, "released") || strings.Contains(got, "held") || s.relays.QueueCount("conv1") != 5 {
		t.Fatalf("only the expired rate limit should pass: %q", got)
	}
}

func TestConversationRelayQuietDeadline(t *testing.T) {
	s, _ := newQuietService(t)
	ctx, now := t.Context(), time.Now().UTC()
	m := relay.Message{From: "lead", Tool: "conversation_send", At: now, NoWake: true, Text: "silent"}
	s.keepRelayLater("conv1", m)
	m.NoWake, m.DeferredWake, m.WakeAt, m.Text = false, true, now.Add(time.Minute), "deadline"
	s.keepRelayLater("conv1", m)
	if s.promoteFanoutWake(ctx, "lead", "conv1", now).Moved() || len(laterFor(s, "conv1")) != 2 || s.a2aHop.InTurnBlock(ctx, "conv1", true, inturn.MaxInlineToolResultBytes) != "" {
		t.Fatal("a quiet or future message entered the turn")
	}
	if !s.promoteFanoutWake(ctx, "lead", "conv1", m.WakeAt).Moved() {
		t.Fatal("missed wake deadline")
	}
	got := s.a2aHop.InTurnBlock(ctx, "conv1", true, inturn.MaxInlineToolResultBytes)
	if left := laterFor(s, "conv1"); len(left) != 1 || !left[0].NoWake || !strings.Contains(got, "deadline") || strings.Contains(got, "silent") {
		t.Fatalf("deadline delivery %q, remaining %v", got, left)
	}
}

func TestConversationRelayMixedReport(t *testing.T) {
	for _, mode := range []string{"short", "exact", "write failure"} {
		t.Run(mode, func(t *testing.T) {
			s, _, st, _, child, parent := a2aAssistantWakeFixture(t)
			ctx, id := t.Context(), parent.Session
			task, seq := seedHeldChildReport(t, s, st, parent, child.Ref, "mixed", a2ahop.Input, "Need a decision")
			var report string
			s.a2aInTurn.HasMatching(id, func(n a2ahop.Note) bool {
				report = n.Text
				return true
			})
			m := relay.Message{From: "lead", Tool: "conversation_send", Text: "Next step", At: time.Now().UTC()}
			s.queueRelay(id, m)
			relay := relayText(m, s.quoteWords(ctx, nil))
			both := inturn.Merge([]string{report, relay})
			budget := len(both)
			if mode == "short" {
				budget--
			} else if mode == "write failure" {
				st.FailPuts(errors.New("write unavailable"))
			}
			got := s.a2aHop.InTurnBlock(ctx, id, true, budget)
			st.FailPuts(nil)
			if report == "" || a2aDeliveryNow(st, task.ID, seq) != relaypriority.A2ADelivered {
				t.Fatal("missing child report")
			}
			if mode == "exact" {
				if got != both || s.relays.QueueCount(id) != 0 {
					t.Fatalf("exact fit: %q", got)
				}
			} else if got != report || s.relays.QueueCount(id) != 1 || s.a2aHop.InTurnBlock(ctx, id, true, budget) != relay {
				t.Fatalf("report or deferred relay lost: %q", got)
			}
		})
	}
}

func TestInTurnBlockWakePathLeavesConversationRelays(t *testing.T) {
	s, _ := newQuietService(t)
	ctx := t.Context()
	msg := relay.Message{From: "conv2", FromTitle: "Parent", Tool: "conversation_send", Text: "keep me for a tool call" + strings.Repeat("y", inturn.MaxInlineToolResultBytes+1), At: time.Now().UTC()}
	s.queueRelay("conv1", msg)
	if merged := s.a2aHop.InTurnBlock(ctx, "conv1", false, 1<<20); merged != "" {
		t.Fatalf("inTurnBlock(includeConv=false) must not take conv relays: %q", merged)
	}
	if merged, claim := s.a2aHop.TakeInTurnForWake(ctx, nil, "conv1"); merged != "" || !claim.Empty() {
		t.Fatalf("takeInTurnForWake must not take conv relays: merged=%q claim=%+v", merged, claim)
	}
	if out := s.a2aHop.A2AAttachInTurn(ctx, "conv1", proto.TextResult("ok", false)); len(out.Content) != 1 || s.relays.QueueCount("conv1") != 1 {
		t.Fatalf("the oversized merged block consumed the relay: content=%+v queued=%d", out.Content, s.relays.QueueCount("conv1"))
	}
	if merged := s.a2aHop.InTurnBlock(ctx, "conv1", true, 1<<20); !strings.Contains(merged, "keep me for a tool call") || s.relays.QueueCount("conv1") != 0 {
		t.Fatalf("tool path must claim and deliver the relay: %q", merged)
	}
}

// C: receipt events stay in seq order; a later queued event waits while an earlier one is queued/sending.
func TestA2ADeliverySequenceGate(t *testing.T) {
	task := &a2ahop.Task{}
	task.Append(a2ahop.Event{ID: "e0", Kind: "message", State: "submitted", Delivery: relaypriority.A2ADelivered})
	task.Append(a2ahop.Event{ID: "auth", Kind: "status", State: "auth_required", Delivery: relaypriority.A2ASending})
	task.Append(a2ahop.Event{ID: "resumed", Kind: "status", State: a2ahop.Working, Delivery: relaypriority.A2AQueued})
	if !a2ahop.EarlierDeliveryPending(task, 2) || a2ahop.EarlierDeliveryPending(task, 1) {
		t.Fatal("earlier-pending gate wrong")
	}
	s, _ := newQuietService(t)
	changed, err := s.a2aHop.A2ADeliver(t.Context(), nil, assistantwire.A2AConfig{}, task, 2, a2ahop.Ref{Machine: "mac", Session: "parent"}, a2ahop.Ref{Machine: "box", Session: "child"})
	if err != nil || changed {
		t.Fatalf("gate must defer: changed=%v err=%v", changed, err)
	}
	if task.Events[2].Delivery != relaypriority.A2AQueued {
		t.Fatalf("deferred event must stay queued: %q", task.Events[2].Delivery)
	}
	task.Events[1].Delivery = relaypriority.A2ADelivered
	if a2ahop.EarlierDeliveryPending(task, 2) {
		t.Fatal("delivered earlier event must open the gate")
	}
}

// seedChildReport creates a parent->child task with one queued report event and returns it with the event's seq.
func seedChildReport(t *testing.T, s *Service, st a2ahop.Store, parent, child a2ahop.Ref, msgID, state, text string) (*a2ahop.Task, int) {
	t.Helper()
	ctx := t.Context()
	view := sendA2AToolView(t, s, ctx, parent, map[string]any{"machine_id": child.Machine, "session_id": child.Session,
		"message_id": msgID, "text": "Run child task " + msgID})
	task := mustA2A(t, ctx, st, view.ID)
	task.Events[0].Delivery = relaypriority.A2ADelivered
	task.Wake = true
	task.Append(a2ahop.Return(task, a2ahop.Event{ID: msgID + "-report", Kind: "status", State: state, Text: text}))
	if err := s.a2aHop.A2ASave(ctx, st, task); err != nil {
		t.Fatal(err)
	}
	return task, task.Events[len(task.Events)-1].Seq
}

func seedHeldChildReport(t *testing.T, s *Service, st a2ahop.Store, parent, child a2ahop.Ref, msgID, state, text string) (*a2ahop.Task, int) {
	task, seq := seedChildReport(t, s, st, parent, child, msgID, state, text)
	s.a2aHop.A2AHoldInTurn(t.Context(), task, a2ahop.EventIndex(task, seq), parent, child, proto.Session{SessionID: parent.Session, Assistant: true})
	return task, seq
}

func seedWakePermissionCard(s *Service, id, session string, route cardbooktest.Route) proto.Interaction {
	now := time.Now()
	ix := proto.Interaction{
		ID: id, MachineID: "box", SessionID: session, Kind: proto.IxPermission, ToolName: "Bash",
		ToolInput: json.RawMessage(`{"command":"go test ./..."}`), CreatedAt: now, ExpiresAt: now.Add(48 * time.Hour),
	}
	pendCard(s, cardbooktest.Card{Ix: ix, Route: route})
	return ix
}

// seedChainCard holds a chain-relayed permission card for parent, its relay queued durably.
func seedChainCard(t *testing.T, s *Service, id, session, parent string, heldAt time.Time, text string) proto.Interaction {
	ix := seedWakePermissionCard(s, id, session, cardbooktest.OnChain("", []string{""}, []string{parent}, nil, "", heldAt))
	msg := routedCardRelay(ix, cardAgentPermission, heldAt, prompts.RoutedCard{})
	msg.CardRouted = true
	editRelay(t, s, func(rs *savedRelay) {
		s.relays.EnsureLoaded(t.Context())
		rs.Queue = (map[string][]relay.Message{parent: {msg}})
	})
	s.a2aInTurn.Hold(parent, "card:"+ix.ID, time.Now(), a2ahop.Note{Card: ix.ID, At: msg.At, Text: text, Relayed: true})
	return ix
}

// wakeHubOn answers s's wakes with resp / err; blocking makes the first wake wait in the node call until unblock.
func wakeHubOn(t *testing.T, s *Service, wh *a2aTestHub, blocking bool, resp json.RawMessage, err error) *a2aTestHub {
	wh.sendResp, wh.sendErr = resp, err
	if blocking {
		wh.entered, wh.release, wh.blockOn = make(chan struct{}), make(chan struct{}), 1
	}
	t.Cleanup(wh.unblock)
	s.hub = wh
	return wh
}

// busyWake is the node's refusal of a wake: nothing was delivered (a2aNoDelivery).
func busyWake() error { return &rpc.Error{Code: "a2a_session_busy", Message: "session busy"} }

// startWake starts and processes task id, which wakes parent; with a blocking hub it returns once the wake waits in
// the node call.
func startWake(t *testing.T, s *Service, st a2ahop.Store, cfg assistantwire.A2AConfig, caller a2ahop.Caller, parent a2ahop.Ref, wh *a2aTestHub, id, text string) *a2ahop.Task {
	t.Helper()
	task, err := s.a2aHop.A2AStart(t.Context(), st, cfg, caller, parent, id, "", text, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.a2aHop.A2AProcess(t.Context(), st, cfg, task); err != nil {
		t.Fatal(err)
	}
	if wh.entered != nil {
		select {
		case <-wh.entered:
		case <-time.After(3 * time.Second):
			t.Fatal("wake did not enter node call")
		}
	}
	return task
}

// retryWakeOK lets wh accept wakes and processes wake again once the coalesce window has passed.
func retryWakeOK(t *testing.T, s *Service, st a2ahop.Store, cfg assistantwire.A2AConfig, wh *a2aTestHub, wake *a2ahop.Task, now *time.Time, clockMu *sync.Mutex) {
	t.Helper()
	wh.mu.Lock()
	wh.sendErr = nil
	wh.mu.Unlock()
	clockMu.Lock()
	*now = now.Add(a2ahop.WakeCoalesceWindow + time.Second)
	clockMu.Unlock()
	cur, err := a2ahop.DecodeA2A(st.A2AGet(t.Context(), wake.ID))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.a2aHop.A2AProcess(t.Context(), st, cfg, cur); err != nil {
		t.Fatal(err)
	}
}

// a2aDeliveryNow is the delivery of task id's event seq (0: its first event, the wake itself); "" when unreadable.
func a2aDeliveryNow(st a2ahop.Store, id string, seq int) string {
	cur, err := a2ahop.DecodeA2A(st.A2AGet(context.Background(), id))
	if err != nil || cur == nil {
		return ""
	}
	if seq == 0 {
		return cur.Events[0].Delivery
	}
	return cur.Events[a2ahop.EventIndex(cur, seq)].Delivery
}

// waitWakeDone waits until task id's event seq has delivery want and parent's wake is no longer in flight.
func waitWakeDone(t *testing.T, s *Service, st a2ahop.Store, parent a2ahop.Ref, id string, seq int, want string) {
	t.Helper()
	waitFor(t, id+" "+want+" with the wake done", func() bool {
		return a2aDeliveryNow(st, id, seq) == want && !s.a2aWakes.IsInFlight(parent)
	})
}

// requireNoneHeld: parent's in-turn book is empty, so a tool result comes back alone.
func requireNoneHeld(t *testing.T, s *Service, parent a2ahop.Ref, what string) {
	t.Helper()
	if out := s.a2aHop.A2AAttachInTurn(t.Context(), parent.Session, proto.TextResult("ok", false)); len(out.Content) != 1 {
		t.Fatalf("%s was resurrected into in-turn book: %+v", what, out.Content)
	}
}

func TestA2AWakeFailurePreservesPiggybackedReportAndCards(t *testing.T) {
	t.Run("no-delivery wake restores held child report, chain card, and supervisory card", func(t *testing.T) {
		s, baseHub, st, cfg, caller, parent := a2aAssistantWakeFixture(t)
		now, clockMu := a2aVirtualClock(s, time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC))
		wh := wakeHubOn(t, s, baseHub, false, nil, busyWake())

		// 1. Hold a queued child report for the idle-released assistant.
		reportTask, reportSeq := seedHeldChildReport(t, s, st, parent, caller.Ref, "wake-fail-child", a2ahop.Complete, "Child report must survive failed wake.")

		// 2. Hold a chain-relayed card (with durable relay queue entry) and a supervisory card.
		heldAt := time.Now().Add(-2 * time.Minute).UTC()
		chainIX := seedChainCard(t, s, "ix_wake_chain", "child-agent", parent.Session, heldAt, "chain card body")
		supIX := seedWakePermissionCard(s, "ix_wake_sup", "child-agent-2", cardbooktest.HeldBy("todo-1", "", []string{""}, []string{parent.Session}, heldAt))
		s.a2aInTurn.Hold(parent.Session, "card:"+supIX.ID, time.Now(), a2ahop.Note{Card: supIX.ID, At: heldAt, Text: "supervisory card body"})

		// 3. Another task triggers an assistant wake that fails with a2aNoDelivery.
		wakeTask := startWake(t, s, st, cfg, caller, parent, wh, "wake-fail-primary", "Primary wake request.")
		waitWakeDone(t, s, st, parent, wakeTask.ID, 0, relaypriority.A2AQueued)

		// The failed wake, and the retry below, carried the piggybacked items.
		requireCarried := func(which string, wantCalls int) {
			t.Helper()
			calls := baseHub.sentCalls()
			if len(calls) != wantCalls {
				t.Fatalf("%s: sent calls = %d, want %d", which, len(calls), wantCalls)
			}
			for _, want := range []string{"Child report must survive failed wake.", "chain card body", "supervisory card body"} {
				if params := string(calls[wantCalls-1].Params); !strings.Contains(params, want) {
					t.Fatalf("%s missing piggybacked text %q: %s", which, want, params)
				}
			}
		}
		requireCarried("first rejected wake", 1)

		// Piggybacked child report must be rolled back to queued (never falsely marked delivered).
		if got := a2aDeliveryNow(st, reportTask.ID, reportSeq); got != relaypriority.A2AQueued {
			t.Fatalf("piggybacked child report delivery = %q after no-delivery wake, want %q", got, relaypriority.A2AQueued)
		}

		// Both approval cards must be restored to undelivered with original since/inTurn and chain relay intact.
		// Showing a card once more, which is taken back here, tells what it was; one that was delivered cannot be shown.
		for name, id := range map[string]string{"chain": chainIX.ID, "supervisory": supIX.ID} {
			at := time.Now()
			since, inTurn, undelivered := s.fleet.cards.ShowInTurn(parent.Session, id, heldAt, at, false)
			if !undelivered || !inTurn.IsZero() || !since.Equal(heldAt) {
				t.Fatalf("%s card route not restored: delivered=%v inTurn=%v since=%v want false/zero/%v", name, !undelivered, inTurn, since, heldAt)
			}
			if !s.fleet.cards.UndoShown(parent.Session, id, heldAt, since, inTurn, at) {
				t.Fatalf("%s card could not be put back", name)
			}
		}
		if q := s.relays.QueueCount(parent.Session); q != 1 {
			t.Fatalf("chain card relay queue length = %d after no-delivery wake, want 1", q)
		}

		// A subsequent successful wake carries the restored report and cards and marks the report delivered.
		retryWakeOK(t, s, st, cfg, wh, wakeTask, now, clockMu)
		waitWakeDone(t, s, st, parent, reportTask.ID, reportSeq, relaypriority.A2ADelivered)
		requireCarried("retry wake", 2)
		if q := s.relays.QueueCount(parent.Session); q != 0 {
			t.Fatalf("chain card relay still queued after successful retry wake: %d", q)
		}
	})

	t.Run("card answered while wake is in flight is not resurrected on no-delivery failure", func(t *testing.T) {
		s, baseHub, st, cfg, caller, parent := a2aAssistantWakeFixture(t)
		wh := wakeHubOn(t, s, baseHub, true, nil, busyWake())
		seedChainCard(t, s, "ix_answered_inflight", "child-agent", parent.Session, time.Now().Add(-time.Minute).UTC(), "answered card")
		wakeTask := startWake(t, s, st, cfg, caller, parent, wh, "wake-answered-card", "Primary wake.")

		// Card is answered while the wake is in flight.
		claimAnswer(t, s, "ix_answered_inflight", proto.Resolution{Allow: proto.Bool(true)}, false)
		wh.unblock()

		waitWakeDone(t, s, st, parent, wakeTask.ID, 0, relaypriority.A2AQueued)
		if q := s.relays.QueueCount(parent.Session); q != 0 {
			t.Fatalf("answered card relay was resurrected into queue: %d", q)
		}
		requireNoneHeld(t, s, parent, "answered card")
	})

	t.Run("superseded input_required report answered while wake is in flight is discarded on no-delivery", func(t *testing.T) {
		s, baseHub, st, cfg, caller, parent := a2aAssistantWakeFixture(t)
		wh := wakeHubOn(t, s, baseHub, true, nil, busyWake())
		ctx := t.Context()

		// A queued input_required question held in-turn for parent.
		qTask, qSeq := seedHeldChildReport(t, s, st, parent, caller.Ref, "wake-superseded-q-req", a2ahop.Input, "Which branch?")
		wakeTask := startWake(t, s, st, cfg, caller, parent, wh, "wake-superseded-primary", "Primary wake.")

		// While the wake is in flight, the parent answers the input_required question via a2aContinue.
		if _, err := s.a2aHop.A2AMutate(ctx, st, cfg, a2aSessionCaller(parent), qTask.ID, func(cur *a2ahop.Task) (bool, error) {
			return a2ahop.Continue(cur, "parent-answer-1", "Use main.")
		}); err != nil {
			t.Fatalf("a2aContinue: %v", err)
		}
		wh.unblock()

		waitWakeDone(t, s, st, parent, wakeTask.ID, 0, relaypriority.A2AQueued)
		curQ, err := a2ahop.DecodeA2A(st.A2AGet(ctx, qTask.ID))
		if err != nil || curQ == nil {
			t.Fatal(err)
		}
		if got := curQ.Events[a2ahop.EventIndex(curQ, qSeq)].Delivery; got != "discarded" {
			t.Fatalf("answered input_required delivery = %q after no-delivery wake, want %q", got, "discarded")
		}
		if a2ahop.EarlierDeliveryPending(curQ, len(curQ.Events)-1) {
			t.Fatal("discarded input_required event must not block the newer answer behind seq gate (C)")
		}
		requireNoneHeld(t, s, parent, "superseded input_required report")
	})

	t.Run("canceled task report while wake is in flight is discarded on no-delivery", func(t *testing.T) {
		s, baseHub, st, cfg, caller, parent := a2aAssistantWakeFixture(t)
		wh := wakeHubOn(t, s, baseHub, true, nil, busyWake())
		ctx := t.Context()

		reportTask, reportSeq := seedHeldChildReport(t, s, st, parent, caller.Ref, "wake-cancel-child", a2ahop.Complete, "Progress before cancel.")
		// Keep reportTask non-terminal (working progress) so a2aCancelReleased cancels it while in flight.
		reportTask, err := a2ahop.DecodeA2A(st.A2AGet(ctx, reportTask.ID))
		if err != nil {
			t.Fatal(err)
		}
		reportTask.State = a2ahop.Working
		reportTask.Events[a2ahop.EventIndex(reportTask, reportSeq)].State = a2ahop.Working
		if err := s.a2aHop.A2ASave(ctx, st, reportTask); err != nil {
			t.Fatal(err)
		}
		wakeTask := startWake(t, s, st, cfg, caller, parent, wh, "wake-cancel-primary", "Primary wake.")

		if _, err := s.a2aHop.A2AMutate(ctx, st, cfg, a2aSessionCaller(parent), reportTask.ID, a2ahop.CancelReleased); err != nil {
			t.Fatalf("a2aCancelReleased: %v", err)
		}
		wh.unblock()

		waitWakeDone(t, s, st, parent, wakeTask.ID, 0, relaypriority.A2AQueued)
		if got := a2aDeliveryNow(st, reportTask.ID, reportSeq); got != "discarded" {
			t.Fatalf("canceled task report delivery = %q after no-delivery wake, want %q", got, "discarded")
		}
		requireNoneHeld(t, s, parent, "canceled task report")
	})

	t.Run("supervisory sigAsk defers while wake carrying its card is in flight, restores on no-delivery, and retires on success", func(t *testing.T) {
		s, baseHub, st, cfg, caller, parent := a2aAssistantWakeFixture(t)
		now, clockMu := a2aVirtualClock(s, time.Date(2026, 12, 9, 11, 0, 0, 0, time.UTC))
		wh := wakeHubOn(t, s, baseHub, true, nil, busyWake())
		ctx := t.Context()

		todo := Todo{ID: "todo-wake-ask", Title: "Deploy check", Supervision: &Supervision{Round: 1}}
		s.todos.mu.Lock()
		s.todos.loaded = true
		if s.todos.todos == nil {
			s.todos.todos = map[string]*Todo{}
		}
		s.todos.todos[todo.ID] = &todo
		s.todos.mu.Unlock()

		heldAt := time.Now().Add(-time.Minute).UTC()
		supIX := seedWakePermissionCard(s, "ix_sup_inflight", "child-agent", cardbooktest.HeldBy(todo.ID, "", []string{""}, []string{parent.Session}, heldAt))
		s.a2aInTurn.Hold(parent.Session, "card:"+supIX.ID, time.Now(), a2ahop.Note{Card: supIX.ID, At: heldAt, Text: "sup card in flight"})

		sig := supervisequeue.Signal{Todo: todo.ID, Kind: supervisequeue.SigAsk, To: parent.Session, Key: supIX.ID + "@0"}
		queuedMsg := relay.Message{Tool: relay.SuperviseTool, Signals: supervisequeue.EncodeSignals([]supervisequeue.Signal{sig}), At: heldAt}
		wakeTask := startWake(t, s, st, cfg, caller, parent, wh, "wake-sigask-1", "Primary wake.")

		// While the wake is in flight, both digestEntryChecked and recheckQueuedDigestDetailed must defer (not drop as moot/stale).
		if _, ok, deferRetry := s.digestEntryChecked(ctx, sig, ""); ok || !deferRetry {
			t.Fatalf("digestEntryChecked during in-flight wake = (ok=%v, deferRetry=%v), want (false, true)", ok, deferRetry)
		}
		if _, stale, keep, _ := s.recheckQueuedDigestDetailed(ctx, parent.Session, queuedMsg); stale || !keep {
			t.Fatalf("recheckQueuedDigestDetailed during in-flight wake = (stale=%v, keep=%v), want (false, true)", stale, keep)
		}

		// No-delivery failure restores the supervisory card so digestEntryChecked sees it again immediately.
		wh.unblock()
		waitWakeDone(t, s, st, parent, wakeTask.ID, 0, relaypriority.A2AQueued)
		if e, ok, deferRetry := s.digestEntryChecked(ctx, sig, ""); !ok || deferRetry || len(e.Asks) != 1 || e.Asks[0].ID != supIX.ID {
			t.Fatalf("digestEntryChecked after no-delivery rollback = (ok=%v, deferRetry=%v, asks=%+v), want card %s", ok, deferRetry, e.Asks, supIX.ID)
		}

		// A subsequent successful wake commits the card and clears wakeInFlight so supervisequeue.SigAsk retires cleanly as moot.
		retryWakeOK(t, s, st, cfg, wh, wakeTask, now, clockMu)
		waitWakeDone(t, s, st, parent, wakeTask.ID, 0, relaypriority.A2ADelivered)
		if _, ok, deferRetry := s.digestEntryChecked(ctx, sig, ""); ok || deferRetry {
			t.Fatalf("digestEntryChecked after successful wake = (ok=%v, deferRetry=%v), want (false, false)", ok, deferRetry)
		}
	})
}

func TestA2AWakeInFlightAndOutcomesForPiggybackedReport(t *testing.T) {
	t.Run("sending while wake is in flight and delivered on success", func(t *testing.T) {
		s, baseHub, st, cfg, caller, parent := a2aAssistantWakeFixture(t)
		wh := wakeHubOn(t, s, baseHub, true, nil, nil)
		reportTask, reportSeq := seedHeldChildReport(t, s, st, parent, caller.Ref, "wake-ok-child", a2ahop.Complete, "In-flight child report.")
		startWake(t, s, st, cfg, caller, parent, wh, "wake-ok-primary", "Wake primary.")

		if got := a2aDeliveryNow(st, reportTask.ID, reportSeq); got != relaypriority.A2ASending {
			t.Fatalf("piggybacked report delivery while wake in flight = %q, want %q", got, relaypriority.A2ASending)
		}
		requireNoneHeld(t, s, parent, "in-flight piggybacked report (shown again by tool call)")
		wh.unblock()
		waitWakeDone(t, s, st, parent, reportTask.ID, reportSeq, relaypriority.A2ADelivered)
	})

	t.Run("queued node response finalizes piggybacked report as delivered", func(t *testing.T) {
		s, baseHub, st, cfg, caller, parent := a2aAssistantWakeFixture(t)
		wh := wakeHubOn(t, s, baseHub, false, json.RawMessage(`{"queued":true}`), nil)
		reportTask, reportSeq := seedHeldChildReport(t, s, st, parent, caller.Ref, "wake-queued-child", a2ahop.Complete, "Queued node piggyback.")
		wakeTask := startWake(t, s, st, cfg, caller, parent, wh, "wake-queued-primary", "Wake queued primary.")
		waitWakeDone(t, s, st, parent, reportTask.ID, reportSeq, relaypriority.A2ADelivered)
		if got := a2aDeliveryNow(st, wakeTask.ID, 0); got != relaypriority.A2ASending {
			t.Fatalf("primary wake delivery after queued node response = %q, want %q", got, relaypriority.A2ASending)
		}
	})

	t.Run("ambiguous error marks piggybacked report uncertain", func(t *testing.T) {
		s, baseHub, st, cfg, caller, parent := a2aAssistantWakeFixture(t)
		wh := wakeHubOn(t, s, baseHub, false, nil, errors.New("transport deadline exceeded"))
		reportTask, reportSeq := seedHeldChildReport(t, s, st, parent, caller.Ref, "wake-uncertain-child", a2ahop.Complete, "Uncertain piggyback.")
		wakeTask := startWake(t, s, st, cfg, caller, parent, wh, "wake-uncertain-primary", "Wake uncertain primary.")
		waitWakeDone(t, s, st, parent, wakeTask.ID, 0, relaypriority.A2AUncertain)
		if got := a2aDeliveryNow(st, reportTask.ID, reportSeq); got != relaypriority.A2AUncertain {
			t.Fatalf("piggybacked report delivery after ambiguous wake error = %q, want %q", got, relaypriority.A2AUncertain)
		}
	})
}

func TestInTurnHookSharesRelayClaim(t *testing.T)       { checkInTurnHook(t, "") }
func TestInTurnHookStartedCustomDirectory(t *testing.T) { checkInTurnHook(t, t.TempDir()) }

func checkInTurnHook(t *testing.T, cwd string) {
	t.Helper()
	d := newFleetDevs()
	d.add("server", "Computer")
	row := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: cwd == "", Cwd: cwd, Agent: "claude", Status: proto.StatusWorking}
	d.setSessions("server", []proto.Session{row})
	s, _ := newQuietServiceWithOpts(t, nil, shortSuperviseTimings, Options{Devices: d})
	stopHolds(t, s)
	ctx := t.Context()
	msg := relay.Message{From: "sender", Tool: "conversation_send", Text: "check the route", At: time.Now().UTC()}
	s.queueRelay("conv1", msg)
	req := assistantwire.InTurnQuery{SessionID: "conv1"}
	if _, err := s.a2aHop.PullInTurn(ctx, "other", req); err == nil {
		t.Fatal("wrong machine claimed relay")
	}
	if cwd != "" {
		if _, err := s.a2aHop.PullInTurn(ctx, "server", req); err == nil {
			t.Fatal("custom directory without manager origin was trusted")
		}
		s.originSet(ctx, "server", row.SessionID, conversationhistory.OriginUser, "", "")
	}
	raw, _ := json.Marshal(req)
	out, handled, err := s.NodeRequest(ctx, "server", assistantwire.NodeInTurn, raw)
	if !handled || err != nil {
		t.Fatal(handled, err)
	}
	result := out.(assistantwire.InTurnReply)
	if !strings.Contains(result.Block, msg.Text) || result.Receipt == "" || result.More {
		t.Fatal(result)
	}
	// The hook has not acknowledged. Both competing paths must yield.
	row.Status = proto.StatusDone
	s.relays.ObserveOwners([]proto.Session{row})
	var wg sync.WaitGroup
	wg.Go(func() { s.drainRelays("server", []proto.Session{row}) })
	mcp := s.a2aHop.A2AAttachInTurn(ctx, row.SessionID, proto.TextResult("ok", false))
	wg.Wait()
	if len(mcp.Content) != 1 || s.relays.QueueCount(row.SessionID) != 1 || drainingNow(s, row.SessionID) {
		t.Fatal("MCP or the drain took the pending hook claim")
	}
	req.Receipt = result.Receipt
	if _, err = s.a2aHop.PullInTurn(ctx, "server", req); err != nil || s.relays.QueueCount("conv1") != 0 {
		t.Fatal("ack did not settle", err)
	}
	requireNoneHeld(t, s, a2ahop.Ref{Session: row.SessionID}, "acknowledged hook")
}
