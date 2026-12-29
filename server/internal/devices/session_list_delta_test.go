package devices

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestListBaseApplyTracksExactSessionDelta(t *testing.T) {
	var base listBase
	s0 := proto.Session{SessionID: "s0", Title: "zero", Status: proto.StatusIdle}
	s1 := proto.Session{SessionID: "s1", Title: "one", Status: proto.StatusIdle}
	s2 := proto.Session{SessionID: "s2", Title: "two", Status: proto.StatusIdle}
	raw0, _ := json.Marshal(s0)
	raw1, _ := json.Marshal(s1)
	raw2, _ := json.Marshal(s2)
	base.take([]proto.Session{s0, s1, s2}, []string{string(raw0), string(raw1), string(raw2)}, false)

	// Step 1: modify s1 only, same order.
	s1Edit := s1
	s1Edit.Status = proto.StatusWorking
	raw1Edit, _ := json.Marshal(s1Edit)
	patch1, _ := json.Marshal(map[string]any{
		"base": 0,
		"rows": map[string]json.RawMessage{"s1": raw1Edit},
	})
	full, list, raws, delta, ask := base.apply(patch1)
	if full == nil || ask || delta.IsFull() {
		t.Fatalf("patch1 failed: full=%v ask=%v delta=%+v", full != nil, ask, delta)
	}
	if len(delta.Changed()) != 1 || delta.OrderChanged() || len(delta.Removed()) != 0 {
		t.Fatalf("patch1 unexpected delta: %+v", delta)
	}
	if _, ok := delta.Changed()["s1"]; !ok {
		t.Fatalf("patch1 missing s1 in Changed: %+v", delta.Changed())
	}
	base.take(list, raws, true)

	// Step 2: remove s2, add s3, reorder [s3, s1, s0].
	s3 := proto.Session{SessionID: "s3", Title: "three", Status: proto.StatusDone}
	raw3, _ := json.Marshal(s3)
	patch2, _ := json.Marshal(map[string]any{
		"base":  1,
		"rows":  map[string]json.RawMessage{"s3": raw3},
		"order": []string{"s3", "s1", "s0"},
	})
	full, list, raws, delta, ask = base.apply(patch2)
	if full == nil || ask || delta.IsFull() {
		t.Fatalf("patch2 failed: full=%v ask=%v delta=%+v", full != nil, ask, delta)
	}
	if !delta.OrderChanged() {
		t.Fatalf("patch2 expected OrderChanged=true")
	}
	if _, ok := delta.Changed()["s3"]; !ok || len(delta.Changed()) != 1 {
		t.Fatalf("patch2 unexpected Changed: %+v", delta.Changed())
	}
	if _, ok := delta.Removed()["s2"]; !ok || len(delta.Removed()) != 1 {
		t.Fatalf("patch2 unexpected Removed: %+v", delta.Removed())
	}
	base.take(list, raws, true)
	if len(list) != 3 || list[0].SessionID != "s3" {
		t.Fatalf("patch2 unexpected assembled list: %+v", list)
	}
}

func TestMachineSessionDeltaSinceCoalescesAndFallsBackSafely(t *testing.T) {
	m := &Machine{cfg: MachineConfig{ID: "mac"}}
	initial := make([]proto.Session, 20)
	for i := range initial {
		initial[i] = proto.Session{SessionID: string(rune('a' + i)), Status: proto.StatusIdle}
	}
	m.setSessionsEvent(initial, true)
	rev0 := m.sessionRevision

	// Consumer with sinceRev==0 must receive Full=true.
	if d := m.sessionDeltaSince(0); !d.IsFull() || d.Revision() != rev0 {
		t.Fatalf("sinceRev=0 expected Full=true rev=%d, got %+v", rev0, d)
	}
	// Up-to-date consumer receives empty non-full delta.
	if d := m.sessionDeltaSince(rev0); d.IsFull() || len(d.Changed()) != 0 || len(d.Removed()) != 0 {
		t.Fatalf("sinceRev=cur expected empty non-full delta, got %+v", d)
	}

	// Apply two consecutive narrow patches and read merged delta.
	m.setSessionsPatchEvent(initial, true, NewPatchSessionDelta(0,
		map[string]struct{}{"a": {}},
		map[string]struct{}{"b": {}},
		false,
	))
	m.setSessionsPatchEvent(initial, true, NewPatchSessionDelta(0,
		map[string]struct{}{"b": {}, "c": {}}, // "b" re-added after removal
		nil,
		true,
	))
	merged := m.sessionDeltaSince(rev0)
	if merged.IsFull() || !merged.OrderChanged() {
		t.Fatalf("merged delta expected Full=false OrderChanged=true, got %+v", merged)
	}
	for _, id := range []string{"a", "b", "c"} {
		if _, ok := merged.Changed()[id]; !ok {
			t.Fatalf("merged delta missing %q in Changed: %+v", id, merged.Changed())
		}
	}
	if _, stillRemoved := merged.Removed()["b"]; stillRemoved {
		t.Fatalf("re-added session b must not remain in Removed: %+v", merged.Removed())
	}

	// Overflowing the ring (>8 patches) degrades safely to Full=true.
	baseRev := merged.Revision()
	for i := range len(m.deltaRing) + 2 {
		m.setSessionsPatchEvent(initial, true, NewPatchSessionDelta(0,
			map[string]struct{}{string(rune('a' + (i % 5))): {}},
			nil,
			false,
		))
	}
	if d := m.sessionDeltaSince(baseRev); !d.IsFull() {
		t.Fatalf("ring overflow expected Full=true, got %+v", d)
	}

	// Incomplete snapshot always degrades to Full=true.
	prevRev := m.deltaRevision
	m.setSessionsPatchEvent(initial, false, NewPatchSessionDelta(0, map[string]struct{}{"a": {}}, nil, false))
	if d := m.sessionDeltaSince(prevRev); !d.IsFull() {
		t.Fatalf("incomplete snapshot expected Full=true, got %+v", d)
	}

	// installSessionsSnapshot must advance deltaRevision and report Full=true
	// without bumping sessionRevision (which guards stale list responses).
	m.setSessionsPatchEvent(initial, true, NewPatchSessionDelta(0, map[string]struct{}{"a": {}}, nil, false))
	beforeSnapDeltaRev := m.deltaRevision
	beforeSnapSessRev := m.sessionRevision
	snap := &sessionSnapshot{seq: 1, revision: beforeSnapSessRev}
	updated := make([]proto.Session, len(initial)-1)
	copy(updated, initial[:len(initial)-1])
	updated[0].Status = proto.StatusWorking
	if accepted, _ := m.installSessionsSnapshot(snap, updated, true, true); !accepted {
		t.Fatalf("expected snapshot accepted")
	}
	if m.sessionRevision != beforeSnapSessRev {
		t.Fatalf("installSessionsSnapshot must not alter sessionRevision")
	}
	if d := m.sessionDeltaSince(beforeSnapDeltaRev); !d.IsFull() || d.Revision() <= beforeSnapDeltaRev {
		t.Fatalf("installSessionsSnapshot must advance deltaRevision with Full=true, got %+v", d)
	}

	// WithChanged must not mutate the original delta's map.
	orig := NewPatchSessionDelta(1, map[string]struct{}{"a": {}}, nil, false)
	copyDelta := orig.WithChanged("b")
	if _, leaked := orig.Changed()["b"]; leaked {
		t.Fatalf("WithChanged mutated original delta map")
	}
	if _, present := copyDelta.Changed()["b"]; !present {
		t.Fatalf("WithChanged missing added id b")
	}

	// sessions.revs updates must advance deltaRevision for only the changed session IDs.
	m.d = &Devices{opts: Options{Event: func(string, string, json.RawMessage) bool { return false }}}
	revBefore := m.deltaRevision
	m.onEvent("sessions.revs", []byte(`{"revs":{"a":42}}`))
	d := m.sessionDeltaSince(revBefore)
	if d.IsFull() || d.Revision() <= revBefore {
		t.Fatalf("sessions.revs expected incremental delta, got %+v", d)
	}
	if _, ok := d.Changed()["a"]; !ok || len(d.Changed()) != 1 {
		t.Fatalf("sessions.revs expected only {a} changed, got %+v", d.Changed())
	}
}
