package taskapp

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// handoffNames is the pool of session ids the generated rows use: A is the id the to-do links.
var handoffNames = []string{"A", "P", "Q"}

// genHandoffRow draws one row of a machine's whole list: a runtime, terminal or plain row with any of the pool's ids
// and aliases, any cached status, archived or not.
func genHandoffRow(t *rapid.T) proto.Session {
	id := rapid.SampledFrom(handoffNames).Draw(t, "id")
	row := proto.Session{SessionID: id, Status: rapid.SampledFrom([]string{proto.StatusWorking, proto.StatusIdle,
		proto.StatusOffline, proto.StatusInterrupted}).Draw(t, "status"), Archived: rapid.Bool().Draw(t, "archived")}
	switch rapid.IntRange(0, 2).Draw(t, "kind") {
	case 0:
		row.SourceKind = proto.SourceRuntime
	case 1:
		row.PaneID = "%1"
	}
	var aliases []string
	for _, n := range handoffNames {
		if n != id && rapid.Bool().Draw(t, "alias "+n) {
			aliases = append(aliases, n)
		}
	}
	row.SetAliases(aliases)
	return row
}

// TestHandoffPresenceRowProperties: across any whole list (several rows naming A, aliases that changed, any cached
// status) and any node answers (listed, absent, unknown) for each name, the handoff gate
//   - asks the node nothing for any other reader, for no row, or while some row naming A is live on its cached words;
//   - never calls A unlisted while the node lists, or cannot rule out, any name the list knows the conversation by;
//   - calls A unlisted when every row naming A is done on its cached words but held live as a runtime's and the node
//     confirms every such name absent;
//   - hands the stop every one of those names (HeldNames) whatever it answers, listed or not;
//   - and otherwise answers as StopPresenceRowBy does.
func TestHandoffPresenceRowProperties(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		list := make([]proto.Session, rapid.IntRange(0, 4).Draw(t, "rows"))
		for i := range list {
			list[i] = genHandoffRow(t)
		}
		forHandoff := rapid.Bool().Draw(t, "forHandoff")
		answer := map[string]int{} // 0 absent, 1 listed, 2 unknown
		for _, n := range handoffNames {
			answer[n] = rapid.IntRange(0, 2).Draw(t, "node "+n)
		}
		var asked []string
		row, done, listed := HandoffPresenceRow(list, "A", testSwitchStopped, forHandoff, func(n string) bool {
			asked = append(asked, n)
			return answer[n] == 0
		})
		handoff, hDone, hListed := StopPresenceRowBy(list, "A", AgentRowDone(testSwitchStopped, forHandoff))
		_, cachedDone, _ := StopPresenceRowBy(list, "A", AgentRowDone(testSwitchStopped, false))
		names := SessionNames(list, "A")
		if forHandoff && len(names) > 1 || forHandoff && hListed {
			for n := range names { // whatever the gate answers, the stop it hands over holds every name
				if !slices.Contains(HeldNames("A", row), n) {
					t.Fatalf("the stop does not hold %s: held %v, names %v (done=%v listed=%v)", n, HeldNames("A", row), names, done, listed)
				}
			}
		}
		if !forHandoff || !hListed || hDone || !cachedDone {
			if len(asked) != 0 || done != hDone || listed != hListed || row.SessionID != handoff.SessionID {
				t.Fatalf("outside the cached-runtime case: asked %v, got (%s %v %v), want (%s %v %v)", asked, row.SessionID, done, listed, handoff.SessionID, hDone, hListed)
			}
			return
		}
		allAbsent := true
		for n := range names {
			if answer[n] != 0 {
				allAbsent = false
			}
		}
		if listed == allAbsent || done {
			t.Fatalf("names %v, answers %v: done=%v listed=%v, want listed=%v", names, answer, done, listed, !allAbsent)
		}
		if listed {
			if row.SessionID != handoff.SessionID {
				t.Fatalf("listed row %s, want %s", row.SessionID, handoff.SessionID)
			}
			return
		}
		for n := range names {
			if !slices.Contains(asked, n) {
				t.Fatalf("unlisted without asking the node about %s (asked %v)", n, asked)
			}
			if !slices.Contains(HeldNames("A", row), n) {
				t.Fatalf("the stop does not hold %s: held %v, names %v", n, HeldNames("A", row), names)
			}
		}
	})
}

// The counterexample rapid found against a gate that asked the node about the linked id alone: the to-do links A,
// the cached runtime row is P with alias A, and the node still lists P (under newer aliases without A) but not A. That
// gate called A unlisted, so a not_found for A released the link of a conversation still running as P.
func TestHandoffPresenceRowKeepsAConversationListedUnderAnotherName(t *testing.T) {
	cached := proto.Session{SessionID: "P", SourceKind: proto.SourceRuntime, Status: proto.StatusOffline}
	cached.SetAliases([]string{"A"})
	var asked []string
	_, done, listed := HandoffPresenceRow([]proto.Session{cached}, "A", testSwitchStopped, true, func(n string) bool {
		asked = append(asked, n)
		return n != "P"
	})
	if done || !listed || !slices.Equal(asked, []string{"A", "P"}) {
		t.Fatalf("done=%v listed=%v asked=%v, want listed after asking about A and P", done, listed, asked)
	}
	unlisted, _, listed := HandoffPresenceRow([]proto.Session{cached}, "A", testSwitchStopped, true, func(string) bool { return true })
	if listed || !slices.Equal(HeldNames("A", unlisted), []string{"A", "P"}) {
		t.Fatalf("both names absent: listed=%v held %v, want unlisted holding A and P", listed, HeldNames("A", unlisted))
	}
}

// TestHandoffPresenceRowProperties' minimized failure against that gate (seed 10033806332703011791): two archived
// runtime rows named A, the second also known as Q, and every name absent on the node. The old gate asked about A
// alone and returned no row, so the stop neither checked Q with the node nor held Q against a concurrent link.
func TestHandoffPresenceRowAsksAndHoldsEveryAlias(t *testing.T) {
	first := proto.Session{SessionID: "A", SourceKind: proto.SourceRuntime, Status: proto.StatusWorking, Archived: true}
	second := first
	second.SetAliases([]string{"Q"})
	var asked []string
	row, done, listed := HandoffPresenceRow([]proto.Session{first, second}, "A", testSwitchStopped, true, func(n string) bool {
		asked = append(asked, n)
		return true
	})
	if done || listed || !slices.Equal(asked, []string{"A", "Q"}) || !slices.Equal(HeldNames("A", row), []string{"A", "Q"}) {
		t.Fatalf("done=%v listed=%v asked=%v held=%v, want unlisted after asking about and holding A and Q", done, listed, asked, HeldNames("A", row))
	}
}

// TestStopHeldProperties: StopHeld stops exactly when the link is current and no name has another open to-do as its
// owner; then it fences exactly those names, releases them once, and runs the stop with the write lock free.
func TestStopHeldProperties(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		names := rapid.SliceOfDistinct(rapid.SampledFrom(handoffNames), rapid.ID[string]).Draw(t, "names")
		owners := map[string]string{}
		for _, n := range names {
			owners[n] = rapid.SampledFrom([]string{"", "todo_a", "todo_b"}).Draw(t, "owner "+n)
		}
		linked := rapid.Bool().Draw(t, "linked")
		stopErr := rapid.SampledFrom([]error{nil, errors.New("runtime_away")}).Draw(t, "stopErr")
		var writing sync.Mutex
		var fenced []string
		releases, stops := 0, 0
		err := StopHeld(&writing, "todo_a", names, func() bool { return linked }, func(n string) string { return owners[n] },
			func(ids []string) func() {
				fenced = slices.Clone(ids)
				return func() { releases++ }
			}, func() error {
				stops++
				if !writing.TryLock() {
					t.Fatal("the stop ran with the write lock held")
				}
				writing.Unlock()
				if releases != 0 {
					t.Fatal("the fence was let go before the stop answered")
				}
				return stopErr
			})
		ok := linked && !slices.ContainsFunc(names, func(n string) bool { return owners[n] == "todo_b" })
		if !ok {
			if !errors.Is(err, ErrAgentChangedHands) || stops != 0 || fenced != nil || releases != 0 {
				t.Fatalf("changed hands: err %v stops %d fenced %v releases %d", err, stops, fenced, releases)
			}
			return
		}
		if !errors.Is(err, stopErr) || stops != 1 || !slices.Equal(fenced, names) || releases != 1 {
			t.Fatalf("stopped: err %v (want %v) stops %d fenced %v (want %v) releases %d", err, stopErr, stops, fenced, names, releases)
		}
		if !writing.TryLock() {
			t.Fatal("the write lock was kept")
		}
	})
}

// When the gate calls the predecessor unlisted it still returns the row it kept, and the stop is handed that row, not
// a bare id: the stop's ownership recheck and close fence (HeldNames) then cover P as well as A, even when the
// session lookup by A found nothing (#12475 follow-up).
func TestStopContinuedTaskAgentHandsAnUnlistedStopEveryName(t *testing.T) {
	kept := proto.Session{SessionID: "P", SourceKind: proto.SourceRuntime, Status: proto.StatusOffline}
	kept.SetAliases([]string{"A"})
	var target proto.Session
	err := StopContinuedTaskAgent(t.Context(), "todo_a", "box", "A", false, false, false,
		staticState(proto.Session{}, false, kept, false, false, 0, nil),
		func(proto.Session) bool { return false }, func() error { return errors.New("unresolved") },
		func(err error) error { return errors.Join(errors.New("state unknown"), err) },
		func(context.Context, string, string, any, any) error { return errors.New("runtime_away") }, // session.info proves nothing
		nil, nil, func(context.Context) bool { return true }, func() {},
		func(got proto.Session, _ bool, _ error) error { target = got; return nil },
		func(error) bool { return false }, t.Logf)
	if err != nil || !slices.Equal(HeldNames("A", target), []string{"A", "P"}) {
		t.Fatalf("err %v, the stop holds %v, want A and P", err, HeldNames("A", target))
	}
}

// TestHandoffPresenceRowProperties' minimized failure against the gate that carried every name only on its unlisted
// answer: a live runtime row A, beside a cached row P that also names A, and a live plain row Q that names A and P. The gate answered
// listed with row A alone, so the stop neither checked P and Q against another to-do's link nor fenced them.
func TestHandoffPresenceRowHoldsEveryNameWhenListed(t *testing.T) {
	live := proto.Session{SessionID: "A", SourceKind: proto.SourceRuntime, Status: proto.StatusWorking}
	cached := proto.Session{SessionID: "P", Status: proto.StatusIdle, Archived: true}
	cached.SetAliases([]string{"A"})
	other := proto.Session{SessionID: "Q", Status: proto.StatusWorking} // a plain row: the first live row, A, is the one picked
	other.SetAliases([]string{"A", "P"})
	row, done, listed := HandoffPresenceRow([]proto.Session{live, cached, other}, "A", testSwitchStopped, true, func(string) bool {
		t.Fatal("the node was asked although a row is live")
		return false
	})
	if done || !listed || row.SessionID == "" || !slices.Equal(SortedNames(HeldNames("A", row)), []string{"A", "P", "Q"}) {
		t.Fatalf("done=%v listed=%v row %s held %v, want listed holding A, P and Q", done, listed, row.SessionID, HeldNames("A", row))
	}
}

// SortedNames is names sorted, for comparing held sets.
func SortedNames(names []string) []string { return slices.Sorted(slices.Values(names)) }
