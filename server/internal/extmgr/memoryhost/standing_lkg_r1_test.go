package memoryhost

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

type controlledRefreshCaller struct {
	entered      chan struct{}
	release      chan struct{}
	page         []byte
	calls        atomic.Int64
	once         sync.Once
	ignoreCancel bool
}

func (c *controlledRefreshCaller) Call(ctx context.Context, method string, params, out any) error {
	c.calls.Add(1)
	c.once.Do(func() { close(c.entered) })
	if c.ignoreCancel {
		<-c.release
	} else {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-c.release:
		}
	}
	*(out.(*json.RawMessage)) = c.page
	return nil
}

func healthyTestPage(t *testing.T) []byte {
	t.Helper()
	raw, err := json.Marshal(wire.MemoryEntriesResult{Tagged: true, StandingFirst: true, Entries: []wire.MemoryEntry{
		{ID: "rule-a", Text: "qa: rule a", Status: "active", Standing: true},
		{ID: "rule-b", Text: "qa: rule b", Status: "active", Standing: true},
		{ID: "fact-c", Text: "qa: later fact", Status: "active"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func memoryTarget(t *testing.T, h testHost) memoryEngineTarget {
	t.Helper()
	for _, src := range h.sources.registry.MemorySources() {
		if src.Extension == "qa-memory" {
			return memoryEngineTarget{source: src}
		}
	}
	t.Fatal("qa-memory target missing")
	return memoryEngineTarget{}
}

func TestRefreshPromotesStartupGenerationAndFirstTurnUsesLKG(t *testing.T) {
	h, _, caller, gen, log, _ := newLKGTestService(t)
	h.sources.purgeRevision = func() uint64 { return 0 }
	gen.Store(0)
	var generationCalls atomic.Int64
	h.sources.tracker.generationOf = func(Runtime) uint64 {
		if generationCalls.Add(1) == 1 {
			return 0
		}
		return 1
	}
	controlled := &controlledRefreshCaller{entered: make(chan struct{}), release: make(chan struct{}), page: healthyTestPage(t)}
	h.sources.tracker.openCaller = func(string) Caller { return controlled }
	target := memoryTarget(t, h)
	_, epoch := h.sources.registry.SnapshotExactWithSettingsEpoch("qa-memory")
	ledger := assistantwire.PurgeLedger{Epoch: 0}
	h.sources.startStandingRefresh(memoryTestBounds(), target, memoryReadResult{epoch: epoch}, &ledger, 0)
	select {
	case <-controlled.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("startup refresh did not enter provider call")
	}
	close(controlled.release)
	log.waitFor(t, "standing_lkg_refresh_stored")

	h.sources.tracker.openCaller = func(string) Caller { return caller }
	caller.setMode("timeout")
	ctx := assistantwire.WithStandingMemoryRead(t.Context())
	ids, err := readLKGStanding(ctx, h)
	if err != nil {
		t.Fatalf("first live turn after startup: %v", err)
	}
	requireLKGIDs(t, ids, []string{"rule-a", "rule-b"})
}

func TestStandingInstallationFencesPurgeRestartEpochAndDisable(t *testing.T) {
	type scenario string
	const (
		purge   scenario = "purge"
		restart scenario = "restart"
		epoch   scenario = "epoch"
		disable scenario = "disable"
	)
	for _, tc := range []scenario{purge, restart, epoch, disable} {
		t.Run(string(tc), func(t *testing.T) {
			h, hp, _, gen, _, _ := newLKGTestService(t)
			ctx := assistantwire.WithStandingMemoryRead(t.Context())
			if _, err := readLKGStanding(ctx, h); err != nil {
				t.Fatal(err)
			}
			var revision atomic.Uint64
			h.sources.purgeRevision = revision.Load
			p := h.sources.registry.SnapshotExact("qa-memory")
			if status := h.sources.StandingInstallation(p); !status.StandingReady || status.StandingEntries != 3 {
				t.Fatalf("initial readiness = %+v", status)
			}
			switch tc {
			case purge:
				revision.Store(10)
			case restart:
				gen.Add(1)
			case epoch:
				hp.epoch.Add(1)
			case disable:
				if err := h.sources.registry.SetEnabled(t.Context(), "qa-memory", false, "test"); err != nil {
					t.Fatal(err)
				}
			}
			for range 2 {
				status := h.sources.StandingInstallation(p)
				if status.StandingReady || status.StandingEntries != 0 {
					t.Fatalf("%s: readiness after invalidation = %+v", tc, status)
				}
			}
		})
	}
}

func TestTrackerCloseCancelsDetachedRefreshAndWaits(t *testing.T) {
	h, _, _, _, _, _ := newLKGTestService(t)
	parent, cancel := context.WithCancel(context.Background())
	h.sources.parentCtx = parent
	h.sources.tracker.bindLifetime(parent)
	controlled := &controlledRefreshCaller{entered: make(chan struct{}), release: make(chan struct{}), page: healthyTestPage(t)}
	h.sources.tracker.openCaller = func(string) Caller { return controlled }
	target := memoryTarget(t, h)
	h.sources.startStandingRefresh(memoryTestBounds(), target, memoryReadResult{generation: 1, epoch: 0}, &assistantwire.PurgeLedger{}, 0)
	select {
	case <-controlled.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("refresh did not enter provider call")
	}
	cancel()
	done := make(chan struct{})
	go func() {
		h.sources.tracker.WaitIdle()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("refresh did not drain after parent cancellation")
	}
}

func TestChangedDuringDetachedRefreshDiscardsDelayedWriteback(t *testing.T) {
	h, _, _, _, log, _ := newLKGTestService(t)
	h.sources.purgeRevision = func() uint64 { return 0 }
	controlled := &controlledRefreshCaller{entered: make(chan struct{}), release: make(chan struct{}), ignoreCancel: true, page: healthyTestPage(t)}
	h.sources.tracker.openCaller = func(string) Caller { return controlled }
	target := memoryTarget(t, h)
	_, epoch := h.sources.registry.SnapshotExactWithSettingsEpoch("qa-memory")
	h.sources.startStandingRefresh(memoryTestBounds(), target, memoryReadResult{generation: 1, epoch: epoch}, &assistantwire.PurgeLedger{}, 0)
	select {
	case <-controlled.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("refresh did not enter provider call")
	}
	p := h.sources.registry.SnapshotExact("qa-memory")
	h.sources.Changed(h.sources.lookup("qa-memory"), p, nil)
	close(controlled.release)
	log.waitFor(t, "standing_lkg_refresh_skipped")
	h.sources.tracker.WaitIdle()
	ready, _, _, _ := h.sources.tracker.lkg.readiness([]memorySourceKey{{extension: "qa-memory", contribution: "memory"}}, 1, 0, h.sources.tracker.clock())
	if ready {
		t.Fatal("late ABA writeback became ready")
	}
}

func TestStandingInstallationPreheatIsSingleFlight(t *testing.T) {
	h, _, _, _, log, _ := newLKGTestService(t)
	h.sources.store = lkgPurgeStore{}
	controlled := &controlledRefreshCaller{entered: make(chan struct{}), release: make(chan struct{}), page: healthyTestPage(t)}
	h.sources.tracker.openCaller = func(string) Caller { return controlled }
	p := h.sources.registry.SnapshotExact("qa-memory")
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { h.sources.StandingInstallation(p) })
	}
	wg.Wait()
	select {
	case <-controlled.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("preheat did not start")
	}
	if got := controlled.calls.Load(); got != 1 {
		t.Fatalf("provider calls = %d, want 1", got)
	}
	close(controlled.release)
	log.waitFor(t, "standing_lkg_refresh_stored")
	h.sources.tracker.WaitIdle()
	if status := h.sources.StandingInstallation(p); !status.StandingReady {
		t.Fatalf("readiness after preheat = %+v", status)
	}
}

func TestStandingPrefixRequiresContinuousDeclarations(t *testing.T) {
	bounds := memoryTestBounds()
	page := func(standingFirst, hasMore bool, standing, fact bool) json.RawMessage {
		result := wire.MemoryEntriesResult{Tagged: true, StandingFirst: standingFirst, HasMore: hasMore}
		if hasMore {
			result.After = "next"
		}
		if standing {
			for i := range 200 {
				result.Entries = append(result.Entries, wire.MemoryEntry{ID: fmt.Sprintf("rule-%03d", i), Text: "rule", Status: "active", Standing: true})
			}
		}
		if fact {
			result.Entries = append(result.Entries, wire.MemoryEntry{ID: "fact", Text: "fact", Status: "active"})
		}
		raw, _ := json.Marshal(result)
		return raw
	}
	for _, secondDeclared := range []bool{true, false} {
		caller := &fakeMemoryCaller{pages: map[string]json.RawMessage{
			"":     page(true, true, true, false),
			"next": page(secondDeclared, true, false, true),
		}}
		if !secondDeclared {
			caller.pages["next"] = page(false, true, false, true)
			caller.pages["next"] = func() json.RawMessage {
				var result wire.MemoryEntriesResult
				_ = json.Unmarshal(page(false, true, false, true), &result)
				result.After = "last"
				raw, _ := json.Marshal(result)
				return raw
			}()
			caller.pages["last"] = page(true, false, false, true)
		}
		p := &wire.MemoryEntriesParams{Contribution: "memory"}
		pages, _, err := readMemoryQueryForStanding(context.Background(), caller, p, bounds, nil, true)
		if err != nil {
			t.Fatalf("second declared=%v: %v", secondDeclared, err)
		}
		wantPages := 2
		if !secondDeclared {
			wantPages = 3
		}
		if len(pages) != wantPages {
			t.Fatalf("second declared=%v: pages=%d want %d", secondDeclared, len(pages), wantPages)
		}
		confirmed := standingReadConfirmed(pages)
		if confirmed != secondDeclared {
			t.Fatalf("second declared=%v: confirmed=%v", secondDeclared, confirmed)
		}
	}
}
