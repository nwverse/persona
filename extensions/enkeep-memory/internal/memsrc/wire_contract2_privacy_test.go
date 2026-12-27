package memsrc

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/profile"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// TestSealPageResult_DropsUnclassifiedAndLogsSanitized proves that sealPageResult
// drops PrivacyUnset(0) on BOTH unfiltered full sync and scene-filtered reads,
// emits one content-free log line (count + entry kind/type only, never text),
// strips Standing on non-work entries, and sets accurate Domain.
func TestSealPageResult_DropsUnclassifiedAndLogsSanitized(t *testing.T) {
	var logs []string
	origLog := logUnclassifiedDrop
	logUnclassifiedDrop = func(format string, args ...any) {
		logs = append(logs, fmt.Sprintf(format, args...))
	}
	t.Cleanup(func() { logUnclassifiedDrop = origLog })

	raw := rawPageResult{res: Result{
		Entries: []Entry{
			{ID: "u1", Text: "SECRET_UNCLASSIFIED_BODY_1", Layer: WireLayerFact, PrivacyTier: entry.PrivacyUnset},
			{ID: "u2", Text: "SECRET_UNCLASSIFIED_BODY_2", Facet: string(entry.World), PrivacyTier: entry.PrivacyUnset},
			{ID: "w1", Text: "work item", Domain: WireDomainWork, Standing: true, PrivacyTier: entry.PrivacyWorkOrGeneral},
			{ID: "l1", Text: "life item", Domain: WireDomainWork, Standing: true, PrivacyTier: entry.PrivacyOwnerLife},
			{ID: "h1", Text: "health item", Domain: WireDomainWork, Standing: true, PrivacyTier: entry.PrivacyOwnerHealth},
		},
		Tagged: true,
	}}

	// Unfiltered full sync: drops PrivacyUnset(0), strips Standing on life/health, stamps accurate Domain.
	res := sealPageResult(raw, Params{Contribution: "memory", Limit: 20})
	if len(res.Entries) != 3 {
		t.Fatalf("full sync entries=%d want 3: %+v", len(res.Entries), res.Entries)
	}
	for _, x := range res.Entries {
		if x.ID == "u1" || x.ID == "u2" {
			t.Fatalf("unclassified entry leaked: %+v", x)
		}
		if x.ID == "l1" && (x.Standing || x.Domain != WireDomainLife) {
			t.Fatalf("life entry not normalized on full sync: %+v", x)
		}
		if x.ID == "h1" && (x.Standing || x.Domain != WireDomainHealth) {
			t.Fatalf("health entry not normalized on full sync: %+v", x)
		}
	}
	if len(logs) != 1 {
		t.Fatalf("expected 1 sanitized drop log line, got %d: %v", len(logs), logs)
	}
	if !strings.Contains(logs[0], "dropped 2") || !strings.Contains(logs[0], "fact=1") || !strings.Contains(logs[0], "world=1") {
		t.Fatalf("unexpected drop log format: %q", logs[0])
	}
	if strings.Contains(logs[0], "SECRET_UNCLASSIFIED_BODY") {
		t.Fatalf("drop log leaked entry content: %q", logs[0])
	}

	// Scene-filtered work_space: drops PrivacyUnset(0), life, health; keeps only work.
	logs = nil
	resWork := sealPageResult(raw, Params{Contribution: "memory", Limit: 20, CallerScene: entry.SceneWorkSpace, Domain: WireDomainGeneral})
	if len(resWork.Entries) != 1 || resWork.Entries[0].ID != "w1" {
		t.Fatalf("work_space leaked non-work entries: %+v", resWork.Entries)
	}
	if len(logs) != 1 {
		t.Fatalf("expected 1 drop log on scene read, got %v", logs)
	}
}

// TestStandingEntriesWithContext_SealsLifeHealthAndUnset proves StandingEntriesWithContext
// never emits life, health, or unclassified entries.
func TestStandingEntriesWithContext_SealsLifeHealthAndUnset(t *testing.T) {
	ev := []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-20", Quote: "direct"}}
	days := []string{"2026-12-18", "2026-12-20"}
	st := &store.State{
		DomainRelabelVersion: 1,
		Entries: map[string]*entry.Entry{
			"st-work": {
				ID: "st-work", Facet: entry.Interaction, Grain: entry.Action, Status: entry.Stable, Domain: entry.Work,
				Text: "Keep deploy logs structured.", Choice: "Keep deploy logs structured.",
				Impact: entry.Impact{Moment: "every_turn", Action: "keep deploy logs structured"},
				Count:  4, Sessions: 3, ActiveDays: days, Evidence: ev, Pinned: true, Last: "2026-12-20",
			},
			"st-life": {
				ID: "st-life", Facet: entry.Interaction, Grain: entry.Action, Status: entry.Stable, Domain: entry.Life,
				Text: "Keep family dinner evening free.", Choice: "Protect family dinner.",
				Impact: entry.Impact{Moment: "every_turn", Action: "protect family dinner"},
				Count:  4, Sessions: 3, ActiveDays: days, Evidence: ev, Pinned: true, Last: "2026-12-20",
			},
			"st-health": {
				ID: "st-health", Facet: entry.Interaction, Grain: entry.Action, Status: entry.Stable, Domain: entry.Health,
				Text: "Track sleep recovery before workouts.", Choice: "Check sleep recovery.",
				Impact: entry.Impact{Moment: "every_turn", Action: "check sleep recovery"},
				Count:  4, Sessions: 3, ActiveDays: days, Evidence: ev, Pinned: true, Last: "2026-12-20",
			},
		},
	}
	got, err := StandingEntriesWithContext(context.Background(), st, nil, nil, Params{Contribution: "memory", ResidentBytes: 16384})
	if err != nil {
		t.Fatalf("StandingEntriesWithContext: %v", err)
	}
	sawWork := false
	for _, x := range got {
		if x.ID == "st-work" {
			sawWork = true
		}
		if x.ID == "st-life" || x.ID == "st-health" || x.PrivacyTier != entry.PrivacyWorkOrGeneral {
			t.Fatalf("StandingEntriesWithContext leaked non-work/unset entry: %+v", x)
		}
	}
	if !sawWork {
		t.Fatalf("StandingEntriesWithContext dropped work entry: %+v", got)
	}
	// Direct sealStandingEntries drops PrivacyUnset(0), life, health.
	sealed := sealStandingEntries([]Entry{
		{ID: "u", PrivacyTier: entry.PrivacyUnset},
		{ID: "l", PrivacyTier: entry.PrivacyOwnerLife},
		{ID: "h", PrivacyTier: entry.PrivacyOwnerHealth},
		{ID: "w", PrivacyTier: entry.PrivacyWorkOrGeneral},
	})
	if len(sealed) != 1 || sealed[0].ID != "w" {
		t.Fatalf("sealStandingEntries=%+v want only [w]", sealed)
	}
}

// TestSelfCardSurface_DiskReloadAndSceneMatrix proves pageWithSelfCardSurface
// recomputes PrivacyTier after JSON disk reload (where json:"-" resets PrivacyTier to 0)
// and enforces scene privacy across work_space, dev_agent_handoff, owner_main, and full sync.
func TestSelfCardSurface_DiskReloadAndSceneMatrix(t *testing.T) {
	ev := []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-20", Quote: "direct"}}
	days := []string{"2026-12-18", "2026-12-20"}
	st := &store.State{
		DomainRelabelVersion: 1,
		Entries: map[string]*entry.Entry{
			"sc-work":   {ID: "sc-work", Facet: entry.World, Status: entry.Stable, Domain: entry.Work, Text: "Synthetic selfcard work tokscwork", Count: 3, Sessions: 2, ActiveDays: days, Evidence: ev, Last: "2026-12-20"},
			"sc-life":   {ID: "sc-life", Facet: entry.World, Status: entry.Stable, Domain: entry.Life, Text: "Synthetic selfcard life toksclife", Count: 3, Sessions: 2, ActiveDays: days, Evidence: ev, Last: "2026-12-20"},
			"sc-health": {ID: "sc-health", Facet: entry.World, Status: entry.Stable, Domain: entry.Health, Text: "Synthetic selfcard health tokschealth", Count: 3, Sessions: 2, ActiveDays: days, Evidence: ev, Last: "2026-12-20"},
		},
	}
	surf := CompileSelfCardSurface(SurfaceCompileInput{
		AsOfDay: "2026-12-20",
		Lang:    "en",
		CoreCandidates: []Candidate{
			{ID: "sc-work", Text: "Synthetic selfcard work tokscwork", Facet: string(entry.World)},
			// Simulate stale/poisoned frozen surface carrying life/health entries from disk:
			{ID: "sc-life", Text: "Synthetic selfcard life toksclife", Facet: string(entry.World)},
			{ID: "sc-health", Text: "Synthetic selfcard health tokschealth", Facet: string(entry.World)},
		},
	})
	// Simulate disk JSON reload: PrivacyTier has json:"-" so every entry reloads with PrivacyTier == 0.
	rawJSON, err := json.Marshal(surf)
	if err != nil {
		t.Fatalf("marshal surface: %v", err)
	}
	var reloaded SelfCardSurface
	if err := json.Unmarshal(rawJSON, &reloaded); err != nil {
		t.Fatalf("unmarshal surface: %v", err)
	}
	if len(reloaded.Entries) == 0 || reloaded.Entries[0].PrivacyTier != entry.PrivacyUnset {
		t.Fatalf("expected disk reload to reset PrivacyTier to 0, got %+v", reloaded.Entries)
	}

	// Non-owner scenes MUST receive only sc-work (0 life, 0 health, 0 standing private items).
	for _, scene := range []string{entry.SceneWorkSpace, entry.SceneDevAgentHandoff, entry.SceneOutward, entry.SceneLockscreenPush, entry.SceneThirdPartyExt, "unknown_scene"} {
		res, _, err := HubPageWith(st, nil, nil, Params{
			Contribution: "memory", Limit: 50, CallerScene: scene, Domain: WireDomainGeneral,
			SelfCardSurface: &reloaded,
		})
		if err != nil {
			t.Fatalf("HubPageWith(%s): %v", scene, err)
		}
		var sawWork bool
		for _, x := range res.Entries {
			if x.ID == "sc-work" {
				sawWork = true
			}
			if x.ID == "sc-life" || x.ID == "sc-health" {
				t.Fatalf("selfcard_atlas scene=%s leaked %s: %+v", scene, x.ID, x)
			}
		}
		if !sawWork {
			t.Fatalf("selfcard_atlas scene=%s dropped sc-work (got %d entries)", scene, len(res.Entries))
		}
	}

	// Owner scene receives sc-life and sc-health on demand, NEVER standing.
	resOwner, _, err := HubPageWith(st, nil, nil, Params{
		Contribution: "memory", Limit: 50, CallerScene: entry.SceneOwnerMain, Domain: WireDomainGeneral,
		SelfCardSurface: &reloaded,
	})
	if err != nil {
		t.Fatalf("HubPageWith(owner_main): %v", err)
	}
	var gotLife, gotHealth bool
	for _, x := range resOwner.Entries {
		if x.ID == "sc-life" {
			gotLife = true
			if x.Standing {
				t.Fatalf("selfcard_atlas owner_main kept Standing=true on sc-life: %+v", x)
			}
		}
		if x.ID == "sc-health" {
			gotHealth = true
			if x.Standing {
				t.Fatalf("selfcard_atlas owner_main kept Standing=true on sc-health: %+v", x)
			}
		}
	}
	if !gotLife || !gotHealth {
		t.Fatalf("selfcard_atlas owner_main missing life=%v health=%v", gotLife, gotHealth)
	}
}

// TestPortraitOverview_N2_WithAndWithoutBioSentences proves N2:
//   - With BioSentences: life/health sentences are stripped pre-synthesis while public sentences stay in work_space.
//   - Without BioSentences (legacy plain-text BioOverview): tagged PrivacyOwnerLife / PrivacyOwnerHealth so
//     non-owner scenes drop the entire block while owner_main still retrieves it on demand.
func TestPortraitOverview_N2_WithAndWithoutBioSentences(t *testing.T) {
	st := &store.State{
		DomainRelabelVersion: 1,
		Entries: map[string]*entry.Entry{
			"e-work":   {ID: "e-work", Facet: entry.Persona, Status: entry.Stable, Domain: entry.Work, Text: "Builds distributed systems"},
			"e-nwi":    {ID: "e-nwi", Facet: entry.Persona, Status: entry.Stable, Domain: entry.Life, Text: "Enjoys weekend pottery"},
			"e-health": {ID: "e-health", Facet: entry.Persona, Status: entry.Stable, Domain: entry.Health, Text: "Tracks blood pressure weekly"},
		},
	}

	// Case A: BioSentences present — private sentence stripped pre-synthesis, public sentence kept.
	extrasWithSents := []Extra{{
		Portrait: &entry.PortraitExportView{
			GeneratedAt: "2026-12-20T08:00:00Z",
			DataThrough: "2026-12-20",
			BioOverview: "Builds distributed systems. Enjoys weekend pottery. Tracks blood pressure weekly.",
			BioSentences: []entry.PortraitBioSentence{
				{Text: "Builds distributed systems.", ClaimIDs: []string{"c-work"}},
				{Text: "Enjoys weekend pottery.", ClaimIDs: []string{"c-nwi"}},
				{Text: "Tracks blood pressure weekly.", ClaimIDs: []string{"c-health"}},
			},
			Claims: []entry.PortraitExportClaim{
				{ID: "c-work", Dimension: entry.PortraitDimIdentityStage, Status: entry.PortraitStatusConfirmed, Text: "Builds distributed systems", EvidenceIDs: []string{"e-work"}, UpdatedAt: "2026-12-20"},
				{ID: "c-nwi", Dimension: entry.PortraitDimNonWorkInterests, Status: entry.PortraitStatusConfirmed, Text: "Enjoys weekend pottery", EvidenceIDs: []string{"e-nwi"}, UpdatedAt: "2026-12-20"},
				{ID: "c-health", Dimension: entry.PortraitDimHealthLifestyle, Status: entry.PortraitStatusConfirmed, Text: "Tracks blood pressure weekly", EvidenceIDs: []string{"e-health"}, UpdatedAt: "2026-12-20"},
			},
		},
	}}
	resA, _, err := HubPageWith(st, nil, extrasWithSents, Params{Contribution: "memory", Limit: 50, CallerScene: entry.SceneWorkSpace, Domain: WireDomainGeneral})
	if err != nil {
		t.Fatalf("HubPageWith BioSentences: %v", err)
	}
	var foundOvA *Entry
	for i := range resA.Entries {
		if resA.Entries[i].ID == "portrait:overview" {
			foundOvA = &resA.Entries[i]
		}
	}
	if foundOvA == nil || !strings.Contains(foundOvA.Text, "distributed systems") {
		t.Fatalf("portrait:overview missing public sentence: %+v", foundOvA)
	}
	if strings.Contains(foundOvA.Text, "pottery") || strings.Contains(foundOvA.Text, "blood pressure") {
		t.Fatalf("N2: portrait:overview leaked private sentence in work_space: %q", foundOvA.Text)
	}

	// Case B: Legacy plain-text BioOverview without BioSentences — dropped in work_space, allowed in owner_main.
	extrasLegacy := []Extra{{
		Portrait: &entry.PortraitExportView{
			GeneratedAt: "2026-12-20T08:00:00Z",
			DataThrough: "2026-12-20",
			BioOverview: "Legacy untraceable summary mentioning family travel and sleep clinic.",
			Claims: []entry.PortraitExportClaim{
				{ID: "c-health", Dimension: entry.PortraitDimHealthLifestyle, Status: entry.PortraitStatusConfirmed, Text: "Follows sleep recovery routine", UpdatedAt: "2026-12-20"},
			},
		},
	}}
	for _, scene := range []string{entry.SceneWorkSpace, entry.SceneDevAgentHandoff, entry.SceneOutward, entry.SceneLockscreenPush, entry.SceneThirdPartyExt, ""} {
		resB, _, err := HubPageWith(st, nil, extrasLegacy, Params{Contribution: "memory", Limit: 50, CallerScene: scene, Domain: WireDomainGeneral})
		if err != nil {
			t.Fatalf("HubPageWith legacy BioOverview(%s): %v", scene, err)
		}
		for _, x := range resB.Entries {
			if x.ID == "portrait:overview" {
				t.Fatalf("N2: legacy BioOverview leaked into scene=%q: %+v", scene, x)
			}
		}
	}
	resOwner, _, err := HubPageWith(st, nil, extrasLegacy, Params{Contribution: "memory", Limit: 50, CallerScene: entry.SceneOwnerMain, Domain: WireDomainGeneral})
	if err != nil {
		t.Fatalf("HubPageWith legacy BioOverview(owner_main): %v", err)
	}
	var sawOwnerOv bool
	for _, x := range resOwner.Entries {
		if x.ID == "portrait:overview" {
			sawOwnerOv = true
			if x.Domain != WireDomainHealth || x.Standing {
				t.Fatalf("legacy BioOverview with health claim expected domain=health Standing=false, got %+v", x)
			}
		}
	}
	if !sawOwnerOv {
		t.Fatal("legacy BioOverview missing on owner_main on-demand read")
	}
}

// seedDormantWorkBacking inserts one dormant work backing entry into st (allocating st.Entries if nil)
// and returns []string{id} for synthetic test fixtures that require provenance under default-deny.
func seedDormantWorkBacking(st *store.State, id string) []string {
	if st.Entries == nil {
		st.Entries = map[string]*entry.Entry{}
	}
	if _, ok := st.Entries[id]; !ok {
		st.Entries[id] = &entry.Entry{
			ID: id, Facet: entry.Interaction, Status: entry.Retired,
			Domain: entry.Work, Text: "Synthetic work backing entry",
		}
	}
	return []string{id}
}

// TestRound4_R4b_FrozenSurfaceVersionAndR3M4_ProfilePointPrivacy covers:
//   - R4b: old v1 FrozenSurface rejected on load (nil, nil); v2 round-trip preserves BackingIDs/RuleBacked.
//   - R3-M4: profileItems pointPrivacyOK drops private points and rebuilds overview/section text without leaking.
func TestRound4_R4b_FrozenSurfaceVersionAndR3M4_ProfilePointPrivacy(t *testing.T) {
	dir := t.TempDir()
	// R4b: old v1 sidecar on disk must be rejected (nil, nil) so caller rebuilds with provenance.
	v1Raw := `{"schema":"enkeep-resident-freeze-surface/1","day":"2026-12-20","entries":[{"id":"w2:selfcard:role","text":"secret health note","standing":true,"rank":1000}]}`
	if err := os.WriteFile(FrozenSurfacePath(dir), []byte(v1Raw), 0o600); err != nil {
		t.Fatalf("write v1 frozen surface: %v", err)
	}
	if loaded, err := LoadFrozenSurface(dir); err != nil || loaded != nil {
		t.Fatalf("R4b: expected v1 FrozenSurface to be rejected (nil, nil), got loaded=%+v err=%v", loaded, err)
	}
	// R4b: v2 round-trip persists BackingIDs & RuleBacked and enforces provenance on disk reload.
	st := &store.State{
		DomainRelabelVersion: 1,
		Entries: map[string]*entry.Entry{
			"e-work":   {ID: "e-work", Facet: entry.World, Status: entry.Stable, Domain: entry.Work, Text: "Work anchor"},
			"e-health": {ID: "e-health", Facet: entry.Persona, Status: entry.Stable, Domain: entry.Health, Text: "Health anchor"},
			"e-life":   {ID: "e-life", Facet: entry.World, Status: entry.Stable, Domain: entry.Life, Text: "Life anchor"},
		},
	}
	v2 := &FrozenSurface{
		Day: "2026-12-20",
		Entries: []Entry{
			{ID: "w2:selfcard:role", Text: "Role: Staff Engineer", Facet: "persona", Status: "active", Standing: true, Rank: 1000, BackingIDs: []string{"e-work"}},
			{ID: "w2:selfcard:hometown", Text: "Private clinic slot", Facet: "persona", Status: "active", Standing: true, Rank: 999, BackingIDs: []string{"e-health"}},
			{ID: "w2:core:mixed", Text: "Mixed hard rule", Facet: "interaction", Status: "active", Standing: true, Rank: 988, BackingIDs: []string{"e-work@src1", "e-life@src2"}, RuleBacked: true},
			{ID: "w2:core:all-life", Text: "All-life hard rule", Facet: "interaction", Status: "active", Standing: true, Rank: 987, BackingIDs: []string{"e-life@src1"}, RuleBacked: true},
			{ID: "w2:atlas:timeline:00", Text: "2026 · records 3", Facet: "overview", Status: "active", Standing: true, Rank: 973},
		},
	}
	if err := SaveFrozenSurface(dir, v2); err != nil {
		t.Fatalf("SaveFrozenSurface v2: %v", err)
	}
	reloaded, err := LoadFrozenSurface(dir)
	if err != nil || reloaded == nil || reloaded.Schema != FrozenSurfaceSchema {
		t.Fatalf("LoadFrozenSurface v2 failed: %+v err=%v", reloaded, err)
	}
	surf := &SelfCardSurface{AsOf: reloaded.Day, Entries: reloaded.Entries}
	resWork, _, err := HubPageWith(st, nil, nil, Params{
		Contribution: "memory", Limit: 50, CallerScene: entry.SceneWorkSpace, Domain: WireDomainGeneral,
		SelfCardSurface: surf,
	})
	if err != nil {
		t.Fatalf("HubPageWith v2 work_space: %v", err)
	}
	workIDs := map[string]bool{}
	for _, e := range resWork.Entries {
		workIDs[e.ID] = true
	}
	if !workIDs["w2:selfcard:role"] || !workIDs["w2:core:mixed"] {
		t.Fatalf("v2 work_space missing allowed work selfcard/mixed-rule: %v", workIDs)
	}
	for _, banned := range []string{"w2:selfcard:hometown", "w2:core:all-life", "w2:atlas:timeline:00"} {
		if workIDs[banned] {
			t.Fatalf("R4b: v2 work_space leaked %s: %v", banned, workIDs)
		}
	}

	// R3-M4: profileItems pointPrivacyOK must drop a point backed by health/life and rebuild overview/section text.
	sum := &profile.Summary{
		Version:     profile.CurrentVersion,
		Day:         "2026-12-20",
		SourceCount: 2,
		Overview:    "Work overview and SECRET_HEALTH_POINT_TEXT",
		Sections: []profile.Section{{
			Facet:   entry.World,
			Summary: "Work section with SECRET_HEALTH_POINT_TEXT",
			Points: []profile.Point{
				{ID: "e-work", Text: "Work point kept", SourceIDs: []string{"e-work"}},
				{ID: "e-health", Text: "SECRET_HEALTH_POINT_TEXT", SourceIDs: []string{"e-health"}},
			},
		}},
	}
	resProf, _, err := HubPageWith(st, sum, nil, Params{Contribution: "memory", Limit: 50, CallerScene: entry.SceneWorkSpace, Domain: WireDomainGeneral})
	if err != nil {
		t.Fatalf("HubPageWith profileItems R3-M4: %v", err)
	}
	var sawProfOv bool
	for _, e := range resProf.Entries {
		if strings.Contains(e.Text, "SECRET_HEALTH_POINT_TEXT") {
			t.Fatalf("R3-M4: profileItems leaked private point text in %s: %q", e.ID, e.Text)
		}
		if e.ID == "profile:overview" {
			sawProfOv = true
		}
	}
	if !sawProfOv {
		t.Fatal("R3-M4: expected work-backed profile:overview to remain visible in work_space")
	}
}

// TestRound4_ColdTierProvenanceAndMemberSummaryFailClosed verifies:
//   - Cold-tier health entry backing a rule/portrait is blocked in work_space & standing, visible on demand in owner_main;
//   - Cold-tier work entry backing a rule/portrait is allowed in work_space & standing;
//   - Per-build memoization looks up a repeated direct cold ID at most once and performs 0 cold reads for ready hot-container members;
//   - Hot container with cold members whose MemberSummary is missing, lacks ColdMaxPrivacy, or is old format (ColdPrivacyVersion=0) fails closed.
func TestRound4_ColdTierProvenanceAndMemberSummaryFailClosed(t *testing.T) {
	ClearPagePoolCache()
	t.Cleanup(ClearPagePoolCache)

	dir := t.TempDir()
	oldDay, asOf := "2025-01-10", "2026-12-20"
	stOpen, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	stOpen.Lock()
	stOpen.S.DomainRelabelVersion = 1
	stOpen.S.ActiveDays = []string{oldDay, asOf}
	coldWork := &entry.Entry{ID: "cold-work-leaf", Facet: entry.Interaction, Grain: entry.Action, Status: entry.Dormant, Domain: entry.Work, Text: "Cold work backing note", First: oldDay, Last: oldDay, Count: 2}
	coldHealth := &entry.Entry{ID: "cold-health-leaf", Facet: entry.Persona, Grain: entry.Action, Status: entry.Dormant, Domain: entry.Health, Text: "Cold health clinic record", First: oldDay, Last: oldDay, Count: 2}
	coldWorkMem := &entry.Entry{ID: "cold-work-mem", Facet: entry.Interaction, Grain: entry.Action, Status: entry.Dormant, Domain: entry.Work, Text: "Cold work member", First: oldDay, Last: oldDay, Count: 2}
	coldHealthMem := &entry.Entry{ID: "cold-health-mem", Facet: entry.Persona, Grain: entry.Action, Status: entry.Dormant, Domain: entry.Health, Text: "Cold health member", First: oldDay, Last: oldDay, Count: 2}
	hotWorkCont := &entry.Entry{
		ID: "hot-cont-work", Facet: entry.Interaction, Grain: entry.Class, Status: entry.Stable, Domain: entry.Work,
		Pinned: true, Origin: entry.Behavior, Text: "Hot work container tokhotworkcont",
		Members: []string{coldWorkMem.ID}, First: oldDay, Last: asOf, Count: 3,
	}
	hotHealthCont := &entry.Entry{
		ID: "hot-cont-health", Facet: entry.Interaction, Grain: entry.Class, Status: entry.Stable, Domain: entry.Work,
		Pinned: true, Origin: entry.Behavior, Text: "Hot container hiding cold health tokhothealthcont",
		Members: []string{coldHealthMem.ID}, First: oldDay, Last: asOf, Count: 3,
	}
	for _, e := range []*entry.Entry{coldWork, coldHealth, coldWorkMem, coldHealthMem, hotWorkCont, hotHealthCont} {
		stOpen.S.Entries[e.ID] = e
	}
	if err := stOpen.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if err := stOpen.Retier(asOf); err != nil {
		t.Fatalf("Retier: %v", err)
	}
	stOpen.Unlock()
	_ = stOpen.Close()

	reopened, err := store.Open(dir)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	defer func() { _ = reopened.Close() }()
	st := reopened.S
	for _, cid := range []string{coldWork.ID, coldHealth.ID, coldWorkMem.ID, coldHealthMem.ID} {
		if st.Entries[cid] != nil {
			t.Fatalf("expected %s to be tiered to cold, still hot", cid)
		}
	}
	if !st.HasColdTier() {
		t.Fatal("expected reopened store to have cold tier attached")
	}

	lookupCounts := map[string]int{}
	st.ColdLookupHook = func(id string) { lookupCounts[id]++ }

	extras := []Extra{
		{
			Entry: Entry{ID: "ov:pattern:cold-cont-ok", Facet: "interaction", Text: "Overview backed by hot work container tokovcontok", Status: "active", Rank: 910},
			Last:  asOf, Score: 90, Kind: entry.KindRules, L1Kind: BucketContract,
			Evidence: []string{hotWorkCont.ID}, CoveredIDs: []string{hotWorkCont.ID, coldWorkMem.ID},
		},
		{
			LedgerItems: []entry.ResidentLedgerItem{
				{ID: "lr-cold-work", Kind: entry.LedgerKindRule, Scope: "global", Status: entry.LedgerStatusHard, Text: "Cold work hard rule toklrcoldwork", CoveredIDs: []string{coldWork.ID}, EvidenceCount: 3, LastEvidenceAt: asOf},
				{ID: "lr-cold-health", Kind: entry.LedgerKindRule, Scope: "global", Status: entry.LedgerStatusHard, Text: "Cold health hard rule toklrcoldhealth", CoveredIDs: []string{coldHealth.ID}, EvidenceCount: 3, LastEvidenceAt: asOf},
			},
			Portrait: &entry.PortraitExportView{
				GeneratedAt: asOf,
				Claims: []entry.PortraitExportClaim{
					{ID: "pt-cold-work", Dimension: entry.PortraitDimIdentityStage, Status: entry.PortraitStatusConfirmed, SourceKind: "self_statement", Text: "Cold work portrait tokptcoldwork", EvidenceIDs: []string{coldWork.ID}, UpdatedAt: asOf},
					{ID: "pt-cold-health", Dimension: entry.PortraitDimIdentityStage, Status: entry.PortraitStatusConfirmed, SourceKind: "self_statement", Text: "Cold health portrait tokptcoldhealth", EvidenceIDs: []string{coldHealth.ID}, UpdatedAt: asOf},
				},
			},
		},
	}

	// 1. work_space: cold-work rule/portrait + hot work container allowed; cold-health rule/portrait + hot-cont-health blocked.
	wsRes, _, err := HubPageWith(st, nil, extras, Params{
		Contribution: "memory", Limit: 100, ResidentBytes: 16384, AsOfDay: asOf,
		CallerScene: entry.SceneWorkSpace, Domain: WireDomainGeneral,
	})
	if err != nil {
		t.Fatalf("HubPageWith(work_space): %v", err)
	}
	var sawLrWork, sawPtWork, sawHotWork bool
	for _, x := range wsRes.Entries {
		for _, bad := range []string{"toklrcoldhealth", "tokptcoldhealth", "tokhothealthcont"} {
			if strings.Contains(x.Text, bad) {
				t.Fatalf("work_space leaked cold-health item (%s): %+v", bad, x)
			}
		}
		if strings.Contains(x.Text, "toklrcoldwork") {
			sawLrWork = true
		}
		if strings.Contains(x.Text, "tokptcoldwork") {
			sawPtWork = true
		}
		if x.ID == hotWorkCont.ID {
			sawHotWork = true
		}
	}
	if !sawLrWork || !sawPtWork || !sawHotWork {
		t.Fatalf("work_space missing cold-work/hot-work items: lr=%v pt=%v hot=%v entries=%+v", sawLrWork, sawPtWork, sawHotWork, wsRes.Entries)
	}
	// Per-build cold lookup discipline: cold members covered by ready hot containers trigger 0 cold reads.
	if lookupCounts[coldWorkMem.ID] != 0 || lookupCounts[coldHealthMem.ID] != 0 {
		t.Fatalf("expected 0 cold reads for ready hot-container members, got counts=%v", lookupCounts)
	}

	// Verify per-build memoization on a single HubPageWith page pass (cold-work-leaf referenced by both lr-cold-work & pt-cold-work).
	lookupCounts = map[string]int{}
	_, _, err = HubPageWith(st, nil, extras, Params{
		Contribution: "memory", Limit: 100, ResidentBytes: 16384, AsOfDay: asOf,
		CallerScene: entry.SceneWorkSpace, Domain: WireDomainGeneral,
	})
	if err != nil {
		t.Fatalf("cached HubPageWith(work_space): %v", err)
	}
	if lookupCounts[coldWork.ID] > 1 || lookupCounts[coldHealth.ID] > 1 {
		t.Fatalf("expected at most 1 cold lookup per ID within a single build, got counts=%v", lookupCounts)
	}

	// 2. owner_main: cold-health rule & portrait remain retrievable on demand (Standing=false, Domain=health).
	ownerRes, _, err := HubPageWith(st, nil, extras, Params{
		Contribution: "memory", Limit: 100, ResidentBytes: 16384, AsOfDay: asOf,
		CallerScene: entry.SceneOwnerMain, Domain: WireDomainGeneral,
	})
	if err != nil {
		t.Fatalf("HubPageWith(owner_main): %v", err)
	}
	var sawOwnerLrHealth, sawOwnerPtHealth bool
	for _, x := range ownerRes.Entries {
		if strings.Contains(x.Text, "toklrcoldhealth") {
			if x.Standing || x.Domain != WireDomainHealth {
				t.Fatalf("owner_main cold-health rule must be Standing=false Domain=health: %+v", x)
			}
			sawOwnerLrHealth = true
		}
		if strings.Contains(x.Text, "tokptcoldhealth") {
			if x.Standing || x.Domain != WireDomainHealth {
				t.Fatalf("owner_main cold-health portrait must be Standing=false Domain=health: %+v", x)
			}
			sawOwnerPtHealth = true
		}
	}
	if !sawOwnerLrHealth || !sawOwnerPtHealth {
		t.Fatalf("owner_main missing cold-health items: lr=%v pt=%v", sawOwnerLrHealth, sawOwnerPtHealth)
	}

	// 3. Missing, incomplete, or old-format MemberSummary on a hot container with cold members MUST fail closed.
	origMS := st.Entries[hotWorkCont.ID].MemberSummary.Clone()
	summaryCases := []struct {
		name   string
		mutate func(*entry.Entry)
	}{
		{"old_format_version_zero", func(e *entry.Entry) {
			cp := origMS.Clone()
			cp.ColdPrivacyVersion = 0
			e.MemberSummary = cp
		}},
		{"missing_cold_max_privacy", func(e *entry.Entry) {
			cp := origMS.Clone()
			cp.ColdMaxPrivacy = entry.PrivacyUnset
			e.MemberSummary = cp
		}},
		{"nil_member_summary_on_cold_store", func(e *entry.Entry) {
			e.MemberSummary = nil
		}},
	}
	for _, sc := range summaryCases {
		t.Run(sc.name, func(t *testing.T) {
			ClearPagePoolCache()
			sc.mutate(st.Entries[hotWorkCont.ID])
			defer func() { st.Entries[hotWorkCont.ID].MemberSummary = origMS.Clone() }()
			res, _, err := HubPageWith(st, nil, extras, Params{
				Contribution: "memory", Limit: 100, ResidentBytes: 16384, AsOfDay: asOf,
				CallerScene: entry.SceneWorkSpace, Domain: WireDomainGeneral,
			})
			if err != nil {
				t.Fatalf("HubPageWith(%s): %v", sc.name, err)
			}
			for _, x := range res.Entries {
				if x.ID == hotWorkCont.ID || x.ID == "ov:pattern:cold-cont-ok" {
					t.Fatalf("%s: container with unverified MemberSummary leaked into work_space: %+v", sc.name, x)
				}
			}
		})
	}
}

func TestFilterHotRecallItems_PreservesUpdatedPrivacyTier(t *testing.T) {
	items := []RecallItem{
		{ID: "hot-1", Kind: RecallKindEntityFact, Domain: WireDomainWork, Text: "Synthetic migrated entry.", PrivacyTier: RecallPrivacyPublicOrWork},
	}
	got := filterHotRecallItems(items, func(it RecallItem) (RecallItem, bool) {
		it.PrivacyTier = RecallPrivacyOwnerHealth
		it.Domain = WireDomainHealth
		return it, true
	})
	if len(got) != 1 {
		t.Fatalf("expected 1 item, got %d", len(got))
	}
	if got[0].PrivacyTier != RecallPrivacyOwnerHealth || got[0].Domain != WireDomainHealth {
		t.Fatalf("filterHotRecallItems dropped PrivacyTier/Domain update: got %+v", got[0])
	}
	// Verify original slice was not mutated in place.
	if items[0].PrivacyTier != RecallPrivacyPublicOrWork || items[0].Domain != WireDomainWork {
		t.Fatalf("filterHotRecallItems mutated backing slice in place: %+v", items[0])
	}
}
