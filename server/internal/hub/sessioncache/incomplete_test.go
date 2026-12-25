package sessioncache

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
	"pgregory.net/rapid"
)

func TestMergeIncompleteMachineListsPreservesKnownSessionsAndDisjointness(t *testing.T) {
	existing := []proto.Session{
		{SessionID: "s-healthy", Status: proto.StatusUnknown},
		{SessionID: "s-ext", Status: proto.StatusUnknown},
		{SessionID: "s-just-archived", Status: proto.StatusIdle},
	}
	archived := []proto.Session{
		{SessionID: "s-just-archived", Status: proto.StatusIdle, Archived: true},
		{SessionID: "s-restored", Status: proto.StatusIdle, Archived: true},
		{SessionID: "s-old-arch", Status: proto.StatusOffline, Archived: true},
	}
	archivedAt := ArchivedIndex(archived)

	incoming := []proto.Session{
		{SessionID: "s-healthy", Status: proto.StatusIdle},
		{SessionID: "s-new", Status: proto.StatusWorking},
		{SessionID: "s-restored", Status: proto.StatusIdle, Archived: false},
	}
	raws := []string{`{"session_id":"s-healthy"}`, `{"session_id":"s-new"}`, `{"session_id":"s-restored"}`}

	merged, nextRaws, nextArchived, nextArchivedAt := MergeIncompleteMachineLists(incoming, raws, existing, archived, archivedAt)

	if nextRaws != nil {
		t.Fatalf("expected raws cleared when existing rows were retained, got %v", nextRaws)
	}
	gotIDs := make([]string, 0, len(merged))
	gotStatus := map[string]string{}
	for _, s := range merged {
		gotIDs = append(gotIDs, s.SessionID)
		gotStatus[s.SessionID] = s.Status
	}
	wantIDs := []string{"s-healthy", "s-new", "s-restored", "s-ext"}
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("merged IDs = %v, want %v", gotIDs, wantIDs)
	}
	if gotStatus["s-healthy"] != proto.StatusIdle || gotStatus["s-new"] != proto.StatusWorking || gotStatus["s-ext"] != proto.StatusUnknown {
		t.Fatalf("unexpected merged statuses: %v", gotStatus)
	}
	if _, stillArchived := nextArchivedAt["s-restored"]; stillArchived {
		t.Fatal("restored live session remained in archivedAt")
	}
	if _, ok := nextArchivedAt["s-just-archived"]; !ok {
		t.Fatal("archived session missing from archivedAt")
	}
	if _, ok := nextArchivedAt["s-old-arch"]; !ok {
		t.Fatal("unlisted archived session evicted from archivedAt")
	}
	if len(nextArchived) != 2 {
		t.Fatalf("nextArchived len = %d, want 2", len(nextArchived))
	}
}

func TestMergeIncompleteArchivedPreservesUnlistedArchivedRows(t *testing.T) {
	existing := []proto.Session{
		{SessionID: "a1", Status: proto.StatusUnknown, Archived: true},
		{SessionID: "a2", Status: proto.StatusUnknown, Archived: true},
	}
	incoming := []proto.Session{
		{SessionID: "a1", Status: proto.StatusOffline, Archived: true},
		{SessionID: "a3", Status: proto.StatusOffline, Archived: true},
	}
	merged := MergeIncompleteArchived(incoming, existing)
	got := make(map[string]string, len(merged))
	for _, s := range merged {
		got[s.SessionID] = s.Status
	}
	if len(merged) != 3 || got["a1"] != proto.StatusOffline || got["a2"] != proto.StatusUnknown || got["a3"] != proto.StatusOffline {
		t.Fatalf("merged archived = %+v", merged)
	}
}

func TestFleetListTakeIncompleteClearsPatchBase(t *testing.T) {
	epoch := new(byte)
	var fl FleetList
	complete := assistantwire.FleetSessions{
		MachineID: "box",
		Sessions:  []proto.Session{{SessionID: "s1"}},
	}
	fl.Take(epoch, complete, []string{`{"session_id":"s1"}`}, 0)
	base0 := 0
	if full, _, _ := fl.Apply(epoch, assistantwire.FleetSessionsPatch{
		MachineID: "box",
		Base:      &base0,
		Rows:      map[wireids.SessionID]assistantwire.FleetSessionRow{"s1": assistantwire.FleetSessionRow(`{"session_id":"s1","title":"x"}`)},
	}, 1<<20); full == nil {
		t.Fatal("complete base should accept patch")
	}

	incomplete := assistantwire.FleetSessions{
		MachineID:  "box",
		Sessions:   []proto.Session{{SessionID: "s1"}},
		Incomplete: true,
	}
	fl.Take(epoch, incomplete, []string{`{"session_id":"s1"}`}, 0)
	if full, _, _ := fl.Apply(epoch, assistantwire.FleetSessionsPatch{
		MachineID: "box",
		Base:      &base0,
		Rows:      map[wireids.SessionID]assistantwire.FleetSessionRow{"s1": assistantwire.FleetSessionRow(`{"session_id":"s1","title":"y"}`)},
	}, 1<<20); full != nil {
		t.Fatal("incomplete snapshot must not establish a patch base")
	}
}

func TestRapidMergeIncompleteMachineListsInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		pool := []string{"s0", "s1", "s2", "s3", "s4", "s5", "s6", "s7"}
		statuses := []string{proto.StatusWorking, proto.StatusIdle, proto.StatusDone, proto.StatusUnknown, proto.StatusOffline}

		drawUnique := func(label string, archivedFlag bool) []proto.Session {
			n := rapid.IntRange(0, len(pool)).Draw(rt, label+"_n")
			used := map[string]bool{}
			out := make([]proto.Session, 0, n)
			for i := 0; i < n; i++ {
				id := pool[rapid.IntRange(0, len(pool)-1).Draw(rt, fmt.Sprintf("%s_id_%d", label, i))]
				if used[id] {
					continue
				}
				used[id] = true
				st := statuses[rapid.IntRange(0, len(statuses)-1).Draw(rt, fmt.Sprintf("%s_st_%d", label, i))]
				s := proto.Session{MachineID: "m", SessionID: id, Status: st, Archived: archivedFlag}
				if !archivedFlag && rapid.IntRange(0, 9).Draw(rt, fmt.Sprintf("%s_del_%d", label, i)) == 0 {
					s.SetDeleted(true)
				}
				out = append(out, s)
			}
			return out
		}

		existing := drawUnique("existing", false)
		archived := drawUnique("archived", true)
		incoming := drawUnique("incoming", false)
		archivedAt := ArchivedIndex(archived)
		raws := make([]string, len(incoming))
		for i, s := range incoming {
			raws[i] = fmt.Sprintf(`{"session_id":%q}`, s.SessionID)
		}

		merged, nextRaws, nextArchived, nextArchivedAt := MergeIncompleteMachineLists(incoming, raws, existing, archived, archivedAt)

		// 1. No duplicate session IDs in merged or nextArchived.
		mergedByID := make(map[string]proto.Session, len(merged))
		for _, s := range merged {
			if _, dup := mergedByID[s.SessionID]; dup {
				rt.Fatalf("duplicate session ID %q in merged list", s.SessionID)
			}
			mergedByID[s.SessionID] = s
		}
		archByID := make(map[string]proto.Session, len(nextArchived))
		for i, s := range nextArchived {
			if _, dup := archByID[s.SessionID]; dup {
				rt.Fatalf("duplicate session ID %q in archived list", s.SessionID)
			}
			archByID[s.SessionID] = s
			if nextArchivedAt[s.SessionID] != i {
				rt.Fatalf("archivedAt mismatch for %q: got %d want %d", s.SessionID, nextArchivedAt[s.SessionID], i)
			}
		}

		// 2. Every incoming row is present with exact incoming values.
		for _, s := range incoming {
			got, ok := mergedByID[s.SessionID]
			if !ok {
				rt.Fatalf("incoming session %q missing from merged", s.SessionID)
			}
			if got.Status != s.Status || got.IsDeleted() != s.IsDeleted() {
				rt.Fatalf("incoming session %q altered: got %+v want %+v", s.SessionID, got, s)
			}
			if (!s.Archived || s.IsDeleted()) && nextArchivedAt != nil {
				if _, stillArch := nextArchivedAt[s.SessionID]; stillArch {
					rt.Fatalf("incoming unarchived/deleted session %q remained in archived", s.SessionID)
				}
			}
		}

		// 3. Every non-deleted existing row absent from incoming and not archived is preserved.
		retainedCount := 0
		inByID := make(map[string]bool, len(incoming))
		for _, s := range incoming {
			inByID[s.SessionID] = true
		}
		for _, old := range existing {
			if old.IsDeleted() {
				continue
			}
			if inByID[old.SessionID] {
				continue
			}
			if _, isArch := nextArchivedAt[old.SessionID]; isArch {
				if _, inLive := mergedByID[old.SessionID]; inLive {
					rt.Fatalf("archived existing session %q leaked into live merged list", old.SessionID)
				}
				continue
			}
			retainedCount++
			got, ok := mergedByID[old.SessionID]
			if !ok {
				rt.Fatalf("existing session %q evicted by incomplete merge", old.SessionID)
			}
			if got.Status != old.Status {
				rt.Fatalf("retained session %q status changed: %q -> %q", old.SessionID, old.Status, got.Status)
			}
		}

		// 4. Raws cleared iff rows were retained.
		if retainedCount > 0 && nextRaws != nil {
			rt.Fatalf("raws must be cleared when %d rows were retained", retainedCount)
		}
		if retainedCount == 0 && len(nextRaws) != len(raws) {
			rt.Fatalf("raws unexpectedly changed when no rows retained: %d -> %d", len(raws), len(nextRaws))
		}
	})
}

func TestMergeIncompleteMetadataPreservesRetainedMutedAndSpaces(t *testing.T) {
	// Incoming partial snapshot has s-healthy (unmuted, updated space key) and s-new (newly muted, new space).
	// Retained omitted rows keep s-ext (muted, SpaceID w-ext), s-wk (WorkspaceID fallback wk-ext),
	// s-loose (no space ""), and s-stopped (offline, must not keep w-stopped alive).
	// s-archived is absent from kept (archived earlier), so neither its mute nor its space carries forward.
	incoming := []proto.Session{
		{MachineID: "m1", SessionID: "s-healthy", SpaceID: "w-shared", State: proto.StateWorking},
		{MachineID: "m1", SessionID: "s-new", SpaceID: "w-new", State: proto.StateNeedsYou},
	}
	deleted := proto.Session{MachineID: "m1", SessionID: "s-del", SpaceID: "w-del", State: proto.StateIdle}
	deleted.SetDeleted(true)
	hidden := proto.Session{MachineID: "m1", SessionID: "s-hidden", SpaceID: "w-hidden", State: proto.StateIdle}
	hidden.SetHiddenByDirectory(true)

	kept := []proto.Session{
		incoming[0],
		incoming[1],
		{MachineID: "m1", SessionID: "s-ext", SpaceID: "w-ext", State: proto.StateIdle, Status: proto.StatusUnknown},
		{MachineID: "m1", SessionID: "s-wk", WorkspaceID: "wk-ext", State: proto.StateIdle, Status: proto.StatusUnknown},
		{MachineID: "m1", SessionID: "s-loose", State: proto.StateIdle, Status: proto.StatusUnknown},
		{MachineID: "m1", SessionID: "s-stopped", SpaceID: "w-stopped", State: proto.StateOffline},
		{MachineID: "m1", SessionID: "s-asst", SpaceID: "w-asst", Assistant: true, State: proto.StateIdle},
		hidden,
		deleted,
	}

	prevMuted := []string{"s-healthy", "s-ext", "s-archived", "s-del"}
	incomingMuted := []string{"s-new"}

	prevSpaces := []assistantwire.FleetSpace{
		{Group: "w-shared", Key: "05"},
		{Group: "w-ext", Key: "01"},
		{Group: "wk-ext", Key: "03"},
		{Group: "", Key: "04"},
		{Group: "w-stopped", Key: "02"},
		{Group: "w-asst", Key: "02"},
		{Group: "w-hidden", Key: "02"},
		{Group: "w-del", Key: "02"},
		{Group: "w-archived", Key: "02"},
	}
	incomingSpaces := []assistantwire.FleetSpace{
		{Group: "w-new", Key: "00"},
		{Group: "w-shared", Key: "02"},
	}

	mutedByMachine := map[string][]string{"m1": prevMuted}
	spacesByMachine := map[string][]assistantwire.FleetSpace{"m1": prevSpaces}

	var changed bool
	mutedByMachine, spacesByMachine, changed = KeepFleetMetadata(
		mutedByMachine, spacesByMachine, "m1", incoming, kept, incomingMuted, incomingSpaces, true,
	)
	if !changed {
		t.Fatal("expected space order change on partial merge with new space and updated key")
	}
	if got := mutedByMachine["m1"]; !slices.Equal(got, []string{"s-new", "s-ext"}) {
		t.Fatalf("merged muted = %v, want [s-new s-ext]", got)
	}
	wantSpaces := []assistantwire.FleetSpace{
		{Group: "w-new", Key: "00"},
		{Group: "w-ext", Key: "01"},
		{Group: "w-shared", Key: "02"},
		{Group: "wk-ext", Key: "03"},
		{Group: "", Key: "04"},
	}
	if got := spacesByMachine["m1"]; !slices.Equal(got, wantSpaces) {
		t.Fatalf("merged spaces = %+v, want %+v", got, wantSpaces)
	}

	// Repeating the same partial snapshot keeps metadata stable and reports changed=false.
	mutedByMachine, spacesByMachine, changed = KeepFleetMetadata(
		mutedByMachine, spacesByMachine, "m1", incoming, kept, incomingMuted, incomingSpaces, true,
	)
	if changed {
		t.Fatal("identical repeated partial snapshot must report changed=false")
	}
	if !slices.Equal(mutedByMachine["m1"], []string{"s-new", "s-ext"}) || !slices.Equal(spacesByMachine["m1"], wantSpaces) {
		t.Fatalf("repeated partial snapshot drifted: muted=%v spaces=%+v", mutedByMachine["m1"], spacesByMachine["m1"])
	}

	// Complete snapshot converges directly to incoming values without carrying forward omitted rows.
	mutedByMachine, spacesByMachine, changed = KeepFleetMetadata(
		mutedByMachine, spacesByMachine, "m1", incoming, incoming, incomingMuted, incomingSpaces, false,
	)
	if !changed {
		t.Fatal("complete convergence dropping retained spaces should report changed=true")
	}
	if !slices.Equal(mutedByMachine["m1"], incomingMuted) || !slices.Equal(spacesByMachine["m1"], incomingSpaces) {
		t.Fatalf("complete convergence mismatch: muted=%v spaces=%+v", mutedByMachine["m1"], spacesByMachine["m1"])
	}
}

func TestRapidMergeIncompleteMetadataInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		idPool := []string{"s0", "s1", "s2", "s3", "s4", "s5"}
		groupPool := []string{"", "w0", "w1", "w2", "w3"}
		states := []string{proto.StateWorking, proto.StateIdle, proto.StateNeedsYou, proto.StateOffline}

		drawSessions := func(label string, archivedFlag bool) []proto.Session {
			n := rapid.IntRange(0, len(idPool)).Draw(rt, label+"_n")
			used := map[string]bool{}
			out := make([]proto.Session, 0, n)
			for i := 0; i < n; i++ {
				id := idPool[rapid.IntRange(0, len(idPool)-1).Draw(rt, fmt.Sprintf("%s_id_%d", label, i))]
				if used[id] {
					continue
				}
				used[id] = true
				grp := groupPool[rapid.IntRange(0, len(groupPool)-1).Draw(rt, fmt.Sprintf("%s_grp_%d", label, i))]
				useWorkspace := rapid.Bool().Draw(rt, fmt.Sprintf("%s_ws_%d", label, i))
				st := states[rapid.IntRange(0, len(states)-1).Draw(rt, fmt.Sprintf("%s_st_%d", label, i))]
				row := proto.Session{
					MachineID: "m1",
					SessionID: id,
					State:     st,
					Archived:  archivedFlag,
					Assistant: !archivedFlag && rapid.IntRange(0, 7).Draw(rt, fmt.Sprintf("%s_asst_%d", label, i)) == 0,
				}
				if useWorkspace {
					row.WorkspaceID = grp
				} else {
					row.SpaceID = grp
				}
				if !archivedFlag && rapid.IntRange(0, 8).Draw(rt, fmt.Sprintf("%s_del_%d", label, i)) == 0 {
					row.SetDeleted(true)
				}
				if !archivedFlag && rapid.IntRange(0, 8).Draw(rt, fmt.Sprintf("%s_hid_%d", label, i)) == 0 {
					row.SetHiddenByDirectory(true)
				}
				out = append(out, row)
			}
			return out
		}

		drawMuted := func(label string) []string {
			var out []string
			for _, id := range idPool {
				if rapid.Bool().Draw(rt, label+"_"+id) {
					out = append(out, id)
				}
			}
			return out
		}

		drawSpaces := func(label string) []assistantwire.FleetSpace {
			var out []assistantwire.FleetSpace
			for _, g := range groupPool {
				if rapid.Bool().Draw(rt, label+"_has_"+g) {
					key := fmt.Sprintf("%02d_%s", rapid.IntRange(0, 9).Draw(rt, label+"_k_"+g), g)
					out = append(out, assistantwire.FleetSpace{Group: g, Key: key})
				}
			}
			slices.SortFunc(out, func(a, b assistantwire.FleetSpace) int {
				return cmp.Or(strings.Compare(a.Key, b.Key), strings.Compare(a.Group, b.Group))
			})
			return out
		}

		existing := drawSessions("existing", false)
		archived := drawSessions("archived", true)
		incoming := drawSessions("incoming", false)
		prevMuted := drawMuted("prevMuted")
		incomingMuted := drawMuted("inMuted")
		prevSpaces := drawSpaces("prevSpaces")
		incomingSpaces := drawSpaces("inSpaces")

		kept, _, _, _ := MergeIncompleteMachineLists(incoming, nil, existing, archived, ArchivedIndex(archived))
		mutedMap, spacesMap, _ := KeepFleetMetadata(
			map[string][]string{"m1": prevMuted},
			map[string][]assistantwire.FleetSpace{"m1": prevSpaces},
			"m1", incoming, kept, incomingMuted, incomingSpaces, true,
		)
		gotMuted := mutedMap["m1"]
		gotSpaces := spacesMap["m1"]

		incomingIDs := map[string]bool{}
		for _, r := range incoming {
			incomingIDs[r.SessionID] = true
		}
		retainedIDs := map[string]bool{}
		retainedGroups := map[string]bool{}
		for _, r := range kept {
			if r.SessionID == "" || r.IsDeleted() || incomingIDs[r.SessionID] {
				continue
			}
			retainedIDs[r.SessionID] = true
			if !r.Assistant && !r.Archived && !r.HiddenByDirectory() && r.State != proto.StateOffline {
				retainedGroups[cmp.Or(r.SpaceID, r.WorkspaceID)] = true
			}
		}

		// 1. Muted invariants: unique, contains incomingMuted, carries forward only retained omitted IDs.
		gotMutedSet := map[string]bool{}
		for _, id := range gotMuted {
			if gotMutedSet[id] {
				rt.Fatalf("duplicate muted session %q in %v", id, gotMuted)
			}
			gotMutedSet[id] = true
		}
		inMutedSet := map[string]bool{}
		for _, id := range incomingMuted {
			inMutedSet[id] = true
			if !gotMutedSet[id] {
				rt.Fatalf("incoming muted %q missing from %v", id, gotMuted)
			}
		}
		prevMutedSet := map[string]bool{}
		for _, id := range prevMuted {
			prevMutedSet[id] = true
			if retainedIDs[id] && !gotMutedSet[id] {
				rt.Fatalf("retained muted %q dropped from %v", id, gotMuted)
			}
			if !retainedIDs[id] && !inMutedSet[id] && gotMutedSet[id] {
				rt.Fatalf("non-retained session %q carried forward into %v", id, gotMuted)
			}
		}
		for id := range gotMutedSet {
			if !inMutedSet[id] && !(prevMutedSet[id] && retainedIDs[id]) {
				rt.Fatalf("unexpected muted session %q in %v", id, gotMuted)
			}
		}

		// 2. Space invariants: unique groups, incoming keys win, retained eligible spaces carried forward,
		// non-retained spaces dropped, and OrderSpaces emits each retained space once.
		gotSpaceByGroup := map[string]string{}
		for _, sp := range gotSpaces {
			if _, dup := gotSpaceByGroup[sp.Group]; dup {
				rt.Fatalf("duplicate space group %q in %+v", sp.Group, gotSpaces)
			}
			gotSpaceByGroup[sp.Group] = sp.Key
		}
		inSpaceByGroup := map[string]string{}
		for _, sp := range incomingSpaces {
			inSpaceByGroup[sp.Group] = sp.Key
			if gotKey, ok := gotSpaceByGroup[sp.Group]; !ok || gotKey != sp.Key {
				rt.Fatalf("incoming space %+v not preserved: got ok=%v key=%q", sp, ok, gotKey)
			}
		}
		prevSpaceByGroup := map[string]string{}
		for _, sp := range prevSpaces {
			prevSpaceByGroup[sp.Group] = sp.Key
			if _, inIncoming := inSpaceByGroup[sp.Group]; inIncoming {
				continue
			}
			if retainedGroups[sp.Group] {
				if gotKey, ok := gotSpaceByGroup[sp.Group]; !ok || gotKey != sp.Key {
					rt.Fatalf("retained space %+v dropped or altered: ok=%v key=%q", sp, ok, gotKey)
				}
			} else if _, ok := gotSpaceByGroup[sp.Group]; ok {
				rt.Fatalf("non-retained space %+v carried forward into %+v", sp, gotSpaces)
			}
		}
		for g := range gotSpaceByGroup {
			if _, ok := inSpaceByGroup[g]; !ok {
				if _, prevOK := prevSpaceByGroup[g]; !prevOK || !retainedGroups[g] {
					rt.Fatalf("unexpected space group %q in %+v", g, gotSpaces)
				}
			}
		}
		var told []ToldSpace
		for _, sp := range gotSpaces {
			told = append(told, ToldSpace{Machine: "m1", Space: sp})
		}
		ordered := OrderSpaces(told, func(mid string) bool { return mid == "m1" })
		if len(ordered) != len(gotSpaces) {
			rt.Fatalf("OrderSpaces len=%d != gotSpaces len=%d", len(ordered), len(gotSpaces))
		}

		// 3. Complete snapshot always converges directly to incoming metadata.
		mutedMap, spacesMap, _ = KeepFleetMetadata(mutedMap, spacesMap, "m1", incoming, incoming, incomingMuted, incomingSpaces, false)
		if !slices.Equal(mutedMap["m1"], incomingMuted) || !slices.Equal(spacesMap["m1"], incomingSpaces) {
			rt.Fatalf("complete snapshot did not converge metadata: muted=%v spaces=%+v", mutedMap["m1"], spacesMap["m1"])
		}
	})
}
