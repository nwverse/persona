package relay

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/a2ahop"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestLedgerOwnerAndHandover(t *testing.T) {
	t.Run("the next hub remembers", func(t *testing.T) {
		h, now := &ledgerHost{}, time.Now()
		b := ledgerOf(t, h, state{})
		doubted := sendFrom("a", "doubted")
		b.NoteDoubt("side", doubted, now)
		b.OwnerSpoke("main", "msg-1")
		b.ObserveOwners([]proto.Session{{SessionID: "main", Status: proto.StatusWorking}})
		for range pairMax {
			_, err := b.ReserveSend(Route{MaxHops: 3, FromMain: true}, "a", "b", now)
			failIf(t, err != nil, "%v", err)
		}
		if _, err := b.ReserveSend(Route{MaxHops: 3, Quote: "main/words"}, "a", "b", now); err != nil {
			t.Fatal(err)
		}
		version, raw, err := b.ExportMemory()
		failIf(t, err != nil, "%v", err)
		next := newLedger(h)
		failIf(t, next.ImportMemory(version+1, raw) == nil, "a payload of another version was read")
		failIf(t, !next.EnsureLoaded(t.Context()), "not loaded")
		if err := next.ImportMemory(version, raw); err != nil {
			t.Fatal(err)
		}
		_, inDoubt := next.Doubted("side", doubted)
		failIf(t, !inDoubt || !next.OwnerTurnActive("main", now.Add(usual.Start+time.Second)), "forgot a doubt, or that the owner's round works")
		if _, err := next.ReserveSend(Route{MaxHops: 3, FromMain: true}, "a", "b", now); err == nil {
			t.Fatal("the rate starts again with the hub")
		}
		if a, _ := next.ReserveSend(Route{MaxHops: 3, FromMain: true, Queue: true, Quote: "main/words"}, "a", "b", now); a.Free {
			t.Fatal("the same words go free twice")
		}
	})
	t.Run("the owner's word starts over", func(t *testing.T) {
		b := ledgerOf(t, &ledgerHost{}, state{Hops: map[string]hop{"side": {Hop: 3, At: time.Now(), From: "a"}}, Handed: map[string]time.Time{"side": time.Now()}})
		b.OwnerSpoke("side", "msg-1")
		failIf(t, len(b.st.Hops) != 0 || b.HandedOver("side"), "still on what was handed to it")
		b.ReleaseUnstartedTurn("side", "msg-0")
		failIf(t, !b.OwnerTurnActive("side", time.Now()), "another message's failure ended the round")
		b.ReleaseUnstartedTurn("side", "msg-1")
		failIf(t, b.OwnerTurnActive("side", time.Now()), "a round that never began holds the queue")
	})
	t.Run("a hand-over taken back", func(t *testing.T) {
		b := ledgerOf(t, &ledgerHost{}, state{})
		fresh, undo := b.ReserveHandover("lead")
		failIf(t, !fresh || !undo() || b.HandedOver("lead"), "it still waits")
		_, undo = b.ReserveHandover("lead")
		b.OwnerSpoke("lead")
		b.NoteHandover("lead")
		failIf(t, undo() || !b.HandedOver("lead"), "a later hand-over was taken back")
	})
	t.Run("a conversation that was opened", func(t *testing.T) {
		b := ledgerOf(t, &ledgerHost{}, state{})
		failIf(t, !b.Spawned(t.Context(), "kid", "parent", "box", 1), "the pin is not saved")
		_, other := b.PinSpawn(t.Context(), "elsewhere", "kid")
		parent, first := b.PinSpawn(t.Context(), "box", "kid")
		_, again := b.PinSpawn(t.Context(), "box", "kid")
		failIf(t, other || !first || again || parent != "parent", "pinned: elsewhere %v, first %v, again %v", other, first, again)
		b.ReportSpawn("kid", "stranger")
		_, silent := b.SettleSpawn(t.Context(), "kid", false)
		_, twice := b.SettleSpawn(t.Context(), "kid", true)
		failIf(t, !silent || twice, "its silence is told %v, then again %v", silent, twice)
	})
	t.Run("a hop is judged on what it was", func(t *testing.T) {
		now := time.Now().UTC()
		b := ledgerOf(t, &ledgerHost{}, state{Hops: map[string]hop{"kid": {Hop: 3, At: now, From: "a"}}})
		from, to := a2ahop.Ref{Session: "kid"}, a2ahop.Ref{Session: "other"}
		check := func(meanwhile func()) (int, error) {
			hop, _, err := b.HopCheck(t.Context(), from, to, now, false, 3, func(a2ahop.Hop, string) (string, bool, bool) {
				failIf(t, !b.mu.TryLock(), "a transcript is read under the lock")
				b.mu.Unlock()
				meanwhile()
				return "item", false, true
			})
			return hop, err
		}
		if _, err := check(func() { b.Delivered(t.Context(), "kid", Message{From: "b", Hop: 3}, false) }); err == nil || b.st.Hops["kid"].From != "b" {
			t.Fatalf("the user's old word cleared a newer request: %v, %+v", err, b.st.Hops["kid"])
		}
		if hop, err := check(func() {}); err != nil || hop != 1 {
			t.Fatalf("the user spoke, and it is hop %d: %v", hop, err)
		}
	})
	t.Run("a stop waits for what is under way", func(t *testing.T) {
		b := ledgerOf(t, &ledgerHost{}, state{})
		going, end, over := make(chan struct{}), make(chan struct{}), make(chan struct{})
		b.Go(func() { close(going); <-end })
		<-going
		go func() { b.AwaitDelivery(); close(over) }()
		select {
		case <-over:
			t.Fatal("it did not wait")
		default:
		}
		failIf(t, b.InflightCount() != 1, "%d under way", b.InflightCount())
		close(end)
		<-over
		failIf(t, b.InflightCount() != 0, "%d under way", b.InflightCount())
	})
}
