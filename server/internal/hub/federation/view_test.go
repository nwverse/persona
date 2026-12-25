package federation

import (
	"fmt"
	"math"
	"slices"
	"testing"
)

func TestComputeViewSymmetricEdgeValidation(t *testing.T) {
	own := &Record{
		HubID: "a",
		Name:  "Alpha",
		Neighbors: []Neighbor{
			{HubID: "b", RTTMS: 10}, // symmetric with b
			{HubID: "c", RTTMS: 5},  // asymmetric: c does not list a
		},
	}
	recs := map[string]*Record{
		"a": own,
		"b": {HubID: "b", Name: "Beta", Neighbors: []Neighbor{{HubID: "a", RTTMS: 20}, {HubID: "d", RTTMS: 8}}},
		"c": {HubID: "c", Name: "Gamma"},                                        // missing reverse edge to a
		"d": {HubID: "d", Name: "Delta", Neighbors: []Neighbor{{HubID: "b"}}},   // symmetric with b, reverse RTT 0
		"e": {HubID: "e", Name: "Epsilon", Neighbors: []Neighbor{{HubID: "a"}}}, // one-way from e to a
	}

	v := ComputeView(own, recs)
	if !v.Available() || v.Self() != "a" {
		t.Fatalf("unexpected view header: available=%t self=%q", v.Available(), v.Self())
	}
	if !v.Reachable("a") || !v.Reachable("b") || !v.Reachable("d") {
		t.Fatalf("expected a, b, d reachable; got %v", v.ReachableIDs())
	}
	if v.Reachable("c") || v.Reachable("e") {
		t.Fatalf("asymmetric neighbors must not be reachable: c=%t e=%t", v.Reachable("c"), v.Reachable("e"))
	}
	if got := v.ReachableIDs(); !slices.Equal(got, []string{"a", "b", "d"}) {
		t.Fatalf("ReachableIDs = %v, want [a b d]", got)
	}
	// Edge a-b has both RTTs (10 and 20) -> average 15.
	if got := v.RTTTo("b"); got != 15 {
		t.Fatalf("RTTTo(b) = %d, want 15", got)
	}
	// Edge b-d has one side measured (8 and 0) -> single measurement 8 suffices, total 15+8=23.
	if got := v.RTTTo("d"); got != 23 || v.Next("d") != "b" {
		t.Fatalf("route to d = (rtt=%d next=%q), want (23, b)", got, v.Next("d"))
	}
	if v.Next("a") != "" || v.Next("c") != "" || v.RTTTo("c") != -1 {
		t.Fatalf("self/unreachable invariants broken: next(a)=%q next(c)=%q rtt(c)=%d", v.Next("a"), v.Next("c"), v.RTTTo("c"))
	}
}

func TestComputeViewRTTWeightingMultiHopAndTieBreaking(t *testing.T) {
	// Two 2-hop paths from a to d:
	// - via b1: a-b1 (measured 40) + b1-d (unknown 0) => partially measured, cheapest prefix 40
	// - via b2: a-b2 (measured 50) + b2-d (measured 10) => fully measured 60 (wins over unknown tail)
	// Also two 2-hop paths from a to e where both tails are unknown:
	// - via b1: a-b1 (40) + b1-e (0) => cheapest prefix 40 wins over b2 (50)
	// Also tie-breaking on equal RTT prefers lexicographically smaller next hop.
	own := &Record{
		HubID: "a",
		Neighbors: []Neighbor{
			{HubID: "b1", RTTMS: 40},
			{HubID: "b2", RTTMS: 50},
			{HubID: "t2", RTTMS: 10},
			{HubID: "t1", RTTMS: 10},
		},
	}
	recs := map[string]*Record{
		"a": own,
		"b1": {HubID: "b1", Neighbors: []Neighbor{
			{HubID: "a", RTTMS: 40},
			{HubID: "d", RTTMS: 0},
			{HubID: "e", RTTMS: 0},
		}},
		"b2": {HubID: "b2", Neighbors: []Neighbor{
			{HubID: "a", RTTMS: 50},
			{HubID: "d", RTTMS: 10},
			{HubID: "e", RTTMS: 0},
		}},
		"d": {HubID: "d", Neighbors: []Neighbor{
			{HubID: "b1", RTTMS: 0},
			{HubID: "b2", RTTMS: 10},
		}},
		"e": {HubID: "e", Neighbors: []Neighbor{
			{HubID: "b1", RTTMS: 0},
			{HubID: "b2", RTTMS: 0},
		}},
		"t1": {HubID: "t1", Neighbors: []Neighbor{
			{HubID: "a", RTTMS: 10},
			{HubID: "z", RTTMS: 10},
		}},
		"t2": {HubID: "t2", Neighbors: []Neighbor{
			{HubID: "a", RTTMS: 10},
			{HubID: "z", RTTMS: 10},
		}},
		"z": {HubID: "z", Neighbors: []Neighbor{
			{HubID: "t2", RTTMS: 10},
			{HubID: "t1", RTTMS: 10},
		}},
	}

	v := ComputeView(own, recs)
	if got := v.Hub("d"); got == nil || !got.Reachable || got.Hops != 2 || got.RTT != 60 || got.Next != "b2" {
		t.Fatalf("route to d = %+v, want hops=2 rtt=60 next=b2", got)
	}
	if got := v.Hub("e"); got == nil || !got.Reachable || got.Hops != 2 || got.RTT != -1 || got.Next != "b1" {
		t.Fatalf("route to e = %+v, want hops=2 rtt=-1 next=b1", got)
	}
	if got := v.Hub("z"); got == nil || !got.Reachable || got.Hops != 2 || got.RTT != 20 || got.Next != "t1" {
		t.Fatalf("tie-break route to z = %+v, want hops=2 rtt=20 next=t1", got)
	}

	// Overflow guard: math.MaxInt weights saturate at math.MaxInt without wrapping negative.
	maxRecs := map[string]*Record{
		"a": {HubID: "a", Neighbors: []Neighbor{{HubID: "b", RTTMS: math.MaxInt}}},
		"b": {HubID: "b", Neighbors: []Neighbor{{HubID: "a", RTTMS: math.MaxInt}, {HubID: "c", RTTMS: math.MaxInt}}},
		"c": {HubID: "c", Neighbors: []Neighbor{{HubID: "b", RTTMS: math.MaxInt}}},
	}
	mv := ComputeView(maxRecs["a"], maxRecs)
	if mv.RTTTo("b") != math.MaxInt || mv.RTTTo("c") != math.MaxInt {
		t.Fatalf("overflowed RTT: b=%d c=%d", mv.RTTTo("b"), mv.RTTTo("c"))
	}
}

func TestComputeViewHighDegreeNeighborIndex(t *testing.T) {
	// Exercise len(Neighbors) > 8 indexed reverse-edge lookup, including:
	// - duplicate neighbor advertisements where the first advertisement must win;
	// - 2-hop routing through a high-degree relay hub;
	// - asymmetric high-degree edge rejected.
	const spokeCount = 12
	hubRec := &Record{HubID: "hub"}
	recs := map[string]*Record{"hub": hubRec}

	for i := range spokeCount {
		id := fmt.Sprintf("s%02d", i)
		// Advertise duplicate entry for s00 on hub; first (RTT=10) must win over second (RTT=999).
		rtt := 10 + i*2
		hubRec.Neighbors = append(hubRec.Neighbors, Neighbor{HubID: id, RTTMS: rtt})
		if i == 0 {
			hubRec.Neighbors = append(hubRec.Neighbors, Neighbor{HubID: id, RTTMS: 999})
		}
		spoke := &Record{HubID: id, Name: "Spoke " + id}
		if i < spokeCount-1 {
			// Spoke also lists >8 entries so both forward and reverse lookup take the indexed path.
			spoke.Neighbors = append(spoke.Neighbors, Neighbor{HubID: "hub", RTTMS: rtt})
			for j := range 9 {
				spoke.Neighbors = append(spoke.Neighbors, Neighbor{HubID: fmt.Sprintf("ghost-%d", j), RTTMS: 1})
			}
		}
		// Last spoke (s11) omits reverse edge to hub -> must stay unreachable.
		recs[id] = spoke
	}
	// Connect tail behind s00 for a 2-hop check through the high-degree hub.
	recs["s00"].Neighbors = append(recs["s00"].Neighbors, Neighbor{HubID: "tail", RTTMS: 6})
	recs["tail"] = &Record{HubID: "tail", Name: "Tail", Neighbors: []Neighbor{{HubID: "s00", RTTMS: 4}}}

	v := ComputeView(hubRec, recs)
	// First advertisement for s00 (10) averaged with reverse (10) = 10, not (999+10)/2.
	if got := v.RTTTo("s00"); got != 10 {
		t.Fatalf("high-degree first-advertisement RTTTo(s00) = %d, want 10", got)
	}
	if got := v.Hub("tail"); got == nil || !got.Reachable || got.Hops != 2 || got.RTT != 15 || got.Next != "s00" {
		t.Fatalf("high-degree 2-hop tail = %+v, want hops=2 rtt=15 next=s00", got)
	}
	if v.Reachable("s11") {
		t.Fatal("asymmetric high-degree spoke s11 must not be reachable")
	}
	if got := ReachableHubs(v); got != spokeCount+1 { // hub + s00..s10 (11) + tail = 13
		t.Fatalf("ReachableHubs = %d, want %d", got, spokeCount+1)
	}
	if got := NewlyReachable(nil, v); len(got) != spokeCount {
		t.Fatalf("NewlyReachable(nil, v) len = %d, want %d (%v)", len(got), spokeCount, got)
	}
	if got := NewlyReachable(v, v); len(got) != 0 {
		t.Fatalf("NewlyReachable(v, v) = %v, want empty", got)
	}
	if got := v.RouteHubs(); len(got) != len(recs) {
		t.Fatalf("RouteHubs len = %d, want %d", len(got), len(recs))
	}
}

func TestTopologyViewNilSafetyAndCenterMembers(t *testing.T) {
	var nilView *TopologyView
	if nilView.Available() || nilView.Reachable("a") || nilView.Next("a") != "" ||
		nilView.RTTTo("a") != -1 || nilView.Name("a") != "" || nilView.Len() != 0 ||
		nilView.Hub("a") != nil || nilView.HasCenterMember("a") ||
		len(nilView.ReachableIDs()) != 0 || len(nilView.RouteHubs()) != 0 ||
		len(NewlyReachable(nil, nilView)) != 0 || ReachableHubs(nilView) != 1 {
		t.Fatal("nil TopologyView violated nil-safety defaults")
	}

	v := NewTopologyView("center", map[string]*ViewHub{
		"center": {Rec: &Record{HubID: "center", Name: "Primary", Center: "center"}, Reachable: true},
		"member": {Rec: &Record{HubID: "member", Name: "Standby", Center: "center"}, Reachable: true, Hops: 1, RTT: 7, Next: "member"},
	})
	if !v.HasCenterMember("center") || v.HasCenterMember("member") {
		t.Fatal("HasCenterMember mismatch")
	}
	if v.Name("member") != "Standby" {
		t.Fatalf("Name(member) = %q, want Standby", v.Name("member"))
	}
}
