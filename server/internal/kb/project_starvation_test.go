package kb

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// dirtyPacedProject puts a dirty project with the given relevance and rewrite history into e's store.
func dirtyPacedProject(t *testing.T, e *Engine, slug string, relevance int, created, rewritten time.Time) {
	t.Helper()
	p := &Project{Slug: slug, Name: "Project " + slug, Kind: "long", Status: "active", Dirty: true,
		Created: created, Updated: created, RewrittenAt: rewritten, Tagging: Tagging{Relevance: relevance}}
	if err := e.Store.putEntity(KindProject, slug, p, &p.Tagging, false); err != nil {
		t.Fatal(err)
	}
}

// A project never rewritten (relevance 0: the first score is written by the rewrite itself) gets its first rewrite
// in bounded time even while higher-relevance projects come due again every cooldown, instead of starving behind
// them forever.
func TestRefreshProjectsNeverRewrittenNotStarved(t *testing.T) {
	for _, maxCalls := range []int{1, 3} {
		t.Run(fmt.Sprintf("max=%d", maxCalls), func(t *testing.T) {
			ctx := context.Background()
			clock := &pacingClock{now: pacingStart().Add(9 * time.Hour)}
			m := &pacingModel{}
			e := pacingEngine(t, t.TempDir(), clock, m, DefaultPacing())
			every := DefaultPacing().projectEvery
			start := clock.now
			hot := make([]string, maxCalls)
			for i := range maxCalls {
				hot[i] = fmt.Sprintf("high-%d", i)
				dirtyPacedProject(t, e, hot[i], 90-i, start.Add(-30*24*time.Hour), start.Add(-every))
			}
			dirtyPacedProject(t, e, "fresh", 0, start, time.Time{})

			rewrote := false
			for round := range 4 {
				clock.now = start.Add(time.Duration(round) * every)
				e.RefreshProjects(ctx, maxCalls)
				if p := mustProject(t, e, "fresh"); !p.RewrittenAt.IsZero() {
					rewrote = true
					break
				}
				for _, slug := range hot {
					markNews(t, e, slug, fmt.Sprintf("hot update round %d", round))
				}
			}
			if !rewrote {
				t.Fatal("the never-rewritten project starved behind higher-relevance projects")
			}
			if p := mustProject(t, e, "fresh"); p.Dirty {
				t.Fatal("the never-rewritten project was not settled by its first rewrite")
			}
		})
	}
}

// A lower-relevance project does not wait forever behind a higher-relevance one that comes due every cooldown: once it
// has waited past the cooldown by a multiple of it, it is rewritten.
func TestRefreshProjectsLongWaitingNotStarved(t *testing.T) {
	ctx := context.Background()
	clock := &pacingClock{now: pacingStart().Add(9 * time.Hour)}
	m := &pacingModel{}
	e := pacingEngine(t, t.TempDir(), clock, m, DefaultPacing())
	every := DefaultPacing().projectEvery
	start := clock.now
	dirtyPacedProject(t, e, "high", 90, start.Add(-30*24*time.Hour), start.Add(-every))
	dirtyPacedProject(t, e, "low", 10, start.Add(-30*24*time.Hour), start.Add(-every))

	rewrote := ""
	for round := range 3 {
		clock.now = start.Add(time.Duration(round) * every)
		e.RefreshProjects(ctx, 1)
		if p := mustProject(t, e, "low"); !p.Dirty {
			rewrote = "low"
			break
		}
		// The high-relevance project gets news and comes due again at every round, as it does in a busy knowledge base.
		markNews(t, e, "high", fmt.Sprintf("hot update round %d", round))
	}
	if rewrote != "low" {
		t.Fatal("the lower-relevance project starved behind the higher-relevance one")
	}
}

// Without starvation, a round still picks the higher-relevance project first, and an explicit refresh still goes
// ahead of everything.
func TestRefreshProjectsKeepsRelevanceOrderAndAskedFirst(t *testing.T) {
	ctx := context.Background()
	clock := &pacingClock{now: pacingStart().Add(9 * time.Hour)}
	m := &pacingModel{}
	e := pacingEngine(t, t.TempDir(), clock, m, DefaultPacing())
	now := clock.now
	due := now.Add(-DefaultPacing().projectEvery)
	dirtyPacedProject(t, e, "low", 10, now.Add(-30*24*time.Hour), due)
	dirtyPacedProject(t, e, "high", 90, now.Add(-30*24*time.Hour), due)
	if n := e.RefreshProjects(ctx, 1); n != 1 {
		t.Fatalf("RefreshProjects = %d, want 1", n)
	}
	if p := mustProject(t, e, "high"); p.Dirty {
		t.Fatal("a higher-relevance project did not go before a lower-relevance one")
	}

	// An explicit refresh goes first even with a starved project waiting.
	dirtyPacedProject(t, e, "never", 0, now.Add(-30*24*time.Hour), time.Time{})
	asked := mustProject(t, e, "low")
	asked.askRewrite()
	if err := e.Store.PutProject(asked); err != nil {
		t.Fatal(err)
	}
	clock.now = now.Add(time.Minute)
	if n := e.RefreshProjects(ctx, 1); n != 1 {
		t.Fatalf("RefreshProjects = %d, want 1", n)
	}
	if p := mustProject(t, e, "low"); p.Dirty || p.RefreshAsked {
		t.Fatal("the explicit refresh did not go first")
	}
	if p := mustProject(t, e, "never"); !p.Dirty {
		t.Fatal("the never-rewritten project was rewritten before the explicit refresh")
	}
}

// Ties go deterministically by the oldest rewrite and then the slug, so the same set of projects always takes the
// same order.
func TestRefreshProjectsOrderIsDeterministic(t *testing.T) {
	ctx := context.Background()
	clock := &pacingClock{now: pacingStart().Add(9 * time.Hour)}
	m := &pacingModel{}
	e := pacingEngine(t, t.TempDir(), clock, m, DefaultPacing())
	now := clock.now
	due := now.Add(-DefaultPacing().projectEvery)
	for _, slug := range []string{"c", "a", "b"} {
		dirtyPacedProject(t, e, slug, 50, now.Add(-30*24*time.Hour), due)
	}
	if n := e.RefreshProjects(ctx, 1); n != 1 {
		t.Fatalf("RefreshProjects = %d, want 1", n)
	}
	if p := mustProject(t, e, "a"); p.Dirty {
		t.Fatal("ties were not broken by slug")
	}
}

// A project locked as a whole (Locked: true, so applyTags keeps its relevance at 0) still gets rewritten once it has
// waited projectStarveAfter cooldowns, instead of starving behind higher-relevance projects forever.
func TestRefreshProjectsLockedZeroRelevanceNotStarved(t *testing.T) {
	ctx := context.Background()
	clock := &pacingClock{now: pacingStart().Add(9 * time.Hour)}
	m := &pacingModel{}
	e := pacingEngine(t, t.TempDir(), clock, m, DefaultPacing())
	every := DefaultPacing().projectEvery
	start := clock.now
	dirtyPacedProject(t, e, "high", 90, start.Add(-30*24*time.Hour), start.Add(-every))
	locked := &Project{Slug: "locked", Name: "Project locked", Kind: "long", Status: "active", Dirty: true,
		Created: start.Add(-30 * 24 * time.Hour), Updated: start.Add(-30 * 24 * time.Hour), RewrittenAt: start.Add(-every),
		Tagging: Tagging{Relevance: 0, Locked: true}}
	if err := e.Store.putEntity(KindProject, "locked", locked, &locked.Tagging, false); err != nil {
		t.Fatal(err)
	}

	rewrote := ""
	for round := range 4 {
		clock.now = start.Add(time.Duration(round) * every)
		e.RefreshProjects(ctx, 1)
		if p := mustProject(t, e, "locked"); !p.Dirty {
			rewrote = "locked"
			if !p.Tagging.Locked || p.Tagging.Relevance != 0 {
				t.Fatalf("the locked project's tagging changed: locked %v, relevance %d", p.Tagging.Locked, p.Tagging.Relevance)
			}
			break
		}
		markNews(t, e, "high", fmt.Sprintf("hot update round %d", round))
	}
	if rewrote != "locked" {
		t.Fatal("the locked zero-relevance project starved behind the higher-relevance one")
	}
}

// With no pacing configured (projectEvery 0), projects are always due, and starvation still counts cooldowns of the
// default projectEvery: a never-rewritten project goes ahead of a higher-relevance one that has only just come due.
func TestRefreshProjectsZeroPacingNotStarved(t *testing.T) {
	ctx := context.Background()
	clock := &pacingClock{now: pacingStart().Add(9 * time.Hour)}
	m := &pacingModel{}
	e := pacingEngine(t, t.TempDir(), clock, m, Pacing{})
	now := clock.now
	dirtyPacedProject(t, e, "high", 90, now.Add(-30*24*time.Hour), now.Add(-defaultProjectEvery))
	dirtyPacedProject(t, e, "never", 0, now.Add(-30*24*time.Hour), time.Time{})
	if n := e.RefreshProjects(ctx, 1); n != 1 {
		t.Fatalf("RefreshProjects = %d, want 1", n)
	}
	if p := mustProject(t, e, "never"); p.Dirty {
		t.Fatal("with zero pacing the never-rewritten project did not go before the higher-relevance one")
	}
}

// A rewrite time ahead of now (the clock went back) is not a starved project: it does not go ahead of a
// higher-relevance project that has only just come due.
func TestRefreshProjectsFutureRewriteNotStarved(t *testing.T) {
	ctx := context.Background()
	clock := &pacingClock{now: pacingStart().Add(9 * time.Hour)}
	m := &pacingModel{}
	e := pacingEngine(t, t.TempDir(), clock, m, DefaultPacing())
	now := clock.now
	every := DefaultPacing().projectEvery
	dirtyPacedProject(t, e, "low", 10, now.Add(-30*24*time.Hour), now.Add(every))
	dirtyPacedProject(t, e, "high", 90, now.Add(-30*24*time.Hour), now.Add(-every))
	if projectStarved(mustProject(t, e, "low"), now, every) {
		t.Fatal("a project rewritten after now was taken as starved")
	}
	if n := e.RefreshProjects(ctx, 1); n != 1 {
		t.Fatalf("RefreshProjects = %d, want 1", n)
	}
	if p := mustProject(t, e, "high"); p.Dirty {
		t.Fatal("a future rewrite time let the lower-relevance project go ahead of the higher-relevance one")
	}
}

// Starved projects drain in order of how long they have waited (projectWaitStart, oldest first), not by relevance, so
// a more recent starved project cannot starve an older one a second time.
func TestRefreshProjectsStarvedDrainOldestWaitFirst(t *testing.T) {
	ctx := context.Background()
	clock := &pacingClock{now: pacingStart().Add(9 * time.Hour)}
	m := &pacingModel{}
	e := pacingEngine(t, t.TempDir(), clock, m, DefaultPacing())
	now := clock.now
	every := DefaultPacing().projectEvery
	dirtyPacedProject(t, e, "older", 10, now.Add(-30*24*time.Hour), now.Add(-5*every))
	dirtyPacedProject(t, e, "newer", 90, now.Add(-30*24*time.Hour), now.Add(-3*every))
	dirtyPacedProject(t, e, "fresh", 95, now.Add(-30*24*time.Hour), now.Add(-every))
	for _, want := range []string{"older", "newer"} {
		if n := e.RefreshProjects(ctx, 1); n != 1 {
			t.Fatalf("RefreshProjects = %d, want 1", n)
		}
		if p := mustProject(t, e, want); p.Dirty {
			t.Fatalf("starved project %s did not go first", want)
		}
	}
	if p := mustProject(t, e, "fresh"); !p.Dirty {
		t.Fatal("a project that has only just come due was rewritten before starved ones")
	}
}

// With no rewrite time, a project waits from its creation, or from its update when creation is missing. A project
// with no recorded time at all is starved at once and goes ahead of timed starved projects.
func TestRefreshProjectsMissingTimeStarvation(t *testing.T) {
	now := pacingStart().Add(9 * time.Hour)
	every := DefaultPacing().projectEvery
	updated := now.Add(-2 * every)
	p := &Project{Slug: "no-created", RewrittenAt: time.Time{}, Created: time.Time{}, Updated: updated}
	if projectStarved(p, now.Add(-time.Minute), every) {
		t.Fatal("a project waiting from its update was starved before projectStarveAfter cooldowns")
	}
	if !projectStarved(p, now, every) {
		t.Fatal("a project waiting projectStarveAfter cooldowns from its update was not starved")
	}
	untimed := &Project{Slug: "untimed", Name: "Project untimed", Kind: "long", Status: "active", Dirty: true}
	if !projectStarved(untimed, now, every) {
		t.Fatal("a project with no recorded time at all was not starved at once")
	}

	ctx := context.Background()
	clock := &pacingClock{now: now}
	m := &pacingModel{}
	e := pacingEngine(t, t.TempDir(), clock, m, DefaultPacing())
	dirtyPacedProject(t, e, "timed", 90, now.Add(-30*24*time.Hour), now.Add(-5*every))
	if err := e.Store.putEntity(KindProject, "untimed", untimed, &untimed.Tagging, false); err != nil {
		t.Fatal(err)
	}
	if !projectWaitStart(mustProject(t, e, "untimed")).IsZero() {
		t.Fatal("the stored untimed project did not read back with all times zero")
	}
	if n := e.RefreshProjects(ctx, 1); n != 1 {
		t.Fatalf("RefreshProjects = %d, want 1", n)
	}
	if p := mustProject(t, e, "untimed"); p.Dirty {
		t.Fatal("a project with no recorded time did not go before a timed starved project")
	}
}

// projectRefreshBefore is a strict weak order: irreflexive, asymmetric and transitive over representative projects.
// Without starvation, ties go by the oldest rewrite, then creation, then slug.
func TestProjectRefreshBeforeStrictWeakOrder(t *testing.T) {
	now := pacingStart().Add(9 * time.Hour)
	every := DefaultPacing().projectEvery
	due := now.Add(-every)
	past := now.Add(-30 * 24 * time.Hour)
	asked := &Project{Slug: "asked", RefreshAsked: true, Relevance: 10, RewrittenAt: due, Created: past}
	projects := []*Project{
		asked,
		{Slug: "starved-low", Relevance: 10, RewrittenAt: now.Add(-5 * every), Created: past},
		{Slug: "starved-high", Relevance: 90, RewrittenAt: now.Add(-3 * every), Created: past},
		{Slug: "starved-untimed"},
		{Slug: "future", Relevance: 10, RewrittenAt: now.Add(every), Created: past},
		{Slug: "due-high", Relevance: 90, RewrittenAt: due, Created: past},
		{Slug: "due-low", Relevance: 10, RewrittenAt: due, Created: past},
		{Slug: "tie-older-rewrite", Relevance: 50, RewrittenAt: now.Add(-3 * every / 2), Created: past},
		{Slug: "tie-newer-rewrite", Relevance: 50, RewrittenAt: now.Add(-every), Created: past},
		{Slug: "tie-older-created", Relevance: 50, RewrittenAt: now.Add(-every / 2), Created: past.Add(-24 * time.Hour)},
		{Slug: "tie-newer-created", Relevance: 50, RewrittenAt: now.Add(-every / 2), Created: past},
		{Slug: "tie-slug-b", Relevance: 50, RewrittenAt: now.Add(-every / 2), Created: past},
	}
	less := func(a, b *Project) bool { return projectRefreshBefore(a, b, now, every) }
	for i, a := range projects {
		if less(a, a) {
			t.Fatalf("%s compares less than itself", a.Slug)
		}
		for j, b := range projects {
			if i == j {
				continue
			}
			if less(a, b) && less(b, a) {
				t.Fatalf("%s and %s each compare less than the other", a.Slug, b.Slug)
			}
		}
	}
	for _, a := range projects {
		for _, b := range projects {
			if !less(a, b) {
				continue
			}
			for _, c := range projects {
				if less(b, c) && !less(a, c) {
					t.Fatalf("not transitive: %s < %s < %s but not %s < %s", a.Slug, b.Slug, c.Slug, a.Slug, c.Slug)
				}
			}
		}
	}
	// Ties among non-starved projects of the same relevance: rewrite time, then creation, then slug.
	for _, pair := range [][2]string{
		{"tie-older-rewrite", "tie-newer-rewrite"},
		{"tie-older-created", "tie-newer-created"},
		{"tie-newer-created", "tie-slug-b"},
	} {
		a, b := projectBySlug(t, projects, pair[0]), projectBySlug(t, projects, pair[1])
		if projectStarved(a, now, every) || projectStarved(b, now, every) {
			t.Fatalf("tie-breaker pair %s, %s is not non-starved", a.Slug, b.Slug)
		}
		if !less(a, b) || less(b, a) {
			t.Fatalf("tie-breaker did not put %s before %s", a.Slug, b.Slug)
		}
	}
}

func projectBySlug(t *testing.T, projects []*Project, slug string) *Project {
	t.Helper()
	for _, p := range projects {
		if p.Slug == slug {
			return p
		}
	}
	t.Fatalf("no project %s", slug)
	return nil
}
