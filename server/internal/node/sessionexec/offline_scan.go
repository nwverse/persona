// Offline scan cache coordination and bounded-wave candidate prewarming.
//
//persona:layer application
package sessionexec

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/sessionhistory/historyread"
)

// OfflineScanGate serializes full offline transcript scans independently of the
// short-lived metadata lock so invalidations and desktop-index reads never block
// behind a running filesystem scan. Its zero value is ready to use.
type OfflineScanGate struct {
	mu sync.Mutex
}

// OfflineCacheResult is produced by one full offline scan outside the state lock.
type OfflineCacheResult[S any, D any] struct {
	list    []S
	desktop D
	dur     time.Duration
}

// OfflineCacheSnapshot is a read-only view of the current cache state taken under
// the caller's short state lock.
type OfflineCacheSnapshot[S any] struct {
	list     []S
	fresh    bool
	startGen uint64
}

// Fresh reports whether the snapshot satisfied the TTL and key checks.
func (s OfflineCacheSnapshot[S]) Fresh() bool { return s.fresh }

// List returns the cached slice when Fresh is true.
func (s OfflineCacheSnapshot[S]) List() []S { return s.list }

// StartGen returns the invalidation generation observed when a refresh begins.
func (s OfflineCacheSnapshot[S]) StartGen() uint64 { return s.startGen }

// CheckOfflineCache evaluates freshness under the caller's lock and returns a
// snapshot (with the current generation when a scan is needed).
func CheckOfflineCache[S any](
	at time.Time, scanDur time.Duration, home string, list []S, gen uint64,
	key string, now time.Time,
) OfflineCacheSnapshot[S] {
	if !at.IsZero() && now.Sub(at) <= OfflineRefreshTTL(scanDur) && home == key {
		return OfflineCacheSnapshot[S]{list: list, fresh: true, startGen: gen}
	}
	return OfflineCacheSnapshot[S]{startGen: gen}
}

// CommitOfflineScan writes res back into the caller's state fields under the
// caller's lock. When the invalidation generation advanced while the scan was
// running, the result is not marked fresh (at stays zero) so the next caller
// rescans with the newer configuration instead of pinning stale rows.
func CommitOfflineScan[S any, D any](
	at *time.Time, scanDur *time.Duration, home *string, list *[]S, desktop *D, gen uint64,
	key string, startGen uint64, res OfflineCacheResult[S, D], now time.Time,
) {
	if gen != startGen {
		*at = time.Time{}
		return
	}
	*list = res.list
	*desktop = res.desktop
	*scanDur = res.dur
	*at = now
	*home = key
}

// GetOfflineScan returns a fresh cached offline list or runs scan under g
// without holding the caller's short state lock during scan, using double-checked
// freshness so concurrent callers share a single scan.
func GetOfflineScan[S any, D any](
	g *OfflineScanGate,
	key string,
	now func() time.Time,
	check func(key string, now time.Time) OfflineCacheSnapshot[S],
	commit func(key string, startGen uint64, res OfflineCacheResult[S, D], now time.Time),
	scan func() ([]S, D),
) []S {
	if snap := check(key, now()); snap.fresh {
		return snap.list
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	snap := check(key, now())
	if snap.fresh {
		return snap.list
	}
	started := now()
	list, desktop := scan()
	finished := now()
	commit(key, snap.startGen, OfflineCacheResult[S, D]{
		list:    list,
		desktop: desktop,
		dur:     finished.Sub(started),
	}, finished)
	return list
}

// OfflineWaveSpec describes one candidate in the newest-first scanOffline slice
// for bounded-wave prewarming.
type OfflineWaveSpec struct {
	id     string
	bucket int
	owned  bool
	hidden bool
}

// NewOfflineWaveSpec constructs an OfflineWaveSpec for CollectOfflineWave.
func NewOfflineWaveSpec(id string, bucket int, owned, hidden bool) OfflineWaveSpec {
	return OfflineWaveSpec{id: id, bucket: bucket, owned: owned, hidden: hidden}
}

// CollectOfflineWave scans cands[start:] in newest-first order and returns the
// indices of un-warmed candidates that fit inside the remaining per-bucket
// budgets (counted/ownedCounted vs limit) and have not already been listed or
// statically hidden. Already-warmed non-skipped candidates still in cands[start:]
// reserve their bucket budget first so a follow-up wave never reaches past the
// cap for over-cap files.
func CollectOfflineWave(
	cands []OfflineWaveSpec,
	start int,
	limit, counted, ownedCounted []int,
	listed map[string]bool,
	warmed []bool,
	skipped []bool,
) []int {
	if start < 0 || start >= len(cands) {
		return nil
	}
	rem := make([]int, len(limit))
	ownedRem := make([]int, len(limit))
	anyOpen := false
	for b := range limit {
		if r := limit[b] - counted[b]; r > 0 {
			rem[b] = r
			anyOpen = true
		}
		if r := limit[b] - ownedCounted[b]; r > 0 {
			ownedRem[b] = r
			anyOpen = true
		}
	}
	if !anyOpen {
		return nil
	}
	var wave []int
	seen := make(map[string]bool)
	for i := start; i < len(cands); i++ {
		c := cands[i]
		if c.hidden || listed[c.id] || seen[c.id] {
			continue
		}
		if warmed[i] {
			if len(skipped) > i && skipped[i] {
				continue
			}
			if rem[c.bucket] <= 0 && (!c.owned || ownedRem[c.bucket] <= 0) {
				continue
			}
			seen[c.id] = true
			if rem[c.bucket] > 0 {
				rem[c.bucket]--
			}
			if c.owned && ownedRem[c.bucket] > 0 {
				ownedRem[c.bucket]--
			}
			continue
		}
		if rem[c.bucket] <= 0 && (!c.owned || ownedRem[c.bucket] <= 0) {
			continue
		}
		seen[c.id] = true
		if rem[c.bucket] > 0 {
			rem[c.bucket]--
		}
		if c.owned && ownedRem[c.bucket] > 0 {
			ownedRem[c.bucket]--
		}
		wave = append(wave, i)
	}
	return wave
}

// OfflineWaveEval holds one prewarmed candidate's oneShotRun verdict and quick
// metadata (populated only when not skipped by oneShotRun).
type OfflineWaveEval[M any] struct {
	skipped bool
	meta    M
}

// OfflineWavePrewarmer lazily evaluates bounded waves of candidates using
// historyread.CollectBounded as the caller consumes them newest-first.
type OfflineWavePrewarmer[M any] struct {
	specs      []OfflineWaveSpec
	limit      []int
	warmed     []bool
	skipped    []bool
	evals      []OfflineWaveEval[M]
	maxWorkers int
	eval       func(idx int) (meta M, skip bool)
}

// NewOfflineWavePrewarmer builds a prewarmer for one scanOffline pass.
func NewOfflineWavePrewarmer[M any](
	n int,
	limit []int,
	maxWorkers int,
	spec func(idx int) OfflineWaveSpec,
	eval func(idx int) (meta M, skip bool),
) *OfflineWavePrewarmer[M] {
	specs := make([]OfflineWaveSpec, n)
	for i := range n {
		specs[i] = spec(i)
	}
	return &OfflineWavePrewarmer[M]{
		specs:      specs,
		limit:      limit,
		warmed:     make([]bool, n),
		skipped:    make([]bool, n),
		evals:      make([]OfflineWaveEval[M], n),
		maxWorkers: maxWorkers,
		eval:       eval,
	}
}

// Eval returns the candidate's (meta, skipped) result, triggering a bounded
// concurrent prewarm wave from idx onward when idx has not been warmed yet.
// Worker panics abort sibling dispatch and re-panic on the caller goroutine.
func (p *OfflineWavePrewarmer[M]) Eval(idx int, counted, ownedCounted []int, listed map[string]bool) (M, bool) {
	if !p.warmed[idx] {
		wave := CollectOfflineWave(p.specs, idx, p.limit, counted, ownedCounted, listed, p.warmed, p.skipped)
		if len(wave) > 0 {
			type item struct {
				idx int
				res OfflineWaveEval[M]
			}
			got, _ := historyread.CollectBounded(context.Background(), wave, p.maxWorkers, func(j int) (item, bool) {
				m, skip := p.eval(j)
				return item{idx: j, res: OfflineWaveEval[M]{skipped: skip, meta: m}}, true
			})
			for _, g := range got {
				p.warmed[g.idx] = true
				p.skipped[g.idx] = g.res.skipped
				p.evals[g.idx] = g.res
			}
		}
		if !p.warmed[idx] {
			m, skip := p.eval(idx)
			p.warmed[idx] = true
			p.skipped[idx] = skip
			p.evals[idx] = OfflineWaveEval[M]{skipped: skip, meta: m}
		}
	}
	e := p.evals[idx]
	return e.meta, e.skipped
}
