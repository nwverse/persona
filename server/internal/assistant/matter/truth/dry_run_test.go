package truth

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/ownerwait"
)

// trees is a database that says of which trees nothing is live; a to-do that roots does not name is a tree of its own.
type trees struct {
	capture
	roots map[string]string
	fail  error
	reads int
}

func (r *trees) UnattendedMatters(_ context.Context, seen, live []string) ([]string, error) {
	r.reads++
	kept := map[string]bool{}
	for _, id := range seen {
		root := cmp.Or(r.roots[id], id)
		kept[root] = kept[root] || slices.Contains(live, id)
	}
	return slices.DeleteFunc(slices.Sorted(maps.Keys(kept)), func(root string) bool { return kept[root] }), r.fail
}

// A signal held back keeps its task attended, as one that waits does. The dry run counts the tasks that nothing else
// keeps so, by why they wait, once in ten minutes, and says how many of them it had not counted before.
func TestDryRunCountsWhatASignalHeldBackHides(t *testing.T) {
	now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	type task struct {
		state       string
		waits, gone bool
	}
	tasks := map[string]task{
		"checked": {state: ownerwait.StateUserCheck, gone: true}, "decides": {state: ownerwait.StateNeedsUser}, "asked": {waits: true, gone: true},
		"closed": {gone: true}, "parked": {state: ownerwait.VerdictParked, gone: true}, "spoken to": {}, "works": {gone: true},
	}
	partOf := map[string]string{}
	var lines []string
	var run DryRun
	pass := func(db *trees, at time.Time, held ...string) {
		t.Helper()
		back, roots := map[string]bool{}, map[string]string{}
		for id := range tasks {
			roots[id] = cmp.Or(partOf[id], id)
		}
		for _, id := range held {
			back[id] = true
		}
		s := NewSweep(Read(t.Context(), scan(func(*Projection) {})), at).WithMatterRoots(roots).WithHeldBack(back)
		for id := range tasks {
			s.Observe(id, id == "works", time.Time{}, nil)
		}
		if err := s.Apply(t.Context(), db, "main", func(id, kind, _, _ string) { t.Errorf("told of %s: %s", id, kind) }); err != nil {
			t.Fatal(err)
		}
		if slices.Sort(db.live); !slices.Equal(db.live, slices.Compact(slices.Sorted(slices.Values(append(held, "works"))))) {
			t.Errorf("live %q with %q held back", db.live, held)
		}
		run.Log(t.Context(), s, db, func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }, func(id string) (string, bool, bool) {
			return tasks[id].state, tasks[id].waits, tasks[id].gone
		})
	}
	all := []string{"asked", "checked", "closed", "decides", "parked", "spoken to", "works"}
	early := &trees{}
	pass(early, now, all...)
	pass(early, now.Add(10*time.Minute-time.Second), all...)
	pass(&trees{}, now.Add(10*time.Minute), all...)
	pass(early, now.Add(20*time.Minute-time.Second), all...)
	if early.reads != 0 {
		t.Error("counted before its time")
	}
	pass(&trees{fail: errors.New("unavailable")}, now.Add(20*time.Minute), all...)
	partOf["asked"] = "tree" // two tasks of one tree, one that waits for the owner with its Agent gone and one spoken to
	tasks = map[string]task{"asked": tasks["asked"], "tree": {}, "new": {}, "works": {}}
	pass(&trees{roots: partOf}, now.Add(30*time.Minute), "asked", "tree", "new")
	want := []string{
		"INFO unattended tasks, dry run, nothing sent: 6 would be told of, 6 of them not at the last count: waits_for_owner_agent_closed=2 waits_for_owner=1 agent_closed=1 parked=1 other=1",
		"INFO unattended tasks, dry run: not counted: unavailable",
		"INFO unattended tasks, dry run, nothing sent: 2 would be told of, 2 of them not at the last count: waits_for_owner_agent_closed=1 waits_for_owner=0 agent_closed=0 parked=0 other=1",
	}
	if !slices.Equal(lines, want) {
		t.Errorf("lines\n%q\nwant\n%q", lines, want)
	}
}
