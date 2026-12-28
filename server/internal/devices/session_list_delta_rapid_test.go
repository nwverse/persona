package devices

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// TestRapidMachineDeltaRingInvariants verifies Machine.deltaRing coalescing, overflow,
// incomplete-snapshot degradation, installSessionsSnapshot fencing, and sessions.revs
// tracking across arbitrary operation sequences.
func TestRapidMachineDeltaRingInvariants(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		m := &Machine{d: &Devices{opts: Options{Event: func(string, string, json.RawMessage) bool { return false }}}}
		const nRows = 12
		cur := make([]proto.Session, nRows)
		for i := range cur {
			cur[i] = proto.Session{SessionID: fmt.Sprintf("s%02d", i), Status: proto.StatusIdle, Rev: 1}
		}
		m.setSessionsEvent(append([]proto.Session(nil), cur...), true)
		consumerRev := m.deltaRevision
		expectedDirty := map[string]bool{}
		expectFull := false

		steps := rapid.IntRange(8, 35).Draw(t, "steps")
		for range steps {
			op := rapid.IntRange(0, 5).Draw(t, "op")
			switch op {
			case 0: // Incremental patch event touching 1-2 rows
				k := rapid.IntRange(1, 2).Draw(t, "k")
				chg := map[string]struct{}{}
				for range k {
					idx := rapid.IntRange(0, len(cur)-1).Draw(t, "idx")
					cur[idx].Rev++
					chg[cur[idx].SessionID] = struct{}{}
					expectedDirty[cur[idx].SessionID] = true
				}
				m.setSessionsPatchEvent(append([]proto.Session(nil), cur...), true, NewPatchSessionDelta(0, chg, nil, false))
			case 1: // sessions.revs update
				idx := rapid.IntRange(0, len(cur)-1).Draw(t, "revIdx")
				cur[idx].Rev++
				raw, _ := json.Marshal(map[string]any{"revs": map[string]int64{cur[idx].SessionID: cur[idx].Rev}})
				m.onEvent("sessions.revs", raw)
				expectedDirty[cur[idx].SessionID] = true
			case 2: // Incomplete snapshot must degrade to Full
				idx := rapid.IntRange(0, len(cur)-1).Draw(t, "incIdx")
				cur[idx].Rev++
				m.setSessionsPatchEvent(append([]proto.Session(nil), cur...), false, NewPatchSessionDelta(0, map[string]struct{}{cur[idx].SessionID: {}}, nil, false))
				expectFull = true
			case 3: // installSessionsSnapshot must advance deltaRevision with Full=true without altering sessionRevision
				beforeSessRev := m.sessionRevision
				cur[0].Rev++
				snap := &sessionSnapshot{seq: m.appliedListSeq + 1, revision: beforeSessRev}
				if accepted, _ := m.installSessionsSnapshot(snap, append([]proto.Session(nil), cur...), true, true); !accepted {
					t.Fatalf("installSessionsSnapshot rejected valid snapshot")
				}
				if m.sessionRevision != beforeSessRev {
					t.Fatalf("installSessionsSnapshot altered sessionRevision")
				}
				expectFull = true
			case 4: // Consumer reads sessionDeltaSince and verifies soundness
				d := m.sessionDeltaSince(consumerRev)
				if d.Revision() != m.deltaRevision {
					t.Fatalf("delta revision %d != machine deltaRevision %d", d.Revision(), m.deltaRevision)
				}
				if expectFull && !d.IsFull() {
					t.Fatalf("expected Full=true after full/incomplete mutation, got %+v", d)
				}
				if !d.IsFull() {
					for id := range expectedDirty {
						_, inC := d.Changed()[id]
						_, inR := d.Removed()[id]
						if !inC && !inR {
							t.Fatalf("delta missed mutated session %s (got changed=%+v removed=%+v)", id, d.Changed(), d.Removed())
						}
					}
				}
				consumerRev = d.Revision()
				clear(expectedDirty)
				expectFull = false
			case 5: // Burst > 8 patches to force ring wraparound/overflow -> must degrade to Full
				for range 9 {
					idx := rapid.IntRange(0, len(cur)-1).Draw(t, "burstIdx")
					cur[idx].Rev++
					m.setSessionsPatchEvent(append([]proto.Session(nil), cur...), true, NewPatchSessionDelta(0, map[string]struct{}{cur[idx].SessionID: {}}, nil, false))
				}
				expectFull = true
			}
		}

		// Final soundness check on remaining unconsumed mutations.
		d := m.sessionDeltaSince(consumerRev)
		if expectFull && !d.IsFull() {
			t.Fatalf("final expected Full=true, got %+v", d)
		}
		if !d.IsFull() {
			for id := range expectedDirty {
				_, inC := d.Changed()[id]
				_, inR := d.Removed()[id]
				if !inC && !inR {
					t.Fatalf("final delta missed mutated session %s", id)
				}
			}
		}
	})
}
