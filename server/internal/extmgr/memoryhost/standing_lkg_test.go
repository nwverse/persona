package memoryhost

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/rpc"
)

type lkgTestRuntime struct {
	signals Signals
	epoch   atomic.Uint64
}

func (r *lkgTestRuntime) MemoryProcess() *host.Proc { return nil }
func (r *lkgTestRuntime) MemoryEpoch() *uint64 {
	epoch := r.epoch.Load()
	return &epoch
}
func (r *lkgTestRuntime) MemorySignals() *Signals { return &r.signals }

type lkgTestCaller struct {
	mu    sync.Mutex
	mode  string
	calls int
	page  []byte
	delay time.Duration
}

func (c *lkgTestCaller) setMode(mode string) {
	c.mu.Lock()
	c.mode = mode
	c.mu.Unlock()
}

func (c *lkgTestCaller) setDelay(delay time.Duration) {
	c.mu.Lock()
	c.delay = delay
	c.mu.Unlock()
}

func (c *lkgTestCaller) callCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

func (c *lkgTestCaller) Call(ctx context.Context, method string, params, out any) error {
	c.mu.Lock()
	c.calls++
	mode := c.mode
	page := c.page
	delay := c.delay
	c.mu.Unlock()
	if method != "memory.entries" {
		return fmt.Errorf("unexpected method %s", method)
	}
	if delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
		}
	}
	switch mode {
	case "timeout":
		return context.DeadlineExceeded
	case "transient":
		return rpc.ErrClosed
	case "empty":
		page = []byte(`{"entries":[],"tagged":true,"has_more":false,"standing_first":true}`)
	}
	*(out.(*json.RawMessage)) = page
	return nil
}

type lkgTestLog struct {
	mu     sync.Mutex
	lines  []string
	events chan string
}

func (l *lkgTestLog) logf(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	l.mu.Lock()
	l.lines = append(l.lines, line)
	l.mu.Unlock()
	select {
	case l.events <- line:
	default:
	}
}

func (l *lkgTestLog) drain() {
	for {
		select {
		case <-l.events:
		default:
			return
		}
	}
}

func (l *lkgTestLog) waitFor(t *testing.T, text string) {
	t.Helper()
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	for {
		select {
		case line := <-l.events:
			if strings.Contains(line, text) {
				return
			}
		case <-timer.C:
			l.mu.Lock()
			lines := append([]string(nil), l.lines...)
			l.mu.Unlock()
			if len(lines) > 12 {
				lines = lines[len(lines)-12:]
			}
			t.Fatalf("timed out waiting for log containing %q; recent logs: %v", text, lines)
		}
	}
}

func (l *lkgTestLog) contains(text string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, line := range l.lines {
		if strings.Contains(line, text) {
			return true
		}
	}
	return false
}

func newLKGTestService(t *testing.T) (testHost, *lkgTestRuntime, *lkgTestCaller, *atomic.Uint64, *lkgTestLog, func(time.Duration)) {
	t.Helper()
	hp := &lkgTestRuntime{}
	gen := &atomic.Uint64{}
	gen.Store(1)
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	var nowNanos atomic.Int64
	nowNanos.Store(now.UnixNano())
	caller := &lkgTestCaller{}
	page := wire.MemoryEntriesResult{Tagged: true, StandingFirst: true, Entries: []wire.MemoryEntry{
		{ID: "rule-a", Text: "qa: keep rule A", Status: "active", Standing: true, Domain: "work"},
		{ID: "rule-b", Text: "qa: keep rule B", Status: "active", Standing: true, Domain: "work"},
		{ID: "rule-c", Text: "qa: keep rule C", Status: "active", Standing: true, Domain: "work"},
		{ID: "fact-d", Text: "qa: dynamic fact", Status: "active", Domain: "work"},
	}}
	raw, err := json.Marshal(page)
	if err != nil {
		t.Fatal(err)
	}
	caller.page = raw
	log := &lkgTestLog{events: make(chan string, 128)}
	reg := memorySourceRegistry(t, map[string]string{"qa-memory": `{"memory_sources":[{"id":"memory","name":"Memory"}]}`})
	_, settingsEpoch := reg.SnapshotExactWithSettingsEpoch("qa-memory")
	hp.epoch.Store(settingsEpoch)
	tracker := &Tracker{generationOf: func(Runtime) uint64 { return gen.Load() }}
	tracker.now = func() time.Time { return time.Unix(0, nowNanos.Load()) }
	tracker.openCaller = func(string) Caller { return caller }
	sources := &Sources{
		registry: reg, tracker: tracker, logf: log.logf,
		lookup: func(id string) Runtime {
			if id == "qa-memory" {
				return hp
			}
			return nil
		},
		sameRevision: func(a, b *extension.Extension) bool {
			return a != nil && b != nil && a.Record.ID == b.Record.ID && a.Manifest == b.Manifest
		},
	}
	h := testHost{&Service{
		started: func() bool { return true }, member: func() bool { return false }, sources: sources,
	}}
	t.Cleanup(func() { tracker.lkg.waitIdle() })
	return h, hp, caller, gen, log, func(d time.Duration) { nowNanos.Add(d.Nanoseconds()) }
}

func readLKGStanding(ctx context.Context, h testHost) ([]string, error) {
	return readLKGStandingBounds(ctx, h, memoryTestBounds())
}

func readLKGStandingBounds(ctx context.Context, h testHost, b MemoryReadBounds) ([]string, error) {
	reads := h.MemorySourceReads(ctx, b)
	if len(reads) != 1 {
		return nil, fmt.Errorf("got %d source reads, want 1", len(reads))
	}
	if reads[0].Err != nil {
		return nil, reads[0].Err
	}
	var ids []string
	for _, page := range reads[0].Pages {
		for _, entry := range page.Entries {
			if entry.Status == "active" && entry.Standing {
				ids = append(ids, entry.ID)
			}
		}
	}
	return ids, nil
}

func requireLKGIDs(t *testing.T, got, want []string) {
	t.Helper()
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("standing ids = %v, want %v", got, want)
	}
}

func TestStandingLKG100Rounds(t *testing.T) {
	h, _, caller, gen, log, _ := newLKGTestService(t)
	ctx := assistantwire.WithStandingMemoryRead(t.Context())
	want := []string{"rule-a", "rule-b", "rule-c"}

	ids, err := readLKGStanding(ctx, h)
	if err != nil {
		t.Fatal(err)
	}
	requireLKGIDs(t, ids, want)

	zeroRounds := 0
	for round := 0; round < 100; round++ {
		if round > 0 && round%25 == 0 {
			gen.Add(1)
			caller.setMode("timeout")
			if ids, err := readLKGStanding(ctx, h); err == nil || len(ids) != 0 {
				t.Fatalf("round %d: restart must invalidate immediately, ids=%v err=%v", round, ids, err)
			}
			caller.setMode("healthy")
			ids, err := readLKGStanding(ctx, h)
			if err != nil {
				t.Fatalf("round %d: rebuild after restart: %v", round, err)
			}
			requireLKGIDs(t, ids, want)
		}

		switch round % 3 {
		case 0:
			caller.setMode("timeout")
		case 1:
			caller.setMode("transient")
		default:
			caller.setMode("healthy")
		}

		if round%10 == 9 {
			var wg sync.WaitGroup
			errs := make(chan error, 8)
			for range 8 {
				wg.Go(func() {
					ids, err := readLKGStanding(ctx, h)
					if err != nil {
						errs <- err
						return
					}
					if len(ids) == 0 {
						errs <- fmt.Errorf("zero standing entries")
						return
					}
					if fmt.Sprint(ids) != fmt.Sprint(want) {
						errs <- fmt.Errorf("incomplete standing set %v", ids)
					}
				})
			}
			wg.Wait()
			close(errs)
			for err := range errs {
				t.Fatalf("concurrent round %d: %v", round, err)
			}
			continue
		}

		ids, err := readLKGStanding(ctx, h)
		if err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
		if len(ids) == 0 {
			zeroRounds++
		}
		if fmt.Sprint(ids) != fmt.Sprint(want) {
			t.Fatalf("round %d: incomplete standing set %v", round, ids)
		}
	}
	if zeroRounds != 0 {
		t.Fatalf("zero-entry rounds = %d, want 0", zeroRounds)
	}
	if !log.contains("standing_lkg_served") {
		t.Fatal("missing standing_lkg_served observation")
	}
	if !log.contains("standing_lkg_live") {
		t.Fatal("missing standing_lkg_live observation")
	}
}

func TestStandingLKGCacheOnlySkipsProvider(t *testing.T) {
	h, _, caller, _, _, _ := newLKGTestService(t)
	live := assistantwire.WithStandingMemoryRead(t.Context())
	want := []string{"rule-a", "rule-b", "rule-c"}
	if _, err := readLKGStanding(live, h); err != nil {
		t.Fatal(err)
	}
	calls := caller.callCount()
	caller.setMode("timeout")
	cacheOnly := assistantwire.WithMemoryLKGOnly(live)
	ids, err := readLKGStanding(cacheOnly, h)
	if err != nil {
		t.Fatal(err)
	}
	requireLKGIDs(t, ids, want)
	if got := caller.callCount(); got != calls {
		t.Fatalf("cache-only read made %d provider calls, want 0", got-calls)
	}
}

func TestStandingLKGInvalidationIsImmediate(t *testing.T) {
	tests := []struct {
		name   string
		reason string
		act    func(t *testing.T, h testHost, hp *lkgTestRuntime, gen *atomic.Uint64, advance func(time.Duration))
	}{
		{
			name: "changed", reason: "reason=changed",
			act: func(t *testing.T, h testHost, _ *lkgTestRuntime, _ *atomic.Uint64, _ func(time.Duration)) {
				p := h.sources.registry.SnapshotExact("qa-memory")
				h.sources.Changed(h.sources.lookup("qa-memory"), p, nil)
			},
		},
		{
			name: "scope grant", reason: "reason=scope",
			act: func(_ *testing.T, _ testHost, hp *lkgTestRuntime, _ *atomic.Uint64, _ func(time.Duration)) {
				hp.epoch.Add(1)
			},
		},
		{
			name: "confirmed empty", reason: "reason=confirmed_empty",
			act: func(t *testing.T, h testHost, _ *lkgTestRuntime, _ *atomic.Uint64, _ func(time.Duration)) {
				// The caller mode is switched by the test wrapper after this action.
			},
		},
		{
			name: "config disabled", reason: "reason=config",
			act: func(_ *testing.T, h testHost, _ *lkgTestRuntime, _ *atomic.Uint64, _ func(time.Duration)) {
				h.sources.ConfigChanged(extension.Change{ID: "qa-memory", Kind: "config"})
			},
		},
		{
			name: "restart", reason: "reason=restart",
			act: func(_ *testing.T, h testHost, hp *lkgTestRuntime, gen *atomic.Uint64, _ func(time.Duration)) {
				gen.Add(1)
				p := h.sources.registry.SnapshotExact("qa-memory")
				h.sources.SourceUp(hp, p)
			},
		},
		{
			name: "ttl", reason: "reason=ttl",
			act: func(_ *testing.T, _ testHost, _ *lkgTestRuntime, _ *atomic.Uint64, advance func(time.Duration)) {
				advance(standingLKGMaxAge + time.Minute)
			},
		},
		{
			name: "purge fence", reason: "",
			act: func(_ *testing.T, h testHost, _ *lkgTestRuntime, _ *atomic.Uint64, _ func(time.Duration)) {
				h.sources.tracker.fence(1)
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h, hp, caller, gen, log, advance := newLKGTestService(t)
			ctx := assistantwire.WithStandingMemoryRead(t.Context())
			if _, err := readLKGStanding(ctx, h); err != nil {
				t.Fatal(err)
			}
			if tc.name == "confirmed empty" {
				caller.setMode("empty")
				if ids, err := readLKGStanding(ctx, h); err != nil || len(ids) != 0 {
					t.Fatalf("confirmed empty read ids=%v err=%v", ids, err)
				}
			} else {
				tc.act(t, h, hp, gen, advance)
			}
			caller.setMode("timeout")
			for round := range 2 {
				ids, err := readLKGStanding(ctx, h)
				if err == nil || len(ids) != 0 {
					t.Fatalf("round %d after invalidation: ids=%v err=%v, want fail-closed empty", round, ids, err)
				}
			}
			if tc.reason != "" && !log.contains(tc.reason) {
				t.Fatalf("missing invalidation observation %q", tc.reason)
			}
		})
	}
}

func TestStandingLKGConcurrentReadsAndChanges(t *testing.T) {
	h, _, caller, _, _, _ := newLKGTestService(t)
	ctx := assistantwire.WithStandingMemoryRead(t.Context())
	if _, err := readLKGStanding(ctx, h); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for worker := range 8 {
		wg.Go(func() {
			for round := range 20 {
				if (worker+round)%4 == 0 {
					caller.setMode("timeout")
				} else {
					caller.setMode("healthy")
				}
				_, _ = readLKGStanding(ctx, h)
			}
		})
	}
	wg.Go(func() {
		for range 10 {
			p := h.sources.registry.SnapshotExact("qa-memory")
			h.sources.Changed(nil, p, nil)
		}
	})
	wg.Wait()
}

func TestStandingLKGSlowReadRefillsWithoutStarvation(t *testing.T) {
	h, _, caller, _, log, advance := newLKGTestService(t)
	caller.setDelay(260 * time.Millisecond)
	bounds := memoryTestBounds()
	bounds.CallTimeout = 2 * time.Second
	bounds.ReadTimeout = 10 * time.Second
	ctx := assistantwire.WithStandingMemoryRead(t.Context())
	want := []string{"rule-a", "rule-b", "rule-c"}

	foreground := func() ([]string, error) {
		readCtx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
		defer cancel()
		return readLKGStandingBounds(readCtx, h, bounds)
	}

	// A cold cache has nothing to serve on the first deadline. The detached
	// completion must still publish instead of every turn canceling all progress.
	if ids, err := foreground(); err == nil || len(ids) != 0 {
		t.Fatalf("cold read ids=%v err=%v, want a bounded miss", ids, err)
	}
	log.waitFor(t, "standing_lkg_refresh_stored")
	requireLKGIDs(t, mustLKGRead(t, foreground), want)

	for round := range 100 {
		ids, err := foreground()
		if err != nil {
			t.Fatalf("round %d with refilled LKG: %v", round, err)
		}
		requireLKGIDs(t, ids, want)
	}
	h.sources.tracker.lkg.waitIdle()

	// TTL expiry also has to be refillable while every foreground attempt is
	// shorter than the complete paginated read.
	advance(standingLKGMaxAge + time.Minute)
	log.drain()
	if ids, err := foreground(); err == nil || len(ids) != 0 {
		t.Fatalf("expired LKG ids=%v err=%v, want fail-closed miss", ids, err)
	}
	log.waitFor(t, "reason=ttl")
	log.drain()
	log.waitFor(t, "standing_lkg_refresh_stored")
	for range 20 {
		requireLKGIDs(t, mustLKGRead(t, foreground), want)
	}
	h.sources.tracker.lkg.waitIdle()

	// memory.changed clears the snapshot and cancels the old generation; the
	// next detached full read belongs to the new generation and can refill.
	p := h.sources.registry.SnapshotExact("qa-memory")
	h.sources.Changed(h.sources.lookup("qa-memory"), p, nil)
	log.drain()
	if ids, err := foreground(); err == nil || len(ids) != 0 {
		t.Fatalf("changed LKG ids=%v err=%v, want fail-closed miss", ids, err)
	}
	log.drain()
	log.waitFor(t, "standing_lkg_refresh_stored")
	for range 20 {
		requireLKGIDs(t, mustLKGRead(t, foreground), want)
	}
}

func mustLKGRead(t *testing.T, read func() ([]string, error)) []string {
	t.Helper()
	ids, err := read()
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

type lkgPurgeStore struct{}

func (lkgPurgeStore) Setting(context.Context, string, any) (bool, error) { return false, nil }
func (lkgPurgeStore) UpdateSetting(context.Context, string, func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	return nil, nil
}

func TestSourceUpPreheatsStandingReadiness(t *testing.T) {
	h, hp, _, _, log, _ := newLKGTestService(t)
	h.sources.store = lkgPurgeStore{}
	p := h.sources.registry.SnapshotExact("qa-memory")
	h.sources.SourceUp(hp, p)
	log.waitFor(t, "standing_lkg_refresh_stored")
	status := h.sources.StandingInstallation(p)
	if !status.StandingReady || status.StandingEntries != 3 || status.StandingRefreshing {
		t.Fatalf("readiness = %+v, want 3 ready entries and no refresh", status)
	}
	raw, err := json.Marshal(status)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"installed_at"`) || !strings.Contains(string(raw), `"standing_ready":true`) {
		t.Fatalf("memory_installation JSON lost embedded fields: %s", raw)
	}
}

func TestStandingReadStopsAtTheFirstNonStandingRow(t *testing.T) {
	h, _, caller, _, _, _ := newLKGTestService(t)
	caller.page = []byte(`{"entries":[{"id":"rule-a","text":"qa: rule","status":"active","standing":true},{"id":"fact-b","text":"qa: later fact","status":"active"}],"tagged":true,"has_more":true,"after":"cursor-2","standing_first":true}`)
	ctx := assistantwire.WithStandingMemoryRead(t.Context())
	ids, err := readLKGStanding(ctx, h)
	if err != nil {
		t.Fatal(err)
	}
	requireLKGIDs(t, ids, []string{"rule-a"})
	if got := caller.callCount(); got != 1 {
		t.Fatalf("provider pages read = %d, want only the standing-prefix page", got)
	}
}
