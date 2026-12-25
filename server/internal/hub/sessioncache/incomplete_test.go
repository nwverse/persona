package sessioncache

import (
	"fmt"
	"slices"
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
