package sessionspatch_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/sessionspatch"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestPrepareDirtyMatchesFullPrepareBitForBit(t *testing.T) {
	var hFull, hDirty sessionspatch.History
	rows := sessionRows(80)
	msg := assistantwire.FleetSessions{
		MachineID: "box00",
		Sessions:  slices.Clone(rows),
		Muted:     []string{"s001"},
		Spaces:    []assistantwire.FleetSpace{{Group: "work", Key: "repo"}},
		TodosTold: []wireids.TodoID{"t1"},
	}

	evFull, payFull := hFull.Prepare(msg, true)
	evDirty, payDirty := hDirty.PrepareDirty(msg, true, map[string]struct{}{"s000": {}})
	if evFull != evDirty || !bytes.Equal(payFull, payDirty) {
		t.Fatalf("initial publish mismatch: full=(%q,%d) dirty=(%q,%d)", evFull, len(payFull), evDirty, len(payDirty))
	}

	rng := rand.New(rand.NewPCG(42, 99))
	nextID := 80
	for step := range 120 {
		dirty := map[string]struct{}{}
		switch step % 8 {
		case 0, 1, 2:
			// Modify 1-3 rows.
			k := 1 + rng.IntN(3)
			msg.Sessions = slices.Clone(msg.Sessions)
			for range k {
				if len(msg.Sessions) == 0 {
					break
				}
				idx := rng.IntN(len(msg.Sessions))
				msg.Sessions[idx].Title = fmt.Sprintf("step-%d-row-%d", step, idx)
				msg.Sessions[idx].Rev++
				dirty[msg.Sessions[idx].SessionID] = struct{}{}
			}
		case 3:
			// No-op repeat with dirty set containing an unchanged row.
			if len(msg.Sessions) > 0 {
				dirty[msg.Sessions[0].SessionID] = struct{}{}
			}
		case 4:
			// Add a new row without explicitly listing it in dirty (PrepareDirty must detect new IDs).
			id := fmt.Sprintf("s%03d", nextID)
			nextID++
			msg.Sessions = append(slices.Clone(msg.Sessions), proto.Session{
				SessionID: id, Cwd: "/code/app", Agent: "codex", Status: proto.StatusWorking, Title: "added " + id,
			})
		case 5:
			// Remove a row.
			if len(msg.Sessions) > 10 {
				idx := rng.IntN(len(msg.Sessions))
				dirty[msg.Sessions[idx].SessionID] = struct{}{}
				msg.Sessions = slices.Delete(slices.Clone(msg.Sessions), idx, idx+1)
			}
		case 6:
			// Swap two rows + toggle Muted/Spaces/TodosTold.
			if len(msg.Sessions) >= 2 {
				msg.Sessions = slices.Clone(msg.Sessions)
				msg.Sessions[0], msg.Sessions[1] = msg.Sessions[1], msg.Sessions[0]
			}
			if step%16 == 6 {
				msg.Muted = nil
				msg.Spaces = nil
				msg.TodosTold = nil
			} else {
				msg.Muted = []string{"s002", "s003"}
				msg.Spaces = []assistantwire.FleetSpace{{Group: "work", Key: fmt.Sprintf("repo-%d", step)}}
				msg.TodosTold = []wireids.TodoID{wireids.TodoID(fmt.Sprintf("todo-%d", step))}
			}
		case 7:
			// Alternate back to full Prepare to guarantee seamless interoperability!
			if len(msg.Sessions) > 0 {
				msg.Sessions = slices.Clone(msg.Sessions)
				msg.Sessions[0].LastText = fmt.Sprintf("full-step-%d", step)
			}
			evF, payF := hFull.Prepare(msg, true)
			evD, payD := hDirty.Prepare(msg, true)
			if evF != evD || !bytes.Equal(payF, payD) {
				t.Fatalf("step %d (interleaved full Prepare) mismatch:\nfull=(%q) %s\ndirty=(%q) %s", step, evF, payF, evD, payD)
			}
			continue
		}

		evF, payF := hFull.Prepare(msg, true)
		evD, payD := hDirty.PrepareDirty(msg, true, dirty)
		if evF != evD {
			t.Fatalf("step %d event mismatch: full=%q dirty=%q", step, evF, evD)
		}
		if !bytes.Equal(payF, payD) {
			// Compare semantic JSON equality (map key order is sorted by encoding/json, so bytes should match too).
			var jf, jd assistantwire.FleetSessionsPatch
			if json.Unmarshal(payF, &jf) != nil || json.Unmarshal(payD, &jd) != nil {
				t.Fatalf("step %d payload mismatch (non-patch):\nfull=%s\ndirty=%s", step, payF, payD)
			}
			t.Fatalf("step %d patch payload mismatch:\nfull =%s\ndirty=%s", step, payF, payD)
		}
	}

	// Verify interleaved no-op full Prepare right after PrepareDirty emits nothing.
	if ev, pay := hDirty.Prepare(msg, true); ev != "" || pay != nil {
		t.Fatalf("no-op full Prepare after PrepareDirty emitted (%q, %s), want empty", ev, pay)
	}

	// Verify incomplete snapshots always fall back to full EventFleetSessions rather than emitting a patch.
	msg.Incomplete = true
	msg.Sessions[0].Rev++
	evInc, _ := hDirty.PrepareDirty(msg, true, map[string]struct{}{msg.Sessions[0].SessionID: {}})
	if evInc != assistantwire.EventFleetSessions {
		t.Fatalf("incomplete PrepareDirty event = %q, want %q", evInc, assistantwire.EventFleetSessions)
	}
}
