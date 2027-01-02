package relay

import (
	"errors"
	"sync"
	"testing"
	"time"
)

// cardsAt has every card with rung on machine. looked is called as the cards are.
type cardsAt struct {
	rung, machine string
	looked        func()
}

func (c *cardsAt) LiveRung(string, Message, time.Time) (string, string, bool) {
	if c.looked != nil {
		c.looked()
	}
	return c.rung, c.machine, true
}
func (c *cardsAt) WakePending(to string, _ Message, _ time.Time) bool { return to == c.rung }

func TestLedgerRoutedCardSaveRollback(t *testing.T) {
	card := Message{Tool: AskAnswerTool, Card: "ix", Text: "card", At: time.Now().UTC()}
	t.Run("the card moved while the state was read", func(t *testing.T) {
		h := &ledgerHost{}
		b := ledgerOf(t, h, state{})
		cards := &cardsAt{rung: "lead"}
		cards.looked = func() { failIf(t, b.mu.TryLock(), "the cards are asked before the lock is taken") }
		b.mu.Lock()
		type route struct {
			rung, machine string
			ok            bool
		}
		done := make(chan route)
		go func() {
			rung, machine, ok := b.EnqueueRoutedCard("lead", "box", card, cards)
			done <- route{rung, machine, ok}
		}()
		cards.rung, cards.machine = "main", "server"
		b.mu.Unlock()
		if got := <-done; got != (route{"main", "server", true}) {
			t.Fatalf("it went to %+v", got)
		}
		st := h.saved(t)
		failIf(t, len(st.Queue.Of("main")) != 1 || len(st.Queue.Of("lead")) != 0, "stored for %v", st.Queue.queuesOf())
		failIf(t, st.Queue.Of("main")[0].Depth != 1 || st.Queue.Of("main")[0].QueuedAt.IsZero(), "it does not say when it queued")
	})
	t.Run("a refused save", func(t *testing.T) {
		h := &ledgerHost{write: func(state) (bool, error) { return false, errWrite }}
		b := ledgerOf(t, h, state{})
		if rung, _, ok := b.EnqueueRoutedCard("lead", "box", card, &cardsAt{rung: "main"}); ok || rung != "main" {
			t.Fatalf("queued %v for %q", ok, rung)
		}
		failIf(t, b.QueueCount("main") != 0 || len(h.saved(t).Queue) != 0, "a refused card waits")
	})
	t.Run("unread", func(t *testing.T) {
		b := newLedger(&ledgerHost{unread: errors.New("corrupt")})
		rung, machine, ok := b.EnqueueRoutedCard("lead", "box", card, &cardsAt{})
		failIf(t, ok || rung != "" || machine != "", "queued on an unread state")
	})
	t.Run("taken over", func(t *testing.T) {
		h := &ledgerHost{}
		b := ledgerOf(t, h, state{})
		release := b.HoldDrain("main")
		at := "bg"
		take := func() (string, bool) { at = "main"; return at, true }
		putBack := func() { at = "bg" }
		h.onWrite(func(state) (bool, error) {
			failIf(t, at != "main" || !b.reserved("main"), "saved with the card at %q, a drain could come in %v", at, !b.reserved("main"))
			return false, errWrite
		})
		saved, _, err := b.TakeOverCard(t.Context(), card, take, putBack)
		failIf(t, saved || err == nil || at != "bg" || b.QueueCount("main") != 0, "half of it stays: card at %q", at)
		h.onWrite(nil)
		for _, again := range []bool{false, true} {
			saved, duplicate, err := b.TakeOverCard(t.Context(), card, take, putBack)
			failIf(t, err != nil || duplicate != again || saved == again && !again, "saved %v, duplicate %v, %v", saved, duplicate, err)
		}
		release()
		failIf(t, b.QueueCount("main") != 1 || at != "main", "%d wait, card at %q", b.QueueCount("main"), at)
	})
}

// A short hold of a queue is no sign that its conversation is given up, and neither ends the other.
func TestReservationsSeparateRetirementFromDrain(t *testing.T) {
	b := newLedger(&ledgerHost{})
	releases := make([]func(), 8)
	for i := range releases {
		releases[i] = b.HoldDrain("side") // each concurrent fallback holds it once
	}
	failIf(t, len(b.RetiringKeys()) != 0 || !b.IsReserved("side"), "a short hold gives the conversation up")
	releases[0]()
	releases[0]() // once only
	failIf(t, b.passing["side"] != 7 || !b.IsReserved("side"), "one release ended the others: %d", b.passing["side"])
	var all sync.WaitGroup
	for _, release := range releases[1:] {
		all.Go(release)
	}
	all.Wait()
	_, left := b.passing["side"]
	failIf(t, left || b.IsReserved("side"), "it is held for ever")

	for _, id := range []string{"b", "a"} {
		failIf(t, !b.ReserveIfIdle(t.Context(), id), "%s is not given up", id)
	}
	failIf(t, string(jsonOf(t, b.RetiringKeys())) != `["a","b"]`, "given up: %q", b.RetiringKeys())
	release := b.HoldDrain("a")
	b.ReleaseRung("a")
	failIf(t, !b.IsReserved("a"), "taking the retirement back ended a hold")
	release()
	failIf(t, b.IsReserved("a"), "a is held for ever")
	if _, ok := b.VacateBackground(t.Context(), "b", nil); !ok || b.retiring["b"] != 2 {
		t.Fatalf("given up %d times", b.retiring["b"])
	}
	b.CancelVacate("b")
	failIf(t, !b.IsReserved("b"), "one cancel took both back")
	b.ReleaseRung("b")

	b = ledgerOf(t, &ledgerHost{}, state{Queue: linesOf(map[string][]Message{"side": {sendFrom("a", "one")}})})
	pick(t, b, "side")
	failIf(t, b.ReserveIfIdle(t.Context(), "side"), "given up while a message goes in")
	b.GiveUpPicked("server", "side")
	b.EndPicked()
	release = b.HoldDrain("side")
	failIf(t, pick(t, b, "side"), "a held queue is drained")
	release()
	failIf(t, !pick(t, b, "side"), "the queue is not drained any more")
	b.EndPicked()
}
