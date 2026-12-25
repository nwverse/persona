package sessioncache

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func instantWait(_ context.Context, _ time.Duration) error { return nil }

func reconcileAfterPage(history string, from, to int, moreAfter bool, items ...proto.Item) Page {
	return Page{
		items:     items,
		moreAfter: moreAfter,
		span:      NewSpan(history, ptr(from), ptr(to), nil),
	}
}

func TestBacklogReconcileHotCacheDeliversFinalReplyWithoutNodeRPC(t *testing.T) {
	var c Cache
	k := NewKey("node-alpha", "conv-reconcile-1")
	sess := NewSession(true, false, false, 7)

	// Simulate an in-progress turn pushing intermediate steps (seq 1..3) and then
	// completing with the final assistant reply (seq 4..5) while a client is disconnected.
	c.ApplyPush(k, sess, NewSpan("hist-a", ptr(0), ptr(3), nil), false, []proto.Item{
		userItem(1, "summarize the build logs"),
		assistantItem(2, "checking step one"),
		assistantItem(3, "intermediate progress update"),
	})
	c.ApplyPush(k, sess, NewSpan("hist-a", ptr(3), ptr(5), nil), false, []proto.Item{
		assistantItem(4, "checked remaining steps"),
		assistantItem(5, "final complete reply"),
	})

	rpcCalls := 0
	page, err := c.BacklogReconcile(
		context.Background(), k, sess, "conv-reconcile-1",
		3, 3, 0, true, true, false,
		BacklogRetryPolicy{Delays: DefaultBacklogRetryPolicy.Delays, Wait: instantWait},
		func(_ map[string]any, _ *Page) error {
			rpcCalls++
			return context.DeadlineExceeded
		},
	)
	if err != nil {
		t.Fatalf("expected hot-cache catch-up hit, got err: %v", err)
	}
	if rpcCalls != 0 {
		t.Fatalf("expected 0 node RPCs on hot-cache hit, got %d", rpcCalls)
	}
	if page.Stale() || page.Partial() || page.Fallback() {
		t.Fatalf("hot-cache hit must not be marked stale/partial/fallback: %+v", page)
	}
	if len(page.Items()) != 2 || page.Items()[0].Seq != 4 || page.Items()[1].Seq != 5 || page.Items()[1].Text != "final complete reply" {
		t.Fatalf("unexpected catch-up items: %+v", page.Items())
	}
}

func TestBacklogReconcileRetriesTransientFailureThenWarmsCache(t *testing.T) {
	var c Cache
	k := NewKey("node-alpha", "conv-reconcile-2")
	sess := NewSession(true, false, false, 9)

	attempts := 0
	var waited []time.Duration
	policy := BacklogRetryPolicy{
		Delays: []time.Duration{150 * time.Millisecond, 350 * time.Millisecond},
		Wait: func(_ context.Context, d time.Duration) error {
			waited = append(waited, d)
			return nil
		},
	}

	page, err := c.BacklogReconcile(
		context.Background(), k, sess, "conv-reconcile-2",
		10, 10, 0, true, false, false, policy,
		func(params map[string]any, out *Page) error {
			attempts++
			if params["after_seq"] != 10 {
				return errors.New("unexpected after_seq")
			}
			if attempts < 3 {
				return errors.New("rpc: connection closed")
			}
			*out = reconcileAfterPage("hist-b", 10, 12, false,
				assistantItem(11, "tool wrap-up"),
				assistantItem(12, "final recovered reply"),
			)
			return nil
		},
	)
	if err != nil {
		t.Fatalf("expected retry recovery, got err: %v", err)
	}
	if attempts != 3 || len(waited) != 2 {
		t.Fatalf("attempts=%d waited=%v, want 3 attempts and 2 backoff waits", attempts, waited)
	}
	if len(page.Items()) != 2 || page.Items()[1].Text != "final recovered reply" {
		t.Fatalf("unexpected recovered page: %+v", page.Items())
	}

	// Second reconnect after recovery must be served directly from the warmed hot cache.
	secondCalls := 0
	cached, err := c.BacklogFetch(k, sess, "conv-reconcile-2", 10, 10, 0, true, false, func(_ map[string]any, _ *Page) error {
		secondCalls++
		return errors.New("should not hit node")
	})
	if err != nil || secondCalls != 0 || len(cached.Items()) != 2 {
		t.Fatalf("warmed since>0 cache miss: calls=%d err=%v items=%d", secondCalls, err, len(cached.Items()))
	}
}

func TestBacklogReconcileSinceGtZeroStaleFallbackAndIncompleteTail(t *testing.T) {
	t.Run("contiguous_complete_tail_falls_back_when_node_times_out", func(t *testing.T) {
		var c Cache
		k := NewKey("node-alpha", "conv-stale-1")
		oldSess := NewSession(true, false, false, 4)
		newerSess := NewSession(true, false, false, 5) // rev advanced while node became unavailable

		c.ApplyPush(k, oldSess, NewSpan("hist-c", ptr(10), ptr(13), nil), false, []proto.Item{
			assistantItem(11, "step a"),
			assistantItem(12, "step b"),
			assistantItem(13, "cached final reply"),
		})

		page, err := c.BacklogReconcile(
			context.Background(), k, newerSess, "conv-stale-1",
			10, 10, 0, true, false, false,
			BacklogRetryPolicy{Delays: []time.Duration{time.Millisecond}, Wait: instantWait},
			func(_ map[string]any, _ *Page) error { return context.DeadlineExceeded },
		)
		if err != nil {
			t.Fatalf("expected fenced stale fallback for since>0, got err: %v", err)
		}
		if !page.Stale() || !page.Fallback() || !page.Partial() {
			t.Fatalf("expected stale+fallback+partial flags, got %+v", page)
		}
		if len(page.Items()) != 3 || page.Items()[2].Seq != 13 {
			t.Fatalf("unexpected stale catch-up items: %+v", page.Items())
		}

		// When hub knows a higher tipSeq than the stale page's to_seq, BacklogFrameState must flag more_after.
		nextAfter, more, moreAfter, batchMore := BacklogFrameState(10, 0, BacklogMaxPages, page, 20)
		if nextAfter != 0 || more || !moreAfter || batchMore {
			t.Fatalf("BacklogFrameState(behind tip) = (%d,%v,%v,%v), want (0,false,true,false)", nextAfter, more, moreAfter, batchMore)
		}
	})

	t.Run("contiguous_incomplete_push_tail_preserves_more_after_and_stops_paging", func(t *testing.T) {
		var c Cache
		k := NewKey("node-alpha", "conv-stale-2")
		sess := NewSession(true, false, false, 6)

		// Node pushed an intermediate batch (batchMore=true) and then dropped before sending the tail.
		c.ApplyPushFrame(k, sess, NewSpan("hist-d", ptr(20), ptr(22), nil), false, true, nil, []proto.Item{
			assistantItem(21, "partial batch item 1"),
			assistantItem(22, "partial batch item 2"),
		})

		page, err := c.BacklogReconcile(
			context.Background(), k, sess, "conv-stale-2",
			20, 20, 0, true, false, false,
			BacklogRetryPolicy{},
			func(_ map[string]any, _ *Page) error { return context.DeadlineExceeded },
		)
		if err != nil {
			t.Fatalf("expected contiguous incomplete stale fallback, got err: %v", err)
		}
		if !page.Stale() || !page.Fallback() || !page.Partial() || !page.MoreAfter() {
			t.Fatalf("expected stale+fallback+partial+more_after, got %+v", page)
		}
		if len(page.Items()) != 2 || page.Items()[0].Seq != 21 || page.Items()[1].Seq != 22 {
			t.Fatalf("unexpected incomplete stale items: %+v", page.Items())
		}

		// Stale pages must not trigger another loop iteration against an unavailable node.
		nextAfter, more, moreAfter, batchMore := BacklogFrameState(20, 0, BacklogMaxPages, page, 22)
		if nextAfter != 0 || more || !moreAfter || batchMore {
			t.Fatalf("BacklogFrameState(stale incomplete) = (%d,%v,%v,%v), want (0,false,true,false)", nextAfter, more, moreAfter, batchMore)
		}
	})

	t.Run("fenced_invalidation_blocks_since_gt_zero_stale_fallback", func(t *testing.T) {
		var c Cache
		k := NewKey("node-alpha", "conv-stale-3")
		sess := NewSession(true, false, false, 2)
		c.ApplyPush(k, sess, NewSpan("hist-e", ptr(5), ptr(8), nil), false, []proto.Item{
			assistantItem(6, "old history item"),
		})

		_, err := c.BacklogReconcile(
			context.Background(), k, sess, "conv-stale-3",
			5, 5, 0, true, false, false,
			BacklogRetryPolicy{},
			func(_ map[string]any, _ *Page) error {
				c.Invalidate("node-alpha", "conv-stale-3")
				c.ApplyPush(k, sess, NewSpan("hist-f", ptr(5), ptr(8), nil), false, []proto.Item{
					assistantItem(6, "post-clear item"),
				})
				return context.DeadlineExceeded
			},
		)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("invalidated ticket must refuse stale fallback, got %v", err)
		}
	})
}

func TestRunBacklogEmitsStructuredIncompleteErrorMetadataWhenCatchUpFails(t *testing.T) {
	var c Cache
	k := NewKey("node-alpha", "conv-err-1")
	sess := NewSession(true, false, false, 15)

	// Page 0 succeeds with batch_more=true; page 1 fails persistently with a timeout.
	var delivered []struct {
		page      Page
		moreAfter bool
		batchMore bool
	}
	var errAfter int
	var gotErr error

	c.RunBacklog(
		context.Background(), k, sess, "conv-err-1", 10, true, false, false, 30,
		BacklogRetryPolicy{Delays: []time.Duration{time.Millisecond}, Wait: instantWait},
		BacklogCallbacks{
			Fetch: func(params map[string]any, out *Page) error {
				if params["after_seq"] == 10 {
					*out = reconcileAfterPage("hist-g", 10, 15, true, assistantItem(15, "mid-turn output"))
					return nil
				}
				return context.DeadlineExceeded
			},
			Deliver: func(p Page, moreAfter, batchMore bool) bool {
				delivered = append(delivered, struct {
					page      Page
					moreAfter bool
					batchMore bool
				}{p, moreAfter, batchMore})
				return true
			},
			OnError: func(after int, err error) {
				errAfter, gotErr = after, err
			},
		},
	)

	if len(delivered) != 1 || !delivered[0].batchMore || delivered[0].moreAfter {
		t.Fatalf("page 0 delivery = %+v, want 1 batch_more page", delivered)
	}
	if errAfter != 15 || !errors.Is(gotErr, context.DeadlineExceeded) {
		t.Fatalf("OnError = (after=%d, err=%v), want (15, DeadlineExceeded)", errAfter, gotErr)
	}

	tip := BuildBacklogTip(&c, k, 30, "hist-g", "done", "idle", 15)
	raw, _ := json.Marshal(map[string]any{"error": "request timed out", "code": "timeout"})
	frame := BacklogErrorFrame(raw, "node-alpha", "conv-err-1", 10, errAfter, gotErr, tip)
	if frame["type"] != "error" || frame["backlog"] != true || frame["incomplete"] != true || frame["retryable"] != true {
		t.Fatalf("unexpected error frame flags: %+v", frame)
	}
	if frame["since_seq"] != 10 || frame["after_seq"] != 15 || frame["latest_seq"] != 30 {
		t.Fatalf("unexpected error frame cursors: %+v", frame)
	}
	if frame["history"] != "hist-g" || frame["session_status"] != "done" || frame["session_state"] != "idle" || frame["session_rev"] != int64(15) {
		t.Fatalf("unexpected error frame session metadata: %+v", frame)
	}

	// Definite protocol refusals are flagged incomplete but not retryable.
	notFound := &rpc.Error{Code: "not_found", Message: "session missing"}
	nonRetry := BacklogErrorFrame(raw, "node-alpha", "conv-err-1", 10, 10, notFound, tip)
	if nonRetry["retryable"] != false || nonRetry["incomplete"] != true || nonRetry["backlog"] != true {
		t.Fatalf("not_found frame should be non-retryable: %+v", nonRetry)
	}
}

func TestBacklogReconcileOfflineServesStaleWithoutCallingNode(t *testing.T) {
	var c Cache
	k := NewKey("node-alpha", "conv-offline-1")
	sess := NewSession(true, false, false, 3)
	c.ApplyPush(k, sess, NewSpan("hist-off", ptr(1), ptr(4), nil), false, []proto.Item{
		assistantItem(2, "step one"),
		assistantItem(4, "cached complete reply"),
	})

	calls := 0
	page, err := c.BacklogReconcile(
		context.Background(), k, sess, "conv-offline-1",
		1, 1, 0, true, false, true,
		BacklogRetryPolicy{Delays: []time.Duration{time.Second}, Wait: instantWait},
		func(_ map[string]any, _ *Page) error {
			calls++
			return errors.New("offline node must not be called")
		},
	)
	if err != nil {
		t.Fatalf("offline backlog should serve cached stale tail, got err: %v", err)
	}
	if calls != 0 || !page.Stale() || !page.Partial() || !page.Fallback() || len(page.Items()) != 2 {
		t.Fatalf("unexpected offline stale response: calls=%d page=%+v", calls, page)
	}
}

func TestBuildItemsFrameMapPreservesReconciliationFields(t *testing.T) {
	hasMore := true
	committed := 12
	m := BuildItemsFrameMap(ItemsFrameParams{
		MachineID:        "node-alpha",
		SessionID:        "conv-frame-1",
		Items:            []proto.Item{assistantItem(13, "reply")},
		Span:             NewSpan("hist-z", ptr(10), ptr(13), ptr(2)),
		CommittedToSeq:   &committed,
		Backlog:          true,
		Partial:          true,
		Fallback:         true,
		Stale:            true,
		HasMore:          &hasMore,
		MoreAfter:        true,
		IncludeHasMore:   true,
		IncludeMoreAfter: true,
		IncludeBatchMore: false,
	})
	if m["type"] != "items" || m["backlog"] != true || m["partial"] != true || m["fallback"] != true || m["stale"] != true {
		t.Fatalf("missing status flags: %+v", m)
	}
	if m["has_more"] != true || m["more_after"] != true || m["committed_to_seq"] != 12 || m["clear_floor_seq"] != 2 {
		t.Fatalf("missing paging/span fields: %+v", m)
	}
	if _, hasBatch := m["batch_more"]; hasBatch {
		t.Fatalf("batch_more must be omitted when IncludeBatchMore=false: %+v", m)
	}
}
