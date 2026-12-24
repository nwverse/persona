package traytell

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"testing"
)

// The batched lookup gives every item the assignment its own lookup gives it, on random plans: own plans that name the
// item once, twice or not at all, that were not started, or are gone; other plans that do or do not name it; items the
// recent history covers and items it does not.
func TestResolveAssignmentsAgreesWithFindAssignment(t *testing.T) {
	type plan struct {
		id      string
		started bool
		recent  bool // in the history both lookups share
		todos   []string
	}
	type item struct {
		id, planID string
		cold       bool
	}
	isStarted := func(p *plan) bool { return p.started }
	eachTask := func(p *plan, fn func(int, string)) {
		for i, id := range p.todos {
			fn(i, id)
		}
	}
	own := func(it item, p *plan) (int, bool) {
		if p == nil || !p.started {
			return -1, false
		}
		at, n := -1, 0
		for i, id := range p.todos {
			if id == it.id {
				at, n = i, n+1
			}
		}
		switch {
		case n == 1:
			return at, true
		case n > 1:
			return -1, true
		case len(p.todos) == 1 && p.todos[0] == "":
			return 0, false
		}
		return -1, false
	}
	errAmbiguous := errors.New("ambiguous")
	seen := map[string]int{}
	for seed := range int64(300) {
		r := rand.New(rand.NewSource(seed))
		var plans []*plan
		byID := map[string]*plan{}
		for i := range 14 {
			p := &plan{id: fmt.Sprint("p", i), started: r.Intn(4) > 0, recent: r.Intn(4) > 0}
			for range r.Intn(3) + 1 {
				p.todos = append(p.todos, []string{"", "", "", fmt.Sprint("t", r.Intn(12)), fmt.Sprint("t", r.Intn(12))}[r.Intn(5)])
			}
			plans, byID[p.id] = append(plans, p), p
		}
		var items []item
		for i := range 12 {
			it := item{id: fmt.Sprint("t", i), cold: true}
			if r.Intn(5) > 0 {
				it.planID = fmt.Sprint("p", r.Intn(16)) // p14 and p15 are gone
			}
			// As in the product, an item that is not cold has every plan that names it in the recent history.
			if r.Intn(2) == 0 {
				it.cold = false
				for _, p := range plans {
					for _, id := range p.todos {
						if id == it.id {
							p.recent = true
						}
					}
				}
			}
			items = append(items, it)
		}
		history := func(context.Context) ([]*plan, error) {
			var recent []*plan
			for _, p := range plans {
				if p.recent {
					recent = append(recent, p)
				}
			}
			return recent, nil
		}
		naming := func(id string) (out []*plan) {
			for _, p := range plans {
				for _, todo := range p.todos {
					if todo == id && p.started {
						out = append(out, p)
						break
					}
				}
			}
			return out
		}
		for _, limit := range []int{1, 1000} { // 1: the history was cut short
			got := map[string]string{}
			err := ResolveAssignments(t.Context(), items, func(it item) string { return it.planID }, func(it item) string { return it.id },
				func(it item) bool { return it.cold }, own,
				func(context.Context, []string) (map[string]*plan, error) { return byID, nil }, history, limit,
				func(_ context.Context, ids []string) (map[string][]*plan, error) {
					out := map[string][]*plan{}
					for _, id := range ids {
						out[id] = naming(id)
					}
					return out, nil
				}, isStarted, eachTask, func(i int, p *plan, at int) {
					if got[items[i].id] != "" {
						t.Errorf("seed %d: %s visited twice", seed, items[i].id)
					}
					got[items[i].id] = fmt.Sprint(p.id, "@", at)
				})
			if err != nil {
				t.Fatal(err)
			}
			for _, it := range items {
				for _, shared := range []func(context.Context) ([]*plan, error){nil, history} {
					p, at, err := FindAssignment(t.Context(), it.id, it.planID, it.cold,
						func(p *plan) (int, bool) { return own(it, p) },
						func(_ context.Context, id string, _ bool) (*plan, error) { return byID[id], nil }, shared, limit,
						func(_ context.Context, id string) ([]*plan, error) { return naming(id), nil }, isStarted, eachTask, errAmbiguous)
					want := ""
					switch {
					case errors.Is(err, errAmbiguous):
						seen["ambiguous"]++
					case err != nil:
						t.Fatal(err)
					case p == nil:
						seen["none"]++
					default:
						want = fmt.Sprint(p.id, "@", at)
						_, settled := own(it, byID[it.planID])
						seen[map[bool]string{true: "own unnamed", false: "named"}[!settled && p.id == it.planID]]++
					}
					if got[it.id] != want {
						t.Fatalf("seed %d, limit %d, shared %v: %+v: batched %q, single %q", seed, limit, shared != nil, it, got[it.id], want)
					}
				}
			}
		}
	}
	for _, kind := range []string{"ambiguous", "none", "own unnamed", "named"} {
		if seen[kind] < 100 {
			t.Errorf("only %d %s cases: %v", seen[kind], kind, seen)
		}
	}
	// A failed read of the started plans never falls back to the item's own unnamed task.
	failed := errors.New("read failed")
	legacy := &plan{id: "p", started: true, todos: []string{""}}
	noHistory := func(context.Context) ([]*plan, error) { return nil, failed }
	it := item{id: "t", planID: "p"}
	if p, _, err := FindAssignment(t.Context(), it.id, it.planID, false, func(p *plan) (int, bool) { return own(it, p) },
		func(context.Context, string, bool) (*plan, error) { return legacy, nil }, noHistory, 1000, nil, isStarted, eachTask, errAmbiguous); p != nil || !errors.Is(err, failed) {
		t.Errorf("single lookup after a failed read = %v, %v", p, err)
	}
	if err := ResolveAssignments(t.Context(), []item{it}, func(it item) string { return it.planID }, func(it item) string { return it.id },
		func(item) bool { return false }, own, func(context.Context, []string) (map[string]*plan, error) { return map[string]*plan{"p": legacy}, nil },
		noHistory, 1000, nil, isStarted, eachTask, func(int, *plan, int) { t.Error("batched lookup used the unnamed task after a failed read") }); !errors.Is(err, failed) {
		t.Errorf("batched lookup after a failed read: %v", err)
	}
}
