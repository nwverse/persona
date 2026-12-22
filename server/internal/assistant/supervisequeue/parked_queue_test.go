package supervisequeue

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestIdleParkedRuntimeQueue(t *testing.T) {
	yes := true
	no := false
	parked := proto.Session{
		Status:       proto.StatusIdle,
		Queued:       []string{"owner msg"},
		Capabilities: &proto.SessionCapabilities{QueueSendNow: &yes},
	}
	if !IdleParkedRuntimeQueue(parked) {
		t.Fatal("idle session with non-relayed queued item and QueueSendNow=true should be parked")
	}
	relayedOnly := parked
	relayedOnly.QueuedRelayed = 1
	if IdleParkedRuntimeQueue(relayedOnly) {
		t.Fatal("session with only relayed queued items must not be treated as parked")
	}
	working := parked
	working.Status = proto.StatusWorking
	if IdleParkedRuntimeQueue(working) {
		t.Fatal("working session must not be treated as idle parked")
	}
	for _, status := range []string{proto.StatusInterrupted, proto.StatusUnknown, proto.StatusOffline, ""} {
		c := parked
		c.Status = status
		if IdleParkedRuntimeQueue(c) {
			t.Fatalf("status %q does not prove the worker is idle", status)
		}
	}
	noCap := parked
	noCap.Capabilities = &proto.SessionCapabilities{QueueSendNow: &no}
	if IdleParkedRuntimeQueue(noCap) {
		t.Fatal("session without QueueSendNow must not be treated as parked")
	}
}

// An entry whose delivery is unconfirmed is never sent again, so it never drains: relays must not wait behind it
// (#38466).
func TestIdleParkedRuntimeQueueSkipsUnconfirmedEntries(t *testing.T) {
	yes := true
	session := func(queued []string, relayed uint16, unconfirmed ...int) proto.Session {
		return proto.Session{
			Status: proto.StatusIdle, Queued: queued, QueuedRelayed: relayed,
			Capabilities: &proto.SessionCapabilities{QueueSendNow: &yes},
			Hierarchy:    &proto.SessionHierarchy{QueuedUnconfirmed: unconfirmed},
		}
	}
	if IdleParkedRuntimeQueue(session([]string{"in doubt"}, 0, 0)) {
		t.Fatal("only an unconfirmed entry: not parked")
	}
	if IdleParkedRuntimeQueue(session([]string{"in doubt", "relay a", "relay b"}, 2, 0)) {
		t.Fatal("an unconfirmed entry and relayed ones: not parked")
	}
	if !IdleParkedRuntimeQueue(session([]string{"in doubt", "owner msg"}, 0, 0)) {
		t.Fatal("a sendable entry besides the unconfirmed one: still parked")
	}
	if !IdleParkedRuntimeQueue(session([]string{"owner msg", "relay"}, 1, 1)) {
		t.Fatal("an index among the relayed entries is not a runtime entry: still parked")
	}
	if IdleParkedRuntimeQueue(session([]string{"in doubt"}, 0, 0, 0)) {
		t.Fatal("a repeated index counts once")
	}
	if !IdleParkedRuntimeQueue(session([]string{"owner msg"}, 0, -1, 5)) {
		t.Fatal("out-of-range indexes are ignored")
	}
}

func TestSelectForParkedRuntimeQueue(t *testing.T) {
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	type row struct {
		withdrawn, queued bool
		lookAfter         time.Time
	}
	items := []row{
		{queued: false},
		{queued: true, lookAfter: now.Add(30 * time.Second)},
	}
	get := func(i int) (bool, bool, time.Time) { return items[i].withdrawn, items[i].queued, items[i].lookAfter }
	if idx, wait := SelectForParkedRuntimeQueue(len(items), 0, now, get); idx != -1 || wait != 30*time.Second {
		t.Fatalf("got (%d, %v), want (-1, 30s)", idx, wait)
	}
	items[1].lookAfter = now.Add(-time.Second)
	if idx, wait := SelectForParkedRuntimeQueue(len(items), 0, now, get); idx != 1 || wait != 0 {
		t.Fatalf("due DeliveryQueued got (%d, %v), want (1, 0)", idx, wait)
	}
	if got := ParkedDeliveryQueuedRecheckWait(5*time.Second, 20*time.Second); got != 20*time.Second {
		t.Fatalf("ParkedDeliveryQueuedRecheckWait = %v, want 20s", got)
	}
}
