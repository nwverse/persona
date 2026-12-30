//go:build !assistant_shard || assistant_cards_views

package assistant

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// sendGate blocks every DeviceAssistantSend until the test releases it, handing each send's text to the test in
// order. It rotates its release channel after every released send so the next send waits deterministically. disable
// releases the current wait and lets every later send pass without blocking.
type sendGate struct {
	texts  chan string
	active atomic.Bool
	stop   chan struct{}
	once   sync.Once
	mu     sync.Mutex
	rel    chan struct{}
}

func newSendGate(f *fakeHub) *sendGate {
	g := &sendGate{texts: make(chan string, 16), stop: make(chan struct{}), rel: make(chan struct{})}
	g.active.Store(true)
	f.beforeNodeCall(DeviceAssistantSend, func(ctx context.Context, call DeviceCall) error {
		if call.Method != DeviceAssistantSend || !g.active.Load() {
			return nil
		}
		var p map[string]any
		_ = json.Unmarshal(call.Params, &p)
		text, _ := p["text"].(string)
		select {
		case g.texts <- text:
		default:
		}
		g.mu.Lock()
		rel, stop := g.rel, g.stop
		g.mu.Unlock()
		select {
		case <-rel:
		case <-stop:
			return nil
		}
		g.mu.Lock()
		if g.active.Load() {
			g.rel = make(chan struct{})
		}
		g.mu.Unlock()
		return nil
	})
	return g
}

func (g *sendGate) waitText(t *testing.T) string {
	t.Helper()
	select {
	case text := <-g.texts:
		return text
	case <-time.After(15 * time.Second):
		t.Fatal("the assistant send never reached the node")
		return ""
	}
}

func (g *sendGate) release() {
	g.mu.Lock()
	rel := g.rel
	g.mu.Unlock()
	select {
	case <-rel:
	default:
		close(rel)
	}
}

func (g *sendGate) disable() {
	g.active.Store(false)
	g.once.Do(func() { close(g.stop) })
	g.release()
}

func ownerAnswerQuestion(t *testing.T) (*routeEnv, proto.Interaction, *question) {
	t.Helper()
	e := newRouteEnv(t, nil, false)
	ix := askQuestion("ix_owner_retire", "conv1")
	ix.MachineID, ix.ToolName = "server", "ask_user"
	ix.ToolInput = []byte(`{"decision_scope":"owner","owner_action":"spending"}`)
	q := &question{ix: ix}
	e.s.questions.mu.Lock()
	if e.s.questions.m == nil {
		e.s.questions.m = make(map[string]*question)
	}
	e.s.questions.m[ix.ID] = q
	e.s.questions.mu.Unlock()
	return e, ix, q
}

func ownerSession(status string) proto.Session {
	return proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Cwd: assistantHome,
		Status: status, UpdatedAt: time.Now().UTC()}
}

func placeholderItem() proto.Item {
	return proto.Item{Role: "assistant", Kind: proto.KindText, Text: "No response requested."}
}

func queuedHeadID(e *routeEnv) string {
	e.s.relays.mu.Lock()
	defer e.s.relays.mu.Unlock()
	q := e.s.relays.st.Queue.Of("conv1")
	if len(q) == 0 {
		return ""
	}
	return relayMsgID("conv1", q[0])
}

func cardWakesDone(e *routeEnv) (map[string]bool, int) {
	e.s.relays.mu.Lock()
	defer e.s.relays.mu.Unlock()
	done := map[string]bool{}
	for id, w := range e.s.relays.st.CardWakes {
		done[id] = w.Done
	}
	return done, len(e.s.relays.st.CardWakes)
}

func followupCount(e *routeEnv) int {
	var n int
	for id := range e.s.todoAsks(context.Background()) {
		if id == "todo_ask_followup_ix_owner_retire" {
			n++
		}
	}
	return n
}

func answerResolution(question string) proto.Resolution {
	return proto.Resolution{Answers: map[string]string{question: "feat/x"}}
}

// TestOwnerAnswerWakeAfterQueueRetires: when the answer's turn ended while it was still queued, its wake is not
// consumed then. The last successful retirement of the answer's queue head rechecks the settled turn once and retries
// the answer, then escalates after the retry also goes unanswered. No second turn-end event is simulated.
func TestOwnerAnswerWakeAfterQueueRetires(t *testing.T) {
	t.Run("late history confirmation retries once and then needs you", func(t *testing.T) {
		e, ix, q := ownerAnswerQuestion(t)
		ctx := context.Background()
		e.listed("server", ownerSession(proto.StatusWorking))
		gate := newSendGate(e.f)
		if err := e.s.askLaterEnded(ctx, q, answerResolution(ix.Questions[0].Question)); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the owner answer is queued while the turn runs", func() bool { return e.s.queuedFor("conv1") == 1 })
		originalID := queuedHeadID(e)

		e.listed("server", ownerSession(proto.StatusIdle))
		e.f.setItems(placeholderItem())
		e.s.assistantTurnSettled(ctx, "server", "conv1")
		originalText := gate.waitText(t)
		e.f.setItems(cardWakeInput(originalText), placeholderItem())
		gate.release()

		retryText := gate.waitText(t) // the post-retirement recheck enqueues and sends the retry
		if retryID := queuedHeadID(e); retryID != originalID+"-retry" {
			t.Fatalf("retry id = %q, want %q", retryID, originalID+"-retry")
		}
		e.f.setItems(cardWakeInput(originalText), placeholderItem(), cardWakeInput(retryText), placeholderItem())
		gate.release()
		waitFor(t, "the retry drain finishes", func() bool { return drainFinished(e.s, "conv1") })

		sends := assistantSendsTo(e.f, "conv1")
		if len(sends) != 2 {
			t.Fatalf("sent %d messages, want the original and one retry: %+v", len(sends), sends)
		}
		seen := map[string]int{}
		for _, a := range sends {
			seen[anyString(a["once_id"])]++
		}
		if seen[originalID] != 1 || seen[originalID+"-retry"] != 1 {
			t.Fatalf("send ids %v, want exactly original and retry once", seen)
		}
		if n := followupCount(e); n != 1 {
			t.Fatalf("follow-up asks = %d, want 1", n)
		}
		done, total := cardWakesDone(e)
		if total != 2 || !done[originalID] || !done[originalID+"-retry"] {
			t.Fatalf("wakes not all retired: %v (%d)", done, total)
		}
		_ = ix
	})

	t.Run("another message blocks the check until it retires", func(t *testing.T) {
		e, ix, q := ownerAnswerQuestion(t)
		ctx := context.Background()
		e.listed("server", ownerSession(proto.StatusWorking))
		gate := newSendGate(e.f)
		if err := e.s.askLaterEnded(ctx, q, answerResolution(ix.Questions[0].Question)); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "answer queued", func() bool { return e.s.queuedFor("conv1") == 1 })
		e.s.queueRelay("conv1", relayMsg{From: "conv2", FromTitle: "Other", Tool: "conversation_send", Text: "blocker", At: time.Now().UTC()})
		originalID := queuedHeadID(e)

		e.listed("server", ownerSession(proto.StatusIdle))
		e.s.assistantTurnSettled(ctx, "server", "conv1")
		answerText := gate.waitText(t)
		e.f.setItems(cardWakeInput(answerText), placeholderItem())
		gate.release()
		// The answer retires while the blocker remains: the post-retirement check must stand down (!More).
		waitFor(t, "answer settled with blocker queued", func() bool {
			return drainFinished(e.s, "conv1") && e.s.queuedFor("conv1") == 1
		})
		if head := queuedHeadID(e); head == originalID+"-retry" {
			t.Fatal("the answer was rechecked while another message waited behind it")
		}
		if n := followupCount(e); n != 0 {
			t.Fatalf("follow-up asks = %d while a blocker waited", n)
		}
		done, _ := cardWakesDone(e)
		if done[originalID] {
			t.Fatal("the answer wake was retired while another message waited behind it")
		}
		gate.disable()
	})

	t.Run("a real text reply only retires the wake", func(t *testing.T) {
		e, ix, q := ownerAnswerQuestion(t)
		ctx := context.Background()
		e.listed("server", ownerSession(proto.StatusWorking))
		gate := newSendGate(e.f)
		if err := e.s.askLaterEnded(ctx, q, answerResolution(ix.Questions[0].Question)); err != nil {
			t.Fatal(err)
		}
		e.listed("server", ownerSession(proto.StatusIdle))
		e.s.assistantTurnSettled(ctx, "server", "conv1")
		originalText := gate.waitText(t)
		e.f.setItems(cardWakeInput(originalText),
			proto.Item{Role: "assistant", Kind: proto.KindText, Text: "Okay, I will not add it tomorrow."})
		gate.release()
		waitFor(t, "the drain finishes", func() bool { return drainFinished(e.s, "conv1") })
		if left := e.s.queuedFor("conv1"); left != 0 {
			t.Fatalf("%d queued after a handled reply, want 0", left)
		}
		if n := followupCount(e); n != 0 {
			t.Fatalf("follow-up asks = %d, want 0", n)
		}
		done, total := cardWakesDone(e)
		if total != 1 || !done[prompts.RelayMessageID(originalText)] {
			t.Fatalf("wake not retired after the text reply: %v (%d)", done, total)
		}
	})
}

// TestOwnerAnswerWakeWaitsForSavedRemoval checks the queue-empty timing gate of the post-retirement recheck: while
// another message waits behind the answer, the answer's retirement must not start the recheck or finish its wake.
// The session-working and non-owner selection gates are covered by the production flow and the existing card wake
// tests; send/save failure retention is covered by the relayfold integration drills.
func TestOwnerAnswerWakeWaitsForSavedRemoval(t *testing.T) {
	e, ix, q := ownerAnswerQuestion(t)
	ctx := context.Background()
	e.listed("server", ownerSession(proto.StatusWorking))
	gate := newSendGate(e.f)
	t.Cleanup(gate.disable)
	if err := e.s.askLaterEnded(ctx, q, answerResolution(ix.Questions[0].Question)); err != nil {
		t.Fatal(err)
	}
	e.s.queueRelay("conv1", relayMsg{From: "conv2", FromTitle: "Other", Tool: "conversation_send", Text: "blocker", At: time.Now().UTC()})
	originalID := queuedHeadID(e)
	e.listed("server", ownerSession(proto.StatusIdle))
	e.s.assistantTurnSettled(ctx, "server", "conv1")
	answerText := gate.waitText(t)
	e.f.setItems(cardWakeInput(answerText), placeholderItem())
	gate.release()
	waitFor(t, "answer settled with blocker queued", func() bool {
		return drainFinished(e.s, "conv1") && e.s.queuedFor("conv1") == 1
	})
	if head := queuedHeadID(e); head == originalID+"-retry" {
		t.Fatal("the answer was rechecked while another message waited behind it")
	}
	if n := followupCount(e); n != 0 {
		t.Fatalf("follow-up asks = %d while a blocker waited", n)
	}
	done, _ := cardWakesDone(e)
	if done[originalID] {
		t.Fatal("the answer wake was retired while another message waited behind it")
	}
	gate.disable()
}

func anyString(v any) string {
	s, _ := v.(string)
	return s
}
