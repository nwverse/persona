package relay

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
)

func sendFrom(from, text string) Message {
	return Message{From: from, Tool: "conversation_send", Text: text, At: time.Now().UTC(), OnceID: from + ":" + text}
}

func texts(queue []Message) (out []string) {
	for _, m := range queue {
		out = append(out, m.Text)
	}
	return out
}

func wantTexts(t *testing.T, what string, queue []Message, want ...string) {
	t.Helper()
	if got := texts(queue); len(got) != len(want) || string(jsonOf(t, got)) != string(jsonOf(t, want)) {
		t.Fatalf("%s: %q, want %q", what, got, want)
	}
}

func TestLedgerAdmissionAndRestore(t *testing.T) {
	refuse := func(state) (bool, error) { return false, errWrite }

	t.Run("a refused save leaves no trace of the message", func(t *testing.T) {
		h := &ledgerHost{}
		b := ledgerOf(t, h, state{Queue: Lines[Message]{}})
		first := sendFrom("a", "first")
		failIf(t, b.Enqueue("side", first) != 1, "not queued")
		h.onWrite(refuse)
		if n, err := b.EnqueueDurable("side", sendFrom("a", "second")); n != 0 || err == nil {
			t.Fatalf("a refused save queued: %d, %v", n, err)
		}
		if saved, added := b.EnqueueOnce("side", sendFrom("b", "third")); saved || added {
			t.Fatal("a refused save counts as queued")
		}
		wantTexts(t, "in memory", b.st.Queue.of("side"), "first")
		h.onWrite(nil)
		if saved, added := b.EnqueueOnce("side", first); !saved || added {
			t.Fatal("a message that waits is queued again")
		}
		again := newLedger(h)
		failIf(t, again.QueueCount("side") != 1, "a restart finds %d messages, want 1", again.QueueCount("side"))
	})
	t.Run("a save whose answer is lost counts by what is stored", func(t *testing.T) {
		h := &ledgerHost{}
		b := ledgerOf(t, h, state{})
		h.onWrite(func(state) (bool, error) { return true, context.DeadlineExceeded })
		failIf(t, b.Enqueue("side", sendFrom("a", "stored")) != 1, "a stored message was called refused")
		h.onWrite(func(state) (bool, error) { return false, context.DeadlineExceeded })
		failIf(t, b.Enqueue("side", sendFrom("a", "dropped")) != 0, "a message that is not stored was called queued")
		wantTexts(t, "stored", h.saved(t).Queue.Of("side"), "stored")
	})
	t.Run("what need not be saved waits in memory and is saved later", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := &ledgerHost{}
			b := ledgerOf(t, h, state{})
			h.onWrite(func(state) (bool, error) { return false, context.DeadlineExceeded })
			failIf(t, b.Enqueue("main", Message{Tool: NoticeTool, Text: "note", At: time.Now()}) != 1, "a notice was lost with its save")
			h.onWrite(nil)
			time.Sleep(ResaveAfter + time.Second) // sleep-ok: on the bubble's clock, past the deferred resave timer
			synctest.Wait()
			wantTexts(t, "saved later", h.saved(t).Queue.Of("main"), "note")
		})
	})
	t.Run("a state that cannot be read is no empty one", func(t *testing.T) {
		h := &ledgerHost{unread: errors.New("corrupt")}
		b := newLedger(h)
		if n, err := b.EnqueueDurable("side", sendFrom("a", "x")); n != 0 || !errors.Is(err, ErrUnreadable) || h.writes != 0 {
			t.Fatalf("queued on an unread state: %d, %v, %d writes", n, err, h.writes)
		}
		_, known := b.WaitingFor("side")
		failIf(t, known, "an unread state says nothing waits")
	})
	t.Run("a tried head keeps its place", func(t *testing.T) {
		tried := sendFrom("a", "tried")
		tried.TriedAt = time.Now().UTC()
		b := ledgerOf(t, &ledgerHost{}, state{Queue: linesOf(map[string][]Message{"side": {tried}})})
		b.Enqueue("side", sendFrom("a", "plain"))
		b.Enqueue("side", Message{Tool: AskAnswerTool, Owner: true, Text: "answer", At: time.Now()})
		failIf(t, b.st.Queue.of("side")[0].Text != "tried", "something went before a tried message: %q", texts(b.st.Queue.of("side")))
	})
	t.Run("a deployment's mark goes with its message", func(t *testing.T) {
		h := &ledgerHost{}
		b := ledgerOf(t, h, state{})
		msg := Message{Tool: NoticeTool, Text: "failed", At: time.Now().UTC()}
		h.onWrite(refuse)
		if queued, err := b.EnqueueDeployment(t.Context(), "main", "build", msg); queued || err == nil || len(b.st.DeploymentFailures) != 0 || b.QueueCount("main") != 0 {
			t.Fatalf("half of a refused save stays: %v %v, marks %v", queued, err, b.st.DeploymentFailures)
		}
		h.onWrite(nil)
		for _, want := range []bool{true, false} {
			if queued, err := b.EnqueueDeployment(t.Context(), "main", "build", msg); err != nil || queued != want {
				t.Fatalf("queued %v, %v, want %v", queued, err, want)
			}
		}
		st := h.saved(t)
		failIf(t, len(st.DeploymentFailures) != 1 || len(st.Queue.of("main")) != 1, "saved apart: %+v", st)
	})
	t.Run("only the very signal a digest tells is off", func(t *testing.T) {
		told := supervisequeue.Signal{Todo: "one", Kind: supervisequeue.SigReview, Key: "old"}
		newer := supervisequeue.Signal{Todo: "two", Kind: supervisequeue.SigReview, Key: "new"}
		stale := newer
		stale.Key = "old"
		b := ledgerOf(t, &ledgerHost{}, state{SupervisePending: map[string]supervisequeue.Signal{told.ID(): told, newer.ID(): newer}})
		b.Enqueue("main", Message{Tool: SuperviseTool, Text: "digest", At: time.Now(), Signals: supervisequeue.EncodeSignals([]supervisequeue.Signal{told, stale})})
		if _, still := b.st.SupervisePending[told.ID()]; still || b.st.SupervisePending[newer.ID()].Key != "new" {
			t.Fatalf("pending %+v", b.st.SupervisePending)
		}
	})
	t.Run("the rate", func(t *testing.T) {
		b, now := ledgerOf(t, &ledgerHost{}, state{}), time.Now()
		r := Route{MaxHops: 3, Queue: true, Quote: "main/words"}
		if a, err := b.ReserveSend(r, "a", "side", now); err != nil || !a.Free || len(b.sent) != 0 {
			t.Fatalf("the owner's words count: %+v, %v", a, err)
		}
		for range pairMax {
			_, err := b.ReserveSend(Route{MaxHops: 3, FromMain: true}, "a", "b", now)
			failIf(t, err != nil, "within the rate: %v", err)
		}
		if _, err := b.ReserveSend(Route{MaxHops: 3, FromMain: true}, "a", "b", now); err == nil {
			t.Fatal("past the rate, and nobody waits")
		}
		a, err := b.ReserveSend(Route{MaxHops: 3, FromMain: true, Queue: true}, "a", "b", now)
		failIf(t, err != nil || !a.Due.After(now), "past the rate it waits for the window: %+v, %v", a, err)
	})
}

func TestDeploymentFailureCASMergeKeepsFingerprintWithWake(t *testing.T) {
	at := time.Now().UTC()
	of := func(key, to string) state {
		return state{DeploymentFailures: map[string]time.Time{key: at}, Queue: linesOf(map[string][]Message{to: {{OnceID: key, At: at}}})}
	}
	merged := mergeState(state{}, of("failure", "supervisor"), of("other", "other"), nil)
	failIf(t, len(merged.DeploymentFailures) != 2 || len(merged.Queue.of("supervisor")) != 1 || len(merged.Queue.of("other")) != 1, "lost concurrent admission: %+v", merged)
}
