package revision

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestViewCommitPartialSkipsHistoricalWithoutDuplicatingOrEvicting(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	v, h := newTestView(now)
	book := &Book{}

	classWorking := projection.ClassOf(assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseWorking})
	classDone := projection.ClassOf(assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseDone})
	classHist := projection.HistoryClass("cold-digest")

	fpActive := [32]byte{0x11}
	fpEvicting := [32]byte{0x22}
	fpCold := [32]byte{0x33}
	evictWake := now.Add(30 * time.Minute)

	// Full snapshot folds cold history under "" while keeping active and evicting by ID.
	v.CommitSeen(h, book, v.Gen(), book.Writes(), map[string]ListedClass{
		"active":   NewListedClass(classWorking, fpActive, time.Time{}),
		"evicting": NewListedClass(classDone, fpEvicting, time.Time{}),
		"":         NewListedClass(classHist, fpCold, time.Time{}),
	}, map[string]time.Time{
		"evicting": evictWake,
	}, nil, false, false, true)

	wantFPs, _, stale := v.TaskFingerprints(book, v.Moves())
	if stale || len(wantFPs) != 3 {
		t.Fatalf("initial fingerprints = %x stale=%v, want 3 non-stale", wantFPs, stale)
	}

	// 1. Partial recheck touching active + an already-folded cold row ("cold_old") skipped by ClassifyViews.
	changed := v.CommitPartial(h, book, v.Gen(), book.Writes(),
		map[string]ListedClass{"active": NewListedClass(classWorking, fpActive, time.Time{})},
		map[string]time.Time{},
		map[string]bool{"active": true, "cold_old": true},
		map[string]bool{"cold_old": true},
		false, false)
	if changed {
		t.Fatal("unchanged partial recheck reported changed=true")
	}
	if _, dup := v.listed["cold_old"]; dup {
		t.Fatal("partial commit duplicated folded historical row cold_old in v.listed")
	}
	if got, _, stale := v.TaskFingerprints(book, v.Moves()); stale || !slices.Equal(got, wantFPs) {
		t.Fatalf("fingerprints after cold_old partial = %x stale=%v, want %x", got, stale, wantFPs)
	}

	// 2. Active-to-cold eviction between full reads: evicting became historical and was skipped.
	// CommitPartial must retain v.listed["evicting"] (so its fingerprint does not disappear) and drop its old wake.
	changed = v.CommitPartial(h, book, v.Gen(), book.Writes(),
		map[string]ListedClass{"active": NewListedClass(classWorking, fpActive, time.Time{})},
		map[string]time.Time{},
		map[string]bool{"active": true, "evicting": true},
		map[string]bool{"evicting": true},
		false, false)
	if changed {
		t.Fatal("active-to-cold partial recheck unexpectedly reported changed=true")
	}
	if _, ok := v.listed["evicting"]; !ok {
		t.Fatal("CommitPartial evicted active-to-cold row from v.listed before next full snapshot")
	}
	if _, hasWake := v.next["evicting"]; hasWake {
		t.Fatal("CommitPartial kept stale wake clock for row that became historical")
	}
	if got, _, stale := v.TaskFingerprints(book, v.Moves()); stale || !slices.Equal(got, wantFPs) {
		t.Fatalf("fingerprints after active-to-cold partial = %x stale=%v, want %x", got, stale, wantFPs)
	}
}

func TestViewCommitPartialDoesNotPolluteUnpopulatedOrStaleListed(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	v, h := newTestView(now)
	book := &Book{}

	classWorking := projection.ClassOf(assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseWorking})
	classNeeds := projection.ClassOf(assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseNeedsYou})
	wake1 := now.Add(15 * time.Minute)

	// 1. Before any full-list snapshot (v.listed == nil), CommitPartial updates v.told and v.next without populating v.listed.
	if changed := v.CommitPartial(h, book, v.Gen(), book.Writes(),
		map[string]ListedClass{"a": NewListedClass(classWorking, [32]byte{1}, time.Time{})},
		map[string]time.Time{"a": wake1},
		map[string]bool{"a": true}, nil, false, false); changed {
		t.Fatal("first partial commit before Run reported changed=true")
	}
	if v.listed != nil {
		t.Fatalf("CommitPartial before first full snapshot populated v.listed: %+v", v.listed)
	}
	if _, _, stale := v.TaskFingerprints(book, v.Moves()); !stale {
		t.Fatal("TaskFingerprints must remain stale when no full snapshot has been committed")
	}
	if !v.next["a"].Equal(wake1) || v.told["a"] != classWorking {
		t.Fatalf("v.told=%+v v.next=%+v, want a tracked", v.told, v.next)
	}

	// 2. Full snapshot at writes=0 with folded history key "", then a DB write + push invalidates listedWrites.
	v.CommitSeen(h, book, v.Gen(), book.Writes(), map[string]ListedClass{
		"a": NewListedClass(classWorking, [32]byte{1}, time.Time{}),
		"":  NewListedClass(projection.HistoryClass("hist-v0"), [32]byte{9}, time.Time{}),
	}, nil, nil, false, false, true)

	book.Changed()
	v.Pushed(h)

	if _, _, stale := v.TaskFingerprints(book, v.Moves()); !stale {
		t.Fatal("TaskFingerprints must be stale after book.Changed() before a new full snapshot")
	}

	// Partial commit for a newly created or reopened active task at writes=1 must NOT mutate old v.listed,
	// while still tracking v.told and v.next.
	wake2 := now.Add(20 * time.Minute)
	v.CommitPartial(h, book, v.Gen(), book.Writes(),
		map[string]ListedClass{"reopened": NewListedClass(classWorking, [32]byte{2}, time.Time{})},
		map[string]time.Time{"reopened": wake2},
		map[string]bool{"reopened": true}, nil, false, false)

	if _, polluted := v.listed["reopened"]; polluted {
		t.Fatal("CommitPartial after book.Changed() mixed new write-generation row into stale v.listed")
	}
	if _, ok := v.listed[""]; !ok {
		t.Fatal("stale v.listed lost previous history entry unexpectedly")
	}
	if v.told["reopened"] != classWorking || !v.next["reopened"].Equal(wake2) {
		t.Fatalf("reopened row not tracked in v.told/v.next: told=%+v next=%+v", v.told, v.next)
	}
	// A subsequent state transition on the reopened row is still detected via v.told.
	if changed := v.CommitPartial(h, book, v.Gen(), book.Writes(),
		map[string]ListedClass{"reopened": NewListedClass(classNeeds, [32]byte{3}, time.Time{})},
		map[string]time.Time{},
		map[string]bool{"reopened": true}, nil, false, false); !changed {
		t.Fatal("subsequent transition on reopened row after book.Changed()+Pushed() was not detected")
	}
}

func TestViewSeedStartupViewsColdStartPostWriteAndFence(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	v, h := newTestView(now)
	h.loaded = true
	book := &Book{}

	classJustFinished := projection.ClassOf(assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseDone, Section: assistantwire.TodoListSectionJustFinished})
	classDone := projection.ClassOf(assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseDone, Section: assistantwire.TodoListSectionDone})
	classParentFull := projection.ClassOf(assistantwire.TodoSummary{
		Phase: assistantwire.TodoPhaseWorking,
		Steps: &assistantwire.TodoStepCount{Done: 2, Total: 3},
	})
	classParentLight := projection.ClassOf(assistantwire.TodoSummary{
		Phase: assistantwire.TodoPhaseWorking,
		Steps: &assistantwire.TodoStepCount{Done: 0, Total: 1},
	})
	wakeAt := now.Add(10 * time.Minute)

	// 1. Stale/failed calls are rejected by fence.
	v.SeedStartupViews(h, book, v.Gen()+1, book.Writes(), map[string]ListedClass{"a": NewListedClass(classJustFinished, [32]byte{1}, time.Time{})}, map[string]time.Time{"a": wakeAt}, false, false)
	v.SeedStartupViews(h, book, v.Gen(), book.Writes()+1, map[string]ListedClass{"a": NewListedClass(classJustFinished, [32]byte{1}, time.Time{})}, map[string]time.Time{"a": wakeAt}, false, false)
	v.SeedStartupViews(h, book, v.Gen(), book.Writes(), map[string]ListedClass{"a": NewListedClass(classJustFinished, [32]byte{1}, time.Time{})}, map[string]time.Time{"a": wakeAt}, true, false)
	v.SeedStartupViews(h, book, v.Gen(), book.Writes(), map[string]ListedClass{"a": NewListedClass(classJustFinished, [32]byte{1}, time.Time{})}, map[string]time.Time{"a": wakeAt}, false, true)
	if v.told != nil || v.next != nil || v.listed != nil || !v.wakeAt.IsZero() {
		t.Fatalf("fenced SeedStartupViews mutated view: told=%+v next=%+v listed=%+v wakeAt=%v", v.told, v.next, v.listed, v.wakeAt)
	}

	// 2. Cold start (v.listed == nil): seeds v.told and v.next and arms wake without populating v.listed.
	v.SeedStartupViews(h, book, v.Gen(), book.Writes(),
		map[string]ListedClass{"a": NewListedClass(classJustFinished, [32]byte{1}, time.Time{})},
		map[string]time.Time{"a": wakeAt}, false, false)
	if v.listed != nil {
		t.Fatal("SeedStartupViews must never populate v.listed")
	}
	if v.told["a"] != classJustFinished || !v.next["a"].Equal(wakeAt) || !v.wakeAt.Equal(wakeAt) {
		t.Fatalf("cold-start seed failed: told=%+v next=%+v wakeAt=%v", v.told, v.next, v.wakeAt)
	}
	// When ViewWake fires at wakeAt, CommitPartial detects the transition against seeded v.told.
	if changed := v.CommitPartial(h, book, v.Gen(), book.Writes(),
		map[string]ListedClass{"a": NewListedClass(classDone, [32]byte{2}, time.Time{})},
		map[string]time.Time{},
		map[string]bool{"a": true}, nil, false, false); !changed {
		t.Fatal("CommitPartial after cold-start SeedStartupViews did not detect time-based transition")
	}

	// 3. Once a full snapshot exists for writes, SeedStartupViews is a strict no-op (must not overwrite parent's full class).
	v.CommitSeen(h, book, v.Gen(), book.Writes(), map[string]ListedClass{
		"parent": NewListedClass(classParentFull, [32]byte{4}, time.Time{}),
		"":       NewListedClass(projection.HistoryClass("cold-children"), [32]byte{5}, time.Time{}),
	}, map[string]time.Time{}, nil, false, false, true)
	v.SeedStartupViews(h, book, v.Gen(), book.Writes(),
		map[string]ListedClass{"parent": NewListedClass(classParentLight, [32]byte{6}, time.Time{})},
		map[string]time.Time{"parent": now.Add(5 * time.Minute)}, false, false)
	if v.told["parent"] != classParentFull {
		t.Fatalf("SeedStartupViews overwrote full snapshot v.told[parent]: got %+v, want %+v", v.told["parent"], classParentFull)
	}
	if _, ok := v.next["parent"]; ok {
		t.Fatal("SeedStartupViews modified v.next even though full snapshot exists for writes")
	}

	// 4. After book.Changed() + Pushed(), previous-generation v.listed[""] still exists but listedWrites != writes.
	// SeedStartupViews must track newly created/reopened active tasks in v.told and v.next without touching v.listed.
	book.Changed()
	v.Pushed(h)
	reopenWake := now.Add(30 * time.Minute)
	v.SeedStartupViews(h, book, v.Gen(), book.Writes(),
		map[string]ListedClass{
			"new_task":      NewListedClass(classJustFinished, [32]byte{7}, time.Time{}),
			"reopened_cold": NewListedClass(classJustFinished, [32]byte{8}, time.Time{}),
		},
		map[string]time.Time{
			"new_task":      reopenWake,
			"reopened_cold": reopenWake,
		}, false, false)
	if _, polluted := v.listed["new_task"]; polluted {
		t.Fatal("SeedStartupViews mutated stale v.listed after book.Changed()")
	}
	if v.told["new_task"] != classJustFinished || v.told["reopened_cold"] != classJustFinished {
		t.Fatalf("post-write SeedStartupViews missed active rows in v.told: %+v", v.told)
	}
	if !v.next["new_task"].Equal(reopenWake) || !v.next["reopened_cold"].Equal(reopenWake) || !v.wakeAt.Equal(reopenWake) {
		t.Fatalf("post-write SeedStartupViews missed wake clocks: next=%+v wakeAt=%v", v.next, v.wakeAt)
	}
}

// Regression for staggered time-based wakes with no client reread between pushes:
// full read of A (10m) and B (20m) -> A wakes and pushes (Pushed clears v.told while keeping B's wake)
// -> optional background SeedStartupViews -> B wakes and MUST still report changed=true without
// overwriting full-snapshot classes (e.g. parent with cold children).
func TestViewStaggeredWakesAfterPushDoNotDropSecondPush(t *testing.T) {
	classJustFinished := projection.ClassOf(assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseDone, Section: assistantwire.TodoListSectionJustFinished})
	classDone := projection.ClassOf(assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseDone, Section: assistantwire.TodoListSectionDone})
	classParentFull := projection.ClassOf(assistantwire.TodoSummary{
		Phase: assistantwire.TodoPhaseWorking,
		Steps: &assistantwire.TodoStepCount{Done: 2, Total: 3},
	})
	classParentLight := projection.ClassOf(assistantwire.TodoSummary{
		Phase: assistantwire.TodoPhaseWorking,
		Steps: &assistantwire.TodoStepCount{Done: 0, Total: 1},
	})

	for _, runRecount := range []bool{true, false} {
		name := "without_recount"
		if runRecount {
			name = "with_recount"
		}
		t.Run(name, func(t *testing.T) {
			now := time.Unix(1_800_000_000, 0).UTC()
			v, h := newTestView(now)
			h.loaded = true
			book := &Book{}

			wakeA := now.Add(10 * time.Minute)
			wakeB := now.Add(20 * time.Minute)
			v.CommitSeen(h, book, v.Gen(), book.Writes(), map[string]ListedClass{
				"a":      NewListedClass(classJustFinished, [32]byte{1}, time.Time{}),
				"b":      NewListedClass(classJustFinished, [32]byte{2}, time.Time{}),
				"parent": NewListedClass(classParentFull, [32]byte{3}, time.Time{}),
			}, map[string]time.Time{
				"a": wakeA,
				"b": wakeB,
			}, nil, false, false, true)

			// 1. A expires at +10m: partial commit detects change, updates v.listed["a"], and push clears v.told.
			if changed := v.CommitPartial(h, book, v.Gen(), book.Writes(),
				map[string]ListedClass{"a": NewListedClass(classDone, [32]byte{11}, time.Time{})},
				map[string]time.Time{},
				map[string]bool{"a": true}, nil, false, false); !changed {
				t.Fatal("first staggered wake (A) did not report changed=true")
			}
			v.Pushed(h)
			if !v.next["b"].Equal(wakeB) {
				t.Fatalf("Pushed dropped B's wake clock: next=%+v", v.next)
			}

			// 2. No client reread; optional background recount runs SeedStartupViews with light parent class.
			if runRecount {
				v.SeedStartupViews(h, book, v.Gen(), book.Writes(),
					map[string]ListedClass{
						"a":      NewListedClass(classDone, [32]byte{11}, time.Time{}),
						"b":      NewListedClass(classJustFinished, [32]byte{2}, time.Time{}),
						"parent": NewListedClass(classParentLight, [32]byte{99}, time.Time{}),
					},
					map[string]time.Time{"b": wakeB}, false, false)
				if v.told["parent"] != classParentFull {
					t.Fatalf("SeedStartupViews corrupted full-snapshot v.told[parent]: got %+v, want %+v", v.told["parent"], classParentFull)
				}
				if v.listed["parent"].task != ([32]byte{3}) {
					t.Fatalf("SeedStartupViews altered v.listed[parent] fingerprint: got %x", v.listed["parent"].task)
				}
			}

			// 3. B expires at +20m: partial commit MUST still detect JustFinished -> Done and report changed=true.
			if changed := v.CommitPartial(h, book, v.Gen(), book.Writes(),
				map[string]ListedClass{"b": NewListedClass(classDone, [32]byte{22}, time.Time{})},
				map[string]time.Time{},
				map[string]bool{"b": true}, nil, false, false); !changed {
				t.Fatal("second staggered wake (B) after push without client reread missed changed=true")
			}
		})
	}
}

// If background SeedStartupViews runs at gen == 0 before the first full list read after Run starts,
// the first full CommitSeen must still report changed=true once so connected clients get the startup push.
func TestViewSeedStartupViewsPreservesFirstStartTellAtGenZero(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	v, h := newTestView(now)
	h.running = true
	h.loaded = true
	book := &Book{}

	classWorking := projection.ClassOf(assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseWorking})
	listed := map[string]ListedClass{"a": NewListedClass(classWorking, [32]byte{1}, time.Time{})}

	v.SeedStartupViews(h, book, v.Gen(), book.Writes(), listed, nil, false, false)
	if v.listed != nil {
		t.Fatal("SeedStartupViews populated v.listed on cold start")
	}

	if changed := v.CommitSeen(h, book, v.Gen(), book.Writes(), listed, nil, nil, false, false, false); !changed {
		t.Fatal("first full CommitSeen at gen==0 after SeedStartupViews must still report changed=true")
	}
	if changed := v.CommitSeen(h, book, v.Gen(), book.Writes(), listed, nil, nil, false, false, false); changed {
		t.Fatal("second full CommitSeen at gen==0 must not repeat the startup tell")
	}
}

func TestViewCommitDispatchesModes(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	v, h := newTestView(now)
	h.loaded = true
	book := &Book{}

	classWorking := projection.ClassOf(assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseWorking})
	classDone := projection.ClassOf(assistantwire.TodoSummary{Phase: assistantwire.TodoPhaseDone})
	classHist := projection.HistoryClass("cold")

	// 1. seedOnly=true initializes v.told and v.next without populating v.listed or returning changed.
	wakeAt := now.Add(5 * time.Minute)
	if changed := v.Commit(h, book, v.Gen(), book.Writes(),
		map[string]ListedClass{"a": NewListedClass(classWorking, [32]byte{1}, time.Time{})},
		map[string]time.Time{"a": wakeAt}, nil, nil, false, false, false, true); changed {
		t.Fatal("Commit(seedOnly=true) unexpectedly reported changed=true")
	}
	if v.listed != nil || !v.next["a"].Equal(wakeAt) {
		t.Fatalf("Commit(seedOnly=true) state: listed=%+v next=%+v", v.listed, v.next)
	}

	// 2. Full commit with moves populates v.listed and records listedMoves.
	v.MarkMachine(h, "mac")
	moves := v.Moves()
	v.Commit(h, book, v.Gen(), book.Writes(),
		map[string]ListedClass{
			"a": NewListedClass(classWorking, [32]byte{1}, time.Time{}),
			"":  NewListedClass(classHist, [32]byte{2}, time.Time{}),
		},
		nil, nil, nil, false, false, true, false, moves)
	if _, _, stale := v.TaskFingerprints(book, 0); stale {
		t.Fatal("Commit(full, moves) did not record fresh listedMoves")
	}

	// 3. Partial commit skips historical rows and updates active rows.
	if changed := v.Commit(h, book, v.Gen(), book.Writes(),
		map[string]ListedClass{"a": NewListedClass(classDone, [32]byte{3}, time.Time{})},
		nil, map[string]bool{"a": true, "cold": true}, map[string]bool{"cold": true}, false, false, true, false); !changed {
		t.Fatal("Commit(partial) missed active transition")
	}
	if _, dup := v.listed["cold"]; dup {
		t.Fatal("Commit(partial) inserted skipped historical row into v.listed")
	}
}
