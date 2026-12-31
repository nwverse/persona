package sessioncache

import (
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestDeletionAcknowledgementAndInventoryShareTombstones(t *testing.T) {
	var c Conversations
	var mu sync.Mutex
	stale := []proto.Session{{SessionID: "a", Title: "old"}, {SessionID: "b"}, {SessionID: "live"}}
	current := stale
	a, b := proto.Session{SessionID: "a"}, proto.Session{SessionID: "b"}
	a.SetDeleted(true)
	b.SetDeleted(true)
	c.Acknowledge(&mu, a, &current, func() {
		if mu.TryLock() {
			mu.Unlock()
			t.Fatal("acknowledgement updated the list outside its lock")
		}
		if c.responseFences["a"] == nil || !current[0].IsDeleted() {
			t.Fatal("deletion was not fenced through invalidation")
		}
	})
	if stale[0].IsDeleted() || len(c.responseFences) != 0 {
		t.Fatal("modified a published list or retained a response lock")
	}
	incoming := []proto.Session{b, a, b}
	unlock := c.LockNew(incoming, c.Contains)
	if len(c.responseFences) != 1 || c.responseFences["b"] == nil {
		t.Fatal("must fence only the first observation of each deletion")
	}
	mu.Lock()
	c.Observe(incoming)
	rows, live := c.Inventory(stale, []string{"secret", "stale", "kept"})
	mu.Unlock()
	unlock()
	if len(rows) != 3 || !rows[0].IsDeleted() || !rows[1].IsDeleted() || rows[0].Title != "" || len(live) != 1 || live["live"] != "kept" {
		t.Fatalf("delayed snapshot restored deleted content: rows=%v live=%v", rows, live)
	}
	if len(c.responseFences) != 0 {
		t.Fatal("retained an inventory response lock")
	}
}
