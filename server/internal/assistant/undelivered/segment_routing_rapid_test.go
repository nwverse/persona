package undelivered

import (
	"testing"

	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"pgregory.net/rapid"
)

// TestRapidKeptDeliveryTargetUsesTheRoot checks that every generated segment layout sends a retried kept message to
// the public logical root, never to an active private segment. The stored coordinates remain the fallback when the
// root is deleted.
func TestRapidKeptDeliveryTargetUsesTheRoot(t *testing.T) {
	machines := []string{"server", "mobile", "linux"}
	sessions := []string{"side-chat", "mobile-chat", "linux-chat"}
	rapid.Check(t, func(rt *rapid.T) {
		conv := &db.LogicalConversation{
			MachineID: machines[rapid.IntRange(0, len(machines)-1).Draw(rt, "rootMachine")],
			SessionID: sessions[rapid.IntRange(0, len(sessions)-1).Draw(rt, "rootSession")],
			Deleted:   rapid.IntRange(0, 4).Draw(rt, "deleted") == 0,
		}
		for i := 0; i < rapid.IntRange(0, 4).Draw(rt, "segments"); i++ {
			state := "retired"
			if rapid.Bool().Draw(rt, "active") {
				state = "active"
			}
			conv.Segments = append(conv.Segments, logwire.Segment{
				MachineID: machines[rapid.IntRange(0, len(machines)-1).Draw(rt, "segMachine")],
				SessionID: sessions[rapid.IntRange(0, len(sessions)-1).Draw(rt, "segSession")],
				State:     state,
			})
		}
		host := &segmentResolverHost{fakeHost: &fakeHost{}, conv: conv}
		c := New(host, nil)
		c.host.logicalResolveFn = host.LogicalInputConversation
		stored := KeptMessage{Machine: "mobile", Session: "mobile-chat"}
		machine, session := c.deliveryTarget(t.Context(), stored)
		if conv.Deleted {
			if machine != stored.Machine || session != stored.Session {
				rt.Fatalf("deleted root changed fallback to %s/%s", machine, session)
			}
			return
		}
		if machine != conv.MachineID || session != conv.SessionID {
			rt.Fatalf("target = %s/%s, want root %s/%s", machine, session, conv.MachineID, conv.SessionID)
		}
	})
}
