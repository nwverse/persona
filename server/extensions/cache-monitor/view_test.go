package cachemonitor

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestWindowsAndColdWakeBoundaries(test *testing.T) {
	entries := []wire.MachineUsageEntry{
		{Engine: "codex", AgeMs: time.Hour.Milliseconds(), Input: 4, CacheWrite: 6, CacheRead: 90},
		{Engine: "agy", AgeMs: time.Hour.Milliseconds() + 1, Input: coldInput},
	}
	for _, duration := range []time.Duration{time.Minute, 5 * time.Minute, 10 * time.Minute, time.Hour, time.Hour + time.Millisecond} {
		gap := duration.Milliseconds()
		entries = append(entries, wire.MachineUsageEntry{Engine: "codex", AgeMs: (7 * 24 * time.Hour).Milliseconds(), Input: coldInput, GapMs: &gap})
	}
	if recent := aggregate(entries, time.Hour); recent.total.steps != 1 || percent(recent.total) != "90.0%" {
		test.Fatalf("hour boundary or denominator: %+v", recent.total)
	}
	if day := aggregate(entries, 24*time.Hour); day.total.steps != 2 || day.total.cold != 0 {
		test.Fatalf("first request counted as a cold wake: %+v", day.total)
	}
	week := aggregate(entries, 7*24*time.Hour)
	if week.total.steps != 7 || week.total.cold != 5 || week.total.coldInput != 250000 {
		test.Fatalf("week totals: %+v", week.total)
	}
	for index, bucket := range week.gaps[1:] {
		if bucket.steps != 1 || bucket.cold != 1 {
			test.Errorf("gap %d: %+v", index+1, bucket)
		}
	}
	gap := int64(0)
	steps := aggregate([]wire.MachineUsageEntry{{Input: coldInput - 1, GapMs: &gap}, {Input: coldInput, CacheRead: 1, GapMs: &gap}, {Input: coldInput, GapMs: &gap}}, time.Hour)
	if steps.total.cold != 1 || steps.gaps[1].cold != 1 || percent(metrics{steps: 1}) != "—" {
		test.Fatal("zero gap, input threshold, cached reads or missing denominator misclassified")
	}
}

func TestLowHitLargeAnchoredPrefix(test *testing.T) {
	// 2026-12 Seed relay breakage: 353k fresh input, only the 28.6k
	// system+tools anchor read, zero cache write. Old cold detector missed it
	// because CacheRead != 0 and GapMs may be absent.
	anchored := wire.MachineUsageEntry{Input: 353_707, CacheRead: 28_638, CacheWrite: 0}
	if !lowHitLarge(anchored) {
		test.Fatal("anchored-prefix large request must be low-hit")
	}
	// Healthy continuation: 377k read against ~380k cacheable prompt.
	warm := wire.MachineUsageEntry{Input: 2_971, CacheRead: 377_032, CacheWrite: 0}
	if lowHitLarge(warm) {
		test.Fatal("warm continuation must not be low-hit")
	}
	// Large but almost fully read is not low-hit.
	mostlyCached := wire.MachineUsageEntry{Input: 1_875, CacheRead: 201_706}
	if lowHitLarge(mostlyCached) {
		test.Fatal("mostly cached large prompt must not be low-hit")
	}
	// Small prompts stay out even at zero read (ordinary first turns).
	small := wire.MachineUsageEntry{Input: 40_000, CacheRead: 0}
	if lowHitLarge(small) {
		test.Fatal("sub-threshold prompt must not be low-hit")
	}
	// Zero denominator guard.
	if lowHitLarge(wire.MachineUsageEntry{}) {
		test.Fatal("empty entry must not be low-hit")
	}
	// Boundary is strict: exactly 20% is not "below 20%".
	if lowHitLarge(wire.MachineUsageEntry{Input: 400_000, CacheRead: 100_000}) {
		test.Fatal("exactly 20% read share must not be low-hit")
	}
	if !lowHitLarge(wire.MachineUsageEntry{Input: 400_001, CacheRead: 100_000}) {
		test.Fatal("just below 20% read share must be low-hit")
	}
	// First turn and zero-read large prompts are candidates by design even
	// without a gap; the table must not claim they are a break.
	firstTurn := wire.MachineUsageEntry{Input: 265_295, CacheRead: 0, CacheWrite: 0}
	if !lowHitLarge(firstTurn) {
		test.Fatal("zero-read large first turn is a low-hit candidate")
	}
	// A request that still writes cache can qualify (the classification is a
	// read-share candidate, not a cache-write diagnostic).
	writing := wire.MachineUsageEntry{Input: 272_617, CacheRead: 0, CacheWrite: 31_538}
	if !lowHitLarge(writing) {
		test.Fatal("large zero-read request with cache write is still a candidate")
	}
	// Input is net-new and already excludes cache reads: the floor is on
	// Input alone, not on Input+CacheRead. A request with net-new input just
	// under the floor stays excluded even if its read share is low.
	subFloor := wire.MachineUsageEntry{Input: 99_000, CacheRead: 10_000}
	if lowHitLarge(subFloor) {
		test.Fatal("sub-floor net-new input must stay excluded")
	}
	// And a large-read request above the floor with a healthy share stays out.
	halfCached := wire.MachineUsageEntry{Input: 100_488, CacheRead: 105_612}
	if lowHitLarge(halfCached) {
		test.Fatal("~51% read share must not be low-hit")
	}

	entries := []wire.MachineUsageEntry{
		{Engine: "claude", AgeMs: 60_000, Input: 353_707, CacheRead: 28_638},
		{Engine: "claude", AgeMs: 60_000, Input: 2_971, CacheRead: 377_032},
		{Engine: "claude", AgeMs: 60_000, Input: 574_588, CacheRead: 0},
	}
	sample := aggregate(entries, time.Hour)
	if sample.total.lowHit != 2 {
		test.Fatalf("low-hit count = %d, want 2: %+v", sample.total.lowHit, sample.total)
	}
	if sample.total.lowHitInput != 353_707+574_588 {
		test.Fatalf("low-hit input = %d", sample.total.lowHitInput)
	}
}

func TestLocalizedProtocolViews(test *testing.T) {
	gap := int64(60000)
	snapshot := &wire.MachineUsageSnapshot{Truncated: true, Entries: []wire.MachineUsageEntry{
		{Engine: "agy", Model: "gemini-2.5-pro", CacheRead: 100, AgeMs: 120000},
		{Engine: "agy", Model: wire.MachineUsageModelOther, Input: coldInput, GapMs: &gap, AgeMs: 60000},
	}}
	for _, locale := range []string{"en-US", "zh-Hans", "ja"} {
		words := messages[language(locale)]
		card := view(wire.UIParams{Locale: locale, Contribution: OverviewID, State: "7d:detail"}, snapshot, "")
		if card.Title != words["overview"] || card.State != "24h" || card.Tabs != nil || len(card.Sections) != 1 || card.Sections[0].Items[0].Value != "0.2%" {
			test.Fatalf("%s overview: %+v", locale, card)
		}
		page := view(wire.UIParams{Locale: locale, Contribution: PageID, Action: "window", Values: map[string]string{"window": "7d"}}, snapshot, "")
		if page.Tabs.Value != "7d" || page.Sections[0].Link.Action.Push.State != "7d:detail" || len(page.Sections[1].Items[0].Series) != 3 {
			test.Fatalf("%s page: %+v", locale, page)
		}
		detail := view(wire.UIParams{Locale: locale, State: "7d:detail"}, snapshot, "")
		if detail.Title != words["details"] || len(detail.Sections[0].Items[0].Rows) != 6 || detail.Sections[1].Items[0].Rows[0][1] != words["other_models"] || detail.Sections[1].Items[0].Rows[0][3] != "50K" {
			test.Fatalf("%s detail: %+v", locale, detail)
		}
		// The low-hit section is always present in detail (empty-state when none).
		var lowHitSection *wire.Section
		for i := range detail.Sections {
			if detail.Sections[i].Title == words["low_hits"] {
				lowHitSection = &detail.Sections[i]
			}
		}
		if lowHitSection == nil || len(lowHitSection.Items) != 1 {
			test.Fatalf("%s low-hit section missing: %+v", locale, detail.Sections)
		}
		for _, result := range []*wire.View{card, page, detail} {
			raw, err := json.Marshal(result)
			if err != nil || wire.CheckViewJSON(raw) != nil || result.Sections[0].Footer == "" || result.Sections[0].Footer != words["truncated"] {
				test.Fatalf("%s invalid or unlabeled partial view: %s", locale, raw)
			}
		}
	}
	// A 350k anchored-prefix entry must surface one low-hit row in every locale.
	for _, locale := range []string{"en-US", "zh-Hans", "ja"} {
		words := messages[language(locale)]
		snapshot := &wire.MachineUsageSnapshot{Entries: []wire.MachineUsageEntry{
			{Engine: "claude", Model: "seed-dev", AgeMs: 60000, Input: 353707, CacheRead: 28638},
			{Engine: "claude", Model: "seed-dev", AgeMs: 60000, Input: 2971, CacheRead: 377032},
		}}
		page := view(wire.UIParams{Locale: locale, Contribution: PageID, State: "24h:detail"}, snapshot, "")
		var found bool
		for _, section := range page.Sections {
			if section.Title != words["low_hits"] {
				continue
			}
			table := section.Items[0]
			if len(table.Rows) != 1 || table.Rows[0][2] != "1" || table.Rows[0][3] != "354K" {
				test.Fatalf("%s low-hit row wrong: %+v", locale, section.Items[0])
			}
			found = true
		}
		if !found {
			test.Fatalf("%s low-hit section absent", locale)
		}
	}
}

func TestNoSelectionNeverReadsUsage(test *testing.T) {
	request := &ext.UIRequest{UIParams: wire.UIParams{Contribution: PageID, Locale: "en", State: "private", Values: map[string]string{"usage_machine": "private"}}}
	program := Program()
	init := &ext.Init{InitializeParams: wire.InitializeParams{Granted: wire.Permissions{Hub: []string{"machines.usage.read"}}}}
	if _, err := program.Init(test.Context(), init, nil); err != nil {
		test.Fatal(err)
	}
	result, err := program.UI[PageID].Render(test.Context(), request)
	raw, _ := json.Marshal(result)
	if err != nil || strings.Contains(string(raw), "private") || result.State != "24h" || result.Sections[0].Items[0].Text != messages["en"]["choose_machine"] {
		test.Fatalf("request supplied a machine or exposed state: %s %v", raw, err)
	}
}
