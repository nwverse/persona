package memsrc

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func synthSWREntry(id, text string) *entry.Entry {
	return &entry.Entry{
		ID:      id,
		Facet:   entry.Interaction,
		Grain:   entry.Action,
		Status:  entry.Stable,
		Origin:  entry.Behavior,
		Text:    text,
		First:   "2026-12-01",
		Last:    "2026-12-20",
		Updated: "2026-12-20T08:00:00Z",
		Count:   3,
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat,
			Ref:    "chats/synth-" + id,
			Day:    "2026-12-20",
			N:      1,
		}},
	}
}

func synthSWRState(entries ...*entry.Entry) *store.State {
	m := make(map[string]*entry.Entry, len(entries))
	for _, e := range entries {
		m[e.ID] = e
	}
	return &store.State{
		Version:    2,
		ActiveDays: []string{"2026-12-20"},
		Entries:    m,
	}
}

// TestStandingCache_MultiSlotConcurrentAndCtxCancel verifies:
//   - >=4 distinct room/profile targets stay cached simultaneously without thrashing;
//   - distinct targets build concurrently outside standingCache.mu (no single-slot lock serialization);
//   - duplicate waiters coalesce on standingSF and cancel immediately on ctx.Done();
//   - slow waits emit content-free diagnostic logs.
func TestStandingCache_MultiSlotConcurrentAndCtxCancel(t *testing.T) {
	ClearPagePoolCache()
	defer ClearPagePoolCache()

	st := synthSWRState(
		synthSWREntry("e1", "Synthetic standing guideline alpha for cache slot test"),
		synthSWREntry("e2", "Synthetic standing guideline beta for cache slot test"),
	)

	// 1. Four distinct targets stay resident simultaneously without evicting one another.
	targets := []struct {
		room    int
		profile string
	}{
		{room: ResidentBytes, profile: StandingProfileLegacy},
		{room: BudgetTier4K, profile: StandingProfileLegacy},
		{room: 16384, profile: StandingProfileLegacy},
		{room: Core15TotalBudgetBytes, profile: StandingProfileCore15},
	}
	buildsBefore := StandingCacheBuildCount()
	for _, tgt := range targets {
		if _, err := StandingEntriesWithContext(context.Background(), st, nil, nil, Params{
			AsOfDay:         "2026-12-20",
			ResidentBytes:   tgt.room,
			StandingProfile: tgt.profile,
		}); err != nil {
			t.Fatalf("StandingEntriesWithContext(%d,%s): %v", tgt.room, tgt.profile, err)
		}
	}
	if got := StandingCacheBuildCount() - buildsBefore; got != 4 {
		t.Fatalf("initial builds for 4 targets = %d, want 4", got)
	}
	for _, tgt := range targets {
		if _, err := StandingEntriesWithContext(context.Background(), st, nil, nil, Params{
			AsOfDay:         "2026-12-20",
			ResidentBytes:   tgt.room,
			StandingProfile: tgt.profile,
		}); err != nil {
			t.Fatalf("repeat StandingEntriesWithContext(%d,%s): %v", tgt.room, tgt.profile, err)
		}
	}
	if got := StandingCacheBuildCount() - buildsBefore; got != 4 {
		t.Fatalf("repeat reads across 4 slots triggered extra builds: got %d, want 4", got)
	}

	// 2. Two distinct targets build concurrently outside the cache mutex (a barrier
	// requiring both goroutines inside workStandingSet simultaneously would deadlock
	// under a global mutex held across computation).
	ClearPagePoolCache()
	var inBuild atomic.Int32
	bothEntered := make(chan struct{})
	restoreHook := SetStandingBuildHookForTest(func() {
		if inBuild.Add(1) == 2 {
			close(bothEntered)
		}
		select {
		case <-bothEntered:
		case <-time.After(2 * time.Second):
		}
	})
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, room := range []int{BudgetTier4K, 16384} {
		wg.Add(1)
		go func(rm int) {
			defer wg.Done()
			_, err := StandingEntriesWithContext(context.Background(), st, nil, nil, Params{
				AsOfDay:       "2026-12-20",
				ResidentBytes: rm,
			})
			errs <- err
		}(room)
	}
	select {
	case <-bothEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("two distinct standingCache targets serialized instead of building concurrently")
	}
	wg.Wait()
	close(errs)
	restoreHook()
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent standing build err: %v", err)
		}
	}

	// 3. Duplicate waiter honors ctx cancellation immediately while the leader finishes,
	// and slow wait logs a content-free wait line.
	ClearPagePoolCache()
	var logMu sync.Mutex
	var logs []string
	prevSink := SetCacheDiagLogf(func(format string, args ...any) {
		logMu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		logMu.Unlock()
	})
	defer SetCacheDiagLogf(prevSink)
	restoreTimings := SetPoolCacheTimingsForTest(3*time.Second, 10*time.Millisecond, 500*time.Millisecond)
	defer restoreTimings()

	started := make(chan struct{})
	release := make(chan struct{})
	var startOnce sync.Once
	restoreHook2 := SetStandingBuildHookForTest(func() {
		startOnce.Do(func() { close(started) })
		<-release
	})
	defer restoreHook2()

	leaderDone := make(chan error, 1)
	go func() {
		_, err := StandingEntriesWithContext(context.Background(), st, nil, nil, Params{
			AsOfDay:       "2026-12-20",
			ResidentBytes: BudgetTier4K,
		})
		leaderDone <- err
	}()
	<-started

	waitCtx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	_, waitErr := StandingEntriesWithContext(waitCtx, st, nil, nil, Params{
		AsOfDay:       "2026-12-20",
		ResidentBytes: BudgetTier4K,
	})
	if !errors.Is(waitErr, context.DeadlineExceeded) {
		t.Fatalf("canceled standingCache waiter err = %v, want context.DeadlineExceeded", waitErr)
	}
	close(release)
	if err := <-leaderDone; err != nil {
		t.Fatalf("standing leader err: %v", err)
	}

	logMu.Lock()
	joined := strings.Join(logs, "\n")
	logMu.Unlock()
	if !strings.Contains(joined, "memsrc: standingCache wait:") {
		t.Fatalf("expected standingCache slow wait log, got:\n%s", joined)
	}
	if strings.Contains(joined, "Synthetic standing guideline") {
		t.Fatalf("standingCache diagnostic log leaked entry text:\n%s", joined)
	}
}

// TestPagePoolCache_SWRBoundedWaitAndStaleRelease verifies:
//   - during a non-withdrawal rebuild, a read exceeding the wait budget returns the
//     previous completed immutable pool promptly without blocking;
//   - once the new pool lands, the stale pool is immediately dropped (steady state = 1 live pool);
//   - cold/slow build logs include ServeReadCacheStats + ev_reads with zero entry text.
func TestPagePoolCache_SWRBoundedWaitAndStaleRelease(t *testing.T) {
	ClearPagePoolCache()
	defer ClearPagePoolCache()

	var logMu sync.Mutex
	var logs []string
	prevSink := SetCacheDiagLogf(func(format string, args ...any) {
		logMu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		logMu.Unlock()
	})
	defer SetCacheDiagLogf(prevSink)
	restoreTimings := SetPoolCacheTimingsForTest(35*time.Millisecond, 20*time.Millisecond, 500*time.Millisecond)
	defer restoreTimings()

	st1 := synthSWRState(synthSWREntry("e1", "Synthetic first snapshot guideline"))
	st2 := synthSWRState(
		synthSWREntry("e1", "Synthetic first snapshot guideline"),
		synthSWREntry("e2", "Synthetic second snapshot guideline"),
	)
	params := Params{AsOfDay: "2026-12-20", Limit: 50, ResidentBytes: BudgetTier4K}

	// Warm st1 pool.
	res1, _, err := HubPageWithContext(context.Background(), st1, nil, nil, params)
	if err != nil {
		t.Fatalf("warm st1: %v", err)
	}
	if len(res1.Entries) != 1 || res1.Entries[0].ID != "e1" {
		t.Fatalf("warm st1 entries = %+v, want [e1]", res1.Entries)
	}

	// Non-withdrawal refresh retains st1 as SWR stale fallback.
	InvalidatePagePoolForRefresh()

	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	restoreHook := SetPoolBuildHookForTest(func() {
		once.Do(func() { close(started) })
		<-release
	})
	defer restoreHook()

	staleBefore := PagePoolStaleServeCount()
	// Trigger rebuild on st2; read should hit the 35ms SWR wait budget and serve st1.
	t0 := time.Now()
	resFallback, _, err := HubPageWithContext(context.Background(), st2, nil, nil, params)
	elapsed := time.Since(t0)
	if err != nil {
		t.Fatalf("SWR fallback read err: %v", err)
	}
	if elapsed > 500*time.Millisecond {
		t.Fatalf("SWR fallback took %v, expected prompt return near 35ms budget", elapsed)
	}
	if PagePoolStaleServeCount() != staleBefore+1 {
		t.Fatalf("PagePoolStaleServeCount did not increment: before=%d after=%d", staleBefore, PagePoolStaleServeCount())
	}
	if len(resFallback.Entries) != 1 || resFallback.Entries[0].ID != "e1" {
		t.Fatalf("SWR fallback entries = %+v, want previous immutable pool [e1]", resFallback.Entries)
	}

	// Unblock st2 rebuild and wait for it to install.
	<-started
	close(release)

	var res2 Result
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		res2, _, err = HubPageWithContext(context.Background(), st2, nil, nil, params)
		if err == nil && len(res2.Entries) == 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(res2.Entries) != 2 {
		t.Fatalf("after rebuild settled, got %d entries, want 2", len(res2.Entries))
	}

	// Steady-state memory check: stale pool must be nil immediately after new pool lands.
	pagePoolCache.mu.RLock()
	staleAfter := pagePoolCache.stale
	baseCount := len(pagePoolCache.bases)
	pagePoolCache.mu.RUnlock()
	if staleAfter != nil {
		t.Fatal("stale fallback pool remained retained after new pool installed")
	}
	if baseCount != 1 {
		t.Fatalf("live pool base count = %d, want 1 (maxPoolBaseCache)", baseCount)
	}

	// Verify content-free logs include wait outcome and ServeReadCacheStats fields.
	logMu.Lock()
	joined := strings.Join(logs, "\n")
	logMu.Unlock()
	for _, want := range []string{
		"memsrc: pool build: cold=true",
		"ev_reads=",
		"read_cache_hits=",
		"read_cache_misses=",
		"read_cache_bytes=",
		"memsrc: poolViewSF wait:",
		"outcome=stale_fallback",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing expected diagnostic log %q in:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "Synthetic first snapshot") || strings.Contains(joined, "Synthetic second snapshot") {
		t.Fatalf("diagnostic logs leaked entry text:\n%s", joined)
	}
}

// TestPagePoolCache_WithdrawalDuringWaitBlocksStaleFallback verifies the
// moment-of-return withdrawalGen invariant: if BumpWithdrawalGen() runs WHILE
// a read request is waiting on a slow rebuild, the read MUST NOT fall back to
// the previous stale pool when the wait budget expires and must wait for the
// fresh rebuild instead.
func TestPagePoolCache_WithdrawalDuringWaitBlocksStaleFallback(t *testing.T) {
	ClearPagePoolCache()
	defer ClearPagePoolCache()

	restoreTimings := SetPoolCacheTimingsForTest(40*time.Millisecond, 2*time.Second, 500*time.Millisecond)
	defer restoreTimings()

	st1 := synthSWRState(
		synthSWREntry("e1", "Synthetic kept entry"),
		synthSWREntry("e-bad", "Synthetic withdrawn entry"),
	)
	st2 := synthSWRState(synthSWREntry("e1", "Synthetic kept entry"))
	params := Params{AsOfDay: "2026-12-20", Limit: 50, ResidentBytes: BudgetTier4K}

	if _, _, err := HubPageWithContext(context.Background(), st1, nil, nil, params); err != nil {
		t.Fatalf("warm st1: %v", err)
	}
	// Non-withdrawal refresh puts st1 into stale fallback.
	InvalidatePagePoolForRefresh()

	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	restoreHook := SetPoolBuildHookForTest(func() {
		once.Do(func() { close(started) })
		<-release
	})
	defer restoreHook()

	staleBefore := PagePoolStaleServeCount()
	type readRes struct {
		res Result
		err error
	}
	ch := make(chan readRes, 1)
	go func() {
		r, _, err := HubPageWithContext(context.Background(), st2, nil, nil, params)
		ch <- readRes{res: r, err: err}
	}()

	// Wait until the rebuild is in flight and the reader is actively waiting,
	// then trigger a withdrawal BEFORE the 40ms wait budget fires.
	<-started
	BumpWithdrawalGen()

	// Sleep past the 40ms wait budget: the reader MUST still be waiting (no stale return).
	select {
	case got := <-ch:
		t.Fatalf("reader returned early despite withdrawal during wait: entries=%+v err=%v", got.res.Entries, got.err)
	case <-time.After(90 * time.Millisecond):
	}

	close(release)
	got := <-ch
	if got.err != nil {
		t.Fatalf("reader after release err: %v", got.err)
	}
	if PagePoolStaleServeCount() != staleBefore {
		t.Fatalf("stale pool was served despite withdrawal during wait: before=%d after=%d", staleBefore, PagePoolStaleServeCount())
	}
	for _, e := range got.res.Entries {
		if e.ID == "e-bad" {
			t.Fatalf("withdrawn entry e-bad leaked from stale pool: %+v", got.res.Entries)
		}
	}
	if len(got.res.Entries) != 1 || got.res.Entries[0].ID != "e1" {
		t.Fatalf("got entries %+v, want [e1]", got.res.Entries)
	}
}

func TestPagePoolCache_ClearDropsStaleAndRetainsZero(t *testing.T) {
	ClearPagePoolCache()
	defer ClearPagePoolCache()

	st := synthSWRState(synthSWREntry("e1", "Synthetic clear check entry"))
	if _, _, err := HubPageWithContext(context.Background(), st, nil, nil, Params{AsOfDay: "2026-12-20", Limit: 50}); err != nil {
		t.Fatal(err)
	}
	InvalidatePagePoolForRefresh()
	if poolRet, _, _ := CacheRetained(); !poolRet {
		t.Fatal("expected stale pool retained between refresh and next install")
	}
	ClearPagePoolCache()
	if p, s, g := CacheRetained(); p || s || g {
		t.Fatalf("CacheRetained after ClearPagePoolCache = (%t,%t,%t), want all false", p, s, g)
	}
}

// TestPagePoolCache_SWRViewIsolationAcrossSessionAndWireKey verifies that
// lookupStalePagePool never serves a stale view built for a different session,
// wire applicability key, or recall catalog.
func TestPagePoolCache_SWRViewIsolationAcrossSessionAndWireKey(t *testing.T) {
	ClearPagePoolCache()
	defer ClearPagePoolCache()

	restoreTimings := SetPoolCacheTimingsForTest(30*time.Millisecond, 2*time.Second, 500*time.Millisecond)
	defer restoreTimings()

	st1 := synthSWRState(synthSWREntry("e1", "Synthetic session A item"))
	st2 := synthSWRState(
		synthSWREntry("e1", "Synthetic session A item"),
		synthSWREntry("e2", "Synthetic session B item"),
	)

	sessA := &settle.SessionFacts{
		Place: settle.Place{Project: "proj-alpha"},
		Now:   "2026-12-20",
	}
	sessB := &settle.SessionFacts{
		Place: settle.Place{Project: "proj-beta"},
		Now:   "2026-12-20",
	}

	// Warm stale pool for session A.
	if _, _, err := HubPageWithContext(context.Background(), st1, nil, nil, Params{
		AsOfDay:            "2026-12-20",
		Limit:              50,
		ResidentBytes:      BudgetTier4K,
		UnifiedLine:        true,
		UnifiedLineSession: sessA,
	}); err != nil {
		t.Fatalf("warm session A: %v", err)
	}
	InvalidatePagePoolForRefresh()

	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	restoreHook := SetPoolBuildHookForTest(func() {
		once.Do(func() { close(started) })
		<-release
	})
	defer restoreHook()

	staleBefore := PagePoolStaleServeCount()
	type readOut struct {
		res Result
		err error
	}
	ch := make(chan readOut, 1)
	go func() {
		// Different session (sessB) must NOT receive sessA's stale pool.
		r, _, err := HubPageWithContext(context.Background(), st2, nil, nil, Params{
			AsOfDay:            "2026-12-20",
			Limit:              50,
			ResidentBytes:      BudgetTier4K,
			UnifiedLine:        true,
			UnifiedLineSession: sessB,
		})
		ch <- readOut{res: r, err: err}
	}()

	<-started
	select {
	case got := <-ch:
		t.Fatalf("session B improperly served session A stale pool: entries=%+v err=%v", got.res.Entries, got.err)
	case <-time.After(70 * time.Millisecond):
	}
	close(release)
	got := <-ch
	if got.err != nil {
		t.Fatalf("session B read err: %v", got.err)
	}
	if PagePoolStaleServeCount() != staleBefore {
		t.Fatalf("stale serve count advanced for mismatched session: before=%d after=%d", staleBefore, PagePoolStaleServeCount())
	}
	if len(got.res.Entries) != 2 {
		t.Fatalf("session B got %d entries, want 2 from fresh st2", len(got.res.Entries))
	}
}

// TestStandingCache_CancelWithScopedClaimsSourceRaceSafe exercises canceling a
// StandingEntriesWithContext caller that owns a ClaimsReadCache while the
// detached standingSF leader is still running, ensuring zero use-after-close or
// data race under -race.
func TestStandingCache_CancelWithScopedClaimsSourceRaceSafe(t *testing.T) {
	ClearPagePoolCache()
	defer ClearPagePoolCache()

	st := synthSWRState(
		synthSWREntry("e1", "Synthetic standing entry with claims source"),
		synthSWREntry("e2", "Synthetic standing entry two with claims source"),
	)
	rc := exitline.NewClaimsReadCache(16)
	relCaller := rc.Retain()
	claimsSrc := &exitline.ClaimsSource{
		Mode:      "on",
		ReadCache: rc,
		Lookup: func(id string) *entry.Entry {
			return st.Entries[id]
		},
		LookupScoped: true,
	}

	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	restoreHook := SetStandingBuildHookForTest(func() {
		once.Do(func() { close(started) })
		<-release
	})
	defer restoreHook()

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := StandingEntriesWithContext(ctx, st, nil, nil, Params{
			AsOfDay:       "2026-12-20",
			ResidentBytes: BudgetTier4K,
			UnifiedLine:   true,
			ClaimsSource:  claimsSrc,
		})
		errCh <- err
	}()

	<-started
	cancel()
	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled StandingEntriesWithContext err = %v, want context.Canceled", err)
	}
	// Release caller's ReadCache lease immediately after ctx cancel while the
	// background standingSF leader is still running (it must have retained its own ref).
	relCaller()
	close(release)

	// Subsequent call on the same key must succeed cleanly once leader finishes.
	out, err := StandingEntriesWithContext(context.Background(), st, nil, nil, Params{
		AsOfDay:       "2026-12-20",
		ResidentBytes: BudgetTier4K,
		UnifiedLine:   true,
		ClaimsSource:  &exitline.ClaimsSource{Mode: "on", Lookup: func(id string) *entry.Entry { return st.Entries[id] }},
	})
	if err != nil {
		t.Fatalf("post-cancel StandingEntriesWithContext err: %v", err)
	}
	if len(out) == 0 {
		t.Fatal("expected non-empty standing entries after background leader completed")
	}
}
