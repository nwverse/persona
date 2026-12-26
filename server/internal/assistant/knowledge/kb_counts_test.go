package knowledge

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kb"
)

// A slow first count scan must not block stats requests, must coalesce concurrent requests into one scan, and must
// leave the response explicitly pending until a real count snapshot exists.
func TestKBStatsCountsPendingSingleflightAndLatency(t *testing.T) {
	s := kbServiceOn(t, newFakeHub(), newKBStore(), t.TempDir(), nil)
	e := kbEng(t, s)

	// Keep the unrelated disk walk out of this test's heavy-disk lock.
	s.kbDisk.mu.Lock()
	s.kbDisk.dir = e.Store.Dir
	s.kbDisk.at = time.Now()
	s.kbDisk.mu.Unlock()

	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	var calls atomic.Int32
	s.kbCounts.measureFn = func(ctx context.Context, _ *kb.Engine, _ func(context.Context) error) (map[string]int, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		select {
		case <-release:
			return map[string]int{}, nil // a real empty archive: ready zero, distinct from pending zero
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	first, err := s.kbStats(context.Background(), e, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if first.CountsReady || !first.CountsPending || first.Entries.Total != 0 {
		t.Fatalf("cold counts = ready %v pending %v total %d", first.CountsReady, first.CountsPending, first.Entries.Total)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("background count scan did not start")
	}

	const readers = 12
	var wg sync.WaitGroup
	errs := make(chan error, readers)
	maxLatency := make(chan time.Duration, readers)
	barrier := make(chan struct{})
	for range readers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-barrier
			at := time.Now()
			out, err := s.kbStats(context.Background(), e, time.Now())
			maxLatency <- time.Since(at)
			if err != nil {
				errs <- err
				return
			}
			if out.CountsReady || !out.CountsPending {
				errs <- fmt.Errorf("in-flight response ready=%v pending=%v", out.CountsReady, out.CountsPending)
			}
		}()
	}
	close(barrier)
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("stats requests blocked behind the in-flight count scan")
	}
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent stats: %v", err)
		}
	}
	close(maxLatency)
	var slowest time.Duration
	for d := range maxLatency {
		if d > slowest {
			slowest = d
		}
	}
	if slowest > 20*time.Millisecond {
		t.Fatalf("slowest O(1) stats request took %v, want <= 20ms", slowest)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("concurrent count scans = %d, want 1", got)
	}

	unblock()
	waitKBCountsRefresh(t, s)
	ready, err := s.kbStats(context.Background(), e, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !ready.CountsReady || ready.CountsPending {
		t.Fatalf("completed counts = ready %v pending %v", ready.CountsReady, ready.CountsPending)
	}
	if ready.Entries.Total != 0 {
		t.Fatalf("a genuine empty archive counted %d, want 0", ready.Entries.Total)
	}
}

// Steady-state polls past kbStatsCountsEvery skip full entry scans when no count-affecting mutation occurred,
// while writes, status changes, deletions, and external directory changes trigger an accurate recount.
func TestKBCountsRefreshSkipsSteadyStateAndUpdatesOnMutation(t *testing.T) {
	s := kbServiceOn(t, newFakeHub(), newKBStore(), t.TempDir(), nil)
	e := kbEng(t, s)

	// Keep the unrelated disk walk out of this test's heavy-disk lock.
	s.kbDisk.mu.Lock()
	s.kbDisk.dir = e.Store.Dir
	s.kbDisk.at = time.Now().Add(24 * time.Hour)
	s.kbDisk.mu.Unlock()

	if err := e.Store.PutProject(&kb.Project{Slug: "alpha", Name: "Alpha"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutChat(&kb.Chat{ID: "src-c1", Source: "src", SourceID: "c1", Kind: "group", Name: "Team"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutPerson(&kb.Person{ID: "src-u1", Source: "src", Name: "Alex"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutItem(&kb.Item{Kind: kb.KindDoc, Source: "src", ID: "d1", Title: "Plan"}); err != nil {
		t.Fatal(err)
	}

	var clock atomic.Int64
	setNow := func(when time.Time) time.Time {
		clock.Store(when.UnixNano())
		return when
	}
	base := setNow(time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC))
	s.kbCounts.nowFn = func() time.Time { return time.Unix(0, clock.Load()).UTC() }
	s.kbCounts.maxYield = time.Millisecond

	var scans atomic.Int32
	s.kbCounts.measureFn = func(ctx context.Context, eng *kb.Engine, yield func(context.Context) error) (map[string]int, error) {
		scans.Add(1)
		return eng.EntryCountsWithYield(ctx, yield)
	}

	// Cold start runs exactly one initial scan.
	if _, err := s.kbStats(context.Background(), e, base); err != nil {
		t.Fatal(err)
	}
	waitKBCountsRefresh(t, s)
	st, err := s.kbStats(context.Background(), e, base.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if !st.CountsReady || st.Entries.Total != 4 || st.Entries.Projects != 1 || st.Entries.Chats != 1 || st.Entries.People != 1 || st.Entries.Docs != 1 {
		t.Fatalf("initial counts = %+v (ready=%v), want total=4", st.Entries, st.CountsReady)
	}
	if got := scans.Load(); got != 1 {
		t.Fatalf("initial scans = %d, want 1", got)
	}

	// Repeated steady-state ticks well past kbStatsCountsEvery must skip full rescans.
	for _, offset := range []time.Duration{2 * time.Minute, 5 * time.Minute, 15 * time.Minute, 60 * time.Minute} {
		at := setNow(base.Add(offset))
		if done := s.maybeRefreshKBCounts(context.Background(), e, at); done != nil {
			t.Fatalf("steady state at +%v unexpectedly scheduled count refresh", offset)
		}
		out, err := s.kbStats(context.Background(), e, at)
		if err != nil {
			t.Fatal(err)
		}
		if !out.CountsReady || out.Entries.Total != 4 {
			t.Fatalf("steady state at +%v counts = %+v", offset, out.Entries)
		}
	}
	if got := scans.Load(); got != 1 {
		t.Fatalf("steady-state rescans occurred: scans = %d, want 1", got)
	}

	// Non-count-affecting updates (existing chat metadata, project note/summary) must not trigger a rescan.
	if err := e.Store.PutChat(&kb.Chat{ID: "src-c1", Source: "src", SourceID: "c1", Kind: "group", Name: "Team Updated"}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutSummary(kb.KindProject, "alpha", "# Alpha\n\nUpdated summary.\n"); err != nil {
		t.Fatal(err)
	}
	atNoop := setNow(base.Add(62 * time.Minute))
	if done := s.maybeRefreshKBCounts(context.Background(), e, atNoop); done != nil {
		t.Fatal("non-count-affecting updates unexpectedly scheduled count refresh")
	}
	if got := scans.Load(); got != 1 {
		t.Fatalf("non-count-affecting updates triggered rescan: scans = %d, want 1", got)
	}

	// Adding a new project triggers an accurate refresh.
	if err := e.Store.PutProject(&kb.Project{Slug: "beta", Name: "Beta"}); err != nil {
		t.Fatal(err)
	}
	atAdd := setNow(base.Add(63 * time.Minute))
	if _, err := s.kbStats(context.Background(), e, atAdd); err != nil {
		t.Fatal(err)
	}
	waitKBCountsRefresh(t, s)
	st, err = s.kbStats(context.Background(), e, atAdd.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if st.Entries.Projects != 2 || st.Entries.Total != 5 {
		t.Fatalf("after PutProject counts = %+v, want projects=2 total=5", st.Entries)
	}
	if got := scans.Load(); got != 2 {
		t.Fatalf("scans after PutProject = %d, want 2", got)
	}

	// Merging a project (status flip) refreshes and decreases live project count.
	if err := e.Store.PutProject(&kb.Project{Slug: "beta", Name: "Beta", Status: "merged"}); err != nil {
		t.Fatal(err)
	}
	atMerge := setNow(base.Add(64 * time.Minute))
	if _, err := s.kbStats(context.Background(), e, atMerge); err != nil {
		t.Fatal(err)
	}
	waitKBCountsRefresh(t, s)
	st, err = s.kbStats(context.Background(), e, atMerge.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if st.Entries.Projects != 1 || st.Entries.Total != 4 {
		t.Fatalf("after project merge counts = %+v, want projects=1 total=4", st.Entries)
	}
	if got := scans.Load(); got != 3 {
		t.Fatalf("scans after merge = %d, want 3", got)
	}

	// Forgetting a source removes its chat, person, and doc and refreshes accurately.
	if _, err := e.ForgetSource("src"); err != nil {
		t.Fatal(err)
	}
	atForget := setNow(base.Add(65 * time.Minute))
	if _, err := s.kbStats(context.Background(), e, atForget); err != nil {
		t.Fatal(err)
	}
	waitKBCountsRefresh(t, s)
	st, err = s.kbStats(context.Background(), e, atForget.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if st.Entries.Chats != 0 || st.Entries.People != 0 || st.Entries.Docs != 0 || st.Entries.Projects != 1 || st.Entries.Total != 1 {
		t.Fatalf("after ForgetSource counts = %+v, want projects=1 total=1", st.Entries)
	}
	if got := scans.Load(); got != 4 {
		t.Fatalf("scans after ForgetSource = %d, want 4", got)
	}

	// External filesystem addition behind Store's back is detected at the next periodic directory stat check.
	extDoc := filepath.Join(e.Store.Dir, kb.KindDoc, "ext-doc.json")
	if err := os.WriteFile(extDoc, []byte(`{"kind":"docs","id":"ext-doc","title":"External Doc"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	futureMtime := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(filepath.Join(e.Store.Dir, kb.KindDoc), futureMtime, futureMtime); err != nil {
		t.Fatal(err)
	}
	atExt := setNow(base.Add(67 * time.Minute))
	if _, err := s.kbStats(context.Background(), e, atExt); err != nil {
		t.Fatal(err)
	}
	waitKBCountsRefresh(t, s)
	st, err = s.kbStats(context.Background(), e, atExt.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if st.Entries.Docs != 1 || st.Entries.Total != 2 {
		t.Fatalf("after external doc write counts = %+v, want docs=1 total=2", st.Entries)
	}
	if got := scans.Load(); got != 5 {
		t.Fatalf("scans after external write = %d, want 5", got)
	}
}

// Concurrent stats readers and entity mutations must be race-free and converge to the final count.
func TestKBCountsRefreshConcurrentReadsAndMutationsRace(t *testing.T) {
	s := kbServiceOn(t, newFakeHub(), newKBStore(), t.TempDir(), nil)
	e := kbEng(t, s)

	s.kbDisk.mu.Lock()
	s.kbDisk.dir = e.Store.Dir
	s.kbDisk.at = time.Now().Add(24 * time.Hour)
	s.kbDisk.mu.Unlock()
	s.kbCounts.maxYield = time.Millisecond

	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				_, _ = s.kbStats(context.Background(), e, time.Now())
			}
		}()
	}

	for i := range 8 {
		slug := fmt.Sprintf("proj-%d", i)
		if err := e.Store.PutProject(&kb.Project{Slug: slug, Name: slug}); err != nil {
			close(stop)
			wg.Wait()
			t.Fatal(err)
		}
	}
	close(stop)
	wg.Wait()

	// Drain any in-flight scan and trigger one final check to converge after concurrent mutations.
	for range 4 {
		waitKBCountsRefresh(t, s)
		st, err := s.kbStats(context.Background(), e, time.Now().Add(2*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if st.CountsReady && st.Entries.Projects == 8 {
			return
		}
	}
	waitKBCountsRefresh(t, s)
	st, err := s.kbStats(context.Background(), e, time.Now().Add(4*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if !st.CountsReady || st.Entries.Projects != 8 {
		t.Fatalf("final concurrent counts = %+v (ready=%v), want projects=8", st.Entries, st.CountsReady)
	}
}
