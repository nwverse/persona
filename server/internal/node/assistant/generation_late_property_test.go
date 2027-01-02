package assistant

import (
	"fmt"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"pgregory.net/rapid"
)

// lateOperation is one that was decided on a process before its conversation had another. It reports whether it claims to
// have acted: its caller then stops the process and clears the conversation's tasks by id, which are the successor's.
type lateOperation struct {
	name string
	run  func(seat seated, old *Process) (acted bool)
}

var lateOperations = []lateOperation{
	{"detach", func(s seated, old *Process) bool { return s.owner.DetachForRestart(old, nil, false) }},
	{"detach for recovery", func(s seated, old *Process) bool {
		var revision uint64
		return s.owner.DetachForRestart(old, &revision, true)
	}},
	{"replace", func(s seated, old *Process) bool { return s.DetachForReplacement(old, nil, false, s.policy) }},
	{"let go", func(s seated, old *Process) bool {
		look, current := s.owner.LetGoAndTake(old, false, 0)
		return current || look.Stop
	}},
	{"heal an overflow", func(s seated, old *Process) bool { return s.owner.TakeWarmOverflowHeal(old.ID(), old) }},
	{"recycle the cache proxy", func(s seated, old *Process) bool {
		current, recycle, _, _ := s.owner.CacheWarmExit(old.ID(), old, false)
		return current || recycle
	}},
	{"forget", func(s seated, old *Process) bool { s.Forget(old, true); return false }},
	{"stop", func(s seated, old *Process) bool { s.StopBound(old); return old.Stopped() }},
	{"go into", func(s seated, old *Process) bool {
		target := Target{owner: s.owner, bound: &boundTo{ref: RefTo(old)}}
		_, err := target.GoesInto(SentBy(false, false, false, false), modelswitch.Execution{},
			agentexec.ReplacementAsk{CategoriesStale: true}, agentexec.ReplacementNeed{Active: true}, false)
		return err != nil
	}},
}

// Operations of replaced generations arrive at once, in any order, after the successor took the conversation: none may
// claim to have acted, and the successor keeps its id, its provisional key and its place for the next connection.
func TestLateGenerationOperationsCannotReplaceSuccessor(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		seat := seatAt(newTestResident(), "generation")
		var generations []*Process
		for i := range rapid.IntRange(2, 4).Draw(rt, "generations") {
			p := appServer("conversation", fmt.Sprint("key-", i))
			p.busy = false // idle: only its place in the table can refuse what follows
			if i > 0 && !seat.DetachForReplacement(generations[i-1], nil, false, seat.policy) {
				rt.Fatalf("generation %d was not detached before its successor", i-1)
			}
			if !seat.Publish(p) {
				rt.Fatalf("generation %d was not published", i)
			}
			generations = append(generations, p)
		}
		last := len(generations) - 1
		successor := generations[last]

		type late struct{ operation, generation int }
		drawn := rapid.SliceOfN(rapid.Custom(func(rt *rapid.T) late {
			return late{rapid.IntRange(0, len(lateOperations)-1).Draw(rt, "operation"), rapid.IntRange(0, last-1).Draw(rt, "generation")}
		}), 1, 12).Draw(rt, "late")
		acted := make([]bool, len(drawn))
		var wg sync.WaitGroup
		for i, l := range drawn {
			wg.Go(func() { acted[i] = lateOperations[l.operation].run(seat, generations[l.generation]) })
		}
		wg.Wait()

		for i, l := range drawn {
			if acted[i] {
				rt.Errorf("%q of generation %d acted on generation %d's conversation", lateOperations[l.operation].name, l.generation, last)
			}
		}
		if got := seat.owner.Session("conversation"); got != successor {
			rt.Errorf("session = %p, want the successor %p", got, successor)
		}
		for i, p := range generations {
			want := p
			if i < last {
				want = nil
			}
			if got := seat.owner.Provisional(fmt.Sprint("key-", i)); got != want {
				rt.Errorf("provisional key %d names %p, want %p", i, got, want)
			}
		}
		if kept, _ := seat.at.kept.Get("conversation"); kept != successor {
			rt.Errorf("the next connection finds %p, want the successor %p", kept, successor)
		}
		if successor.Stopped() || successor.Retiring() || !successor.Alive() {
			rt.Errorf("the successor was let go: stopped %v, retiring %v", successor.Stopped(), successor.Retiring())
		}
	})
}
