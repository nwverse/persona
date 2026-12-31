package relay

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/relayfold/quoteverify"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestLedgerConditionalAttempt(t *testing.T) {
	head := Message{From: "a", Tool: "conversation_send", Text: "head", At: time.Now(), Quote: &quoteverify.Request{}, OnceID: "one"}
	next := head
	next.TriedAt = time.Now()
	open := func(t *testing.T) (*ledgerHost, *Ledger) {
		h := &ledgerHost{}
		b := ledgerOf(t, h, state{Queue: linesOf(map[string][]Message{"side": {head}})})
		h.writes = 0
		return h, b
	}
	t.Run("saved before it is sent", func(t *testing.T) {
		h, b := open(t)
		owned, err := b.PrepareAttempt("side", viaJSON(t, head), next)
		failIf(t, !owned || err != nil, "the head is not known by its content: %v, %v", owned, err)
		failIf(t, h.writes != 1 || h.saved(t).Queue.Of("side")[0].TriedAt.IsZero(), "the try is not saved")
	})
	t.Run("refused", func(t *testing.T) {
		h, b := open(t)
		h.onWrite(func(state) (bool, error) { return false, errWrite })
		if owned, err := b.PrepareAttempt("side", head, next); err == nil {
			t.Fatalf("a try nobody saved may go: %v", owned)
		}
		failIf(t, !b.st.Queue.of("side")[0].TriedAt.IsZero(), "the refused mark stays in memory")
	})
	t.Run("another head", func(t *testing.T) {
		h, b := open(t)
		other := head
		other.Text = "changed"
		owned, err := b.PrepareAttempt("side", other, next)
		failIf(t, owned || err != nil || h.writes != 0, "a head that is not the one to go was marked: %v, %v, %d writes", owned, err, h.writes)
		wantTexts(t, "the head", b.st.Queue.of("side"), "head")
	})
	t.Run("in doubt", func(t *testing.T) {
		digest := Message{Tool: SuperviseTool, Text: "digest", At: time.Now(), TriedAt: time.Now(), Signals: supervisequeue.EncodeSignals([]supervisequeue.Signal{{Kind: supervisequeue.SigReview, Todo: "one"}})}
		h := &ledgerHost{}
		b := ledgerOf(t, h, state{Queue: linesOf(map[string][]Message{"side": {digest}})})
		if noted, saved := b.RecordDoubt("side", digest); !saved || noted.DoubtedAt.IsZero() || h.saved(t).Queue.Of("side")[0].DoubtedAt.IsZero() {
			t.Fatal("a restart would not know that the digest may have arrived")
		}
		_, doubted := b.Doubted("side", digest)
		failIf(t, !doubted || !b.Unresolved("side"), "the doubt is not remembered")
		failIf(t, b.ReplaceDigest(t.Context(), "side", Message{Tool: SuperviseTool, Text: "other", At: time.Now()}, ""), "a digest in doubt was replaced")
	})
	t.Run("a tried notice is not replaced", func(t *testing.T) {
		tried := Message{From: "t1", Tool: NoticeTool, State: "done", Text: "tried", At: time.Now(), TriedAt: time.Now()}
		b := ledgerOf(t, &ledgerHost{}, state{Queue: linesOf(map[string][]Message{"side": {tried}})})
		failIf(t, b.ReplaceNotice("side", Message{From: "t1", Tool: NoticeTool, State: "failed", Text: "new"}), "replaced")
	})
}

// An event whose own try failed has its queue looked at again after the gap, but only where it is the head: another head's
// timer is not its own.
func TestEventRetry(t *testing.T) {
	event := func(key string) Message {
		return Message{From: "ext", Key: key, Tool: ExtensionEventTool, Text: key, At: time.Now()}
	}
	for _, tc := range []struct {
		name  string
		ahead []Message
		try   EventTry
		after time.Duration // 0: no timer
		drain bool
	}{
		{"first", nil, EventTry{Failed: true}, time.Minute, false},
		{"in doubt", nil, EventTry{Failed: true, Doubtful: true}, LookGap, false},
		{"behind another", []Message{sendFrom("a", "ahead")}, EventTry{Failed: true}, 0, true},
		{"not tried", nil, EventTry{}, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := &ledgerHost{}
				b := ledgerOf(t, h, state{Queue: linesOf(map[string][]Message{"main": tc.ahead})})
				delivery, drain, err := b.EnqueueEvent("server", "main", event("disk"), tc.try, EventOptions{QueueMost: 5})
				failIf(t, err != nil || delivery != assistantwire.EventQueued || drain != tc.drain, "%s, drain %v, %v", delivery, drain, err)
				failIf(t, (b.timed("main")) != (tc.after > 0), "a timer waits: %v", b.timed("main"))
				if tc.after > 0 {
					time.Sleep(tc.after - time.Second) // sleep-ok: on the bubble's clock, just before the retry timer fires
					synctest.Wait()
					failIf(t, len(h.drained) != 0, "looked at before the gap")
				}
				time.Sleep(2 * time.Second) // sleep-ok: on the bubble's clock, past the retry timer deadline
				synctest.Wait()
				failIf(t, (len(h.drained) == 1) != (tc.after > 0), "looked at %d times", len(h.drained))
				b.Drained([]string{"main"}, time.Now())
			})
		})
	}
	b := ledgerOf(t, &ledgerHost{}, state{})
	for i, want := range []string{assistantwire.EventQueued, assistantwire.EventReplaced} {
		delivery, _, err := b.EnqueueEvent("server", "main", event("disk"), EventTry{}, EventOptions{QueueMost: 1, Replace: true})
		failIf(t, err != nil || delivery != want, "event %d: %s, %v", i, delivery, err)
	}
	if _, _, err := b.EnqueueEvent("server", "main", event("cpu"), EventTry{}, EventOptions{QueueMost: 1, Replace: true}); err == nil || b.QueueCount("main") != 1 {
		t.Fatalf("the full queue took one more: %v", err)
	}
}
