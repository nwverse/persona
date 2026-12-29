package sessionspatch_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/sessionspatch"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func BenchmarkPrepareDirtyVsFull(b *testing.B) {
	for _, count := range []int{300, 1000} {
		rows := sessionRows(count)
		baseMsg := assistantwire.FleetSessions{
			MachineID: "box00",
			Sessions:  slices.Clone(rows),
			Muted:     []string{"s001"},
			Spaces:    []assistantwire.FleetSpace{{Group: "work", Key: "repo"}},
		}
		b.Run(fmt.Sprintf("full/%d", count), func(b *testing.B) {
			var h sessionspatch.History
			h.Prepare(baseMsg, true)
			msg := baseMsg
			msg.Sessions = slices.Clone(rows)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; b.Loop(); i++ {
				msg.Sessions[0].Rev = int64(i + 1)
				msg.Sessions[0].LastText = fmt.Sprintf("reply tick %d", i)
				ev, _ := h.Prepare(msg, true)
				if ev != assistantwire.EventFleetSessionsPatch {
					b.Fatalf("expected patch event, got %q", ev)
				}
			}
		})
		b.Run(fmt.Sprintf("dirty/%d", count), func(b *testing.B) {
			var h sessionspatch.History
			h.Prepare(baseMsg, true)
			msg := baseMsg
			msg.Sessions = slices.Clone(rows)
			dirty := map[string]struct{}{msg.Sessions[0].SessionID: {}}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; b.Loop(); i++ {
				msg.Sessions[0].Rev = int64(i + 1)
				msg.Sessions[0].LastText = fmt.Sprintf("reply tick %d", i)
				ev, _ := h.PrepareDirty(msg, true, dirty)
				if ev != assistantwire.EventFleetSessionsPatch {
					b.Fatalf("expected patch event, got %q", ev)
				}
			}
		})
	}
}
