package devices

import (
	"fmt"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices/heldstore"
	"pgregory.net/rapid"
)

// TestRapidHeldFindAllowedMarksExactlyOne checks the last line of defense for owner actions: all matching rows are
// collected before any busy flag changes, and multiple physical copies are ambiguous rather than first-wins.
func TestRapidHeldFindAllowedMarksExactlyOne(t *testing.T) {
	machines := []string{"server", "mobile", "linux"}
	sessions := []string{"side-chat", "shared-chat", "mobile-chat"}
	ops := []string{"op-a", "op-b"}
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 8).Draw(rt, "rows")
		type generated struct {
			machine, session, op string
			seq                  int64
		}
		var rows []generated
		for i := 0; i < n; i++ {
			rows = append(rows, generated{
				machine: machines[rapid.IntRange(0, len(machines)-1).Draw(rt, "machine")],
				session: sessions[rapid.IntRange(0, len(sessions)-1).Draw(rt, "session")],
				op:      ops[rapid.IntRange(0, len(ops)-1).Draw(rt, "op")],
				seq:     int64(i + 1),
			})
		}
		allowed := map[string]heldMachineSet{}
		for _, session := range sessions {
			if !rapid.Bool().Draw(rt, "allowSession") {
				continue
			}
			if rapid.Bool().Draw(rt, "anyMachine") {
				allowed[session] = nil // legacy non-logical lookup
				continue
			}
			set := heldMachineSet{}
			for _, machine := range machines {
				if rapid.Bool().Draw(rt, "allowMachine") {
					set[machine] = true
				}
			}
			allowed[session] = set
		}
		msg := ops[rapid.IntRange(0, len(ops)-1).Draw(rt, "msg")]
		deleting := rapid.Bool().Draw(rt, "deleting")

		var matches []generated
		for _, row := range rows {
			machineSet, ok := allowed[row.session]
			if !ok || row.op != msg || machineSet != nil && !machineSet[row.machine] {
				continue
			}
			matches = append(matches, row)
		}

		for _, reverse := range []bool{false, true} {
			ordered := slices.Clone(rows)
			if reverse {
				slices.Reverse(ordered)
			}
			h := &heldBook{rows: map[string][]*heldRow{}}
			for _, row := range ordered {
				h.rows[row.machine] = append(h.rows[row.machine], &heldRow{HeldOperation: heldstore.HeldOperation{
					Seq: row.seq, MachineID: row.machine, SessionID: row.session, OpID: row.op, State: heldstore.HeldFailed,
				}})
			}
			got, err := h.heldFindAllowed(allowed, msg, deleting)
			if err != nil {
				rt.Fatalf("heldFindAllowed: %v", err)
			}
			switch {
			case len(matches) > 1:
				if got != nil {
					rt.Fatalf("reverse=%v: %d candidates, selected seq %d", reverse, len(matches), got.Seq)
				}
			case len(matches) == 0:
				if got != nil {
					rt.Fatalf("reverse=%v: no candidates, selected seq %d", reverse, got.Seq)
				}
			case got == nil || got.Seq != matches[0].seq:
				rt.Fatalf("reverse=%v: selected %+v, want seq %d", reverse, got, matches[0].seq)
			}
			for machine, rows := range h.rows {
				for _, row := range rows {
					wantBusy := len(matches) == 1 && matches[0].seq == row.Seq
					if row.busy != wantBusy {
						rt.Fatalf("reverse=%v: %s/%s seq %d busy=%v, want %v", reverse, machine, row.SessionID, row.Seq, row.busy, wantBusy)
					}
				}
			}
		}
	})
}

func TestRapidHeldOwnerLookupDoesNotCrossRoots(t *testing.T) {
	machines := []string{"server", "other", "mobile"}
	sessions := []string{"side-chat", "shared-chat", "agent-chat"}
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 3).Draw(rt, "roots")
		convs := make([]db.LogicalConversation, 0, n)
		used := map[[2]string]bool{}
		for i := 0; i < n; i++ {
			machine := machines[rapid.IntRange(0, len(machines)-1).Draw(rt, "rootMachine")]
			session := sessions[rapid.IntRange(0, len(sessions)-1).Draw(rt, "rootSession")]
			if used[[2]string{machine, session}] {
				machine = fmt.Sprintf("%s-%d", machine, i)
			}
			used[[2]string{machine, session}] = true
			c := db.LogicalConversation{
				MachineID: machine, SessionID: session,
				Deleted: rapid.IntRange(0, 4).Draw(rt, "deleted") == 0,
			}
			for j := 0; j < rapid.IntRange(0, 2).Draw(rt, "segments"); j++ {
				c.Segments = append(c.Segments, logwire.Segment{
					MachineID: machines[rapid.IntRange(0, len(machines)-1).Draw(rt, "segMachine")],
					SessionID: sessions[rapid.IntRange(0, len(sessions)-1).Draw(rt, "segSession")],
					State:     []string{"active", "retired"}[rapid.IntRange(0, 1).Draw(rt, "state")],
				})
			}
			convs = append(convs, c)
		}
		st := &heldRootsMem{heldMem: newHeldMem(), convs: convs}
		d := newTestDevices(t)
		d.opts.Store = st
		d.held.rows = map[string][]*heldRow{}
		for i := 0; i < rapid.IntRange(1, 5).Draw(rt, "rows"); i++ {
			machine := machines[rapid.IntRange(0, len(machines)-1).Draw(rt, "rowMachine")]
			session := sessions[rapid.IntRange(0, len(sessions)-1).Draw(rt, "rowSession")]
			d.held.rows[machine] = append(d.held.rows[machine], &heldRow{HeldOperation: heldstore.HeldOperation{
				Seq: int64(i + 1), MachineID: machine, SessionID: session, OpID: "op-a", State: heldstore.HeldFailed,
			}})
		}
		sid := sessions[rapid.IntRange(0, len(sessions)-1).Draw(rt, "querySession")]
		machine := ""
		if choice := rapid.IntRange(0, len(machines)).Draw(rt, "queryMachine"); choice < len(machines) {
			machine = machines[choice]
		}

		related := 0
		var wantRoot [2]string
		for i := range convs {
			c := &convs[i]
			if c.Deleted {
				continue
			}
			matches := false
			if machine == "" {
				matches = heldRootHasSession(c, sid)
			} else if c.SessionID == sid && heldRootHasMachine(c, []string{machine}) {
				matches = true
			} else {
				matches = slices.ContainsFunc(c.Segments, func(seg logwire.Segment) bool {
					return seg.MachineID == machine && seg.SessionID == sid
				})
			}
			if matches {
				related++
				wantRoot = [2]string{c.MachineID, c.SessionID}
			}
		}

		got, err := d.heldFindForOwner(t.Context(), machine, sid, "op-a", true)
		if err != nil {
			rt.Fatalf("lookup: %v", err)
		}
		if related > 1 && got != nil {
			rt.Fatalf("%d related roots, selected seq %d", related, got.Seq)
		}
		if got != nil {
			other, lookupErr := st.LogicalConversation(t.Context(), got.MachineID, got.SessionID)
			if lookupErr != nil {
				rt.Fatalf("validate selected row: %v", lookupErr)
			}
			if other != nil && !other.Deleted {
				key := [2]string{other.MachineID, other.SessionID}
				if related != 1 || key != wantRoot {
					rt.Fatalf("selected row belongs to root %v, related=%d want %v", key, related, wantRoot)
				}
			}
			busy := 0
			for _, rows := range d.held.rows {
				for _, row := range rows {
					if row.busy {
						busy++
					}
				}
			}
			if busy != 1 {
				rt.Fatalf("selected seq %d but %d rows are busy", got.Seq, busy)
			}
		}
	})
}

func TestRapidHeldRouteIndexConservation(t *testing.T) {
	machines := []string{"server", "mobile", "linux"}
	rapid.Check(t, func(rt *rapid.T) {
		h := &heldBook{rows: map[string][]*heldRow{}}
		row := &heldRow{HeldOperation: heldstore.HeldOperation{Seq: 7, MachineID: "mobile", SessionID: "mobile-chat"}}
		h.rows["mobile"] = []*heldRow{row}
		source := heldSessionKey{"mobile", "mobile-chat"}
		for step := 0; step < 5; step++ {
			wake := make([]string, 0, len(machines))
			for _, machine := range machines {
				if rapid.Bool().Draw(rt, "wakeMachine") {
					wake = append(wake, machine)
				}
			}
			if len(wake) == 0 {
				wake = append(wake, "server")
			}
			target := heldRoute{
				MachineID: machines[rapid.IntRange(0, len(machines)-1).Draw(rt, "targetMachine")],
				SessionID: "active-chat", WakeMachines: wake,
			}
			h.setRouteLocked(row, target)
			total := 0
			for _, groups := range h.routed {
				total += groups[source]
			}
			if total != len(wake) {
				rt.Fatalf("step %d: route count %d, want %d (%v)", step, total, len(wake), wake)
			}
			h.setRouteLocked(row, target) // idempotent
			total = 0
			for _, groups := range h.routed {
				total += groups[source]
			}
			if total != len(wake) {
				rt.Fatalf("step %d: repeated route doubled counts to %d", step, total)
			}
			if row.MachineID != "mobile" || row.SessionID != "mobile-chat" || row.Seq != 7 {
				rt.Fatalf("stored identity changed: %+v", row.HeldOperation)
			}
		}
		h.dropLocked("mobile", 7)
		if len(h.routed) != 0 {
			rt.Fatalf("drop left route index: %+v", h.routed)
		}
	})
}
