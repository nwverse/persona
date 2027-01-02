package memsrc

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func standingFirstFixture(nStanding, nNonStanding int) (*store.State, []Extra) {
	st := &store.State{Entries: make(map[string]*entry.Entry, nStanding+nNonStanding)}
	distinctRules := []string{
		"Always check greenhouse thermometer readings before opening glass roof vents.",
		"Never unload stoneware pottery kiln shelves while pyrometer reads above ninety degrees.",
		"Always wipe brass orchard pruning shears with linseed oil after trimming cedar.",
		"Never archive library lantern repair receipts without stamping the cabinet shelf code.",
		"Always inspect sailboat forestay turnbuckles and cotter pins before leaving harbor.",
	}
	ledItems := make([]entry.ResidentLedgerItem, 0, nStanding)
	for i := 0; i < nStanding; i++ {
		id := fmt.Sprintf("lr-stand-%02d", i)
		text := distinctRules[i%len(distinctRules)]
		if i >= len(distinctRules) {
			text = fmt.Sprintf("%s (variant %02d)", text, i)
		}
		ledItems = append(ledItems, entry.ResidentLedgerItem{
			ID:                 id,
			Kind:               entry.LedgerKindRule,
			Scope:              "global",
			Text:               text,
			Status:             entry.LedgerStatusHard,
			Origin:             ledger.OriginUserAuthored,
			ConfirmedBy:        "user",
			EvidenceCount:      3,
			LastEvidenceAt:     "2026-12-20",
			RankScore:          0.95 - float64(i)*0.01,
			PermissionPolarity: entry.PermissionRestrictOrVerify,
		})
	}
	for i := 0; i < nNonStanding; i++ {
		id := fmt.Sprintf("w-nonstand-%02d", i)
		st.Entries[id] = &entry.Entry{
			ID:     id,
			Facet:  entry.Workflow,
			Grain:  entry.Action,
			Text:   fmt.Sprintf("Inspect orchard irrigation line %02d on Sunday.", i),
			Status: entry.Shifting,
			Count:  2,
			First:  "2026-12-01",
			Last:   "2026-12-20",
			Tagged: true,
			Origin: entry.Behavior,
		}
	}
	var extras []Extra
	if len(ledItems) > 0 {
		extras = []Extra{{LedgerItems: ledItems}}
	}
	return st, extras
}

func walkPagesStandingFirst(t *testing.T, st *store.State, extras []Extra, base Params) ([]Result, []Entry) {
	t.Helper()
	var pages []Result
	var all []Entry
	p := base
	p.After = ""
	for i := 0; i < 64; i++ {
		res, _, err := HubPageWithContext(context.Background(), st, nil, extras, p)
		if err != nil {
			t.Fatalf("page %d: %v", i+1, err)
		}
		pages = append(pages, res)
		all = append(all, res.Entries...)
		if !res.HasMore {
			break
		}
		if res.After == "" {
			t.Fatalf("page %d: has_more=true with empty after", i+1)
		}
		p.After = res.After
	}
	return pages, all
}

func assertStrictStandingOrder(t *testing.T, entries []Entry) (standingCount, nonStandingCount int) {
	t.Helper()
	seenNonStanding := false
	for i, e := range entries {
		if e.Standing {
			if seenNonStanding {
				t.Fatalf("entry %d (%s) has standing=true after a non-standing entry", i, e.ID)
			}
			standingCount++
		} else {
			seenNonStanding = true
			nonStandingCount++
		}
	}
	return standingCount, nonStandingCount
}

func TestStandingFirstPaginationAndEmptyStates(t *testing.T) {
	ClearPagePoolCache()
	t.Cleanup(ClearPagePoolCache)

	t.Run("standing fits within first page", func(t *testing.T) {
		st, extras := standingFirstFixture(2, 5)
		pages, all := walkPagesStandingFirst(t, st, extras, Params{
			Contribution:  "memory",
			Limit:         4,
			ResidentBytes: BudgetTier4K,
			AsOfDay:       "2026-12-21",
			StandingReady: true,
		})
		if len(pages) < 2 {
			t.Fatalf("expected >= 2 pages, got %d", len(pages))
		}
		standN, nonStandN := assertStrictStandingOrder(t, all)
		if standN != 2 || nonStandN != 5 {
			t.Fatalf("counts = (%d standing, %d non-standing), want (2, 5)", standN, nonStandN)
		}
		for i, pg := range pages {
			if !pg.StandingFirst {
				t.Fatalf("page %d: StandingFirst = false, want true", i+1)
			}
			raw, err := json.Marshal(pg)
			if err != nil {
				t.Fatalf("page %d marshal: %v", i+1, err)
			}
			if !strings.Contains(string(raw), `"standing_first":true`) {
				t.Fatalf("page %d JSON missing standing_first=true: %s", i+1, raw)
			}
		}
		// Page 2 contains only non-standing entries yet must still declare standing_first=true.
		for _, e := range pages[1].Entries {
			if e.Standing {
				t.Fatalf("page 2 unexpectedly contained standing entry %s", e.ID)
			}
		}
	})

	t.Run("standing spans multiple pages", func(t *testing.T) {
		st, extras := standingFirstFixture(5, 3)
		pages, all := walkPagesStandingFirst(t, st, extras, Params{
			Contribution:  "memory",
			Limit:         2,
			ResidentBytes: BudgetTier4K,
			AsOfDay:       "2026-12-21",
			StandingReady: true,
		})
		if len(pages) != 4 {
			t.Fatalf("expected 4 pages, got %d", len(pages))
		}
		standN, nonStandN := assertStrictStandingOrder(t, all)
		if standN != 5 || nonStandN != 3 {
			t.Fatalf("counts = (%d standing, %d non-standing), want (5, 3)", standN, nonStandN)
		}
		for i, pg := range pages {
			if !pg.StandingFirst {
				t.Fatalf("page %d: StandingFirst = false, want true", i+1)
			}
		}
	})

	t.Run("standing empty with non-standing entries", func(t *testing.T) {
		st, _ := standingFirstFixture(0, 3)
		pages, all := walkPagesStandingFirst(t, st, nil, Params{
			Contribution:  "memory",
			Limit:         2,
			ResidentBytes: BudgetTier4K,
			AsOfDay:       "2026-12-21",
			StandingReady: true,
		})
		if len(pages) != 2 {
			t.Fatalf("expected 2 pages, got %d", len(pages))
		}
		standN, nonStandN := assertStrictStandingOrder(t, all)
		if standN != 0 || nonStandN != 3 {
			t.Fatalf("counts = (%d standing, %d non-standing), want (0, 3)", standN, nonStandN)
		}
		for i, pg := range pages {
			if !pg.StandingFirst {
				t.Fatalf("page %d: StandingFirst = false, want true", i+1)
			}
		}
	})

	t.Run("empty state ready snapshot", func(t *testing.T) {
		st := &store.State{Entries: map[string]*entry.Entry{}}
		res, _, err := HubPageWithContext(context.Background(), st, nil, nil, Params{
			Contribution:  "memory",
			Limit:         10,
			AsOfDay:       "2026-12-21",
			StandingReady: true,
		})
		if err != nil {
			t.Fatalf("HubPageWithContext: %v", err)
		}
		if len(res.Entries) != 0 || res.HasMore || !res.StandingFirst {
			t.Fatalf("empty ready state: entries=%d has_more=%t standing_first=%t", len(res.Entries), res.HasMore, res.StandingFirst)
		}
	})

	t.Run("direct call without StandingReady omits standing_first by default", func(t *testing.T) {
		st, extras := standingFirstFixture(2, 3)
		res, _, err := HubPageWithContext(context.Background(), st, nil, extras, Params{
			Contribution:  "memory",
			Limit:         10,
			ResidentBytes: BudgetTier4K,
			AsOfDay:       "2026-12-21",
		})
		if err != nil {
			t.Fatalf("HubPageWithContext default StandingReady: %v", err)
		}
		if res.StandingFirst {
			t.Fatal("direct call without StandingReady must leave StandingFirst=false")
		}
		raw, err := json.Marshal(res)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		if strings.Contains(string(raw), "standing_first") {
			t.Fatalf("direct call without StandingReady must omit standing_first: %s", raw)
		}
	})
}

func TestStandingFirstAllFourProfilesAndSceneFilters(t *testing.T) {
	ClearPagePoolCache()
	t.Cleanup(ClearPagePoolCache)

	st, extras := standingFirstFixture(3, 4)
	profiles := []struct {
		name  string
		value string
		room  int
	}{
		{name: "legacy", value: StandingProfileLegacy, room: BudgetTier4K},
		{name: "core15", value: StandingProfileCore15, room: Core15TotalBudgetBytes},
		{name: "applicability", value: StandingProfileApplicability, room: ApplicabilityMaxResidentBytes},
		{name: "nucleus4k", value: StandingProfileNucleus4K, room: Nucleus4KTotalBudgetBytes},
	}

	for _, prof := range profiles {
		t.Run("profile_"+prof.name, func(t *testing.T) {
			pages, all := walkPagesStandingFirst(t, st, extras, Params{
				Contribution:    "memory",
				Limit:           2,
				ResidentBytes:   prof.room,
				AsOfDay:         "2026-12-21",
				StandingProfile: prof.value,
				StandingReady:   true,
			})
			if len(pages) < 2 {
				t.Fatalf("profile %s: expected >= 2 pages, got %d", prof.name, len(pages))
			}
			standN, nonStandN := assertStrictStandingOrder(t, all)
			if standN == 0 || nonStandN == 0 {
				t.Fatalf("profile %s: expected both standing and non-standing entries, got (%d, %d)", prof.name, standN, nonStandN)
			}
			for i, pg := range pages {
				if !pg.StandingFirst {
					t.Fatalf("profile %s page %d: StandingFirst = false, want true", prof.name, i+1)
				}
			}

			// Any filter parameter must omit standing_first on wire.
			filtered, _, err := HubPageWithContext(context.Background(), st, nil, extras, Params{
				Contribution:    "memory",
				Limit:           10,
				ResidentBytes:   prof.room,
				AsOfDay:         "2026-12-21",
				StandingProfile: prof.value,
				StandingReady:   true,
				Space:           "orchard",
			})
			if err != nil {
				t.Fatalf("profile %s filtered: %v", prof.name, err)
			}
			if filtered.StandingFirst {
				t.Fatalf("profile %s filtered: StandingFirst = true, want false", prof.name)
			}
			raw, err := json.Marshal(filtered)
			if err != nil {
				t.Fatalf("profile %s filtered marshal: %v", prof.name, err)
			}
			if strings.Contains(string(raw), "standing_first") {
				t.Fatalf("profile %s filtered JSON must omit standing_first: %s", prof.name, raw)
			}
		})
	}

	filterCases := []struct {
		name string
		mod  func(*Params)
	}{
		{name: "space", mod: func(p *Params) { p.Space = "orchard" }},
		{name: "domain", mod: func(p *Params) { p.Domain = WireDomainWork }},
		{name: "query", mod: func(p *Params) { p.Query = "greenhouse" }},
		{name: "projects", mod: func(p *Params) { p.Projects = []string{"lantern"} }},
		{name: "layers", mod: func(p *Params) { p.Layers = []string{WireLayerInteractionRule} }},
		{name: "task_type", mod: func(p *Params) { p.TaskType = "review" }},
		{name: "tool_scopes", mod: func(p *Params) { p.ToolScopes = []string{"git"} }},
		{name: "error_sig", mod: func(p *Params) { p.ErrorSig = "err_timeout" }},
		{name: "kinds", mod: func(p *Params) { p.Kinds = []string{"workflow_card"} }},
	}
	for _, tc := range filterCases {
		t.Run("filter_"+tc.name, func(t *testing.T) {
			p := Params{Contribution: "memory", Limit: 10, ResidentBytes: BudgetTier4K, AsOfDay: "2026-12-21", StandingReady: true}
			tc.mod(&p)
			res, _, err := HubPageWithContext(context.Background(), st, nil, extras, p)
			if err != nil {
				t.Fatalf("filter %s: %v", tc.name, err)
			}
			if res.StandingFirst {
				t.Fatalf("filter %s: StandingFirst = true, want false", tc.name)
			}
			raw, err := json.Marshal(res)
			if err != nil {
				t.Fatalf("filter %s marshal: %v", tc.name, err)
			}
			if strings.Contains(string(raw), "standing_first") {
				t.Fatalf("filter %s JSON must omit standing_first: %s", tc.name, raw)
			}
		})
	}
}

func TestStandingFirstSelfCardSurface(t *testing.T) {
	ClearPagePoolCache()
	t.Cleanup(ClearPagePoolCache)

	st, _ := standingFirstFixture(0, 4)
	surf := &SelfCardSurface{
		AsOf: "2026-12-21",
		Entries: []Entry{
			{ID: "w2:selfcard:slot1", Text: "Self-card line 1", Facet: string(entry.Persona), Status: "active", Standing: true, Rank: 1000},
			{ID: "w2:selfcard:slot2", Text: "Self-card line 2", Facet: string(entry.Persona), Status: "active", Standing: true, Rank: 999},
			{ID: "w2:atlas:tools:00", Text: "Atlas guide line", Facet: "overview", Status: "active", Standing: true, Rank: 973},
		},
	}

	pages, all := walkPagesStandingFirst(t, st, nil, Params{
		Contribution:    "memory",
		Limit:           2,
		AsOfDay:         "2026-12-21",
		SelfCardSurface: surf,
		StandingReady:   true,
	})
	if len(pages) != 4 {
		t.Fatalf("self-card surface expected 4 pages, got %d", len(pages))
	}
	standN, nonStandN := assertStrictStandingOrder(t, all)
	if standN != 3 || nonStandN != 4 {
		t.Fatalf("self-card counts = (%d standing, %d non-standing), want (3, 4)", standN, nonStandN)
	}
	for i, pg := range pages {
		if !pg.StandingFirst {
			t.Fatalf("self-card page %d: StandingFirst = false, want true", i+1)
		}
	}

	// Bypass without StandingReady omits standing_first on the self-card path too.
	unready, _, err := HubPageWithContext(context.Background(), st, nil, nil, Params{
		Contribution:    "memory",
		Limit:           10,
		AsOfDay:         "2026-12-21",
		SelfCardSurface: surf,
	})
	if err != nil {
		t.Fatalf("self-card unready: %v", err)
	}
	if unready.StandingFirst {
		t.Fatal("self-card unready: StandingFirst = true, want false")
	}
	if raw, _ := json.Marshal(unready); strings.Contains(string(raw), "standing_first") {
		t.Fatalf("self-card unready JSON must omit standing_first: %s", raw)
	}

	filtered, _, err := HubPageWithContext(context.Background(), st, nil, nil, Params{
		Contribution:    "memory",
		Limit:           10,
		AsOfDay:         "2026-12-21",
		SelfCardSurface: surf,
		StandingReady:   true,
		Space:           "orchard",
	})
	if err != nil {
		t.Fatalf("self-card filtered: %v", err)
	}
	if filtered.StandingFirst {
		t.Fatal("self-card filtered: StandingFirst = true, want false")
	}
	raw, err := json.Marshal(filtered)
	if err != nil {
		t.Fatalf("self-card filtered marshal: %v", err)
	}
	if strings.Contains(string(raw), "standing_first") {
		t.Fatalf("self-card filtered JSON must omit standing_first: %s", raw)
	}
}

func TestStandingFirstEnvelopeBudgetAndByteIdenticalExceptNewField(t *testing.T) {
	ClearPagePoolCache()
	t.Cleanup(ClearPagePoolCache)

	if got := resultEnvelopeBytes(Result{}); got != 64 {
		t.Fatalf("resultEnvelopeBytes(empty) = %d, want 64", got)
	}
	if got := resultEnvelopeBytes(Result{StandingBytes: ApplicabilityMaxResidentBytes}); got != 64 {
		t.Fatalf("resultEnvelopeBytes(standing_bytes only) = %d, want 64", got)
	}
	if got := resultEnvelopeBytes(Result{StandingFirst: true}); got != 86 {
		t.Fatalf("resultEnvelopeBytes(standing_first) = %d, want 86", got)
	}
	if got := resultEnvelopeBytes(Result{StandingBytes: ApplicabilityMaxResidentBytes, StandingFirst: true}); got != 86 {
		t.Fatalf("resultEnvelopeBytes(standing_bytes+standing_first) = %d, want 86", got)
	}

	// Verify serialized JSON stays well within both MaxBytes+MaxAfter and the 1 MiB hub cap
	// even when StandingBytes and StandingFirst are both emitted.
	st := &store.State{Entries: make(map[string]*entry.Entry, 280)}
	bigText := strings.Repeat("synthetic-greenhouse-note-", 140)
	for i := 0; i < 280; i++ {
		id := fmt.Sprintf("synth-cap-%04d", i)
		st.Entries[id] = &entry.Entry{
			ID: id, Facet: entry.Workflow, Grain: entry.Action, Status: entry.Stable, Origin: entry.Behavior,
			Text: fmt.Sprintf("%s #%04d", bigText, i), First: "2026-12-01", Last: "2026-12-20", Count: 2, Tagged: true,
		}
	}
	pages, _ := walkPagesStandingFirst(t, st, nil, Params{
		Contribution:    "memory",
		Limit:           MaxLimit,
		AsOfDay:         "2026-12-21",
		StandingProfile: StandingProfileApplicability,
		ResidentBytes:   ApplicabilityMaxResidentBytes,
		StandingReady:   true,
	})
	if len(pages) < 2 {
		t.Fatalf("expected MaxBytes split across >= 2 pages, got %d", len(pages))
	}
	for i, pg := range pages {
		if !pg.StandingFirst {
			t.Fatalf("large page %d: StandingFirst = false, want true", i+1)
		}
		raw, err := json.Marshal(pg)
		if err != nil {
			t.Fatalf("large page %d marshal: %v", i+1, err)
		}
		if len(raw) > MaxBytes+MaxAfter {
			t.Fatalf("large page %d size %d exceeded MaxBytes+MaxAfter (%d)", i+1, len(raw), MaxBytes+MaxAfter)
		}
		// Removing only ,"standing_first":true must match Result with StandingFirst=false byte-for-byte.
		stripped := bytes.Replace(raw, []byte(`,"standing_first":true`), nil, 1)
		withoutFlag := pg
		withoutFlag.StandingFirst = false
		wantRaw, err := json.Marshal(withoutFlag)
		if err != nil {
			t.Fatalf("large page %d baseline marshal: %v", i+1, err)
		}
		if !bytes.Equal(stripped, wantRaw) {
			t.Fatalf("large page %d differs outside standing_first field", i+1)
		}
	}
}
