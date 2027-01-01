package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona/sdk/go/ext"
)

// TestMemoryEntriesStandingFirstReadiness verifies:
//   - before first Publish (startup not-ready window) and on canceled context: returns error, never standing_first;
//   - snapshot published while ledger is not loaded: omits standing_first;
//   - after loading ledger and republishing: sets standing_first=true on unfiltered pages and omits on filtered pages;
//   - missing overview/portrait blocks standing_first, while overview_standing=single does not require overview.
func TestMemoryEntriesStandingFirstReadiness(t *testing.T) {
	a, st := toolApp(t)
	raw := func(v any) json.RawMessage { b, _ := json.Marshal(v); return b }

	// 1. Live is nil (pre-startup).
	out, err := a.memory(t.Context(), "entries", raw(map[string]any{"contribution": "memory", "limit": 10}))
	var coded *ext.Error
	if !errors.As(err, &coded) || coded.Code != "not_ready" {
		t.Fatalf("with nil Live: err=%v, want not_ready", err)
	}
	if r, ok := out.(memsrc.Result); ok && r.StandingFirst {
		t.Fatal("with nil Live: StandingFirst must be false")
	}

	// 2. Live exists but first Publish has not run yet (nil snapshot).
	a.c.Live = &curate.Live{}
	a.c.OnPublish = a.onPublish
	res, _, err := a.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 10})
	if !errors.As(err, &coded) || coded.Code != "not_ready" {
		t.Fatalf("before first Publish: err=%v, want not_ready", err)
	}
	if res.StandingFirst {
		t.Fatal("before first Publish: StandingFirst must be false")
	}
	if b, _ := json.Marshal(res); strings.Contains(string(b), "standing_first") {
		t.Fatalf("before first Publish: zero Result must omit standing_first: %s", b)
	}

	// 3. Canceled context must fail with error and never emit standing_first=true.
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	cRes, _, cErr := a.memoryPageCtx(canceledCtx, memsrc.Params{Contribution: memorySourceID, Limit: 10})
	if !errors.Is(cErr, context.Canceled) {
		t.Fatalf("canceled ctx: err=%v, want context.Canceled", cErr)
	}
	if cRes.StandingFirst {
		t.Fatal("canceled ctx: StandingFirst must be false")
	}

	st.S.Entries = map[string]*entry.Entry{
		"i-ready": {
			ID: "i-ready", Facet: entry.Interaction, Grain: entry.Class,
			Text: "Always rinse garden tools before storing them.", Status: entry.Stable,
			Count: 3, Origin: entry.Behavior,
			Leverage: &entry.Leverage{Reach: entry.ReachCrossProject, Horizon: entry.HorizonLasting},
		},
		"w-recall": {
			ID: "w-recall", Facet: entry.Workflow, Text: "Water herbs in the evening.",
			Status: entry.Shifting, Count: 2, Origin: entry.Behavior,
		},
	}

	// 4. Snapshot published while ledger is unloaded (even with overview and portrait open):
	//    must NOT set standing_first.
	a.openOverview(st.Dir)
	a.openPortrait(st.Dir)
	a.ledMu.Lock()
	a.led = nil
	a.ledMu.Unlock()
	a.c.Publish()

	outNoLed, err := a.memory(t.Context(), "entries", raw(map[string]any{"contribution": "memory", "limit": 200}))
	if err != nil {
		t.Fatalf("published without ledger: %v", err)
	}
	noLedRes, ok := outNoLed.(memsrc.Result)
	if !ok || len(noLedRes.Entries) == 0 {
		t.Fatalf("published without ledger: unexpected result %+v", outNoLed)
	}
	if noLedRes.StandingFirst {
		t.Fatal("published without ledger: StandingFirst = true, want false")
	}
	if rawNoLed, err := json.Marshal(noLedRes); err != nil || strings.Contains(string(rawNoLed), "standing_first") {
		t.Fatalf("published without ledger JSON must omit standing_first: %s (err=%v)", rawNoLed, err)
	}

	// 5. Load ledger and republish: unfiltered page must now declare standing_first=true.
	a.DrainPublish()
	a.openLedger(st.Dir)
	a.c.Publish()

	outReady, err := a.memory(t.Context(), "entries", raw(map[string]any{"contribution": "memory", "limit": 200}))
	if err != nil {
		t.Fatalf("after ledger load + Publish unfiltered: %v", err)
	}
	readyRes, ok := outReady.(memsrc.Result)
	if !ok || !readyRes.StandingFirst {
		t.Fatalf("after ledger load + Publish unfiltered: res=%+v, want StandingFirst=true", outReady)
	}
	if rawReady, err := json.Marshal(readyRes); err != nil || !strings.Contains(string(rawReady), `"standing_first":true`) {
		t.Fatalf("after ledger load + Publish JSON missing standing_first=true: %s (err=%v)", rawReady, err)
	}

	// 6. Scene-filtered read on ready snapshot still omits standing_first.
	outFiltered, err := a.memory(t.Context(), "entries", raw(map[string]any{
		"contribution": "memory",
		"limit":        200,
		"space":        "orchard",
	}))
	if err != nil {
		t.Fatalf("after Publish filtered: %v", err)
	}
	filteredRes, ok := outFiltered.(memsrc.Result)
	if !ok || filteredRes.StandingFirst {
		t.Fatalf("after Publish filtered: res=%+v, want StandingFirst=false", outFiltered)
	}
	if rawFiltered, err := json.Marshal(filteredRes); err != nil || strings.Contains(string(rawFiltered), "standing_first") {
		t.Fatalf("after Publish filtered JSON must omit standing_first: %s (err=%v)", rawFiltered, err)
	}

	// 7. Missing overview blocks standing_first when overview can stand, but not under overview_standing=single.
	// Use isolated apps so background recall index workers never race on mutated app fields.
	t.Run("missing overview blocks default mode", func(t *testing.T) {
		a2, st2 := toolApp(t)
		a2.c.Live = &curate.Live{}
		a2.c.OnPublish = a2.onPublish
		a2.openPortrait(st2.Dir)
		st2.S.Entries = map[string]*entry.Entry{
			"i-ready": {
				ID: "i-ready", Facet: entry.Interaction, Grain: entry.Class,
				Text: "Always rinse garden tools before storing them.", Status: entry.Stable,
				Count: 3, Origin: entry.Behavior,
				Leverage: &entry.Leverage{Reach: entry.ReachCrossProject, Horizon: entry.HorizonLasting},
			},
		}
		a2.c.Publish()
		outNoOv, err := a2.memory(t.Context(), "entries", raw(map[string]any{"contribution": "memory", "limit": 200}))
		if err != nil {
			t.Fatalf("without overview: %v", err)
		}
		if resNoOv, _ := outNoOv.(memsrc.Result); resNoOv.StandingFirst {
			t.Fatal("without overview (default mode): StandingFirst = true, want false")
		}
	})

	t.Run("overview_standing=single does not require overview", func(t *testing.T) {
		a3, st3 := toolApp(t)
		a3.c.Live = &curate.Live{}
		a3.c.OnPublish = a3.onPublish
		a3.c.Cfg.OverviewStanding = curate.OverviewStandingSingle
		a3.openPortrait(st3.Dir)
		st3.S.Entries = map[string]*entry.Entry{
			"i-ready": {
				ID: "i-ready", Facet: entry.Interaction, Grain: entry.Class,
				Text: "Always rinse garden tools before storing them.", Status: entry.Stable,
				Count: 3, Origin: entry.Behavior,
				Leverage: &entry.Leverage{Reach: entry.ReachCrossProject, Horizon: entry.HorizonLasting},
			},
		}
		a3.c.Publish()
		outSingle, err := a3.memory(t.Context(), "entries", raw(map[string]any{"contribution": "memory", "limit": 200}))
		if err != nil {
			t.Fatalf("overview_standing=single: %v", err)
		}
		if resSingle, _ := outSingle.(memsrc.Result); !resSingle.StandingFirst {
			t.Fatal("overview_standing=single without overview: StandingFirst = false, want true")
		}
	})
}
