package httpauth

import (
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extwire"
)

// One manager's nonces at the cap refuse only that manager's proofs, until they age out.
func TestProofNonceCapIsEachManagers(t *testing.T) {
	var n proofNonces
	now := time.Now()
	for i := 0; i < proofNoncesMost; i++ {
		if v := n.first("m-0b0b0b", fmt.Sprintf("nonce-b-%08d", i), now, now); v != proofOK {
			t.Fatalf("B's proof %d refused before the cap: %v", i, v)
		}
	}
	if v := n.first("m-0b0b0b", "nonce-b-over", now, now); v != proofBusy {
		t.Fatalf("B past the cap: %v", v)
	}
	if v := n.first("m-0b0b0b", "nonce-b-00000001", now, now); v != proofReplayed {
		t.Fatalf("B's nonce again: %v", v)
	}
	if v := n.first("m-0c0c0c", "nonce-c-00000001", now, now); v != proofOK {
		t.Fatalf("C while B is full: %v", v)
	}
	later := now.Add(extwire.ProofWindow + 2*time.Second)
	if v := n.first("m-0b0b0b", "nonce-b-later", later, later); v != proofOK {
		t.Fatalf("B once its nonces aged out: %v", v)
	}
	if got := n.count("m-0b0b0b"); got != 1 {
		t.Fatalf("B's nonces after aging out: %d", got)
	}
}

// count is how many of manager's nonces are kept (tests).
func (n *proofNonces) count(manager string) int {
	n.mu.Lock()
	defer n.mu.Unlock()
	if m := n.byMgr[manager]; m != nil {
		return len(m.seen)
	}
	return 0
}

func TestRosterSeen(t *testing.T) {
	var c rosterSeen
	now := time.Now()
	if _, ok := c.get("m-1", now); ok {
		t.Fatal("an answer never kept")
	}
	c.put("m-1", true, now)
	c.put("m-2", false, now)
	if has, ok := c.get("m-1", now.Add(rosterSeenFor-time.Millisecond)); !ok || !has {
		t.Fatal("m-1 kept as in the roster")
	}
	if has, ok := c.get("m-2", now); !ok || has {
		t.Fatal("m-2 kept as not in the roster")
	}
	if _, ok := c.get("m-1", now.Add(rosterSeenFor)); ok {
		t.Fatal("kept past rosterSeenFor")
	}
	for i := 0; i < rosterSeenMost+10; i++ {
		c.put(fmt.Sprintf("m-x%d", i), true, now)
	}
	if len(c.seen) > rosterSeenMost {
		t.Fatalf("%d kept, most %d", len(c.seen), rosterSeenMost)
	}
}

func TestProofNonceAtomicConsumption(t *testing.T) {
	var book proofNonces
	now := time.Now()
	answers := make(chan int, 32)
	for range cap(answers) {
		go func() { answers <- book.first("manager", "nonce", now, now) }()
	}
	taken := 0
	for range cap(answers) {
		switch <-answers {
		case proofOK:
			taken++
		case proofReplayed:
		default:
			t.Fatal("unexpected proof verdict")
		}
	}
	if taken != 1 {
		t.Fatalf("nonce admitted %d times", taken)
	}
}
