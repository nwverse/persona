package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// Each read setting has a single-field change from Defaults. This also guards
// against a missing assignment being masked by another setting in the update.
func TestUpdateConfigFields(t *testing.T) {
	t.Setenv(curate.StandingAutoPromoteEnv, "")
	t.Setenv(curate.ClaimsReadEnv, "")
	t.Setenv(curate.ApplicabilityMergeEnv, "")
	t.Cleanup(func() { overview.SetExitApplicabilityMerge("") })

	const (
		memory          = iota // includes person exports, standing traces and the page pool
		refresh                // also reset overview and portrait refresh deduplication
		rebuildPortrait        // invalidate the portrait rebuild key but retain the current snapshot
	)
	reads := map[string]struct {
		raw    string
		effect int
	}{
		"Language":                      {`{"language":"en"}`, rebuildPortrait},
		"Timezone":                      {`{"timezone":"UTC"}`, rebuildPortrait},
		"StandingAutoPromote":           {`{"standing_auto_promote":"active"}`, rebuildPortrait},
		"AllowS6CorroboratedFourFacets": {`{"allow_s6_corroborated_four_facets":false}`, rebuildPortrait},
		"ApplicabilityMerge":            {`{"applicability_merge":"shadow"}`, rebuildPortrait},
		"ClaimsRead":                    {`{"claims_read":"on"}`, rebuildPortrait},
		"OverviewStanding":              {`{"overview_standing":"single"}`, refresh},
		"OverviewPrincipleV2":           {`{"overview_principle_v2":"shadow"}`, refresh},
		"OverviewPrincipleV2Error":      {`{"overview_principle_v2":"invalid"}`, refresh},
		"FocusPeopleLimit":              {`{"focus_people_limit":10}`, memory},
		"PeoplePortraitDualChannel":     {`{"people_portrait_dual_channel":false}`, memory},
		"AutoApplyKinds":                {`{"auto_apply_kinds":[]}`, memory},         // overview writeback status
		"PrivateKeywords":               {`{"privacy_keywords":["sample"]}`, memory}, // online tension brief
		"StandingProfile":               {`{"standing_profile":"core15"}`, memory},
		"ResidentBytes":                 {`{"resident_bytes":4096}`, memory},
		"SelfcardAtlas":                 {`{"selfcard_atlas":true}`, memory},
		"WireApplicability":             {`{"wire_applicability":true}`, memory},
		"StanceLayer":                   {`{"stance_layer":"on"}`, memory},
	}

	// These settings affect work scheduling, future writes, diagnostics,
	// isolated stance/history pipelines or model calls, not cached projections.
	hot := `DailyAt WeeklyAt PauseBackground SettleV2 ApplicabilityMergeCoercedFromConfig
		StanceV2Mode StanceV2 HistoryLane ModelRoute ModelPrimary ModelLong ModelShort
		ModelFallback ModelLongAbove ModelTimeout ModelEffort`
	// Keep the existing startup-only contract for proposal policy, extraction
	// and triage, graph schema, replay planning, weekly aging and fast cadence.
	restart := `Mode ShadowDays AutoApplyMinPrecision ProposalExpiryDays
		DailyTier WeeklyTier ActivityDays Tiers EngagedDays NoiseMembers MentionWindow
		AdmitAllBelowTokens AIMinRelevance PinChats BlockChats BlockSenders BulkDomains
		OwnerAliases Graph CustomTypes CustomPredicates BackfillDays RerunRange StaleDays FastMinutes`

	check := func(typ reflect.Type, names []string) {
		t.Helper()
		seen := make(map[string]bool)
		for _, name := range names {
			if _, ok := typ.FieldByName(name); !ok || seen[name] {
				t.Errorf("%s.%s: unknown or duplicate classification", typ, name)
			}
			seen[name] = true
		}
		for i := 0; i < typ.NumField(); i++ {
			if name := typ.Field(i).Name; !seen[name] {
				t.Errorf("%s.%s: classify the read dependencies and reload behavior", typ, name)
			}
		}
	}
	names := strings.Fields(hot + " " + restart)
	for name := range reads {
		names = append(names, name)
	}
	check(reflect.TypeOf(curate.Config{}), names)
	// All fields in these two blocks are hot, outside the memory.entries path.
	check(reflect.TypeOf(curate.StanceV2Config{}), []string{"Mode"})
	check(reflect.TypeOf(curate.HistoryLaneConfig{}), strings.Fields(`Enabled Mode Shadow
		Sources HistoryHorizon Windows Model Effort MaxTokens MaxConcurrency MaxRPM MemoryYieldMiB
		MaxCallsPerNight MaxBytesPerNight MaxDaysPerNight PilotMonths PilotChats`))

	for name, tc := range reads {
		t.Run(name, func(t *testing.T) {
			raw := []byte(tc.raw)
			want, err := parseAppConfig(raw)
			if err != nil {
				t.Fatal(err)
			}
			before := curate.Defaults()
			if reflect.DeepEqual(reflect.ValueOf(before).FieldByName(name).Interface(), reflect.ValueOf(want).FieldByName(name).Interface()) {
				t.Fatal("fixture did not change the classified field")
			}
			a := &app{c: &curate.Curator{Cfg: before}}
			m := &a.memCache
			m.memValid, m.ppValid, m.traceExtrasValid, m.exitValid, m.aliasValid = true, true, true, true, true
			a.ovRefreshValid, a.portraitRefOK, a.portraitHasFP = true, true, true
			pt := portrait.New("zh-Hans")
			a.portraitSnap = pt
			if err := a.UpdateConfig(raw); err != nil {
				t.Fatal(err)
			}
			if got := a.cfg(); !reflect.DeepEqual(got, want) || got.LedgerPolicy() != want.LedgerPolicy() {
				t.Fatalf("wrong curator config after applying %s", tc.raw)
			}
			if m.gen != 1 || m.memValid || m.ppValid || m.traceExtrasValid || m.exitValid || m.aliasValid {
				t.Fatalf("read caches not invalidated exactly once (gen=%d)", m.gen)
			}
			if a.ovRefreshValid != (tc.effect < refresh) || a.portraitRefOK != (tc.effect < refresh) {
				t.Fatal("incorrect refresh deduplication state")
			}
			rebuild := tc.effect == rebuildPortrait
			if a.portraitSnap != pt || a.portraitHasFP == rebuild || (a.portraitSeq == 1) != rebuild {
				t.Fatal("incorrect retained portrait snapshot, fingerprint or sequence")
			}
			if err := a.UpdateConfig(raw); err != nil {
				t.Fatal(err)
			}
			if m.gen != 1 {
				t.Fatal("identical update invalidated caches")
			}
		})
	}
}

func TestUpdateConfigLedgerDefaultsAndSnapshots(t *testing.T) {
	a := &app{c: &curate.Curator{Cfg: curate.Defaults()}}
	apply := func(raw string) curate.Config {
		t.Helper()
		if err := a.UpdateConfig([]byte(raw)); err != nil {
			t.Fatal(err)
		}
		return a.cfg()
	}
	on := apply(`{"allow_s6_corroborated_four_facets":true}`)
	if on.AllowS6CorroboratedFourFacets == nil || a.memCacheGeneration() != 0 {
		t.Fatal("explicit default should be stored without invalidation")
	}
	const raw = `{"allow_s6_corroborated_four_facets":false,"privacy_keywords":["first"],"resident_bytes":4096}`
	off := apply(raw)
	again := apply(raw)
	if off.AllowS6CorroboratedFourFacets == again.AllowS6CorroboratedFourFacets || &off.PrivateKeywords[0] == &again.PrivateKeywords[0] {
		t.Fatal("snapshots share mutable fields")
	}
	reset := apply(`{"privacy_keywords":["second"]}`)
	if !on.LedgerPolicy().AllowS6CorroboratedFourFacets || off.LedgerPolicy().AllowS6CorroboratedFourFacets ||
		off.PrivateKeywords[0] != "first" || reset.AllowS6CorroboratedFourFacets != nil ||
		!reset.LedgerPolicy().AllowS6CorroboratedFourFacets || reset.ResidentBytes != 4096 || a.memCacheGeneration() != 2 {
		t.Fatal("incorrect snapshot, default restoration or combined invalidation")
	}
}

func TestUpdateConfigReadLanguageAndCutoff(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := &app{hubLoc: time.UTC, c: &curate.Curator{
		St: st, Live: &curate.Live{}, Cfg: curate.Defaults(), Loc: time.UTC, Lang: "zh-Hans",
		Now: func() time.Time { return time.Date(2026, 1, 2, 1, 0, 0, 0, time.UTC) },
	}}
	a.c.Publish()
	old := a.c.Live.Snapshot()
	if err := a.UpdateConfig([]byte(`{"language":"en","timezone":"America/New_York","focus_people_limit":10,"people_portrait_dual_channel":false}`)); err != nil {
		t.Fatal(err)
	}
	key := a.personPortraitsKey(old.State, a.memCacheGeneration(), "", sharedClaimsInput{})
	if key.lang != "en" || key.focusLimit != 10 || key.dualChannel || a.serviceAsOfDay() != "2025-12-31" {
		t.Fatal("person exports or ledger cutoff still use startup settings")
	}
	if a.profileSnapshot(old.State).Lang != "en" || a.c.Live.Snapshot().Profile.Lang != "en" || old.Profile.Lang != "zh-Hans" {
		t.Fatal("profile was stale or the previous snapshot was mutated")
	}
	if err := a.UpdateConfig([]byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if a.serviceAsOfDay() != "2026-01-01" || a.profileSnapshot(old.State).Lang != "zh-Hans" {
		t.Fatal("clearing overrides did not restore hub defaults")
	}
}

func TestUpdateConfigRetainsAndRebuildsPortrait(t *testing.T) {
	t.Setenv(curate.StandingAutoPromoteEnv, "")
	t.Setenv(curate.ClaimsReadEnv, "")
	t.Setenv(curate.ApplicabilityMergeEnv, "")
	t.Cleanup(func() { overview.SetExitApplicabilityMerge("") })

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := func() time.Time { return time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC) }
	a := &app{
		hubLoc:      time.UTC,
		pubDebounce: time.Hour, // keep the refresh pending until the test drains it explicitly
		c: &curate.Curator{
			St: st, Cfg: curate.Defaults(), Loc: time.UTC, Lang: "zh-Hans",
			Live: &curate.Live{}, Now: now,
		},
	}
	a.openOverview(dir)
	a.openLedger(dir)
	t.Cleanup(a.Close)

	const entryID = "i-update-config-portrait"
	st.Lock()
	st.S.ActiveDays = []string{"2026-12-25"}
	st.S.Entries[entryID] = &entry.Entry{
		ID: entryID, Facet: entry.Persona, Status: entry.Stable, Origin: entry.SelfReport,
		Text: "I like pruning herbs in the quiet morning", Count: 2, First: "2026-12-25", Last: "2026-12-25",
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/update-config-portrait", Day: "2026-12-25",
			Role: "user", Who: entry.WhoSelf, Quote: "I like pruning herbs in the quiet morning",
		}},
	}
	zh := portrait.Build(st.S, portrait.BuildOptions{
		Now: now(), Lang: "zh-Hans", DataThrough: "2026-12-25",
		ApplicabilityMerge: a.applicabilityMergeMode(),
	})
	if zh.BioOverview == "" {
		st.Unlock()
		t.Fatal("fixture did not produce a portrait overview")
	}
	a.c.Publish()
	st.Unlock()
	if err := a.saveAndSetPortrait(dir, zh, false); err != nil {
		t.Fatal(err)
	}
	a.c.OnPublish = a.onPublish
	liveSeq := a.c.Live.Snapshot().Seq
	portraitSeq := func() uint64 {
		a.portraitMu.RLock()
		defer a.portraitMu.RUnlock()
		return a.portraitSeq
	}

	overviewEntry := func(label string) memsrc.Entry {
		t.Helper()
		res, _, err := a.memoryPage(memsrc.Params{
			Contribution: memorySourceID, Limit: 100, ResidentBytes: 8192, AsOfDay: "2026-12-25",
		})
		if err != nil {
			t.Fatalf("%s: memoryPage: %v", label, err)
		}
		for _, e := range res.Entries {
			if e.ID == "portrait:overview" {
				return e
			}
		}
		t.Fatalf("%s: portrait carrier missing from memory.entries", label)
		return memsrc.Entry{}
	}
	assertOverview := func(label, bio string) {
		t.Helper()
		e := overviewEntry(label)
		if !strings.Contains(e.Text, bio) {
			t.Fatalf("%s: portrait overview %q does not contain rebuilt bio %q", label, e.Text, bio)
		}
	}

	assertOverview("before UpdateConfig", zh.BioOverview)

	if err := a.UpdateConfig([]byte(`{"language":"en"}`)); err != nil {
		t.Fatal(err)
	}
	if got := a.portraitLoadedSnapshot(); got != zh {
		t.Fatalf("immediately after language update portrait snapshot changed or disappeared: %p", got)
	}
	a.portraitMu.RLock()
	hasFP, refOK := a.portraitHasFP, a.portraitRefOK
	a.portraitMu.RUnlock()
	if hasFP || refOK {
		t.Fatal("language update did not invalidate the portrait fingerprint and refresh key")
	}
	assertOverview("immediately after language update", zh.BioOverview)

	a.DrainPublish()
	if got := a.c.Live.Snapshot().Seq; got != liveSeq {
		t.Fatalf("config refresh unexpectedly published new state: seq %d -> %d", liveSeq, got)
	}
	en := a.portraitLoadedSnapshot()
	if en == nil || en.Lang != "en" {
		t.Fatalf("portrait after scheduled refresh = %+v, want lang en", en)
	}
	if en.BioOverview == zh.BioOverview {
		t.Fatalf("language rebuild did not change the deterministic bio: %q", en.BioOverview)
	}
	raw, err := os.ReadFile(filepath.Join(dir, portrait.FileName))
	if err != nil {
		t.Fatal(err)
	}
	diskPT, err := portrait.ParseBytes(raw)
	if err != nil {
		t.Fatal(err)
	}
	if diskPT.Lang != "en" {
		t.Fatalf("portrait.json lang = %q, want en", diskPT.Lang)
	}
	assertOverview("after language rebuild", en.BioOverview)

	seqBeforePolicy := portraitSeq()
	if err := a.UpdateConfig([]byte(`{"language":"en","standing_auto_promote":"active"}`)); err != nil {
		t.Fatal(err)
	}
	if got := a.portraitLoadedSnapshot(); got != en {
		t.Fatalf("immediately after policy update portrait snapshot changed or disappeared: %p", got)
	}
	a.portraitMu.RLock()
	hasFP, refOK, seqAfterPolicy := a.portraitHasFP, a.portraitRefOK, a.portraitSeq
	a.portraitMu.RUnlock()
	if hasFP || refOK || seqAfterPolicy != seqBeforePolicy+1 {
		t.Fatalf("policy update did not reset portrait rebuild state: hasFP=%v refOK=%v seq=%d (before=%d)",
			hasFP, refOK, seqAfterPolicy, seqBeforePolicy)
	}
	assertOverview("immediately after policy update", en.BioOverview)
	a.DrainPublish()
	if got := a.portraitLoadedSnapshot(); got == nil || got.Lang != "en" {
		t.Fatalf("portrait after policy refresh = %+v, want retained en snapshot", got)
	}
	if got := portraitSeq(); got <= seqAfterPolicy {
		t.Fatalf("policy publish refresh did not reload/rebuild the portrait: seq %d -> %d", seqAfterPolicy, got)
	}
	assertOverview("after policy rebuild", a.portraitLoadedSnapshot().BioOverview)
}
