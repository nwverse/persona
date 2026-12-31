package botguard

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestExactReadReplyKey(t *testing.T) {
	exact46 := strings.Repeat("a", MaxUUID-4)
	over47 := strings.Repeat("a", MaxUUID-3)
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"", ""},
		{"rd-abc_123:0", "rd-abc_123:0"},
		{exact46, exact46},
		{over47, ""},
		{"bad space", ""},
		{"bad/slash", ""},
		{"bad.dot", ""},
		{"bad\nline", ""},
	} {
		if got := ExactReadReplyKey(tc.in); got != tc.want {
			t.Errorf("ExactReadReplyKey(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestReserveReadReplyWindowAndCap(t *testing.T) {
	t0 := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

	// Reserve 8 distinct keys.
	var slots []ReadReplySlot
	replies := 0
	for i := 1; i <= ReadRepliesMax; i++ {
		key := "rd-k" + string(rune('0'+i))
		next, nr, reused, ok := ReserveReadReply(slots, replies, ReadRepliesMax, key, false, t0)
		if !ok || reused || nr != i || len(next) != i {
			t.Fatalf("slot %d: ok=%v reused=%v nr=%d len=%d", i, ok, reused, nr, len(next))
		}
		slots, replies = next, nr
	}

	// Retry 8th key at 59m59s (within 1h window): succeeds without charging even at cap.
	next, nr, reused, ok := ReserveReadReply(slots, replies, ReadRepliesMax, "rd-k8", false, t0.Add(time.Hour-time.Second))
	if !ok || !reused || nr != ReadRepliesMax || len(next) != ReadRepliesMax {
		t.Fatalf("retry at 59m59s: ok=%v reused=%v nr=%d len=%d", ok, reused, nr, len(next))
	}

	// Same key on different in_thread route at cap: refused.
	if _, _, _, ok := ReserveReadReply(slots, replies, ReadRepliesMax, "rd-k8", true, t0.Add(time.Minute)); ok {
		t.Fatal("different in_thread route at cap must be refused")
	}

	// At exact 1h boundary (expired): refused at cap.
	if _, _, _, ok := ReserveReadReply(slots, replies, ReadRepliesMax, "rd-k8", false, t0.Add(time.Hour)); ok {
		t.Fatal("expired key at 1h boundary must not reuse slot at cap")
	}

	// Negative clock skew (now < at): must not extend window.
	if _, _, _, ok := ReserveReadReply(slots, replies, ReadRepliesMax, "rd-k8", false, t0.Add(-time.Second)); ok {
		t.Fatal("negative clock skew must not match reservation")
	}

	// Expired reservation on non-full source: prunes stale slot and charges a new one.
	single, r1, reused, ok := ReserveReadReply(nil, 0, ReadRepliesMax, "rd-old", false, t0)
	if !ok || reused || r1 != 1 {
		t.Fatalf("initial reserve: ok=%v reused=%v r=%d", ok, reused, r1)
	}
	after, r2, reused, ok := ReserveReadReply(single, r1, ReadRepliesMax, "rd-old", false, t0.Add(time.Hour+time.Second))
	if !ok || reused || r2 != 2 || len(after) != 1 || !after[0].at.Equal(t0.Add(time.Hour+time.Second)) {
		t.Fatalf("after 1h expiry: ok=%v reused=%v r=%d slots=%+v", ok, reused, r2, after)
	}

	// JSON round-trip and CloneReadReplies isolation.
	raw, err := json.Marshal(after)
	if err != nil {
		t.Fatal(err)
	}
	var decoded []ReadReplySlot
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded) != 1 || decoded[0] != after[0] {
		t.Fatalf("json round-trip: got %+v, want %+v", decoded, after)
	}
	cloned := CloneReadReplies(after)
	cloned[0].key = "mutated"
	if after[0].key == "mutated" {
		t.Fatal("CloneReadReplies shared backing array")
	}
}
