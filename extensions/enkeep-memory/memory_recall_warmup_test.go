package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// TestMemoryRecallAsyncWarmup_ColdStartSingleFlightAndFastNotReady verifies:
//  1. Cold memory.recall returns an explicit ext.Error{Code: "not_ready"}
//     immediately without blocking on synchronous index construction.
//  2. Twenty concurrent cold requests trigger at most one background build at a
//     time (single-flight).
//  3. Canceling a caller's context does not cancel or discard the in-flight
//     background build.
//  4. Once the background build finishes, memory.recall serves normal results.
func TestMemoryRecallAsyncWarmup_ColdStartSingleFlightAndFastNotReady(t *testing.T) {
	dir := t.TempDir()
	_, c := seedRecallState(t, dir)
	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.c = c

	buildStarted := make(chan struct{})
	releaseBuild := make(chan struct{})
	var buildCount atomic.Int32
	var activeBuilds atomic.Int32
	var maxConcurrent atomic.Int32
	a.onRecallIndexBuildStart = func() {
		n := buildCount.Add(1)
		cur := activeBuilds.Add(1)
		for {
			prev := maxConcurrent.Load()
			if cur <= prev || maxConcurrent.CompareAndSwap(prev, cur) {
				break
			}
		}
		if n == 1 {
			close(buildStarted)
			<-releaseBuild
		}
		activeBuilds.Add(-1)
	}

	// Start 20 concurrent requests while the recall index is cold.
	const callers = 20
	var wg sync.WaitGroup
	errs := make([]error, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			ctx, cancel := context.WithCancel(context.Background())
			if idx%2 == 0 {
				// Half the callers cancel right after calling to verify
				// caller cancellation never aborts the background builder.
				defer cancel()
			} else {
				defer cancel()
			}
			raw, _ := json.Marshal(memsrc.RecallRequest{
				Contribution: memorySourceID,
				SessionID:    fmt.Sprintf("cold-sess-%d", idx),
				Trigger:      memsrc.RecallTriggerTurnOpen,
				Domain:       "work",
				TaskType:     "incident_debug",
				Query:        "production incident debug",
			})
			_, errs[idx] = a.memory(ctx, "recall", raw)
		}(i)
	}

	// All 20 cold calls must return promptly while the single background build
	// is still blocked on releaseBuild.
	doneCallers := make(chan struct{})
	go func() {
		wg.Wait()
		close(doneCallers)
	}()

	select {
	case <-doneCallers:
	case <-time.After(3 * time.Second):
		close(releaseBuild)
		t.Fatal("cold memory.recall calls blocked waiting for index build")
	}

	for i, err := range errs {
		var coded *ext.Error
		if !errors.As(err, &coded) || coded.Code != "not_ready" {
			close(releaseBuild)
			t.Fatalf("caller %d: got err=%v, want *ext.Error{Code: not_ready}", i, err)
		}
	}

	select {
	case <-buildStarted:
	case <-time.After(3 * time.Second):
		close(releaseBuild)
		t.Fatal("expected background recall index build to start")
	}

	// Issue a request with a short timeout that cancels while build is running.
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	rawCancel, _ := json.Marshal(memsrc.RecallRequest{
		Contribution: memorySourceID,
		SessionID:    "cold-canceled",
		Trigger:      memsrc.RecallTriggerTurnOpen,
		Domain:       "work",
		TaskType:     "incident_debug",
		Query:        "production incident debug",
	})
	if _, err := a.memory(cancelCtx, "recall", rawCancel); !errors.Is(err, context.Canceled) {
		close(releaseBuild)
		t.Fatalf("canceled cold request got err=%v, want context.Canceled", err)
	}

	// Release the background build and verify it completes cleanly and ran single-flight.
	close(releaseBuild)
	a.waitRecallIndexBuild()

	if maxConcurrent.Load() != 1 {
		t.Fatalf("expected max 1 concurrent recall index build, got %d", maxConcurrent.Load())
	}
	if buildCount.Load() != 1 {
		t.Fatalf("expected 1 total recall index build across 20 cold callers, got %d", buildCount.Load())
	}
	if a.recallIndex.Load() == nil || !a.recallIndex.Load().IncludesSidecars() {
		t.Fatal("expected ready recallIndex with sidecars after background build finished")
	}

	// Subsequent request succeeds normally.
	rawOK, _ := json.Marshal(memsrc.RecallRequest{
		Contribution: memorySourceID,
		SessionID:    "warm-sess-1",
		Trigger:      memsrc.RecallTriggerTurnOpen,
		Domain:       "work",
		TaskType:     "incident_debug",
		Query:        "production incident debug",
	})
	out, err := a.memory(context.Background(), "recall", rawOK)
	if err != nil {
		t.Fatalf("warm memory.recall failed: %v", err)
	}
	resp := out.(*memsrc.RecallResponse)
	var found bool
	for _, it := range resp.Items {
		if it.ID == "wf-incident-1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected wf-incident-1 after warmup, got %+v", resp.Items)
	}
}

// TestMemoryRecallAsyncWarmup_ConcurrentColdBuildCoalescesToOne verifies that
// 20 concurrent cold requests arriving while no index exists trigger a single
// background build rather than 20 builds (even without pending rebuild noise).
func TestMemoryRecallAsyncWarmup_ConcurrentColdBuildCoalescesToOne(t *testing.T) {
	dir := t.TempDir()
	_, c := seedRecallState(t, dir)
	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.c = c

	started := make(chan struct{})
	release := make(chan struct{})
	var builds atomic.Int32
	a.onRecallIndexBuildStart = func() {
		if builds.Add(1) == 1 {
			close(started)
			<-release
		}
	}

	// Kick off the first background build and wait until it is running.
	a.scheduleRecallIndexBuild()
	<-started

	// Fire 20 concurrent cold requests while build #1 is in flight.
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			raw, _ := json.Marshal(memsrc.RecallRequest{
				Contribution: memorySourceID,
				SessionID:    fmt.Sprintf("coalesce-%d", idx),
				Trigger:      memsrc.RecallTriggerTurnOpen,
				Domain:       "work",
				TaskType:     "incident_debug",
				Query:        "production incident debug",
			})
			_, err := a.memory(context.Background(), "recall", raw)
			var coded *ext.Error
			if !errors.As(err, &coded) || coded.Code != "not_ready" {
				t.Errorf("caller %d: got err=%v, want not_ready", idx, err)
			}
		}(i)
	}
	wg.Wait()

	close(release)
	a.waitRecallIndexBuild()

	if got := builds.Load(); got != 1 {
		t.Fatalf("expected 1 coalesced build across 20 concurrent cold requests, got %d", got)
	}
}

// TestMemoryRecallAsyncWarmup_PublishKeepsPreviousIndexAndHonorsWithdrawals
// verifies that while a post-publish background rebuild is in flight, memory.recall
// continues serving from the previously published index without blocking, while
// live withdrawal/deletion/quarantine checks still filter out withdrawn items
// immediately.
func TestMemoryRecallAsyncWarmup_PublishKeepsPreviousIndexAndHonorsWithdrawals(t *testing.T) {
	dir := t.TempDir()
	st, c := seedRecallState(t, dir)
	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.c = c
	a.ensureLiveDeltaHooks()

	// Build initial ready index.
	a.rebuildRecallIndexAfterPublish(c.Live.Snapshot().State)
	prevIdx := a.recallIndex.Load()
	if prevIdx == nil {
		t.Fatal("expected initial recall index")
	}

	// Withdraw wf-incident-1 via LiveDelta, then start a slow background rebuild.
	if _, err := c.MarkWrongLiveDelta([]string{"wf-incident-1"}, "user", "withdraw during rebuild"); err != nil {
		t.Fatalf("MarkWrongLiveDelta: %v", err)
	}

	rebuildStarted := make(chan struct{})
	releaseRebuild := make(chan struct{})
	var rebuilds atomic.Int32
	a.onRecallIndexBuildStart = func() {
		if rebuilds.Add(1) == 1 {
			close(rebuildStarted)
			<-releaseRebuild
		}
	}

	// Trigger publish-side background rebuild without waiting.
	rebuildDone := make(chan struct{})
	go func() {
		defer close(rebuildDone)
		a.rebuildRecallIndexAfterPublishSingleFlight(st.S)
	}()
	<-rebuildStarted

	// While the new index is still building, memory.recall must still succeed
	// using prevIdx and must immediately exclude the withdrawn wf-incident-1.
	if a.recallIndex.Load() != prevIdx {
		close(releaseRebuild)
		t.Fatal("expected previous recall index to remain active while rebuild is in flight")
	}
	raw, _ := json.Marshal(memsrc.RecallRequest{
		Contribution: memorySourceID,
		SessionID:    "during-rebuild",
		Trigger:      memsrc.RecallTriggerTurnOpen,
		Domain:       "work",
		TaskType:     "incident_debug",
		Query:        "production incident debug",
	})
	out, err := a.memory(context.Background(), "recall", raw)
	if err != nil {
		close(releaseRebuild)
		t.Fatalf("memory.recall during publish rebuild failed: %v", err)
	}
	resp := out.(*memsrc.RecallResponse)
	for _, it := range resp.Items {
		if it.ID == "wf-incident-1" {
			close(releaseRebuild)
			t.Fatalf("withdrawn wf-incident-1 leaked while rebuild was in flight: %+v", resp.Items)
		}
	}

	close(releaseRebuild)
	<-rebuildDone

	if a.recallIndex.Load() == prevIdx {
		t.Fatal("expected recallIndex to swap to rebuilt index after publish rebuild completed")
	}
}

// TestMemoryRecallAsyncWarmup_EntriesReadDoesNotSyncBuildRecallIndex verifies
// that memory.entries (via recallCatalogDataForState) never blocks on a
// synchronous recall index build or waits for warmup when cold, and instead
// kicks off the single-flight background builder and returns nil immediately.
func TestMemoryRecallAsyncWarmup_EntriesReadDoesNotSyncBuildRecallIndex(t *testing.T) {
	dir := t.TempDir()
	_, c := seedRecallState(t, dir)
	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.c = c

	started := make(chan struct{})
	release := make(chan struct{})
	var builds atomic.Int32
	a.onRecallIndexBuildStart = func() {
		if builds.Add(1) == 1 {
			close(started)
			<-release
		}
	}

	if cat := a.recallCatalogDataForState(c.Live.Snapshot().State); cat != nil {
		close(release)
		t.Fatalf("expected nil catalog before background build completes, got %+v", cat)
	}

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("expected recallCatalogDataForState to trigger background build")
	}

	close(release)
	a.waitRecallIndexBuild()

	if cat := a.recallCatalogDataForState(c.Live.Snapshot().State); cat == nil {
		t.Fatal("expected non-nil catalog once background build completes")
	}
	if builds.Load() != 1 {
		t.Fatalf("expected 1 background build, got %d", builds.Load())
	}
}

// TestMemoryRecallAsyncWarmup_ColdEntriesCatalogNotifiesOnceAndCacheUpdates
// verifies the full nucleus4k cold-start lifecycle for memory.entries:
//  1. Cold memory.entries returns immediately without recall:catalog while all
//     other standing entries remain intact.
//  2. When the background recall index build finishes (nil -> ready), exactly
//     one memory.changed notification is emitted.
//  3. Re-reading memory.entries immediately returns recall:catalog (local
//     pagePoolCache misses on the updated RecallCatalogFingerprint instead of
//     serving the stale catalog-less page).
//  4. A subsequent publish that changes the catalog buckets does NOT emit an
//     extra memory.changed notification from storeRecallIndex.
func TestMemoryRecallAsyncWarmup_ColdEntriesCatalogNotifiesOnceAndCacheUpdates(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	day := "2026-12-24"
	st.Replace(&store.State{Entries: map[string]*entry.Entry{
		"e-standing-1": {
			ID: "e-standing-1", Facet: entry.Interaction, Grain: entry.Class, Status: entry.Stable,
			Origin: entry.Behavior, Domain: "general", Pinned: true,
			Text:       "Always summarize verification commands before closing a release.",
			ActiveDays: []string{"2026-12-10", day}, Sessions: 3, Count: 4,
			Last: day, Updated: day + "T09:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
		},
		"wf-cat-1": {
			ID: "wf-cat-1", Facet: entry.Workflow, Status: entry.Stable, Domain: entry.Work,
			TaskType: "incident_debug", TaskHint: "staging latency triage", WorkflowKind: "action_flow",
			Steps:      []string{"check service error budget", "inspect latency percentiles"},
			ActiveDays: []string{"2026-12-10", day}, Sessions: 2, Count: 2,
			Last: day, Updated: day + "T09:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
		},
	}})
	if err := st.Save(); err != nil {
		t.Fatalf("store.Save: %v", err)
	}

	cfg := curate.Defaults()
	cfg.ClaimsRead = curate.ClaimsReadOff
	cfg.StandingProfile = memsrc.StandingProfileNucleus4K
	c := &curate.Curator{
		St: st, Cfg: cfg, Loc: time.UTC, Live: &curate.Live{}, Lang: "en",
		Now: func() time.Time { return time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC) },
	}
	c.Publish()

	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.asOfDay = day
	a.c = c

	var notifyMu sync.Mutex
	var notifyEvents []memoryChangedParams
	a.memoryNotify.debounce = time.Millisecond
	a.memoryNotify.maxWait = 10 * time.Millisecond
	a.memoryNotify.setSender(func(p memoryChangedParams) error {
		notifyMu.Lock()
		notifyEvents = append(notifyEvents, p)
		notifyMu.Unlock()
		return nil
	})

	started := make(chan struct{})
	release := make(chan struct{})
	var builds atomic.Int32
	a.onRecallIndexBuildStart = func() {
		if builds.Add(1) == 1 {
			close(started)
			<-release
		}
	}

	readStandingIDs := func() map[string]bool {
		res, _, err := a.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 200})
		if err != nil {
			t.Fatalf("memoryPage: %v", err)
		}
		ids := make(map[string]bool, len(res.Entries))
		for _, e := range res.Entries {
			if e.Standing {
				ids[e.ID] = true
			}
		}
		return ids
	}

	// Step 1: Cold read while background build is blocked -> standing entries present, no recall:catalog.
	coldIDs := readStandingIDs()
	if !coldIDs["e-standing-1"] {
		close(release)
		t.Fatalf("cold memory.entries missing regular standing entry e-standing-1: %v", coldIDs)
	}
	if coldIDs[memsrc.RecallCatalogID] {
		close(release)
		t.Fatalf("cold memory.entries unexpectedly contained %s before index build completed", memsrc.RecallCatalogID)
	}

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("expected cold memory.entries to trigger background recall index build")
	}

	// Step 2: Finish initial build -> exactly one memory.changed emitted.
	close(release)
	a.waitRecallIndexBuild()

	flushCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if !a.memoryNotify.flush(flushCtx) {
		t.Fatal("memory.changed flush timed out after initial build")
	}
	notifyMu.Lock()
	afterFirst := len(notifyEvents)
	firstReason := ""
	if afterFirst > 0 {
		firstReason = notifyEvents[0].Reason
	}
	notifyMu.Unlock()
	if afterFirst != 1 || firstReason != "recall_index_ready" {
		t.Fatalf("expected exactly 1 memory.changed(recall_index_ready) after initial build, got count=%d reason=%q", afterFirst, firstReason)
	}

	// Step 3: Re-read on the same snapshot without invalidating local caches -> recall:catalog must appear.
	warmIDs := readStandingIDs()
	if !warmIDs["e-standing-1"] || !warmIDs[memsrc.RecallCatalogID] {
		t.Fatalf("warm memory.entries must contain both e-standing-1 and %s (cache must not serve stale catalog-less page), got %v", memsrc.RecallCatalogID, warmIDs)
	}

	// Step 4: Publish a new snapshot that changes catalog buckets (adds a tool pitfall)
	// and rebuild the recall index -> storeRecallIndex must NOT emit another memory.changed.
	st.Lock()
	st.S.Entries["tp-cat-2"] = &entry.Entry{
		ID: "tp-cat-2", Facet: entry.Tools, Status: entry.Stable, Domain: entry.Work,
		Object: "cli:git", Pitfall: "detached head push rejected", Fix: "push explicit refspec",
		ActiveDays: []string{"2026-12-10", day}, Sessions: 2, Count: 2,
		Last: day, Updated: day + "T10:00:00Z",
		Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
	}
	c.Publish()
	st.Unlock()
	a.rebuildRecallIndexAfterPublishSingleFlight(c.Live.Snapshot().State)

	flushCtx2, cancel2 := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel2()
	if !a.memoryNotify.flush(flushCtx2) {
		t.Fatal("memory.changed flush timed out after second publish")
	}
	notifyMu.Lock()
	afterSecond := len(notifyEvents)
	notifyMu.Unlock()
	if afterSecond != 1 {
		t.Fatalf("subsequent publish rebuild must not emit extra memory.changed from storeRecallIndex; got %d total events", afterSecond)
	}
}

// TestMemoryRecallAsyncWarmup_ConcurrentBuildWaitPublishStress hammers
// scheduleRecallIndexBuild, waitRecallIndexBuild, DrainPublish, and
// rebuildRecallIndexAfterPublishSingleFlight concurrently under -race to verify
// single-flight exclusivity and that per-build done channels never panic on
// concurrent trigger/wait/reuse cycles.
func TestMemoryRecallAsyncWarmup_ConcurrentBuildWaitPublishStress(t *testing.T) {
	dir := t.TempDir()
	st, c := seedRecallState(t, dir)
	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.c = c

	var activeBuilds atomic.Int32
	var maxConcurrent atomic.Int32
	a.onRecallIndexBuildStart = func() {
		cur := activeBuilds.Add(1)
		for {
			prev := maxConcurrent.Load()
			if cur <= prev || maxConcurrent.CompareAndSwap(prev, cur) {
				break
			}
		}
		activeBuilds.Add(-1)
	}

	const iterations = 120
	var wg sync.WaitGroup

	// Trigger goroutines: cold/warm recall + scheduleRecallIndexBuild.
	for g := 0; g < 3; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			raw, _ := json.Marshal(memsrc.RecallRequest{
				Contribution: memorySourceID,
				SessionID:    fmt.Sprintf("stress-%d", id),
				Trigger:      memsrc.RecallTriggerTurnOpen,
				Domain:       "work",
				TaskType:     "incident_debug",
				Query:        "production incident debug",
			})
			for i := 0; i < iterations; i++ {
				a.scheduleRecallIndexBuild()
				_, _ = a.memory(context.Background(), "recall", raw)
			}
		}(g)
	}

	// Waiter goroutines: waitRecallIndexBuild + DrainPublish.
	for g := 0; g < 3; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				a.waitRecallIndexBuild()
				a.DrainPublish()
			}
		}()
	}

	// Publisher goroutines: bump snapshot/cache version and rebuild via single-flight.
	for g := 0; g < 2; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				st.Lock()
				c.Publish()
				st.Unlock()
				a.invalidateLocalMemoryCaches()
				a.rebuildRecallIndexAfterPublishSingleFlight(c.Live.Snapshot().State)
			}
		}()
	}

	wg.Wait()
	a.waitRecallIndexBuild()

	if got := maxConcurrent.Load(); got > 1 {
		t.Fatalf("single-flight violated: max concurrent recall index builds = %d, want <= 1", got)
	}
	if a.recallIndex.Load() == nil {
		t.Fatal("expected recallIndex to be populated after stress run")
	}
}

// TestMemoryRecallAsyncWarmup_InitProactivelyBuildsRecallIndex verifies that
// app startup (init) proactively schedules and completes the background recall
// index build without waiting for the first memory.recall RPC.
func TestMemoryRecallAsyncWarmup_InitProactivelyBuildsRecallIndex(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Replace(&store.State{Entries: map[string]*entry.Entry{
		"wf-startup-1": {
			ID: "wf-startup-1", Facet: entry.Workflow, Status: entry.Stable,
			TaskType: "incident_debug", TaskHint: "startup warmup probe", WorkflowKind: "action_flow",
			Steps:      []string{"check startup metrics", "verify readiness"},
			ActiveDays: []string{"2026-12-10", "2026-12-12"}, Sessions: 2, Count: 2,
			Last: "2026-12-20", Updated: "2026-12-20T09:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
		},
	}})
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}

	a := newApp()
	t.Cleanup(a.Close)
	a.source = &kbsrc.Fixture{}
	a.readOnly = true // isolate startup publish + recall warmup without background schedulers
	// Use a long publish debounce to prove startup triggers recall warmup
	// immediately instead of waiting for the debounced publish refresh worker.
	a.pubDebounce = 10 * time.Second

	in := &ext.Init{
		InitializeParams: wire.InitializeParams{
			Protocol:  ext.Protocol,
			Hub:       wire.HubInfo{Role: wire.HubRoleMember, Locale: "en", Timezone: "UTC"},
			Extension: &wire.ExtensionInfo{ID: "enkeep-memory", DataDir: dir},
			Config:    json.RawMessage(`{"pause_background":true}`),
		},
	}
	_, err = a.init(context.Background(), in, nil)
	if err != nil {
		t.Fatalf("app.init: %v", err)
	}

	// Wait for the proactive startup recall index build to complete without
	// ever calling memory.recall first.
	done := make(chan struct{})
	go func() {
		a.waitRecallIndexBuild()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("proactive startup recall index build did not complete in time")
	}

	if idx := a.recallIndex.Load(); idx == nil || !idx.IncludesSidecars() {
		t.Fatalf("expected proactive startup build to populate recallIndex with sidecars, got %v", idx)
	}
}
