package node

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// With the switch on, a high-context idle ordinary Claude chat is released straight away without writing /compact;
// main and lead chats still compact, and a task Agent (persisted task id) keeps the existing release compaction.
// With the switch off (default), the ordinary chat keeps the historical compact-before-release behaviour.
//
// Ordinary chats carry a known Delivery compaction profile here: with an unknown profile the existing compactIdle
// guard releases without compacting regardless of this switch, which would hide the gate under test.
func TestSweepIdleReleaseMainLeadsOnly(t *testing.T) {
	knownProfile := assistantwire.DeliveryProfile()
	cases := []struct {
		name         string
		switchOn     bool
		state        sessionState
		wantCompact  bool
		wantReleased bool
	}{
		{name: "switch on main compacts", switchOn: true, state: sessionState{IsMain: true, CompactProfile: knownProfile}, wantCompact: true},
		{name: "switch on leader compacts", switchOn: true, state: sessionState{IsLeader: true, CompactProfile: knownProfile}, wantCompact: true},
		{name: "switch on ordinary side chat released without compact", switchOn: true, state: sessionState{CompactProfile: knownProfile}, wantReleased: true},
		{name: "switch on task agent compacts", switchOn: true, state: sessionState{TaskID: "task-9", CompactProfile: knownProfile}, wantCompact: true},
		{name: "switch off ordinary compacts", switchOn: false, state: sessionState{CompactProfile: knownProfile}, wantCompact: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			n, p, sink := idleCompactFixture(t)
			if tc.switchOn {
				n.setAgyIdleCompaction(assistantwire.AgyIdleCompaction{AssistantMainLeadsOnly: true})
			}
			n.state.put(p.id, tc.state)
			p.mu.Lock()
			p.lastActive = time.Now().Add(-(assistantIdleTimeout + time.Minute))
			p.compactIdleAt, p.context = 100_000, 200_000
			p.mu.Unlock()
			n.sweepAssistants()
			compacted := strings.Contains(sink.String(), `"/compact"`)
			n.mu.Lock()
			kept := n.processes.Session(p.id) == p
			n.mu.Unlock()
			if compacted != tc.wantCompact {
				t.Fatalf("compacted=%v want %v (sink=%s)", compacted, tc.wantCompact, sink.String())
			}
			if tc.wantReleased && kept {
				t.Fatal("ordinary chat should have been released, process still registered")
			}
			if tc.wantCompact && !kept {
				t.Fatal("compacted process should stay registered while /compact runs")
			}
		})
	}
}
