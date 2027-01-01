package relay

import (
	"testing"
	"time"
)

func TestLedgerFinishWakeKeepsReplacement(t *testing.T) {
	answer := Message{Tool: AskAnswerTool, Owner: true, Card: "ix", Text: "yes", At: time.Now().UTC(), OnceID: "first"}
	retry := answer
	retry.OnceID = "retry"
	open := func(t *testing.T) (*ledgerHost, *Ledger, WakeObservation) {
		h := &ledgerHost{}
		b := ledgerOf(t, h, state{CardWakes: map[string]CardWake{"first": {To: "side", Delivery: "first", Msg: answer}}})
		found, done := b.ObserveCardWakes(t.Context(), "side", "side", true)
		done()
		failIf(t, len(found) != 1, "found %+v", found)
		return h, b, found[0]
	}
	t.Run("once", func(t *testing.T) {
		h, b, seen := open(t)
		failIf(t, !b.FinishCardWake(t.Context(), seen, &retry) || b.FinishCardWake(t.Context(), seen, &retry), "finished not at all, or twice")
		st := h.saved(t)
		wantTexts(t, "the retry", st.Queue.Of("side"), "yes")
		failIf(t, !st.CardWakes["first"].Done, "the wake still waits")
	})
	t.Run("replaced meanwhile", func(t *testing.T) {
		_, b, seen := open(t)
		wake := b.st.CardWakes["first"]
		wake.Msg.Text = "no"
		b.st.CardWakes["first"] = wake
		failIf(t, b.FinishCardWake(t.Context(), seen, &retry) || b.st.CardWakes["first"] != wake || b.QueueCount("side") != 0, "the newer wake is gone: %+v", b.st.CardWakes)
	})
	t.Run("refused", func(t *testing.T) {
		h, b, seen := open(t)
		h.onWrite(func(state) (bool, error) { return false, errWrite })
		failIf(t, b.FinishCardWake(t.Context(), seen, &retry) || b.st.CardWakes["first"].Done || b.QueueCount("side") != 0, "half of a refused save stays")
	})
	t.Run("the retry waits already", func(t *testing.T) {
		_, b, seen := open(t)
		b.Enqueue("side", retry)
		failIf(t, !b.FinishCardWake(t.Context(), seen, &retry) || b.QueueCount("side") != 1, "%d wait", b.QueueCount("side"))
	})
	t.Run("nothing is looked for while something waits", func(t *testing.T) {
		_, b, _ := open(t)
		b.Enqueue("side", sendFrom("a", "one"))
		found, done := b.ObserveCardWakes(t.Context(), "side", "side", true)
		done()
		failIf(t, len(found) != 0, "found %+v", found)
	})
	t.Run("a card that left", func(t *testing.T) {
		_, b, _ := open(t)
		routed := Message{Tool: NoticeTool, Card: "other", Text: "card", At: time.Now().UTC()}
		wakes := map[string]CardWake{"kept": {To: "side", Msg: routed}, "left": {To: "gone", Msg: routed}, "first": {To: "else"}}
		if err := b.RegisterCardWakes(t.Context(), wakes, &cardsAt{rung: "side"}); err != nil {
			t.Fatal(err)
		}
		failIf(t, b.st.CardWakes["kept"].Done || !b.st.CardWakes["left"].Done || b.st.CardWakes["first"].To != "side", "wakes %+v", b.st.CardWakes)
	})
}
