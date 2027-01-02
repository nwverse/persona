package durablehistory

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type syncCallbackEvent struct {
	machine string
	session string
	rev     int64
}

func newDeltaFixtureWithOpts(t *testing.T, opts ...Option) (*Component, *deltaHost, *deltaNode, *pageStore) {
	t.Helper()
	base := platformtest.NewBase(t)
	st := newPageStore()
	base.SetStore(st)
	base.SetDevices(assistantwire.Device{ID: "pc", Online: true, Reachable: true})
	host := &deltaHost{FakeBase: base, sessions: map[string]proto.Session{}}
	node := &deltaNode{}
	base.HandleCalls(node.answer)
	return New(host, host.opts(opts...)...), host, node, st
}

// TestWithAfterHistorySyncInvokedOnAllSyncPaths proves the explicit WithAfterHistorySync option replaces all three
// former host type assertions: (1) settled Sync, (2) freshly persisted Sync, and (3) persisted delta sync
// (syncActiveConversationDelta), and remains race-free.
func TestWithAfterHistorySyncInvokedOnAllSyncPaths(t *testing.T) {
	ctx := t.Context()
	var mu sync.Mutex
	var events []syncCallbackEvent
	var expectedStore PageStore

	c, host, node, st := newDeltaFixtureWithOpts(t, WithAfterHistorySync(func(_ context.Context, gotStore PageStore, machine string, sess proto.Session) {
		if expectedStore != nil && gotStore != expectedStore {
			t.Errorf("AfterHistorySync store mismatch: got %T", gotStore)
		}
		mu.Lock()
		events = append(events, syncCallbackEvent{machine: machine, session: sess.SessionID, rev: sess.Rev})
		mu.Unlock()
	}))
	expectedStore = st

	// Path 2: Sync persists a page from the node.
	node.setAnswer(func(_ context.Context, _ Params) (any, error) {
		return map[string]any{
			"history":  "h1",
			"items":    deltaItems(2),
			"from_seq": 0,
			"to_seq":   2,
		}, nil
	})
	node.setHandoffAnswer(func(_ context.Context, _ Params) (any, error) {
		return map[string]any{"summary": "initial summary"}, nil
	})

	sessRev1 := proto.Session{
		MachineID: "pc",
		SessionID: "s1",
		Assistant: true,
		Status:    proto.StatusIdle,
		Rev:       1,
		UpdatedAt: time.Date(2030, 1, 1, 10, 0, 0, 0, time.UTC),
	}
	host.setSession(sessRev1)
	if err := c.Sync(ctx, st, "pc", sessRev1); err != nil {
		t.Fatalf("Sync(rev1): %v", err)
	}

	mu.Lock()
	if len(events) != 1 || events[0] != (syncCallbackEvent{machine: "pc", session: "s1", rev: 1}) {
		mu.Unlock()
		t.Fatalf("after persisted sync: events = %+v, want 1 event for pc/s1 rev 1", events)
	}
	mu.Unlock()

	// Path 1: Sync confirms an already-settled history (revision + full coverage + SummaryKnown) without contacting
	// the node (no node handler is installed on cSettled).
	settledNow := time.Date(2030, 1, 1, 10, 0, 5, 0, time.UTC)
	cSettled, hostSettled, _, _ := newDeltaFixtureWithOpts(t, WithAfterHistorySync(func(_ context.Context, gotStore PageStore, machine string, sess proto.Session) {
		if gotStore != st {
			t.Errorf("AfterHistorySync(settled) store mismatch: got %T", gotStore)
		}
		mu.Lock()
		events = append(events, syncCallbackEvent{machine: machine, session: sess.SessionID, rev: sess.Rev})
		mu.Unlock()
	}))
	UseClock(cSettled, func() time.Time { return settledNow })
	MarkProbed(cSettled, "pc", "s1", settledNow)
	hostSettled.SetStore(st)
	hostSettled.setSession(sessRev1)
	if err := st.PutConversationSummary(ctx, "pc", "s1", "h1", 1, "initial summary"); err != nil {
		t.Fatalf("PutConversationSummary: %v", err)
	}
	if err := cSettled.Sync(ctx, st, "pc", sessRev1); err != nil {
		t.Fatalf("Sync(settled): %v", err)
	}

	mu.Lock()
	if len(events) != 2 || events[1] != (syncCallbackEvent{machine: "pc", session: "s1", rev: 1}) {
		mu.Unlock()
		t.Fatalf("after settled sync: events = %+v, want 2 events", events)
	}
	mu.Unlock()

	// Path 3: syncActiveConversationDelta persists an active-session delta.
	sessRev2 := sessRev1
	sessRev2.Rev = 2
	host.setSession(sessRev2)
	c.MarkChanged("pc", "s1")
	node.setAnswer(func(_ context.Context, p Params) (any, error) {
		after := 0
		if p.After != nil {
			after = *p.After
		}
		return map[string]any{
			"history":  "h1",
			"items":    []proto.Item{deltaNewItem(3, "delta reply")},
			"from_seq": after,
			"to_seq":   3,
		}, nil
	})

	c.syncActiveConversationDelta(searchKey{machine: "pc", session: "s1"})

	mu.Lock()
	got := append([]syncCallbackEvent(nil), events...)
	mu.Unlock()
	if len(got) != 3 || got[2] != (syncCallbackEvent{machine: "pc", session: "s1", rev: 2}) {
		t.Fatalf("after delta sync: events = %+v, want 3rd event for pc/s1 rev 2", got)
	}
}

// TestAfterHistorySyncNilOptionIsNoOp ensures omitting WithAfterHistorySync remains safe in isolated unit tests.
func TestAfterHistorySyncNilOptionIsNoOp(t *testing.T) {
	ctx := t.Context()
	c, host, node, st := newDeltaFixtureWithOpts(t, nil)
	node.setAnswer(func(_ context.Context, _ Params) (any, error) {
		return map[string]any{"history": "h1", "items": deltaItems(1), "from_seq": 0, "to_seq": 1}, nil
	})
	node.setHandoffAnswer(func(_ context.Context, _ Params) (any, error) {
		return map[string]any{"summary": "s"}, nil
	})
	sess := proto.Session{MachineID: "pc", SessionID: "s1", Assistant: true, Status: proto.StatusIdle, Rev: 1}
	host.setSession(sess)
	if err := c.Sync(ctx, st, "pc", sess); err != nil {
		t.Fatalf("Sync with nil option: %v", err)
	}
}
