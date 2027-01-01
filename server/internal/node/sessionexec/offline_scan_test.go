package sessionexec_test

import (
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"pgregory.net/rapid"
)

type fakeOfflineStore struct {
	mu      sync.Mutex
	gate    sessionexec.OfflineScanGate
	at      time.Time
	scanDur time.Duration
	home    string
	list    []string
	desktop string
	gen     uint64
}

func (s *fakeOfflineStore) forget() {
	s.mu.Lock()
	s.gen++
	s.at = time.Time{}
	s.mu.Unlock()
}

func (s *fakeOfflineStore) desktopFor(key string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.home != key {
		return ""
	}
	return s.desktop
}

func (s *fakeOfflineStore) get(key string, now func() time.Time, scan func() ([]string, string)) []string {
	return sessionexec.GetOfflineScan(&s.gate, key, now,
		func(k string, t time.Time) sessionexec.OfflineCacheSnapshot[string] {
			s.mu.Lock()
			defer s.mu.Unlock()
			return sessionexec.CheckOfflineCache(s.at, s.scanDur, s.home, s.list, s.gen, k, t)
		},
		func(k string, startGen uint64, res sessionexec.OfflineCacheResult[string, string], t time.Time) {
			s.mu.Lock()
			defer s.mu.Unlock()
			sessionexec.CommitOfflineScan(&s.at, &s.scanDur, &s.home, &s.list, &s.desktop, s.gen, k, startGen, res, t)
		},
		scan,
	)
}

// TestOfflineScanGateDoesNotBlockInvalidateOrDesktopRead proves that while a full
// offline scan is blocked inside scan(), both forget() and desktopFor() return
// immediately without contending on the scan gate, and that invalidation mid-scan
// leaves the cache marked stale so the next caller rescans instead of pinning
// stale rows.
func TestOfflineScanGateDoesNotBlockInvalidateOrDesktopRead(t *testing.T) {
	now := time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC)
	store := &fakeOfflineStore{
		home:    "/home/user",
		desktop: "prev-desktop",
		list:    []string{"old"},
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	var scanCalls atomic.Int32
	firstDone := make(chan []string, 1)

	go func() {
		firstDone <- store.get("/home/user", func() time.Time { return now }, func() ([]string, string) {
			n := scanCalls.Add(1)
			if n == 1 {
				close(entered)
				<-release
				return []string{"stale-scan"}, "stale-desktop"
			}
			return []string{"fresh-scan"}, "fresh-desktop"
		})
	}()

	<-entered

	// Both desktopFor and forget must complete while the scan is blocked.
	opDone := make(chan string, 1)
	go func() {
		gotDesktop := store.desktopFor("/home/user")
		store.forget()
		opDone <- gotDesktop
	}()

	select {
	case gotDesktop := <-opDone:
		if gotDesktop != "prev-desktop" {
			t.Fatalf("desktopFor during scan = %q, want prev-desktop", gotDesktop)
		}
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("forget / desktopFor blocked while offline scan was running")
	}

	close(release)
	gotFirst := <-firstDone
	if !slices.Equal(gotFirst, []string{"stale-scan"}) {
		t.Fatalf("first caller got %v, want [stale-scan]", gotFirst)
	}

	// Cache must remain stale (at.IsZero()) after mid-scan invalidation; old desktop stays intact.
	store.mu.Lock()
	atZero := store.at.IsZero()
	desk := store.desktop
	store.mu.Unlock()
	if !atZero {
		t.Fatal("mid-scan invalidation was overwritten as fresh cache")
	}
	if desk != "prev-desktop" {
		t.Fatalf("mid-scan invalidated scan overwrote desktop = %q, want prev-desktop", desk)
	}

	// Next caller must rescan with the newer configuration.
	gotSecond := store.get("/home/user", func() time.Time { return now }, func() ([]string, string) {
		scanCalls.Add(1)
		return []string{"fresh-scan"}, "fresh-desktop"
	})
	if !slices.Equal(gotSecond, []string{"fresh-scan"}) {
		t.Fatalf("second caller got %v, want [fresh-scan]", gotSecond)
	}
	if scanCalls.Load() != 2 {
		t.Fatalf("scan calls = %d, want 2", scanCalls.Load())
	}
	if got := store.desktopFor("/home/user"); got != "fresh-desktop" {
		t.Fatalf("desktopFor after fresh scan = %q, want fresh-desktop", got)
	}
}

// TestOfflineScanGateCoalescesConcurrentCallers proves that two concurrent callers
// arriving on a cold cache execute scan() exactly once via double-checked freshness.
func TestOfflineScanGateCoalescesConcurrentCallers(t *testing.T) {
	now := time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC)
	store := &fakeOfflineStore{}

	entered := make(chan struct{})
	release := make(chan struct{})
	var scanCalls atomic.Int32

	var wg sync.WaitGroup
	results := make([][]string, 2)
	for i := range 2 {
		wg.Go(func() {
			results[i] = store.get("/home/user", func() time.Time { return now }, func() ([]string, string) {
				if scanCalls.Add(1) == 1 {
					close(entered)
					<-release
				}
				return []string{"shared-result"}, "shared-desktop"
			})
		})
	}

	<-entered
	// Start a third concurrent caller after the first is definitely inside scan().
	thirdDone := make(chan []string, 1)
	go func() {
		thirdDone <- store.get("/home/user", func() time.Time { return now }, func() ([]string, string) {
			scanCalls.Add(1)
			return []string{"unexpected"}, ""
		})
	}()
	close(release)
	wg.Wait()
	third := <-thirdDone

	if scanCalls.Load() != 1 {
		t.Fatalf("concurrent callers ran scan %d times, want 1", scanCalls.Load())
	}
	for i, r := range [][]string{results[0], results[1], third} {
		if !slices.Equal(r, []string{"shared-result"}) {
			t.Fatalf("caller %d got %v, want [shared-result]", i, r)
		}
	}
}

// TestOfflineWavePrewarmerMatchesSerialAndNeverWarmsOverCap uses rapid property
// testing to verify that bounded-wave prewarming produces the exact same listed
// output, order, duplicate-ID handling, bucket limits, ownedOnly quotas, and
// rejection backfills as a purely serial reference loop, and never warms candidates
// beyond open bucket slots.
func TestOfflineWavePrewarmerMatchesSerialAndNeverWarmsOverCap(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		const numBuckets = 4
		nCands := rapid.IntRange(0, 60).Draw(t, "nCands")
		idPool := rapid.IntRange(1, 25).Draw(t, "idPool")
		limits := make([]int, numBuckets)
		for b := range numBuckets {
			limits[b] = rapid.IntRange(0, 8).Draw(t, fmt.Sprintf("limit_%d", b))
		}
		limits[2] = nCands // keptOnes-like unbounded bucket
		ownedOnly := rapid.Bool().Draw(t, "ownedOnly")

		type cand struct {
			id      string
			bucket  int
			owned   bool
			hidden  bool
			oneShot bool
			elig    bool
			tag     int
		}
		cands := make([]cand, nCands)
		for i := range nCands {
			cands[i] = cand{
				id:      fmt.Sprintf("id-%02d", rapid.IntRange(0, idPool-1).Draw(t, fmt.Sprintf("id_%d", i))),
				bucket:  rapid.IntRange(0, numBuckets-1).Draw(t, fmt.Sprintf("bucket_%d", i)),
				owned:   ownedOnly && rapid.Bool().Draw(t, fmt.Sprintf("owned_%d", i)),
				hidden:  rapid.Bool().Draw(t, fmt.Sprintf("hidden_%d", i)),
				oneShot: rapid.Bool().Draw(t, fmt.Sprintf("oneShot_%d", i)),
				elig:    rapid.Bool().Draw(t, fmt.Sprintf("elig_%d", i)),
				tag:     i,
			}
		}

		// Serial reference implementation matching sessions_offline.go semantics.
		var serialOut []int
		{
			counted := make([]int, numBuckets)
			ownedCounted := make([]int, numBuckets)
			listed := map[string]bool{}
			for _, c := range cands {
				if listed[c.id] {
					continue
				}
				if counted[c.bucket] >= limits[c.bucket] && (!c.owned || ownedCounted[c.bucket] >= limits[c.bucket]) {
					continue
				}
				if c.oneShot {
					continue
				}
				listed[c.id] = true
				if c.hidden {
					continue
				}
				if !c.elig {
					continue
				}
				serialOut = append(serialOut, c.tag)
				counted[c.bucket]++
				if c.owned {
					ownedCounted[c.bucket]++
				}
			}
		}

		// Concurrent wave prewarmer implementation.
		var waveOut []int
		evalCounts := make([]atomic.Int32, nCands)
		{
			counted := make([]int, numBuckets)
			ownedCounted := make([]int, numBuckets)
			listed := map[string]bool{}
			prewarm := sessionexec.NewOfflineWavePrewarmer(nCands, limits, 4,
				func(j int) sessionexec.OfflineWaveSpec {
					c := cands[j]
					return sessionexec.NewOfflineWaveSpec(c.id, c.bucket, c.owned, c.hidden)
				},
				func(j int) (int, bool) {
					evalCounts[j].Add(1)
					if cands[j].oneShot {
						return 0, true
					}
					return cands[j].tag, false
				},
			)
			for i, c := range cands {
				if listed[c.id] {
					continue
				}
				if counted[c.bucket] >= limits[c.bucket] && (!c.owned || ownedCounted[c.bucket] >= limits[c.bucket]) {
					continue
				}
				tag, skipped := prewarm.Eval(i, counted, ownedCounted, listed)
				if skipped {
					continue
				}
				listed[c.id] = true
				if c.hidden {
					continue
				}
				if !c.elig {
					continue
				}
				waveOut = append(waveOut, tag)
				counted[c.bucket]++
				if c.owned {
					ownedCounted[c.bucket]++
				}
			}
		}

		if !slices.Equal(waveOut, serialOut) {
			t.Fatalf("wave output %v != serial output %v", waveOut, serialOut)
		}
		for i := range nCands {
			if got := evalCounts[i].Load(); got > 1 {
				t.Fatalf("candidate %d evaluated %d times, want <= 1", i, got)
			}
		}
	})
}

// TestOfflineWavePrewarmerPropagatesWorkerPanic verifies that a panic inside an
// eval callback aborts sibling dispatch and re-panics on the caller goroutine.
func TestOfflineWavePrewarmerPropagatesWorkerPanic(t *testing.T) {
	const total = 16
	limits := []int{total}
	counted := []int{0}
	ownedCounted := []int{0}
	listed := map[string]bool{}
	prewarm := sessionexec.NewOfflineWavePrewarmer(total, limits, 4,
		func(j int) sessionexec.OfflineWaveSpec {
			return sessionexec.NewOfflineWaveSpec(fmt.Sprintf("id-%d", j), 0, false, false)
		},
		func(j int) (int, bool) {
			if j == 3 {
				panic("offline-wave-boom")
			}
			return j, false
		},
	)

	defer func() {
		r := recover()
		if r != "offline-wave-boom" {
			t.Fatalf("recover() = %v, want offline-wave-boom", r)
		}
	}()
	_, _ = prewarm.Eval(0, counted, ownedCounted, listed)
	t.Fatal("expected Eval to re-panic")
}

// TestOfflineWaveNeverWarmsOverCap verifies that when every bucket in the first
// wave is satisfied without rejections, over-cap candidates past the limit are
// never evaluated.
func TestOfflineWaveNeverWarmsOverCap(t *testing.T) {
	const capSize = 5
	const total = 20
	limits := []int{capSize}
	counted := []int{0}
	ownedCounted := []int{0}
	listed := map[string]bool{}
	evals := make([]atomic.Int32, total)
	prewarm := sessionexec.NewOfflineWavePrewarmer(total, limits, 4,
		func(j int) sessionexec.OfflineWaveSpec {
			return sessionexec.NewOfflineWaveSpec(fmt.Sprintf("id-%d", j), 0, false, false)
		},
		func(j int) (int, bool) {
			evals[j].Add(1)
			return j, false
		},
	)

	for i := range total {
		if counted[0] >= limits[0] {
			continue
		}
		_, skipped := prewarm.Eval(i, counted, ownedCounted, listed)
		if skipped {
			continue
		}
		listed[fmt.Sprintf("id-%d", i)] = true
		counted[0]++
	}
	for i := capSize; i < total; i++ {
		if evals[i].Load() != 0 {
			t.Fatalf("over-cap candidate %d was warmed (%d times), want 0", i, evals[i].Load())
		}
	}
}
