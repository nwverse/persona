package main

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func servedPublishState(n int, marker string) *store.State {
	st := &store.State{
		Entries:    make(map[string]*entry.Entry, n+3),
		ActiveDays: []string{"2026-12-23", "2026-12-24"},
	}
	facets := []entry.Facet{entry.Interaction, entry.Workflow, entry.Judgement}
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("synth-garden-%02d", i)
		st.Entries[id] = &entry.Entry{
			ID: id, Facet: facets[i%len(facets)], Grain: entry.Class,
			Text:   fmt.Sprintf("%s synthetic garden rule %d: label seed jars before winter storage", marker, i),
			Status: entry.Stable, Count: 3 + n - i, Origin: entry.Behavior,
			First: "2026-12-23", Last: "2026-12-24",
			Leverage: &entry.Leverage{Reach: entry.ReachCrossProject, Horizon: entry.HorizonLasting},
		}
	}
	st.Entries["synth-library-basic"] = &entry.Entry{
		ID: "synth-library-basic", Facet: entry.Persona, Type: "role", Status: entry.Stable, Origin: entry.SelfReport,
		Text: "Maintains a synthetic public library archive", Count: 2,
		First: "2026-12-01", Last: "2026-12-24",
		Evidence: []entry.Evidence{{Source: entry.SrcAbout, Ref: "about/library", Day: "2026-12-01", Role: "user", Who: entry.WhoSelf, Quote: "Maintains a synthetic public library archive"}},
	}
	st.Entries["synth-library-detail"] = &entry.Entry{
		ID: "synth-library-detail", Facet: entry.Persona, Type: "habit", Status: entry.Stable, Origin: entry.SelfReport,
		Text: "Prefers sketching library reading-room chairs in charcoal on Sunday mornings", Count: 2,
		First: "2026-12-01", Last: "2026-12-24",
		Evidence: []entry.Evidence{{Source: entry.SrcAbout, Ref: "about/chairs", Day: "2026-12-01", Role: "user", Who: entry.WhoSelf, Quote: "Prefers sketching library reading-room chairs in charcoal"}},
	}
	return st
}

func newServedPublishApp(t *testing.T, n int) (*app, *curate.Curator, *time.Time) {
	t.Helper()
	memsrc.ClearPagePoolCache()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	a, _, c, _ := newWithdrawalTestApp(t, servedPublishState(n, "old"))
	c.OnPublish = func(*store.State) {}
	c.Now = func() time.Time { return now }
	c.Cfg.StandingProfile = memsrc.StandingProfileApplicability
	c.Cfg.ResidentBytes = memsrc.ApplicabilityMaxResidentBytes
	t.Cleanup(memsrc.ClearPagePoolCache)
	return a, c, &now
}

func publishServedState(a *app, c *curate.Curator, st *store.State) {
	c.St.Lock()
	defer c.St.Unlock()
	c.St.Replace(st)
	c.Publish()
}

func (a *app) warmMemoryPoolForSnapshot(st *store.State) {
	a.pubMu.Lock()
	s := a.servedPub.published
	dirty := s == nil || s.snap.State != st || s.version < a.servedPub.want
	a.pubMu.Unlock()
	if dirty {
		a.servedChanged(false, "test")
	}
	a.waitWarmPool()
}

func readServedPage(t *testing.T, a *app, p memsrc.Params) memsrc.Result {
	t.Helper()
	if p.Contribution == "" {
		p.Contribution = memorySourceID
	}
	if p.Limit == 0 {
		p.Limit = 50
	}
	res, _, err := a.memoryPageCtx(context.Background(), p)
	if err != nil {
		t.Fatalf("memoryPageCtx: %v", err)
	}
	return res
}

func resultIDs(res memsrc.Result) map[string]bool {
	out := make(map[string]bool, len(res.Entries))
	for _, e := range res.Entries {
		out[e.ID] = true
	}
	return out
}

type servedScene struct {
	name string
	p    memsrc.Params
}

func servedScenes() []servedScene {
	return []servedScene{
		{name: "main", p: memsrc.Params{ResidentBytes: 32768, NonMainEntityRecallVerified: false}},
		{name: "supervisor", p: memsrc.Params{ResidentBytes: 16384, NonMainEntityRecallVerified: false, Space: "library"}},
		{name: "space", p: memsrc.Params{ResidentBytes: 32768, NonMainEntityRecallVerified: true, Space: "orchard"}},
		{name: "topic", p: memsrc.Params{ResidentBytes: 32768, NonMainEntityRecallVerified: true, Space: "orchard", TaskType: "research"}},
	}
}

func TestServedPublishFourViewsStayReadableDuringRebuild(t *testing.T) {
	a, c, _ := newServedPublishApp(t, 8)
	for _, scene := range servedScenes() {
		res := readServedPage(t, a, scene.p)
		if len(res.Entries) == 0 {
			t.Fatalf("baseline %s view is empty", scene.name)
		}
	}
	firstSet := a.publishedServed("")
	if firstSet == nil || firstSet.params.Views == nil {
		t.Fatal("baseline read did not own a per-served ViewSet")
	}
	if ids := resultIDs(readServedPage(t, a, servedScenes()[0].p)); !ids["synth-library-detail"] {
		t.Fatal("main baseline should contain the synthetic personal detail")
	}
	for _, scene := range servedScenes()[2:] {
		res := readServedPage(t, a, scene.p)
		for _, e := range res.Entries {
			if e.ID == "synth-library-detail" && e.Standing {
				t.Fatalf("%s view leaked the personal detail in its standing prefix", scene.name)
			}
		}
		if ids := resultIDs(res); !ids["synth-library-basic"] {
			t.Fatalf("%s view lost the basic identity entry", scene.name)
		}
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	var builds atomic.Int32
	restore := memsrc.SetStandingBuildHooksForTest(func() {
		builds.Add(1)
		once.Do(func() { close(entered) })
		<-release
	}, nil)
	defer restore()

	publishServedState(a, c, servedPublishState(9, "new"))
	a.servedChanged(false, "wire_places")
	select {
	case <-entered:
	case <-time.After(15 * time.Second):
		t.Fatal("background build did not start")
	}
	_, _, baseBefore := memsrc.PagePoolCacheStats()
	for i := 0; i < 4; i++ {
		for _, scene := range servedScenes() {
			res := readServedPage(t, a, scene.p)
			if len(res.Entries) == 0 {
				t.Fatalf("%s view empty during rebuild", scene.name)
			}
		}
	}
	_, _, baseAfter := memsrc.PagePoolCacheStats()
	if baseAfter != baseBefore {
		t.Fatalf("foreground rebuilt the pool during background refresh: %d -> %d", baseBefore, baseAfter)
	}
	close(release)
	a.waitWarmPool()
	if got := a.publishedServed(""); got == nil || got.snap.State == nil || len(got.st.Entries) != 11 {
		t.Fatalf("new served set was not installed: %+v", got)
	} else if got.params.Views == nil || got.params.Views == firstSet.params.Views {
		t.Fatal("new served set did not receive an independent ViewSet")
	}
	builtAtSwap := builds.Load()
	for _, scene := range servedScenes() {
		if res := readServedPage(t, a, scene.p); len(res.Entries) == 0 {
			t.Fatalf("%s view empty after swap", scene.name)
		}
	}
	if builds.Load() != builtAtSwap {
		t.Fatal("a recently read view was not prebuilt before the swap")
	}
}

func TestServedPublishInstallsBuiltSnapshotWhileBackgroundMoves(t *testing.T) {
	a, c, _ := newServedPublishApp(t, 5)
	readServedPage(t, a, memsrc.Params{})
	publishServedState(a, c, servedPublishState(6, "built"))
	entered := make(chan struct{})
	release := make(chan struct{})
	var buildCalls atomic.Int32
	restore := memsrc.SetStandingBuildHooksForTest(func() {
		if buildCalls.Add(1) == 1 {
			close(entered)
			<-release
		}
	}, nil)
	defer restore()
	a.servedChanged(false, "curate")
	<-entered
	publishServedState(a, c, servedPublishState(7, "newer-without-worker"))
	close(release)
	a.waitWarmPool()
	if got := a.publishedServed(""); got == nil || len(got.st.Entries) != 8 {
		t.Fatalf("built background snapshot was not installed: %+v", got)
	}
	a.servedChanged(false, "test")
	a.waitWarmPool()
	if got := a.publishedServed(""); got == nil || len(got.st.Entries) != 9 {
		t.Fatalf("newer snapshot did not replace the installed one: %+v", got)
	}
}

func TestServedPublishInvalidationAfterSnapshotBlocksInstall(t *testing.T) {
	a, c, _ := newServedPublishApp(t, 6)
	readServedPage(t, a, memsrc.Params{})

	next := servedPublishState(6, "removed")
	delete(next.Entries, "synth-garden-00")
	publishServedState(a, c, next)
	var fired atomic.Bool
	a.onAfterClaimsSnapshot = func() {
		if fired.CompareAndSwap(false, true) {
			a.invalidateMemoryCaches("mark_wrong")
		}
	}
	_ = readServedPage(t, a, memsrc.Params{}) // the read that started before invalidation may finish old
	a.onAfterClaimsSnapshot = nil

	ids := resultIDs(readServedPage(t, a, memsrc.Params{}))
	if ids["synth-garden-00"] {
		t.Fatal("read started after invalidation returned the removed entry")
	}
	if a.publishedServed("") == nil {
		t.Fatal("post-invalidation read did not publish a fresh served set")
	}
}

func TestServedPublishInvalidationBetweenVersionAndSnapshotAndBeforeSwap(t *testing.T) {
	for _, stage := range []string{"snapshot", "swap"} {
		t.Run(stage, func(t *testing.T) {
			a, c, _ := newServedPublishApp(t, 6)
			readServedPage(t, a, memsrc.Params{})
			next := servedPublishState(6, "checkpoint-"+stage)
			delete(next.Entries, "synth-garden-02")
			publishServedState(a, c, next)
			var fired atomic.Bool
			if stage == "snapshot" {
				a.onServedCheckpoint = func(got string) {
					if got == "snapshot" && fired.CompareAndSwap(false, true) {
						a.invalidateMemoryCaches("mark_wrong")
					}
				}
				a.noteServedChange(true, "test_setup")
				_ = readServedPage(t, a, memsrc.Params{})
				a.onServedCheckpoint = nil
			} else {
				restore := memsrc.SetStandingBuildHooksForTest(nil, func() {
					if fired.CompareAndSwap(false, true) {
						a.invalidateMemoryCaches("mark_wrong")
					}
				})
				a.servedChanged(false, "test")
				a.waitWarmPool()
				restore()
			}
			a.pubMu.Lock()
			published, floor := a.servedPub.published, a.servedPub.floor
			a.pubMu.Unlock()
			if published != nil && published.version < floor {
				t.Fatalf("stale build installed after invalidation at %s", stage)
			}
			ids := resultIDs(readServedPage(t, a, memsrc.Params{}))
			if ids["synth-garden-02"] {
				t.Fatalf("read after %s invalidation returned removed entry", stage)
			}
		})
	}
}

func TestServedPublishInvalidationDuringBackgroundBuildNotInstalled(t *testing.T) {
	a, c, _ := newServedPublishApp(t, 6)
	readServedPage(t, a, memsrc.Params{})
	next := servedPublishState(6, "withdraw-during-build")
	delete(next.Entries, "synth-garden-01")
	publishServedState(a, c, next)

	entered := make(chan struct{})
	release := make(chan struct{})
	var buildCalls atomic.Int32
	restore := memsrc.SetStandingBuildHooksForTest(func() {
		if buildCalls.Add(1) == 1 {
			close(entered)
			<-release
		}
	}, nil)
	defer restore()
	a.servedChanged(false, "curate")
	<-entered
	a.invalidateMemoryCaches("mark_wrong")
	readDone := make(chan struct{})
	var ids map[string]bool
	go func() {
		defer close(readDone)
		ids = resultIDs(readServedPage(t, a, memsrc.Params{}))
	}()
	select {
	case <-readDone:
	case <-time.After(10 * time.Second):
		close(release)
		t.Fatal("post-invalidation read waited for the pre-invalidation build")
	}
	if ids["synth-garden-01"] {
		t.Fatal("post-invalidation read returned the entry removed from the new snapshot")
	}
	close(release)
	a.waitWarmPool()
	if got := a.publishedServed(""); got == nil {
		t.Fatal("post-invalidation read did not publish its fresh served inputs")
	}
}

func TestServedPublishFiveInvalidationsDuringOneReadKeepAtMostTwoBuilds(t *testing.T) {
	a, c, _ := newServedPublishApp(t, 6)
	readServedPage(t, a, memsrc.Params{})
	next := servedPublishState(6, "five-withdrawals")
	delete(next.Entries, "synth-garden-01")
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	var active, peak atomic.Int32
	a.onServedCheckpoint = func(stage string) {
		if stage != "snapshot" {
			return
		}
		cur := active.Add(1)
		for {
			old := peak.Load()
			if cur <= old || peak.CompareAndSwap(old, cur) {
				break
			}
		}
		once.Do(func() {
			close(entered)
			<-release
		})
	}
	a.onWarmMemoryPoolDone = func() { active.Add(-1) }
	publishServedState(a, c, next)
	a.servedChanged(true, "withdraw-start")
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("initial invalidation build did not start")
	}
	readDone := make(chan map[string]bool, 1)
	go func() {
		res := readServedPage(t, a, memsrc.Params{})
		readDone <- resultIDs(res)
	}()
	for i := 0; i < 5; i++ {
		a.servedChanged(true, fmt.Sprintf("withdraw-%d", i))
	}
	close(release)
	var ids map[string]bool
	select {
	case ids = <-readDone:
	case <-time.After(15 * time.Second):
		t.Fatal("read restarted indefinitely after repeated invalidations")
	}
	if ids["synth-garden-01"] {
		t.Fatal("read returned the withdrawn entry from the new snapshot")
	}
	a.waitWarmPool()
	if got := peak.Load(); got > 2 {
		t.Fatalf("concurrent served builds = %d, want at most 2", got)
	}
}

func TestServedPublishFloorRejectsStaleInstall(t *testing.T) {
	a, c, _ := newServedPublishApp(t, 6)
	readServedPage(t, a, memsrc.Params{})
	next := servedPublishState(6, "floor-stale")
	delete(next.Entries, "synth-garden-01")
	publishServedState(a, c, next)
	entered := make(chan struct{})
	release := make(chan struct{})
	var buildCalls atomic.Int32
	restore := memsrc.SetStandingBuildHooksForTest(func() {
		if buildCalls.Add(1) == 1 {
			close(entered)
			<-release
		}
	}, nil)
	defer restore()
	firstInstalled := make(chan struct{})
	releaseWorker := make(chan struct{})
	var hookOnce sync.Once
	a.onWarmMemoryPoolDone = func() {
		hookOnce.Do(func() {
			close(firstInstalled)
			<-releaseWorker
		})
	}
	a.servedChanged(false, "curate")
	<-entered
	a.invalidateMemoryCaches("mark_wrong")
	close(release)
	select {
	case <-firstInstalled:
	case <-time.After(10 * time.Second):
		t.Fatal("old build did not finish")
	}
	a.pubMu.Lock()
	published, floor := a.servedPub.published, a.servedPub.floor
	a.pubMu.Unlock()
	if published != nil && published.version < floor {
		t.Fatalf("stale version %d installed below floor %d", published.version, floor)
	}
	close(releaseWorker)
	a.waitWarmPool()
}

func TestServedPublishContinuousChangesInstallLatestAndNotifyOnce(t *testing.T) {
	a, c, _ := newServedPublishApp(t, 4)
	readServedPage(t, a, memsrc.Params{})
	var mu sync.Mutex
	var reasons []string
	a.memoryNotify.setSender(func(p memoryChangedParams) error {
		mu.Lock()
		reasons = append(reasons, p.Reason)
		mu.Unlock()
		return nil
	})
	a.memoryNotify.debounce = 5 * time.Millisecond

	entered := make(chan struct{})
	release := make(chan struct{})
	var buildCalls atomic.Int32
	restore := memsrc.SetStandingBuildHooksForTest(func() {
		if buildCalls.Add(1) == 1 {
			close(entered)
			<-release
		}
	}, nil)
	defer restore()

	publishServedState(a, c, servedPublishState(5, "middle"))
	var warmCalls atomic.Int32
	firstDone := make(chan struct{})
	var firstInstalled atomic.Bool
	a.onWarmMemoryPoolDone = func() {
		if warmCalls.Add(1) == 1 {
			if s := a.publishedServed(""); s != nil && len(s.st.Entries) == 7 {
				firstInstalled.Store(true)
			}
			close(firstDone)
		}
	}
	a.servedChanged(false, "curate")
	<-entered
	publishServedState(a, c, servedPublishState(6, "latest"))
	a.servedChanged(false, "curate")
	close(release)
	select {
	case <-firstDone:
	case <-time.After(10 * time.Second):
		t.Fatal("first built snapshot did not finish while latest change was pending")
	}
	if !firstInstalled.Load() {
		t.Fatal("first built snapshot was not installed while changes were still arriving")
	}
	a.waitWarmPool()

	s := a.publishedServed("")
	if s == nil || len(s.st.Entries) != 8 {
		t.Fatalf("latest snapshot not installed: %+v", s)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !a.memoryNotify.waitIdle(ctx) {
		t.Fatal("Hub notification did not finish")
	}
	mu.Lock()
	got := append([]string(nil), reasons...)
	mu.Unlock()
	if len(got) == 0 || got[len(got)-1] != "curate" {
		t.Fatalf("last background change did not notify Hub: %v", got)
	}
}

func TestServedPublishDayRolloverAndColdStart(t *testing.T) {
	a, _, now := newServedPublishApp(t, 5)
	if res := readServedPage(t, a, memsrc.Params{}); len(res.Entries) == 0 {
		t.Fatal("cold start returned an empty page")
	}
	first := a.publishedServed("")
	if first == nil || first.params.AsOfDay != "2026-12-25" {
		t.Fatalf("cold-start served day = %+v", first)
	}
	*now = now.Add(24 * time.Hour)
	entered := make(chan struct{})
	release := make(chan struct{})
	var buildOnce, releaseOnce sync.Once
	restore := memsrc.SetStandingBuildHooksForTest(func() {
		buildOnce.Do(func() { close(entered) })
		<-release
	}, nil)
	defer restore()
	releaseBuild := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseBuild()
	res := readServedPage(t, a, memsrc.Params{})
	if len(res.Entries) == 0 {
		t.Fatal("day rollover read was empty")
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("day rollover refresh did not start")
	}
	gen := a.memCacheGeneration()
	res = readServedPage(t, a, memsrc.Params{})
	if len(res.Entries) == 0 {
		t.Fatal("second day rollover read was empty")
	}
	if a.memCacheGeneration() != gen {
		t.Fatal("every read queued another day-change refresh")
	}
	if got := a.publishedServed(""); got != first || got.params.AsOfDay != "2026-12-25" {
		t.Fatal("day rollover swapped before the background build completed")
	}
	releaseBuild()
	a.waitWarmPool()
	if got := a.publishedServed(""); got == nil || got.params.AsOfDay != "2026-12-26" {
		t.Fatalf("day rollover did not publish the new day: %+v", got)
	}
}

func TestServedPublishDrainResumeRebuildsPendingWant(t *testing.T) {
	a, c, _ := newServedPublishApp(t, 5)
	readServedPage(t, a, memsrc.Params{})
	a.drain.phase.Store(int32(drainDraining))
	publishServedState(a, c, servedPublishState(8, "after-drain"))
	a.servedChanged(true, "drain-withdrawal")
	wantEntries := len(c.Live.Snapshot().State.Entries)
	a.pubMu.Lock()
	pending := a.servedPub.published == nil && a.servedPub.want > 0
	a.pubMu.Unlock()
	if !pending {
		t.Fatal("drain did not retain the pending invalidation version")
	}
	a.drain.phase.Store(int32(drainActive))
	a.resumePublishAfterDrain()
	a.DrainPublish()
	a.pubMu.Lock()
	s, want := a.servedPub.published, a.servedPub.want
	a.pubMu.Unlock()
	if s == nil || s.version != want || len(s.st.Entries) != wantEntries {
		t.Fatalf("resume did not build pending want: served=%+v want=%d", s, want)
	}
}

func TestServedPublishChangeAtExitIsNotLost(t *testing.T) {
	a, _, _ := newServedPublishApp(t, 5)
	readServedPage(t, a, memsrc.Params{})
	a.DrainPublish()
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	a.onPublisherExit = func() {
		once.Do(func() {
			close(entered)
			<-release
		})
	}
	a.servedChanged(false, "before-exit")
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("publisher did not reach its exit decision")
	}
	secondStarted := make(chan struct{})
	go func() {
		close(secondStarted)
		a.servedChanged(false, "at-exit")
	}()
	<-secondStarted
	close(release)
	deadline := time.Now().Add(10 * time.Second)
	for {
		a.pubMu.Lock()
		s, want, running := a.servedPub.published, a.servedPub.want, a.servedPub.running
		a.pubMu.Unlock()
		if s != nil && s.version == want && !running {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("change at exit was lost: served=%+v want=%d running=%v", s, want, running)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestServedPublishRetriesAfterBuildFailure(t *testing.T) {
	a, c, _ := newServedPublishApp(t, 4)
	readServedPage(t, a, memsrc.Params{})
	old := a.publishedServed("")
	var calls atomic.Int32
	first := make(chan struct{}, 1)
	a.onWarmBuildError = func() error {
		calls.Add(1)
		select {
		case first <- struct{}{}:
		default:
		}
		return fmt.Errorf("synthetic build failure")
	}
	publishServedState(a, c, servedPublishState(5, "retry"))
	a.servedChanged(false, "test")
	select {
	case <-first:
	case <-time.After(5 * time.Second):
		t.Fatal("background build did not start")
	}
	done := make(chan struct{})
	go func() {
		a.waitWarmPool()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("failed build immediately retried inside the same worker loop")
	}
	if calls.Load() != 1 {
		t.Fatalf("build calls before backoff = %d, want 1", calls.Load())
	}
	if got := a.publishedServed(""); got != old {
		t.Fatal("failed build replaced the published set")
	}
	a.pubMu.Lock()
	delay, pending, retryAt := a.servedPub.retryDelay, a.servedPub.build, a.servedPub.retryAt
	a.pubMu.Unlock()
	if delay < 30*time.Second || pending != nil {
		t.Fatalf("failure retry delay=%s active build=%v, want backoff and no queued immediate rebuild", delay, pending)
	}
	if wait := time.Until(retryAt); wait < 29*time.Second || wait > 31*time.Second {
		t.Fatalf("first retry scheduled in %s, want about 30s", wait)
	}
	a.onWarmBuildError = nil
	a.pubMu.Lock()
	a.servedPub.retryDelay = 0
	a.pubMu.Unlock()
}

func TestServedPublishOldSetAnswersAfterColdSegmentsDeleted(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "on")
	a, c, _ := newServedPublishApp(t, 6)
	st := c.St
	st.Lock()
	for i := 0; i < 6; i++ {
		id := fmt.Sprintf("synth-cold-%d", i)
		st.S.Entries[id] = &entry.Entry{
			ID: id, Facet: entry.Judgement, Grain: entry.Action, Status: entry.Dormant,
			Text: "Synthetic library archive note " + id, Origin: entry.Behavior,
			First: "2026-09-01", Last: "2026-09-01", Updated: "2026-09-01T00:00:00Z",
			Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/synthetic-library", Day: "2026-09-01", N: 1, Who: entry.WhoSelf, Quote: "synthetic garden quote"}},
		}
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatalf("save before retier: %v", err)
	}
	if err := st.Retier("2026-12-24"); err != nil {
		st.Unlock()
		t.Fatalf("retier: %v", err)
	}
	c.Publish()
	man := st.ColdManifest()
	st.Unlock()
	if man == nil || len(man.Segments) == 0 {
		t.Fatal("synthetic state did not produce cold segments")
	}
	readServedPage(t, a, memsrc.Params{Limit: 200})
	old := a.publishedServed("")
	if old == nil {
		t.Fatal("no served set before cold deletion")
	}
	for _, seg := range man.Segments {
		if err := os.Remove(filepath.Join(st.Dir, store.ColdDirName, seg.File)); err != nil && !os.IsNotExist(err) {
			t.Fatalf("remove old cold segment: %v", err)
		}
	}
	// A failed on-demand cold lookup degrades to nil; it must not turn into a
	// whole-page error or invalidate the already published pool.
	_ = old.st.ColdEntryByID("synth-cold-0")
	res := readServedPage(t, a, memsrc.Params{Limit: 200})
	if len(res.Entries) == 0 {
		t.Fatal("old served set returned an empty page after cold segments were deleted")
	}
	if a.publishedServed("") != old {
		t.Fatal("cold deletion unexpectedly replaced the published set")
	}
}

func TestRecallCatalogBuildsOnlyForItsOwnInputChanges(t *testing.T) {
	a, c, _ := newServedPublishApp(t, 5)
	seed := servedPublishState(5, "recall-capable")
	seed.Entries["synth-garden-00"].TaskType = "garden_sow"
	seed.Entries["synth-garden-00"].WorkflowKind = "action_flow"
	seed.Entries["synth-garden-00"].Steps = []string{"inspect the label", "record the season"}
	publishServedState(a, c, seed)
	a.DrainPublish()
	a.waitRecallIndexBuild()
	var builds atomic.Int32
	a.onRecallIndexBuildStart = func() { builds.Add(1) }
	waitForRecall := func(require bool) {
		t.Helper()
		done := a.triggerRecallIndexBuild(nil)
		if done == nil {
			if require {
				t.Fatal("recall build was not scheduled after an input change")
			}
			return
		}
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			t.Fatal("recall build did not finish")
		}
		a.waitRecallIndexBuild()
	}
	waitForRecall(false)
	waitForRecall(false)
	if done := a.triggerRecallIndexBuild(nil); done != nil {
		_, _, gen1, _ := a.currentRecallBuildVersion()
		_, _, gen2, _ := a.currentRecallBuildVersion()
		a.memCacheMu.RLock()
		storedGen, storedSnap, storedDelta := a.recallIndexBuildGen, a.recallIndexSnapSeq, a.recallIndexDeltaGen
		a.memCacheMu.RUnlock()
		snap, delta, _, _ := a.currentRecallBuildVersion()
		t.Fatalf("unchanged recall inputs scheduled another build: snap=%d/%d delta=%d/%d input=%d,%d stored=%d",
			snap, storedSnap, delta, storedDelta, gen1, gen2, storedGen)
	}
	builds.Store(0)
	for i := 0; i < 3; i++ {
		publishServedState(a, c, servedPublishState(6+i, fmt.Sprintf("recall-input-%d", i)))
		waitForRecall(true)
	}
	if got := builds.Load(); got != 3 {
		t.Fatalf("recall builds after three input changes = %d, want 3", got)
	}
	a.servedChanged(false, "wire_places")
	a.scheduleRecallIndexBuild()
	for i := 0; i < 5; i++ {
		a.scheduleRecallIndexBuild()
	}
	a.waitRecallIndexBuild()
	time.Sleep(50 * time.Millisecond)
	if got := builds.Load(); got != 3 {
		t.Fatalf("unrelated refresh or repeated scheduling rebuilt the catalog: %d", got)
	}
}

func TestRecallBuilderExitsWhileWarmIsBlockedAndNextBuildRuns(t *testing.T) {
	a, c, _ := newServedPublishApp(t, 5)
	warmEntered := make(chan struct{})
	releaseWarm := make(chan struct{})
	var warmCalls atomic.Int32
	a.onWarmBuildError = func() error {
		if warmCalls.Add(1) == 1 {
			close(warmEntered)
			<-releaseWarm
		}
		return nil
	}
	var builds atomic.Int32
	a.onRecallIndexBuildStart = func() { builds.Add(1) }
	a.scheduleRecallIndexBuild()
	a.servedChanged(false, "test")
	select {
	case <-warmEntered:
	case <-time.After(10 * time.Second):
		t.Fatal("first warm did not start")
	}
	firstDone := make(chan struct{})
	go func() {
		a.waitRecallIndexBuild()
		close(firstDone)
	}()
	select {
	case <-firstDone:
	case <-time.After(5 * time.Second):
		t.Fatal("recall builder stayed blocked behind warm")
	}

	publishServedState(a, c, servedPublishState(6, "recall-next-build"))
	done := a.triggerRecallIndexBuild(c.Live.Snapshot().State, true)
	if done == nil {
		t.Fatal("second recall build was not scheduled")
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("next recall build could not complete while first warm was blocked")
	}
	if got := builds.Load(); got < 2 {
		t.Fatalf("recall build starts = %d, want at least 2", got)
	}
	close(releaseWarm)
	a.waitWarmPool()
}

func TestServedInputsStayOnTheirOwnWireAndViewSet(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "memory_source.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	findFunc := func(name string) *ast.FuncDecl {
		var found *ast.FuncDecl
		ast.Inspect(file, func(n ast.Node) bool {
			if fn, ok := n.(*ast.FuncDecl); ok && fn.Name.Name == name {
				found = fn
			}
			return true
		})
		return found
	}
	for _, name := range []string{"servedParams", "memoryPageCtx"} {
		fn := findFunc(name)
		if fn == nil {
			t.Fatalf("%s not found", name)
		}
		ast.Inspect(fn, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if ok && (sel.Sel.Name == "wirePlaceIndexSnapshot" || sel.Sel.Name == "wireReader" ||
				sel.Sel.Name == "frozenSelfCardSurfaceWithSnapshots") {
				t.Errorf("%s reads a latest-state source %s instead of its served inputs", name, sel.Sel.Name)
			}
			return true
		})
	}
	build := findFunc("buildServedInputs")
	if build == nil {
		t.Fatal("buildServedInputs not found")
	}
	newViewSet := false
	ast.Inspect(build, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "NewViewSet" {
				newViewSet = true
			}
		}
		return true
	})
	if !newViewSet {
		t.Fatal("served input construction does not allocate its own ViewSet")
	}
}

func TestServedPublishEightColdReadsCoalesceIntoOneBuild(t *testing.T) {
	a, _, _ := newServedPublishApp(t, 5)
	a.DrainPublish()
	a.pubMu.Lock()
	a.pubClosed = true
	a.servedPub.published = nil
	a.pubMu.Unlock()

	var builds atomic.Int32
	a.onServedCheckpoint = func(stage string) {
		if stage == "snapshot" {
			builds.Add(1)
		}
	}
	start := make(chan struct{})
	ready := sync.WaitGroup{}
	ready.Add(8)
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		go func() {
			ready.Done()
			<-start
			_, _, err := a.memoryPageCtx(context.Background(), memsrc.Params{Limit: 20})
			errs <- err
		}()
	}
	ready.Wait()
	close(start)
	for i := 0; i < 8; i++ {
		select {
		case err := <-errs:
			if err != nil {
				t.Fatalf("concurrent cold read: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("concurrent cold read did not finish")
		}
	}
	if got := builds.Load(); got != 1 {
		t.Fatalf("cold builds = %d, want 1", got)
	}
}

func TestServedPublishRecallCatalogChangesStayBackgroundAndNotifyAfterSwap(t *testing.T) {
	a, c, _ := newServedPublishApp(t, 5)
	c.Cfg.StandingProfile = memsrc.StandingProfileNucleus4K
	readServedPage(t, a, memsrc.Params{})
	old := a.publishedServed("")
	var mu sync.Mutex
	var notified []string
	a.memoryNotify.setSender(func(p memoryChangedParams) error {
		s := a.publishedServed("")
		if s == nil {
			mu.Lock()
			notified = append(notified, "nil-served")
			mu.Unlock()
			return nil
		}
		cat := s.params.RecallCatalog
		if cat == nil {
			mu.Lock()
			notified = append(notified, "nil-catalog")
			mu.Unlock()
			return nil
		}
		fp := memsrc.RecallCatalogFingerprint(cat)
		mu.Lock()
		notified = append(notified, fp)
		mu.Unlock()
		return nil
	})
	a.memoryNotify.debounce = 5 * time.Millisecond

	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	a.onWarmBuildError = func() error {
		once.Do(func() { close(entered) })
		<-release
		return nil
	}
	defer func() { a.onWarmBuildError = nil }()

	fingerprints := make(map[string]bool)
	var indices []*memsrc.RecallIndex
	var versionFPs []string
	for _, task := range []string{"sow", "prune", "water"} {
		src := memsrc.RecallSource{
			ID: "synth-catalog-" + task, Facet: "workflow", Domain: "work", TaskType: "garden_" + task,
			Entities:     []string{"project:garden_" + task},
			WorkflowKind: "action_flow", Steps: []string{"inspect the shelf", "record the label"},
			Durable: true, Count: 1, LastDay: "2026-12-24", ActiveDays: []string{"2026-12-24"},
		}
		idx := memsrc.BuildRecallIndex([]memsrc.RecallSource{src}, memsrc.DefaultRecallIndexOptions())
		cat := idx.Catalog()
		fp := memsrc.RecallCatalogFingerprint(&cat)
		if fingerprints[fp] {
			t.Fatalf("duplicate synthetic catalog fingerprint for %s", task)
		}
		fingerprints[fp] = true
		indices = append(indices, idx)
		versionFPs = append(versionFPs, fp)
	}
	storeVersion := func(i int, seq uint64) {
		a.storeRecallIndex(indices[i], &recallLiveInvertedIndex{}, seq, 0, seq)
	}
	storeVersion(0, 1)
	storeVersion(1, 2)
	a.servedChanged(false, "test")
	if a.publishedServed("") != old {
		t.Fatal("catalog change dropped the published set before the background swap")
	}
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("catalog refresh did not start a background build")
	}
	before := a.publishedServed("")
	for i := 0; i < 3; i++ {
		if res := readServedPage(t, a, memsrc.Params{}); len(res.Entries) == 0 {
			t.Fatal("read was empty during catalog rebuild")
		}
	}
	if a.publishedServed("") != before {
		t.Fatal("served pointer changed before the new catalog was warmed")
	}
	thirdFP := versionFPs[2]
	publishServedState(a, c, servedPublishState(7, "latest-state"))
	storeVersion(2, 3)
	a.servedChanged(false, "test")
	close(release)
	a.waitWarmPool()
	latest := a.publishedServed("")
	if latest == nil || latest.params.RecallCatalog == nil {
		t.Fatal("latest catalog was not installed")
	}
	if fp := memsrc.RecallCatalogFingerprint(latest.params.RecallCatalog); fp != thirdFP {
		t.Fatalf("installed catalog fingerprint %q, want the third version %q", fp, thirdFP)
	}
	if len(latest.st.Entries) != 9 {
		t.Fatalf("latest published state was not installed: entries=%d, want 9", len(latest.st.Entries))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !a.memoryNotify.waitIdle(ctx) {
		t.Fatal("Hub notification did not finish")
	}
	mu.Lock()
	events := append([]string(nil), notified...)
	mu.Unlock()
	if len(events) == 0 {
		t.Fatal("catalog swap did not notify Hub")
	}
	for _, event := range events {
		if !fingerprints[event] {
			t.Fatalf("Hub notified before a catalog was installed: %q", event)
		}
	}
	if events[len(events)-1] != thirdFP {
		t.Fatalf("last Hub notification = %q, want third catalog %q", events[len(events)-1], thirdFP)
	}

	var warmDone atomic.Int32
	a.onWarmMemoryPoolDone = func() { warmDone.Add(1) }
	storeVersion(2, 4)
	a.waitWarmPool()
	if warmDone.Load() != 0 {
		t.Fatal("unchanged catalog triggered another background rebuild")
	}
}

func TestServedPublishNewInvalidationEntryDefaultsToImmediate(t *testing.T) {
	a, _, _ := newServedPublishApp(t, 4)
	readServedPage(t, a, memsrc.Params{})
	a.invalidateMemoryCaches("future_entry_kind")
	if a.publishedServed("") != nil {
		t.Fatal("a new invalidation reason was not treated as immediate withdrawal")
	}
	if !strings.Contains(a.memCache.lastReason, "future") {
		t.Fatalf("invalidation reason was not retained: %q", a.memCache.lastReason)
	}
}
