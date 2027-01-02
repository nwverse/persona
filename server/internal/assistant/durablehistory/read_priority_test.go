package durablehistory

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestDurableHistoryForegroundReadsAreNotMarkedBackfill(t *testing.T) {
	c, host, node, st := newDeltaFixture(t)
	seedDeltaHistory(t, st, deltaItems(4), 1)
	host.setSession(proto.Session{
		MachineID: "pc", SessionID: "s1", Assistant: true, Status: proto.StatusIdle, Rev: 2,
	})

	var mu sync.Mutex
	var backfillFlags []bool
	node.setAnswer(func(ctx context.Context, p Params) (any, error) {
		mu.Lock()
		backfillFlags = append(backfillFlags, devicewire.IsBackfillRead(ctx))
		mu.Unlock()
		after := 0
		if p.After != nil {
			after = *p.After
		}
		return map[string]any{
			"history": "h1", "from_seq": after, "to_seq": 5,
			"items": []proto.Item{deltaNewItem(5, "fresh reply")},
		}, nil
	})

	// 1. Foreground Answer (fold_work=1&turns=2) when durable store lags behind rev:
	// triggers catchUpHistoryDelta -> SharedRead with limit=500. Must NOT be marked backfill.
	page := deltaAnswerT(t, c, map[string]any{
		"session_id": "s1", "turns": 2, "fold_work": true, "lazy_images": true,
	})
	if len(page.Items) == 0 {
		t.Fatal("expected foreground Answer to return items")
	}

	// 2. Direct foreground SharedRead with after_seq=0 & limit=500 (initial full load).
	if _, err := c.SharedRead(t.Context(), "pc", map[string]any{
		"session_id": "s1", "after_seq": 0, "limit": historyDeltaLimit, "lazy_images": true,
	}); err != nil {
		t.Fatalf("foreground after_seq=0 SharedRead: %v", err)
	}

	// 3. Direct foreground SharedRead with after_seq=4 & limit=500 (live incremental poll).
	if _, err := c.SharedRead(t.Context(), "pc", map[string]any{
		"session_id": "s1", "after_seq": 4, "limit": historyDeltaLimit, "lazy_images": true,
	}); err != nil {
		t.Fatalf("foreground after_seq=4 SharedRead: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(backfillFlags) < 3 {
		t.Fatalf("expected at least 3 source calls, got %d", len(backfillFlags))
	}
	for i, bf := range backfillFlags {
		if bf {
			t.Fatalf("foreground read call #%d was erroneously marked as backfill", i)
		}
	}
}

func TestDurableHistoryBackgroundReadsAreExplicitlyMarkedBackfill(t *testing.T) {
	t.Run("Sync background sweep marks session.items as backfill", func(t *testing.T) {
		c, host, node, st := newDeltaFixture(t)
		host.setSession(proto.Session{
			MachineID: "pc", SessionID: "s1", Assistant: true, Status: proto.StatusIdle, Rev: 1,
		})
		var mu sync.Mutex
		var flags []bool
		node.setAnswer(func(ctx context.Context, p Params) (any, error) {
			mu.Lock()
			flags = append(flags, devicewire.IsBackfillRead(ctx))
			mu.Unlock()
			return map[string]any{
				"history": "h1", "from_seq": 0, "to_seq": 2, "items": deltaItems(2),
			}, nil
		})
		node.setHandoffAnswer(func(context.Context, Params) (any, error) {
			return map[string]any{"summary": "done"}, nil
		})

		if err := c.Sync(t.Context(), st, "pc", proto.Session{
			MachineID: "pc", SessionID: "s1", Assistant: true, Status: proto.StatusIdle, Rev: 1,
		}); err != nil {
			t.Fatalf("background Sync: %v", err)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(flags) == 0 {
			t.Fatal("expected Sync to issue at least one session.items call")
		}
		for i, bf := range flags {
			if !bf {
				t.Fatalf("background Sync call #%d was missing explicit backfill mark", i)
			}
		}
	})

	t.Run("syncActiveConversationDelta marks catchUpHistoryDelta as backfill", func(t *testing.T) {
		c, host, node, st := newDeltaFixture(t)
		seedDeltaHistory(t, st, deltaItems(4), 1)
		s := proto.Session{
			MachineID: "pc", SessionID: "s1", Assistant: true, Status: proto.StatusWorking, Rev: 2,
		}
		host.setSession(s)
		c.MarkChanged("pc", "s1")

		var mu sync.Mutex
		var flags []bool
		node.setAnswer(func(ctx context.Context, p Params) (any, error) {
			mu.Lock()
			flags = append(flags, devicewire.IsBackfillRead(ctx))
			mu.Unlock()
			return map[string]any{
				"history": "h1", "from_seq": 4, "to_seq": 5,
				"items": []proto.Item{deltaNewItem(5, "delta")},
			}, nil
		})

		c.syncActiveConversationDelta(searchKey{"pc", "s1"})

		mu.Lock()
		defer mu.Unlock()
		if len(flags) == 0 {
			t.Fatal("expected syncActiveConversationDelta to issue a delta session.items call")
		}
		for i, bf := range flags {
			if !bf {
				t.Fatalf("background delta worker call #%d was missing explicit backfill mark", i)
			}
		}
	})
}

// TestDurableHistoryForegroundDoesNotCoalesceOntoBlockedBackgroundFlight verifies
// that a throttled background delta catch-up or SharedRead cannot block or trap a
// concurrent foreground read for the same conversation (preventing priority inversion).
func TestDurableHistoryForegroundDoesNotCoalesceOntoBlockedBackgroundFlight(t *testing.T) {
	c, host, node, st := newDeltaFixture(t)
	seedDeltaHistory(t, st, deltaItems(4), 1)
	host.setSession(proto.Session{
		MachineID: "pc", SessionID: "s1", Assistant: true, Status: proto.StatusIdle, Rev: 2,
	})
	stored := deltaStored(t, st)

	bgStarted := make(chan struct{})
	bgRelease := make(chan struct{})
	var bgOnce sync.Once
	node.setAnswer(func(ctx context.Context, p Params) (any, error) {
		if devicewire.IsBackfillRead(ctx) {
			bgOnce.Do(func() { close(bgStarted) })
			<-bgRelease
		}
		return map[string]any{
			"history": "h1", "from_seq": 4, "to_seq": 5,
			"items": []proto.Item{deltaNewItem(5, "reply")},
		}, nil
	})

	// 1. Start a blocked background catchUpHistoryDelta.
	bgDone := make(chan deltaResult, 1)
	go func() {
		bgDone <- c.catchUpHistoryDelta(withHistoryBackgroundRead(context.Background()), st, "pc", "s1", stored)
	}()
	select {
	case <-bgStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("background catchUpHistoryDelta did not enter source call")
	}

	// 2. Concurrent foreground catchUpHistoryDelta for the exact same conversation must NOT block behind background.
	fgCtx, fgCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer fgCancel()
	fgRes := c.catchUpHistoryDelta(fgCtx, st, "pc", "s1", stored)
	if fgRes.kind != deltaPersisted {
		t.Fatalf("foreground catchUpHistoryDelta kind=%d err=%v, want deltaPersisted", fgRes.kind, fgRes.err)
	}

	// 3. Concurrent foreground SharedRead must NOT coalesce onto or wait on a blocked background SharedRead either.
	bgSharedStarted := make(chan struct{})
	bgSharedRelease := make(chan struct{})
	var bgSharedOnce sync.Once
	node.setAnswer(func(ctx context.Context, p Params) (any, error) {
		if devicewire.IsBackfillRead(ctx) {
			bgSharedOnce.Do(func() { close(bgSharedStarted) })
			<-bgSharedRelease
		}
		return map[string]any{
			"history": "h1", "from_seq": 0, "to_seq": 5, "items": deltaItems(5),
		}, nil
	})
	p := map[string]any{"session_id": "s1", "after_seq": 0, "limit": historyDeltaLimit, "lazy_images": true}
	bgSharedDone := make(chan error, 1)
	go func() {
		_, err := c.SharedRead(withHistoryBackgroundRead(context.Background()), "pc", p)
		bgSharedDone <- err
	}()
	select {
	case <-bgSharedStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("background SharedRead did not enter source call")
	}

	fgSharedCtx, fgSharedCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer fgSharedCancel()
	if _, err := c.SharedRead(fgSharedCtx, "pc", p); err != nil {
		t.Fatalf("foreground SharedRead blocked by background SharedRead: %v", err)
	}

	close(bgSharedRelease)
	close(bgRelease)
	if err := <-bgSharedDone; err != nil {
		t.Fatalf("background SharedRead failed: %v", err)
	}
	res := <-bgDone
	if res.kind != deltaPersisted {
		t.Fatalf("background catchUpHistoryDelta kind=%d err=%v", res.kind, res.err)
	}

	// Sanity check: confirm the Wire method constant is what we exercised.
	if calls := node.deltaCalls(); len(calls) == 0 || calls[0].method != assistantwire.DeviceSessionItems {
		t.Fatalf("expected session.items delta calls, got %+v", calls)
	}
	_ = db.ConversationHistory{}
}
