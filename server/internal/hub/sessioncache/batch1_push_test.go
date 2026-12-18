package sessioncache

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// hub-push-end: an intermediate catch-up frame (the SDK loop still has a next page) must update existing rows but
// must not make the window look complete, even though the client-facing more_after flag is withheld. Only a
// terminal frame proves the end; the commit watermark is propagated.

func TestPushIntermediateBatchDoesNotClaimEnd(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	s := Session{listed: true, rev: 1}

	// First page of a multi-page catch-up: client MoreAfter is false (the SDK withholds it internally) but
	// BatchMore is true because another page follows.
	c.ApplyPushFrame(k, s, Span{history: "h", fromSeq: ptr(0), toSeq: ptr(2)},
		PushFrame{BatchMore: true}, []proto.Item{userItem(1, "q"), assistantItem(2, "a")})

	if _, ok := c.Lookup(k, s, Query{turns: 2}); ok {
		t.Fatal("intermediate batch must not claim the transcript end")
	}

	// The terminal frame arrives with no continuation and completes the window.
	c.ApplyPushFrame(k, s, Span{history: "h", fromSeq: ptr(2), toSeq: ptr(4)},
		PushFrame{}, []proto.Item{userItem(3, "q2"), assistantItem(4, "a2")})
	got, ok := c.Lookup(k, s, Query{turns: 2})
	if !ok || len(got.Items()) != 4 {
		t.Fatalf("terminal push must complete the window: ok=%v items=%d", ok, len(got.Items()))
	}
}

func TestPushIntermediateFrameKeepsExistingEntryIncomplete(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	s := Session{listed: true, rev: 1}
	c.Store(k, s, Query{turns: 2}, latestPage("h", false, userItem(1, "q"), assistantItem(2, "a")))

	// A later catch-up page advances the tip but is not terminal.
	c.ApplyPushFrame(k, s, Span{history: "h", fromSeq: ptr(2), toSeq: ptr(4)},
		PushFrame{BatchMore: true}, []proto.Item{userItem(3, "q2"), assistantItem(4, "a2")})
	if _, ok := c.Lookup(k, s, Query{turns: 2}); ok {
		t.Fatal("a continuing catch-up frame must clear the prior end claim")
	}

	// The capped last frame carries the client-facing more_after too: still not complete.
	c.ApplyPushFrame(k, s, Span{history: "h", fromSeq: ptr(4), toSeq: ptr(6)},
		PushFrame{MoreAfter: true, BatchMore: true}, []proto.Item{userItem(5, "q3"), assistantItem(6, "a3")})
	if _, ok := c.Lookup(k, s, Query{turns: 2}); ok {
		t.Fatal("a frame advertising more_after must not claim the end")
	}
}

func TestPushPropagatesCommittedWatermark(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	s := Session{listed: true, rev: 1}
	commit := 3
	c.ApplyPushFrame(k, s, Span{history: "h", fromSeq: ptr(0), toSeq: ptr(10)},
		PushFrame{CommittedToSeq: &commit}, []proto.Item{assistantItem(10, "proj")})

	c.mu.Lock()
	e := c.entries[k]
	c.mu.Unlock()
	if e == nil || e.committedToSeq == nil || *e.committedToSeq != 3 {
		t.Fatalf("push must record committed_to_seq, got %+v", e)
	}
	if !e.projectionFrontierSet || e.projectionFrontier != 3 {
		t.Fatalf("push watermark must initialize the replaced frontier to 3, got set=%v frontier=%d", e.projectionFrontierSet, e.projectionFrontier)
	}
}
