package relay

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/keptwatch"
	"github.com/nwverse/persona/server/internal/assistant/relayfold/quoteverify"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
)

func TestLedgerCarrySettlement(t *testing.T) {
	kept := func(b *Ledger, text string) {
		t.Helper()
		_, _, _, err := b.KeepQuiet("side", sendFrom("a", text), time.Now(), "")
		failIf(t, err != nil, "keep %s: %v", text, err)
	}
	freeze := func(t *testing.T, b *Ledger, once string) (Carry, func(bool)) {
		t.Helper()
		carry, done, err := b.FreezeForSend(t.Context(), "side", once, time.UTC, "")
		failIf(t, err != nil, "freeze: %v", err)
		return carry, done
	}
	t.Run("every try carries what the first one did", func(t *testing.T) {
		h := &ledgerHost{}
		b := ledgerOf(t, h, state{})
		kept(b, "one")
		first, done := freeze(t, b, "send")
		kept(b, "two")
		wantTexts(t, "the first try", first.Items, "one")
		done(false)
		b = newLedger(h) // the hub starts again
		again, done := freeze(t, b, "send")
		failIf(t, again.Text != first.Text, "another try carries %q, want %q", again.Text, first.Text)
		h.kept = nil
		done(true)
		wantTexts(t, "still kept", h.saved(t).Later["side"], "two")
		failIf(t, !slices.Contains(h.kept, "changed"), "nobody hears that less is kept: %q", h.kept)
	})
	t.Run("a send that carried nothing takes nothing later", func(t *testing.T) {
		b := ledgerOf(t, &ledgerHost{}, state{})
		freeze(t, b, "send")
		kept(b, "late")
		carry, done := freeze(t, b, "send")
		done(true)
		failIf(t, len(carry.Items) != 0 || len(b.st.Later["side"]) != 1, "carried %q", texts(carry.Items))
	})
	t.Run("nothing goes without its reservation", func(t *testing.T) {
		h := &ledgerHost{}
		b := ledgerOf(t, h, state{})
		kept(b, "one")
		h.onWrite(func(state) (bool, error) { return false, errWrite })
		if carry, _, err := b.FreezeForSend(t.Context(), "side", "send", time.UTC, ""); err == nil || carry.Text != "" {
			t.Fatalf("carries %q, %v", carry.Text, err)
		}
		h.onWrite(nil)
		wantTexts(t, "kept", h.saved(t).Later["side"], "one")
		failIf(t, len(h.saved(t).LaterSends) != 0, "a refused reservation is stored")
	})
	t.Run("the owner's", func(t *testing.T) {
		b := ledgerOf(t, &ledgerHost{}, state{})
		kept(b, "one")
		carry, _, err := b.FreezeForOwner(t.Context(), "side", "msg", true, time.UTC, "")
		failIf(t, err != nil || len(carry.Items) != 1 || !b.CarriesForOwner(t.Context(), "side", "msg"), "carries %+v, %v", carry, err)
		b.OwnerOutcome(t.Context(), "side", "msg", false)
		failIf(t, len(b.st.Later["side"]) != 1 || !b.CarriesForOwner(t.Context(), "side", "msg"), "a send that did not arrive settled what it carried")
		b.ForgetOwner(t.Context(), "side", "msg")
		failIf(t, len(b.st.Later["side"]) != 1 || b.CarriesForOwner(t.Context(), "side", "msg"), "the reservation stays")
		if _, _, err := b.FreezeForOwner(t.Context(), "side", "msg", true, time.UTC, ""); err != nil {
			t.Fatal(err)
		}
		b.OwnerOutcome(t.Context(), "side", "msg", true)
		b.OwnerOutcome(t.Context(), "side", "msg", true) // said twice
		failIf(t, len(b.st.Later["side"]) != 0 || len(b.st.LaterSends) != 0, "delivered, and still kept: %+v", b.st.LaterSends)
	})
	t.Run("what is settled is what was frozen", func(t *testing.T) {
		for name, freeze := range map[string]func(b *Ledger) (Carry, func(bool)){
			"a send": func(b *Ledger) (Carry, func(bool)) { return freeze(t, b, "send") },
			"the owner's": func(b *Ledger) (Carry, func(bool)) {
				carry, done, err := b.FreezeForOwner(t.Context(), "side", "msg", true, time.UTC, "")
				failIf(t, err != nil, "%v", err)
				return carry, done
			},
		} {
			for _, try := range []string{"the first try", "another try"} {
				b := ledgerOf(t, &ledgerHost{}, state{})
				for _, text := range []string{"one", "two"} {
					msg := sendFrom("a", text)
					msg.Quote = &quoteverify.Request{}
					_, _, _, err := b.KeepQuiet("side", msg, time.Now(), "")
					failIf(t, err != nil, "keep: %v", err)
				}
				quoted := b.st.Later["side"][0].Quote
				carry, done := freeze(b)
				if try == "another try" {
					clear(carry.Items)
					clear(carry.ItemIDs)
					for _, frozen := range b.st.LaterSends {
						quoted = frozen.Items[0].Quote
					}
					carry, done = freeze(b)
				}
				wantTexts(t, name+", "+try, carry.Items, "one", "two")
				failIf(t, quoted == nil || carry.Items[0].Quote != quoted, "%s, %s: what a message points to was copied", name, try)
				carry.Items[0], carry.Items[1] = sendFrom("b", "else"), Message{}
				clear(carry.ItemIDs)
				kept(b, "later")
				done(true)
				wantTexts(t, name+", "+try+": still kept", b.st.Later["side"], "later")
			}
		}
	})
	t.Run("a run's conclusion is noted before it is consumed, and without the lock", func(t *testing.T) {
		h := &ledgerHost{}
		b := ledgerOf(t, h, state{})
		run := Message{From: "schedule", Tool: scheduledrun.CardRoutineDone, Text: "ran", OnceID: "run-1", At: time.Now()}
		if _, _, _, err := b.KeepQuiet("side", run, time.Now(), ""); err != nil {
			t.Fatal(err)
		}
		_, done := freeze(t, b, "send")
		noted := false
		h.committed = func() {
			failIf(t, !b.mu.TryLock(), "the schedules are asked under the lock")
			noted = len(b.st.Later["side"]) == 1
			b.mu.Unlock()
		}
		done(true)
		failIf(t, !noted || len(b.st.Later["side"]) != 0, "consumed first, or not at all")
		_, _, duplicate, err := b.KeepQuiet("side", run, time.Now(), "")
		failIf(t, !duplicate || err != nil, "the consumed conclusion is kept again: %v", err)
	})
}

func TestRelayCASLaterSettlementUsesValues(t *testing.T) {
	msg := Message{From: "source", Tool: "conversation_send", Text: "quiet report", At: time.Now(), QueuedAt: time.Now(), Quote: &quoteverify.Request{}}
	h := &ledgerHost{}
	b := ledgerOf(t, h, state{Later: map[string][]Message{"conv1": {msg}}})
	// A look-by notice may be saved while the carried copy is in flight. It does not create a new kept message.
	b.st.Later["conv1"][0].LookByTold = true
	failIf(t, !b.settleKept(t.Context(), "conv1", "", "", []Message{msg}), "a quiet message as stored did not settle")
	failIf(t, len(h.saved(t).Later["conv1"]) != 0, "settled quiet message retained after reload")
}

// Unsettled owner: reservations expire after ownerCarried (24h, matching undeliveredGiveUp), while manager
// assistant.send once_id reservations stay until KeptFor (7d).
func TestOwnerRelayLaterExpiresSoonerThanManagerOnceID(t *testing.T) {
	now := time.Now().UTC()
	fresh, stale, manager := keptwatch.CarryKey("conv1", keptwatch.OwnerOnce("fresh-owner")), keptwatch.CarryKey("conv1", keptwatch.OwnerOnce("stale-owner")), keptwatch.CarryKey("conv1", "manager-once-1")
	b := ledgerOf(t, &ledgerHost{}, state{LaterSends: map[string]Carry{
		fresh:   {At: now.Add(-ownerCarried + time.Hour), Text: "fresh"},
		stale:   {At: now.Add(-ownerCarried - time.Hour), Text: "stale"},
		manager: {At: now.Add(-ownerCarried - time.Hour), Text: "manager"},
	}})
	b.pruneAll(now)
	_, hasFresh := b.st.LaterSends[fresh]
	_, hasStale := b.st.LaterSends[stale]
	_, hasManager := b.st.LaterSends[manager]
	failIf(t, !hasFresh || hasStale || !hasManager, "unexpected prune result: fresh=%v stale=%v manager=%v", hasFresh, hasStale, hasManager)
	b.pruneAll(now.Add(KeptFor))
	_, hasManager = b.st.LaterSends[manager]
	failIf(t, hasManager, "manager once_id reservation survived past KeptFor (7d)")
}
