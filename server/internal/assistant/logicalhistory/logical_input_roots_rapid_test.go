package logicalhistory

import (
	"fmt"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"pgregory.net/rapid"
)

var retainedAliasTargets = map[string]string{
	"old-server": "server",
	"old-mobile": "mobile",
	"old-linux":  "linux",
}

func retainedCanonicalMachine(machine string) string {
	if target, ok := retainedAliasTargets[machine]; ok {
		return target
	}
	return machine
}

func retainedMachineAliases(machine string) []string {
	canonical := retainedCanonicalMachine(machine)
	out := []string{machine, canonical}
	for alias, target := range retainedAliasTargets {
		if target == canonical {
			out = append(out, alias)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func retainedRootKey(c *db.LogicalConversation) [2]string {
	return [2]string{c.MachineID, c.SessionID}
}

func retainedRootHasSession(c *db.LogicalConversation, session string) bool {
	return c.SessionID == session || slices.ContainsFunc(c.Segments, func(seg logwire.Segment) bool {
		return seg.SessionID == session
	})
}

func retainedRootMatchesPair(c *db.LogicalConversation, machine, session string) bool {
	same := func(id string) bool {
		return id != "" && retainedCanonicalMachine(id) == retainedCanonicalMachine(machine)
	}
	if c.SessionID == session {
		if same(c.MachineID) || slices.ContainsFunc(c.Segments, func(seg logwire.Segment) bool { return same(seg.MachineID) }) {
			return true
		}
	}
	return slices.ContainsFunc(c.Segments, func(seg logwire.Segment) bool {
		return seg.SessionID == session && same(seg.MachineID)
	})
}

// modelRetainedResolve is the strict ownership rule independently of the index: filter live roots by session and
// machine, fail closed on more than one distinct root or a deleted match, and never infer ownership from a public id
// plus an unrelated machine. The display-only stale-public fallback is not part of owner actions and delivery.
func modelRetainedResolve(roots []db.LogicalConversation, machine, session string) (key [2]string, failClosed bool) {
	if session == "" {
		return [2]string{}, false
	}
	var related []*db.LogicalConversation
	deletedMatch := false
	for i := range roots {
		c := &roots[i]
		matches := false
		if machine != "" {
			matches = retainedRootMatchesPair(c, machine, session)
		} else {
			matches = retainedRootHasSession(c, session)
		}
		if c.Deleted {
			deletedMatch = deletedMatch || matches
			continue
		}
		if matches {
			related = append(related, c)
		}
	}
	if len(related) == 1 {
		return retainedRootKey(related[0]), false
	}
	if len(related) > 1 || deletedMatch && len(related) == 0 {
		return [2]string{}, true
	}
	return [2]string{}, false
}

func retainedTestIndex(rows []db.LogicalConversation, precomputed bool) *retainedInputRootIndex {
	index := map[[2]string]*db.LogicalConversation{}
	bySession := map[string][]*db.LogicalConversation{}
	for i := range rows {
		c := &rows[i]
		if c.Deleted {
			continue // LogicalConversations loads live roots; resolve also skips a deleted row left in a fixture.
		}
		index[retainedRootKey(c)] = c
		seen := map[string]bool{c.SessionID: true}
		bySession[c.SessionID] = append(bySession[c.SessionID], c)
		for _, seg := range c.Segments {
			if seg.MachineID != "" && seg.SessionID != "" {
				index[[2]string{seg.MachineID, seg.SessionID}] = c
			}
			if seg.SessionID != "" && !seen[seg.SessionID] {
				seen[seg.SessionID] = true
				bySession[seg.SessionID] = append(bySession[seg.SessionID], c)
			}
		}
	}
	ix := &retainedInputRootIndex{
		rows:        rows,
		index:       index,
		aliases:     retainedMachineAliases,
		sameMachine: func(a, b string) bool { return retainedCanonicalMachine(a) == retainedCanonicalMachine(b) },
	}
	if precomputed {
		ix.bySession = bySession
	}
	return ix
}

func TestRapidRetainedInputRootResolution(t *testing.T) {
	machines := []string{"server", "mobile", "linux"}
	sessions := []string{"side-chat", "shared", "chat"}
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 4).Draw(rt, "rootCount")
		roots := make([]db.LogicalConversation, 0, n)
		used := map[[2]string]bool{}
		for i := 0; i < n; i++ {
			machine := machines[rapid.IntRange(0, len(machines)-1).Draw(rt, "machine")]
			session := sessions[rapid.IntRange(0, len(sessions)-1).Draw(rt, "session")]
			if used[[2]string{machine, session}] {
				machine = fmt.Sprintf("%s-%d", machine, i)
			}
			used[[2]string{machine, session}] = true
			deleted := rapid.IntRange(0, 4).Draw(rt, "deleted") == 0
			c := db.LogicalConversation{MachineID: machine, SessionID: session, Deleted: deleted}
			c.Segments = append(c.Segments, logwire.Segment{MachineID: machine, SessionID: session, State: "active"})
			extra := rapid.IntRange(0, 3).Draw(rt, "segments")
			for j := 0; j < extra; j++ {
				m := machines[rapid.IntRange(0, len(machines)-1).Draw(rt, "segMachine")]
				s := sessions[rapid.IntRange(0, len(sessions)-1).Draw(rt, "segSession")]
				state := "retired"
				if rapid.Bool().Draw(rt, "active") {
					state = "active"
				}
				c.Segments = append(c.Segments, logwire.Segment{MachineID: m, SessionID: s, State: state})
			}
			roots = append(roots, c)
		}

		type query struct{ machine, session string }
		var queries []query
		for _, c := range roots {
			queries = append(queries, query{c.MachineID, c.SessionID}, query{"forgotten", c.SessionID})
			for _, seg := range c.Segments {
				queries = append(queries, query{seg.MachineID, seg.SessionID})
				if aliases := retainedMachineAliases(seg.MachineID); len(aliases) > 1 {
					queries = append(queries, query{aliases[0], seg.SessionID})
				}
			}
		}
		for i := 0; i < 4; i++ {
			queries = append(queries,
				query{machines[rapid.IntRange(0, len(machines)-1).Draw(rt, "queryMachine")], sessions[rapid.IntRange(0, len(sessions)-1).Draw(rt, "querySession")]},
				query{"", sessions[rapid.IntRange(0, len(sessions)-1).Draw(rt, "querySession")]},
			)
		}

		reversed := slices.Clone(roots)
		slices.Reverse(reversed)
		statesFlipped := slices.Clone(roots)
		for i := range statesFlipped {
			statesFlipped[i].Segments = slices.Clone(statesFlipped[i].Segments)
			for j := range statesFlipped[i].Segments {
				if statesFlipped[i].Segments[j].State == "active" {
					statesFlipped[i].Segments[j].State = "retired"
				} else {
					statesFlipped[i].Segments[j].State = "active"
				}
			}
		}
		indexes := []*retainedInputRootIndex{
			retainedTestIndex(slices.Clone(roots), true),
			retainedTestIndex(reversed, true),
			retainedTestIndex(statesFlipped, false), // nil collisions forces the row scan
		}
		for _, q := range queries {
			want, ambiguous := modelRetainedResolve(roots, q.machine, q.session)
			for variant, ix := range indexes {
				got, err := ix.resolveOwner(q.machine, q.session)
				if ambiguous {
					if got != nil {
						rt.Fatalf("resolve(%q,%q) variant %d returned %+v under ambiguity", q.machine, q.session, variant, got)
					}
					continue // an alias-index error is also fail-closed
				}
				if want == ([2]string{}) {
					if got != nil || err != nil {
						rt.Fatalf("resolve(%q,%q) variant %d = %+v, %v; want no owner", q.machine, q.session, variant, got, err)
					}
					continue
				}
				if err != nil || got == nil || retainedRootKey(got) != want {
					rt.Fatalf("resolve(%q,%q) variant %d = %+v, %v; want %v", q.machine, q.session, variant, got, err, want)
				}
			}
		}
	})
}

func TestRetainedInputRootSamePhysicalKeyCollisionExample(t *testing.T) {
	a := retainedRootFixture()
	b := retainedRootFixture()
	b.MachineID, b.SessionID = "other", "other-chat"
	b.Segments = []logwire.Segment{{MachineID: "mobile", SessionID: "shared-chat", State: "active"}}
	a.Segments = append(a.Segments, logwire.Segment{MachineID: "mobile", SessionID: "shared-chat", State: "retired"})
	for _, precomputed := range []bool{false, true} {
		ix := retainedTestIndex([]db.LogicalConversation{*a, *b}, precomputed)
		if got, err := ix.resolveOwner("mobile", "shared-chat"); got != nil {
			t.Fatalf("precomputed=%v: duplicate physical key resolved to %+v, %v", precomputed, got, err)
		}
	}
}

func TestRetainedInputOwnerDoesNotInheritPublicIDOnUnrelatedMachine(t *testing.T) {
	conv := retainedRootFixture()
	ix := retainedTestIndex([]db.LogicalConversation{*conv}, true)
	if got, err := ix.resolveOwner("laptop", "side-chat"); err != nil || got != nil {
		t.Fatalf("unrelated machine inherited the public root: %+v, %v", got, err)
	}
	if got, err := ix.resolveOwner("linux", "side-chat"); err != nil || got == nil || retainedRootKey(got) != retainedRootKey(conv) {
		t.Fatalf("public root id on a segment machine = %+v, %v", got, err)
	}
	if got, err := ix.resolve("forgotten", "side-chat"); err != nil || got == nil {
		t.Fatalf("display-only stale public fallback = %+v, %v", got, err)
	}
	if got, err := ix.resolveOwner("forgotten", "side-chat"); err != nil || got != nil {
		t.Fatalf("owner/delivery used the stale public fallback: %+v, %v", got, err)
	}
}

func TestRetainedInputRootSegmentMachineMustMatchItsOwnSegmentExample(t *testing.T) {
	conv := &db.LogicalConversation{
		MachineID: "server-1", SessionID: "side-chat",
		Segments: []logwire.Segment{
			{MachineID: "server-1", SessionID: "side-chat", State: "retired"},
			{MachineID: "server", SessionID: "shared-chat", State: "retired"},
			{MachineID: "mobile", SessionID: "mobile-chat", State: "active"},
		},
	}
	for _, precomputed := range []bool{false, true} {
		ix := retainedTestIndex([]db.LogicalConversation{*conv}, precomputed)
		if got, err := ix.resolveOwner("server", "mobile-chat"); got != nil {
			t.Fatalf("precomputed=%v: unrelated machine/session segments combined into %+v, %v", precomputed, got, err)
		}
		if got, err := ix.resolveOwner("server", "side-chat"); err != nil || got == nil || retainedRootKey(got) != retainedRootKey(conv) {
			t.Fatalf("public root id on a segment machine = %+v, %v; want the unique root", got, err)
		}
		if got, err := ix.resolveOwner("mobile", "mobile-chat"); err != nil || got == nil || retainedRootKey(got) != retainedRootKey(conv) {
			t.Fatalf("exact active segment = %+v, %v; want the unique root", got, err)
		}
	}
}
