package kb

import (
	"fmt"
	"testing"
	"time"
)

func TestRefreshProjectsKeepsOldestSlotAfterReuse(test *testing.T) {
	for _, limit := range []int{1, 2} {
		test.Run(fmt.Sprintf("limit=%d", limit), func(test *testing.T) {
			pace := DefaultPacing()
			start := pacingStart()
			clock := &pacingClock{now: start}
			model := &pacingModel{}
			engine := pacingEngine(test, test.TempDir(), clock, model, pace)
			dirtyPacedProject(test, engine, "unchanged", 0, start, time.Time{})
			if engine.RefreshProjects(test.Context(), 1) != 1 {
				test.Fatal("initial rewrite failed")
			}
			clock.advance(3 * pace.projectEvery)
			unchanged := mustProject(test, engine, "unchanged")
			unchanged.markDirty()
			if err := engine.Store.PutProject(unchanged); err != nil {
				test.Fatal(err)
			}
			dirtyPacedProject(test, engine, "waiting", 0, start.Add(pace.projectEvery), time.Time{})
			dirtyPacedProject(test, engine, "popular", 95, start, clock.now.Add(-pace.projectEvery))
			if limit == 2 {
				dirtyPacedProject(test, engine, "asked", 0, start, clock.now)
				asked := mustProject(test, engine, "asked")
				asked.askRewrite()
				if err := engine.Store.PutProject(asked); err != nil {
					test.Fatal(err)
				}
			}

			if got := engine.RefreshProjects(test.Context(), limit); got != limit {
				test.Fatalf("refreshed %d projects, want %d", got, limit)
			}
			if reused := mustProject(test, engine, "unchanged"); reused.Dirty || !reused.RewrittenAt.Equal(start) {
				test.Fatal("the oldest project should reuse its summary without moving its rewrite time")
			}
			if waiting := mustProject(test, engine, "waiting"); waiting.Dirty || !waiting.RewrittenAt.Equal(clock.now) {
				test.Fatal("the next overdue project missed its first rewrite")
			}
			if !mustProject(test, engine, "popular").Dirty {
				test.Fatal("a recently rewritten project displaced overdue work")
			}
			if limit == 2 && mustProject(test, engine, "asked").Dirty {
				test.Fatal("the explicit refresh did not run")
			}
			if _, calls, _, _ := model.counts(); calls != 1+limit {
				test.Fatalf("got %d calls including the initial rewrite, want %d", calls, 1+limit)
			}
		})
	}
}
