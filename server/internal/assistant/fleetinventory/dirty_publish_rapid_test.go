package fleetinventory

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentviewwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// TestRapidDirtyBookInvariants verifies DirtyBook state-machine invariants across arbitrary
// sequences of device deltas, folded hierarchy changes, quiet/unread/view projection flips,
// in-place Undelivered edits, ambient shifts, aborted publishes (including nil-batch full
// aborts), and periodic full reconciles.
func TestRapidDirtyBookInvariants(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var book DirtyBook
		now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
		nRows := rapid.IntRange(4, 16).Draw(t, "nRows")
		rows := make([]proto.Session, nRows)
		for i := range rows {
			id := fmt.Sprintf("s%02d", i)
			rows[i] = proto.Session{
				SessionID: id,
				Status:    proto.StatusDone,
				State:     proto.StateIdle,
				Rev:       1,
			}
			// Wire deterministic hierarchies: lead/worker, side, and 3-level subagent chain.
			switch i {
			case 1:
				rows[0].Space, rows[0].TabID, rows[0].PaneIndex = "sp", "t1", proto.Int(0)
				rows[1].Space, rows[1].TabID, rows[1].PaneIndex = "sp", "t1", proto.Int(1)
			case 2:
				rows[2].Origin = "aside"
				rows[2].SetParentAgentID("s00")
			case 3:
				rows[3].ParentSessionID = "s00"
				rows[3].IsSubagent = true
			case 4:
				if nRows > 4 {
					rows[4].ParentSessionID = "s03"
					rows[4].IsSubagent = true
				}
			}
		}

		published := map[string]string{}
		var rev uint64 = 1
		ambientArchive := uint64(1)
		makeAmbient := func() PublishAmbient {
			return NewPublishAmbient().
				WithRevisions(ambientArchive, 1, 1, 1).
				WithPolicy("en", 5*time.Minute, false, false).
				WithDigests(0, 0).WithCounts(0, 0, 0).WithMainRoute("s00", "mac")
		}

		applyPublish := func(cur []proto.Session, dirty map[string]struct{}) {
			if dirty == nil {
				clear(published)
				for i := range cur {
					b, _ := json.Marshal(cur[i])
					published[cur[i].SessionID] = string(b)
				}
				return
			}
			present := make(map[string]bool, len(cur))
			for i := range cur {
				id := cur[i].SessionID
				present[id] = true
				if _, ok := dirty[id]; ok {
					b, _ := json.Marshal(cur[i])
					published[id] = string(b)
				}
			}
			for id := range published {
				if !present[id] {
					delete(published, id)
				}
			}
		}

		// Initial full publish.
		FoldSessions(rows, nil).Apply(rows)
		PreparePublish(&book, "mac", rows, book.Consume("mac"), makeAmbient(), "s00", "mac", time.Time{}, now, true,
			func(d map[string]struct{}) (string, int) { applyPublish(rows, d); return "patch", 1 },
			func() (string, int) { applyPublish(rows, nil); return "full", 0 },
		)

		steps := rapid.IntRange(10, 45).Draw(t, "steps")
		for step := range steps {
			now = now.Add(time.Duration(rapid.IntRange(1, 15).Draw(t, "dt")) * time.Second)
			op := rapid.IntRange(0, 6).Draw(t, "op")
			rev++
			var changed, removed map[string]struct{}
			fullDelta := false

			switch op {
			case 0: // Device row mutation (Rev + Status/State)
				idx := rapid.IntRange(0, len(rows)-1).Draw(t, "idx")
				rows[idx].Rev++
				if rapid.Bool().Draw(t, "working") {
					rows[idx].Status = proto.StatusWorking
					rows[idx].State = proto.StateWorking
				} else {
					rows[idx].Status = proto.StatusDone
					rows[idx].State = proto.StateIdle
				}
				changed = map[string]struct{}{rows[idx].SessionID: {}}
			case 1: // Quiet / UnseenResult / View flip on an unrelated row while another row gets a device delta
				target := rapid.IntRange(0, len(rows)-1).Draw(t, "quietIdx")
				other := rapid.IntRange(0, len(rows)-1).Draw(t, "otherIdx")
				rows[target].Quiet = !rows[target].Quiet
				rows[target].UnseenResult = rapid.Bool().Draw(t, "unseen")
				rank := rapid.IntRange(10, 50).Draw(t, "rank")
				rows[target].SetView(&agentviewwire.AgentView{Phase: agentviewwire.AgentPhaseIdle, Rank: rank})
				rows[other].Rev++
				changed = map[string]struct{}{rows[other].SessionID: {}}
			case 2: // In-place UndeliveredMessage state/error edit (same Rev, same count)
				target := rapid.IntRange(0, len(rows)-1).Draw(t, "heldIdx")
				other := rapid.IntRange(0, len(rows)-1).Draw(t, "heldOther")
				state := rapid.SampledFrom([]string{"waiting", "failed"}).Draw(t, "uState")
				errMsg := rapid.SampledFrom([]string{"", "offline", "timeout"}).Draw(t, "uErr")
				u := []proto.UndeliveredMessage{{ID: "u1", State: state, Text: "msg", Error: errMsg}}
				rows[target].Undelivered = &u
				rows[other].Rev++
				changed = map[string]struct{}{rows[other].SessionID: {}}
			case 3: // Ambient revision change
				ambientArchive++
				changed = map[string]struct{}{rows[0].SessionID: {}}
			case 4: // Full delta (reconnect / ring overflow)
				fullDelta = true
				rows[0].Rev++
			case 5: // Aborted publish (delivery.Begin == false) — must restore batch (including nil full batch!)
				if rapid.Bool().Draw(t, "abortFull") {
					// Simulate nil-batch full publish abort
					taken := book.Consume("mac")
					admitted := false
					book.RestoreIf("mac", taken, &admitted)
				} else {
					idx := rapid.IntRange(0, len(rows)-1).Draw(t, "abortIdx")
					rows[idx].Rev++
					book.Note("mac", devices.NewPatchSessionDelta(rev, map[string]struct{}{rows[idx].SessionID: {}}, nil, false))
					taken := book.Consume("mac")
					admitted := false
					book.RestoreIf("mac", taken, &admitted)
				}
				continue
			case 6: // Remove last non-root row if > 4 rows remain
				if len(rows) > 4 {
					remID := rows[len(rows)-1].SessionID
					rows = rows[:len(rows)-1]
					removed = map[string]struct{}{remID: {}}
				} else {
					rows[0].Rev++
					changed = map[string]struct{}{rows[0].SessionID: {}}
				}
			}

			if fullDelta {
				book.Note("mac", devices.NewFullSessionDelta(rev))
			} else {
				book.Note("mac", devices.NewPatchSessionDelta(rev, changed, removed, false))
			}

			FoldSessions(rows, nil).Apply(rows)
			batch := book.Consume("mac")
			PreparePublish(&book, "mac", rows, batch, makeAmbient(), "s00", "mac", time.Time{}, now, true,
				func(d map[string]struct{}) (string, int) { applyPublish(rows, d); return "patch", 1 },
				func() (string, int) { applyPublish(rows, nil); return "full", 0 },
			)

			// Invariant: hub-reconstructed rows must match current folded rows bit-for-bit at every step.
			if len(published) != len(rows) {
				t.Fatalf("step %d len mismatch: got %d want %d", step, len(published), len(rows))
			}
			for i := range rows {
				want, _ := json.Marshal(rows[i])
				if got := published[rows[i].SessionID]; got != string(want) {
					t.Fatalf("step %d row %s diverged:\n got: %s\nwant: %s", step, rows[i].SessionID, got, want)
				}
			}
		}
	})
}
