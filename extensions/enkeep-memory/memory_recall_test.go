package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stance"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func seedRecallState(t *testing.T, dir string) (*store.Store, *curate.Curator) {
	t.Helper()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	state := &store.State{Entries: map[string]*entry.Entry{
		"wf-incident-1": {
			ID: "wf-incident-1", Facet: entry.Workflow, Status: entry.Stable,
			TaskType: "incident_debug", TaskHint: "production incident", WorkflowKind: "action_flow",
			Steps:        []string{"read only facts first", "locate the root cause", "apply a minimal stopgap"},
			AntiPatterns: []string{"change before measuring"},
			ActiveDays:   []string{"2026-12-10", "2026-12-12"}, Sessions: 2, Count: 2,
			Last: "2026-12-20", Updated: "2026-12-20T09:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
		},
		"tp-git-1": {
			ID: "tp-git-1", Facet: entry.Tools, Status: entry.Stable,
			Object: "cli:git", Pitfall: "not a git repository in a nested directory",
			Fix:        "run git with -C pointing at the repository root",
			ActiveDays: []string{"2026-12-11", "2026-12-18"}, Sessions: 2, Count: 2,
			Last: "2026-12-19", Updated: "2026-12-19T09:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-11"}},
		},
	}}
	st.Replace(state)
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	c := &curate.Curator{St: st, Cfg: curate.Defaults(), Loc: time.UTC, Live: &curate.Live{}, Now: func() time.Time { return time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC) }}
	c.Publish()
	return st, c
}

func TestMemoryRPC_RecallTurnOpenEndToEnd(t *testing.T) {
	dir := t.TempDir()
	_, c := seedRecallState(t, dir)
	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.c = c

	raw, _ := json.Marshal(memsrc.RecallRequest{
		Contribution: memorySourceID, SessionID: "sess-recall-1", Trigger: "turn_open",
		Domain: "work", TaskType: "incident_debug", Query: "production incident debug",
	})
	out, err := a.memory(context.Background(), "recall", raw)
	if err != nil {
		t.Fatalf("memory.recall error: %v", err)
	}
	resp, ok := out.(*memsrc.RecallResponse)
	if !ok {
		t.Fatalf("unexpected type %T", out)
	}
	if len(resp.Items) == 0 {
		t.Fatal("expected at least one workflow card from seeded synthetic state")
	}
	var foundWF bool
	for _, it := range resp.Items {
		if it.Kind == memsrc.RecallKindWorkflowCard && it.ID == "wf-incident-1" {
			foundWF = true
		}
		if it.Kind == "" {
			t.Fatal("every item needs a canonical kind")
		}
	}
	if !foundWF {
		t.Fatalf("seeded workflow card not selected: %+v", resp.Items)
	}
	if resp.TotalBytes > memsrc.RecallDefaultTotalBytes {
		t.Fatalf("total bytes %d over cap", resp.TotalBytes)
	}

	// Unknown contribution is rejected.
	bad, _ := json.Marshal(memsrc.RecallRequest{Contribution: "other", Trigger: "turn_open"})
	if _, err := a.memory(context.Background(), "recall", bad); err == nil {
		t.Fatal("expected no-contribution error")
	}
	// Bad trigger rejected.
	badTrig, _ := json.Marshal(memsrc.RecallRequest{Contribution: memorySourceID, Trigger: "nope"})
	if _, err := a.memory(context.Background(), "recall", badTrig); err == nil {
		t.Fatal("expected invalid trigger error")
	}
}

func TestMemoryRPC_RecallToolErrorAndAntiRepeat(t *testing.T) {
	dir := t.TempDir()
	_, c := seedRecallState(t, dir)
	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.c = c

	call := func() *memsrc.RecallResponse {
		raw, _ := json.Marshal(memsrc.RecallRequest{
			Contribution: memorySourceID, SessionID: "sess-tool-1", Trigger: "tool_error",
			ToolScopes: []string{"cli:git"}, ErrorSig: "not_a_git_repository",
		})
		out, err := a.memory(context.Background(), "recall", raw)
		if err != nil {
			t.Fatalf("recall: %v", err)
		}
		return out.(*memsrc.RecallResponse)
	}
	first := call()
	if len(first.Items) != 1 || first.Items[0].ID != "tp-git-1" {
		t.Fatalf("first tool_error should return the precise pitfall, got %+v", first.Items)
	}
	// Second identical call in the same session is suppressed by anti-repeat.
	second := call()
	if len(second.Items) != 0 {
		t.Fatalf("repeat tool_error must be suppressed, got %+v", second.Items)
	}
}

func TestMemoryRPC_RecallMissRetryWritesContentFreeFeedback(t *testing.T) {
	dir := t.TempDir()
	_, c := seedRecallState(t, dir)
	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.c = c

	raw, _ := json.Marshal(memsrc.RecallRequest{
		Contribution: memorySourceID, SessionID: "sess-miss-1", Trigger: "miss_retry",
		CatalogHandle: "incident-debug",
	})
	out, err := a.memory(context.Background(), "recall", raw)
	if err != nil {
		t.Fatalf("miss_retry: %v", err)
	}
	resp := out.(*memsrc.RecallResponse)
	// The catalog handle must expand to the real seeded incident_debug card,
	// not just produce a feedback event.
	if len(resp.Items) == 0 {
		t.Fatalf("catalog handle incident-debug must expand to the seeded card, got none (warnings=%v)", resp.Warnings)
	}
	var found bool
	for _, it := range resp.Items {
		if it.ID == "wf-incident-1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected wf-incident-1 from handle expansion, got %+v", resp.Items)
	}
	if resp.Feedback == nil || resp.Feedback.SessionHash == "" {
		t.Fatal("expected content-free feedback record")
	}
	if resp.Feedback.MissedItemID != "incident-debug" {
		t.Fatalf("unexpected feedback hint %q", resp.Feedback.MissedItemID)
	}
	data, err := os.ReadFile(filepath.Join(dir, "recall-feedback.jsonl"))
	if err != nil {
		t.Fatalf("feedback log not written: %v", err)
	}
	if len(data) == 0 || containsChineseOrSecret(string(data)) {
		t.Fatalf("feedback log empty or leaked content: %q", data)
	}
}

func containsChineseOrSecret(s string) bool {
	for _, r := range s {
		if r >= 0x4e00 && r <= 0x9fff {
			return true
		}
	}
	lower := strings.ToLower(s)
	for _, marker := range []string{"password=", "api_key=", "token="} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func TestBuildRecallIndexFromInputs_MultiSourceAndPrivacyWalls(t *testing.T) {
	st := &store.State{
		Entries: map[string]*entry.Entry{
			"p-fact": {
				ID: "p-fact", Facet: entry.People, Part: entry.PartFact, Status: entry.Stable,
				Person: "person:jordan", Domain: "life",
				Text:       "leads the overseas craft studio partnership with Riley",
				ActiveDays: []string{"2026-12-10", "2026-12-12"}, Count: 2,
				Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
			},
			"p-inferred-drop": {
				ID: "p-inferred-drop", Facet: entry.People, Part: entry.PartInferred, Inferred: true, Status: entry.Stable,
				Person: "person:jordan", Domain: "life",
				Text:       "inferred personality reading must not enter recall",
				ActiveDays: []string{"2026-12-10", "2026-12-12"}, Count: 2,
			},
			"w-scoped": {
				ID: "w-scoped", Facet: entry.Interaction, Status: entry.Stable, Domain: "work",
				Text:       "Keep host routing rules managed in declarative config rather than one-off manual edits.",
				Scopes:     []entry.Scope{{Kind: entry.ScopeProject, Name: "router-ops"}},
				ActiveDays: []string{"2026-12-10", "2026-12-14"}, Count: 2,
				Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
			},
		},
		Contacts: map[string]*entry.Contact{
			"person:jordan": {
				Person: "person:jordan", Name: "Jordan Lin", Aliases: []string{"JLin"}, Score: 10,
			},
		},
		Graph: &store.Graph{
			Nodes: map[string]*store.Node{
				"n-person-1": {ID: "n-person-1", Type: "person", Name: "Jordan Lin", Status: "active", Refs: []string{"person:jordan"}},
				"n-person-2": {ID: "n-person-2", Type: "person", Name: "Riley Chen", Status: "active"},
			},
			Assertions: map[string]*store.Assertion{
				"a-family": {
					ID: "a-family", S: "n-person-1", P: "alumni_mentor_of", O: "n-person-2",
					Status: "active", Confidence: "high", Source: "user", Observed: "2026-12-18",
				},
				"a-health-drop": {
					ID: "a-health-drop", S: "n-person-1", P: "medical_clinic", O: "n-person-2",
					Status: "active", Confidence: "high", Source: "user", Observed: "2026-12-18",
				},
			},
		},
	}

	ov := &overview.State{
		Patterns: map[string]*overview.Pattern{
			"ov-pragmatic": {
				ID: "ov-pragmatic", Facet: string(entry.Judgement), Kind: overview.KindPrinciple,
				Lifecycle: overview.Core, Dimension: "decision",
				Text:         "Evaluate engineering and product proposals by concrete ROI; avoid over-engineered multi-platform builds.",
				Subjects:     []string{"roi", "architecture"},
				SourcesCount: 4, ScenesCount: 3, LastEvidence: "2026-12-20",
			},
			"ov-health-drop": {
				ID: "ov-health-drop", Facet: string(entry.Judgement), Kind: overview.KindPrinciple,
				Lifecycle: overview.Core, Categories: []string{entry.CatHealth},
				Text: "Synthetic health pattern must never enter recall.",
			},
		},
	}

	pt := portrait.New("en")
	for i := range pt.Sections {
		switch pt.Sections[i].Dimension {
		case entry.PortraitDimThinkingDecision:
			pt.Sections[i].Claims = []portrait.PortraitClaim{
				{
					ID: "cl-think-1", Dimension: entry.PortraitDimThinkingDecision,
					Status: entry.PortraitStatusConfirmed,
					Text:   "Dislikes abstract preaching and grand narratives; prefers direct problem-focused reasoning.",
				},
				{
					ID: "cl-think-proposed", Dimension: entry.PortraitDimThinkingDecision,
					Status: entry.PortraitStatusProposed,
					Text:   "Unconfirmed proposed claim must not enter recall.",
				},
			}
		case entry.PortraitDimFinanceLegal:
			pt.Sections[i].Claims = []portrait.PortraitClaim{
				{
					ID: "cl-visa-1", Dimension: entry.PortraitDimFinanceLegal,
					Status:   entry.PortraitStatusConfirmed,
					Text:     "Keeps H-1B consular paperwork copies inside the local legal archive.",
					Subjects: []string{"h-1b", "visa"},
				},
			}
		case entry.PortraitDimHealthLifestyle:
			pt.Sections[i].Claims = []portrait.PortraitClaim{
				{
					ID: "cl-health-drop", Dimension: entry.PortraitDimHealthLifestyle,
					Status: entry.PortraitStatusConfirmed,
					Text:   "Synthetic health lifestyle claim must never enter recall.",
				},
			}
		}
	}

	led := &ledger.State{
		Rules: map[string]*ledger.LedgerRule{
			"lr-cfg": {
				ID: "lr-cfg", Kind: ledger.KindRule, Scope: "global",
				Status: ledger.StatusHard, ConfirmedBy: "user",
				Text:          "Keep runtime limits configurable instead of hardcoding magic caps.",
				Subjects:      []string{"config", "hardcode"},
				EvidenceCount: 3, LastEvidenceAt: "2026-12-20",
			},
		},
	}

	stState := stance.NewState()
	stState.Records["st-verified"] = &stance.Record{
		ID: "st-verified", Layer: stance.LayerDomainPrinciple, Domain: stance.DomainGeneral,
		Topic: "recommendation framing", StanceSummary: "Ground recommendations in explicit user intent instead of guessing personality labels.",
		Confidence: stance.ConfidenceHigh, Status: stance.StatusActive, UpdatedAt: "2026-12-20T00:00:00Z",
		SourceRefs: []stance.SourceRef{{Source: "S1", Ref: "chat/1", Day: "2026-12-20", Quote: "ground in intent", SpeakerStatus: stance.SpeakerVerifiedSelf, SpeakerVerified: true}},
	}
	stState.Records["st-unverified"] = &stance.Record{
		ID: "st-unverified", Layer: stance.LayerStance, Domain: stance.DomainGeneral,
		Topic: "unverified recap", StanceSummary: "Should never enter recall.",
		Confidence: stance.ConfidenceTentative, Status: stance.StatusActive, UpdatedAt: "2026-12-20T00:00:00Z",
		SourceRefs: []stance.SourceRef{{Source: "S2", Ref: "recap/1", Day: "2026-12-20", Quote: "recap", SpeakerStatus: stance.SpeakerUnverifiedRecap, SpeakerVerified: false}},
	}
	stState.Records["st-health"] = &stance.Record{
		ID: "st-health", Layer: stance.LayerStance, Domain: stance.DomainHealth,
		Topic: "health topic", StanceSummary: "Health stance must never enter recall.",
		Confidence: stance.ConfidenceHigh, Status: stance.StatusActive, UpdatedAt: "2026-12-20T00:00:00Z",
		SourceRefs: []stance.SourceRef{{Source: "S1", Ref: "chat/2", Day: "2026-12-20", Quote: "health", SpeakerStatus: stance.SpeakerVerifiedSelf, SpeakerVerified: true}},
	}

	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-24"
	opts.IncludesSidecars = true
	idx := BuildRecallIndexFromInputs(RecallProjectionInputs{
		State: st, Overview: ov, Portrait: pt, Ledger: led, Stances: stState,
	}, opts)

	// Verify forbidden items never entered the index.
	forbidden := map[string]bool{
		"p-inferred-drop": true, "graph:a-health-drop": true, "ov:ov-health-drop": true,
		"pt:cl-think-proposed": true, "pt:cl-health-drop": true,
		"st:st-unverified": true, "st:st-health": true,
	}
	for _, it := range idx.Items() {
		if forbidden[it.ID] || it.Domain == memsrc.WireDomainHealth {
			t.Fatalf("forbidden item entered unified recall index: %+v", it)
		}
	}

	// Non-engineering deliberation query recalls verified stance + portrait/overview principles.
	delib := memsrc.SelectRecall(memsrc.RecallRequest{
		Trigger:  memsrc.RecallTriggerTurnOpen,
		Domain:   memsrc.WireDomainGeneral,
		TaskType: "open_deliberation",
		Query:    "recommendation framing without grand narratives",
	}, idx, nil, time.Now())
	var gotStance, gotPortrait bool
	for _, it := range delib.Items {
		if it.ID == "st:st-verified" {
			gotStance = true
		}
		if it.ID == "pt:cl-think-1" {
			gotPortrait = true
		}
		if it.Domain == memsrc.WireDomainLife || it.Domain == memsrc.WireDomainHealth {
			t.Fatalf("life/health item leaked into general non-private recall: %+v", it)
		}
	}
	if !gotStance || !gotPortrait {
		t.Fatalf("expected verified stance and portrait thinking principle, got %+v", delib.Items)
	}

	// Engineering query recalls ledger hard rule and scoped router-ops rule.
	eng := memsrc.SelectRecall(memsrc.RecallRequest{
		Trigger:  memsrc.RecallTriggerTurnOpen,
		Domain:   memsrc.WireDomainWork,
		TaskType: "solution_design",
		Projects: []string{"router-ops"},
		Query:    "configurable limits vs hardcode in router-ops",
	}, idx, nil, time.Now())
	var gotLedger, gotScoped bool
	for _, it := range eng.Items {
		if it.ID == "led:lr-cfg" {
			gotLedger = true
		}
		if it.ID == "w-scoped" {
			gotScoped = true
		}
		if it.Domain == memsrc.WireDomainLife {
			t.Fatalf("life item leaked into work query: %+v", it)
		}
	}
	if !gotLedger || !gotScoped {
		t.Fatalf("expected ledger rule and scoped project rule, got %+v", eng.Items)
	}

	// Owner private life space query recalls H-1B finance_legal claim and Jordan Lin contact fact.
	lifeResp := memsrc.SelectRecall(memsrc.RecallRequest{
		Trigger:             memsrc.RecallTriggerTurnOpen,
		Domain:              memsrc.WireDomainLife,
		IsOwnerPrivateSpace: true,
		TaskType:            "personal_affair",
		Query:               "Jordan Lin partnership and H-1B visa paperwork",
	}, idx, nil, time.Now())
	var gotVisa, gotJordan bool
	for _, it := range lifeResp.Items {
		if it.ID == "pt:cl-visa-1" {
			gotVisa = true
		}
		if it.ID == "p-fact" || it.ID == "graph:a-family" {
			gotJordan = true
		}
	}
	if !gotVisa || !gotJordan {
		t.Fatalf("expected life visa claim and contact relation in owner private space, got %+v", lifeResp.Items)
	}
}

func TestMemoryRPC_RecallUpgradesStateOnlyCacheWithSidecars(t *testing.T) {
	dir := t.TempDir()
	_, c := seedRecallState(t, dir)
	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.c = c

	// Seed a verified legacy stance on disk to verify read-only loading.
	stState := stance.NewState()
	stState.Records["st-rpc-1"] = &stance.Record{
		ID: "st-rpc-1", Layer: stance.LayerDomainPrinciple, Domain: stance.DomainGeneral,
		Topic: "pragmatic delivery", StanceSummary: "Prefer smallest reversible change backed by direct measurements.",
		Confidence: stance.ConfidenceHigh, Status: stance.StatusActive, UpdatedAt: "2026-12-20T00:00:00Z",
		SourceRefs: []stance.SourceRef{{Source: "S1", Ref: "chat/1", Day: "2026-12-20", Quote: "smallest reversible", SpeakerStatus: stance.SpeakerVerifiedSelf, SpeakerVerified: true}},
	}
	if err := stance.SaveAtomic(dir, stState); err != nil {
		t.Fatalf("save stance: %v", err)
	}

	// Pre-populate a startup state-only index (IncludesSidecars == false), matching
	// what recallCatalogDataForState builds if it races Publish.
	snap := c.Live.Snapshot()
	stateOnlyIdx := BuildRecallIndexFromState(snap.State, nil, memsrc.DefaultRecallIndexOptions())
	if stateOnlyIdx.IncludesSidecars() {
		t.Fatal("state-only index must report IncludesSidecars=false")
	}
	a.recallIndex.Store(stateOnlyIdx)

	raw, _ := json.Marshal(memsrc.RecallRequest{
		Contribution: memorySourceID, SessionID: "sess-upgrade-1", Trigger: "turn_open",
		Domain: "general", TaskType: "open_deliberation", Query: "pragmatic delivery reversible measurements",
	})
	out, err := a.memory(context.Background(), "recall", raw)
	if err != nil {
		t.Fatalf("memory.recall error: %v", err)
	}
	resp := out.(*memsrc.RecallResponse)
	var found bool
	for _, it := range resp.Items {
		if it.ID == "st:st-rpc-1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected RPC to upgrade state-only cache and return st:st-rpc-1, got %+v", resp.Items)
	}
	if cur := a.recallIndex.Load(); cur == nil || !cur.IncludesSidecars() {
		t.Fatal("cached index should now report IncludesSidecars=true")
	}
}

func TestMemoryRPC_LiveQueryLookupFindsOverflowEntriesWithPrivacyWall(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	entries := map[string]*entry.Entry{}
	// Seed > RecallEntityHardCap higher-ID work entries so the target entity
	// overflows the static hot index capacity.
	for i := 0; i < memsrc.RecallEntityHardCap+20; i++ {
		id := "e-fill-" + itoaRoot(i)
		entries[id] = &entry.Entry{
			ID: id, Facet: entry.World, Status: entry.Stable, Domain: "work", Pinned: true,
			Text:       "Synthetic filler work record number " + itoaRoot(i),
			ActiveDays: []string{"2026-12-10", "2026-12-12"}, Count: 3,
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
		}
	}
	// Target life person/project entry that overflows the static cap.
	entries["z-target-person"] = &entry.Entry{
		ID: "z-target-person", Facet: entry.World, Status: entry.Stable, Domain: "life",
		Text:       "Morgan Rivera collaborates on the overseas porcelain craft venture.",
		ActiveDays: []string{"2026-12-10", "2026-12-12"}, Count: 2,
		Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
	}
	// Health entry with matching keywords must still be hard-blocked.
	entries["z-target-health"] = &entry.Entry{
		ID: "z-target-health", Facet: entry.World, Status: entry.Stable, Domain: "health",
		Text:       "Morgan Rivera clinic blood pressure summary.",
		ActiveDays: []string{"2026-12-10", "2026-12-12"}, Count: 2,
		Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
	}
	st.Replace(&store.State{Entries: entries})
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	c := &curate.Curator{St: st, Cfg: curate.Defaults(), Loc: time.UTC, Live: &curate.Live{}, Now: func() time.Time { return time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC) }}
	c.Publish()

	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.c = c

	// Work query must never see the life entry or health entry.
	rawWork, _ := json.Marshal(memsrc.RecallRequest{
		Contribution: memorySourceID, SessionID: "sess-ovf-work", Trigger: "turn_open",
		Domain: "work", IsOwnerPrivateSpace: true, Query: "Morgan Rivera porcelain craft",
		Entities: []string{"Morgan Rivera"},
	})
	outWork, err := a.memory(context.Background(), "recall", rawWork)
	if err != nil {
		t.Fatalf("work recall: %v", err)
	}
	for _, it := range outWork.(*memsrc.RecallResponse).Items {
		if it.ID == "z-target-person" || it.ID == "z-target-health" {
			t.Fatalf("work query leaked %s", it.ID)
		}
	}

	// Owner private life query surfaces z-target-person through the same single
	// pipeline while keeping z-target-health blocked.
	rawLife, _ := json.Marshal(memsrc.RecallRequest{
		Contribution: memorySourceID, SessionID: "sess-ovf-life", Trigger: "turn_open",
		Domain: "life", IsOwnerPrivateSpace: true, Query: "Morgan Rivera porcelain craft",
		Entities: []string{"Morgan Rivera"},
	})
	outLife, err := a.memory(context.Background(), "recall", rawLife)
	if err != nil {
		t.Fatalf("life recall: %v", err)
	}
	respLife := outLife.(*memsrc.RecallResponse)
	var gotTarget bool
	for _, it := range respLife.Items {
		if it.ID == "z-target-health" || it.Domain == memsrc.WireDomainHealth {
			t.Fatalf("health entry leaked: %+v", it)
		}
		if it.ID == "z-target-person" {
			gotTarget = true
		}
	}
	if !gotTarget {
		t.Fatalf("expected overflow live entry z-target-person in owner private space, got %+v", respLife.Items)
	}
	if respLife.TotalBytes > memsrc.RecallDefaultTotalBytes {
		t.Fatalf("total bytes %d > cap %d", respLife.TotalBytes, memsrc.RecallDefaultTotalBytes)
	}
}

func TestQueryLiveRecallCandidates_SharedIDFAndRelevanceFloor(t *testing.T) {
	entries := make(map[string]*entry.Entry, 620)
	for i := 0; i < 600; i++ {
		id := fmt.Sprintf("bg-%04d", i)
		entries[id] = &entry.Entry{
			ID: id, Facet: entry.World, Status: entry.Stable, Domain: "work",
			Text:       fmt.Sprintf("General background note %d about routine planning and commonphrase status updates.", i),
			ActiveDays: []string{"2026-12-10", "2026-12-12"}, Sessions: 2, Count: 2,
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
		}
	}
	entries["j-rare-config"] = &entry.Entry{
		ID: "j-rare-config", Facet: entry.Judgement, Status: entry.Dormant, Domain: "work",
		Text:       "Keep quota ceiling configurable rather than hardcoding a static constant in release binaries.",
		Situation:  "When quota ceiling values are uncertain",
		Choice:     "Expose configurable quota ceiling",
		ActiveDays: []string{"2026-08-01"}, Sessions: 1, Count: 1,
		Evidence: []entry.Evidence{
			{Role: "user", Who: entry.WhoSelf, Day: "2026-08-01"},
			{Role: "user", Who: entry.WhoSelf, Day: "2026-08-05"},
		},
	}

	pt := &portrait.Portrait{
		Sections: []portrait.DimensionSection{
			{
				Dimension: entry.PortraitDimThinkingDecision,
				Claims: []portrait.PortraitClaim{
					{
						ID:        "pt-rootcause",
						Dimension: entry.PortraitDimThinkingDecision,
						Status:    entry.PortraitStatusConfirmed,
						Text:      "After isolating a production failure rootcause, state the system invariant before picking a fix.",
						UpdatedAt: "2026-12-15",
					},
				},
			},
		},
	}

	in := RecallProjectionInputs{
		State:    &store.State{Entries: entries},
		Portrait: pt,
	}
	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-25"
	idx := BuildRecallIndexFromInputs(in, opts)

	// 1) Rare domain query surfaces dormant multi-evidence judgement despite 600
	// background entries sharing "commonphrase".
	reqRare := memsrc.RecallRequest{
		Trigger: memsrc.RecallTriggerTurnOpen, Domain: memsrc.WireDomainWork,
		TaskType: "solution_design", Query: "commonphrase configurable quota ceiling hardcoding",
	}
	extras, stats := QueryLiveRecallCandidatesFromInputs(in, reqRare, opts)
	resp := memsrc.SelectRecallWithStats(reqRare, idx, extras, stats, nil, time.Now())
	if len(resp.Items) == 0 || resp.Items[0].ID != "j-rare-config" {
		t.Fatalf("expected j-rare-config ranked first, got %+v", resp.Items)
	}

	// 2) Confirmed sidecar portrait claim surfaces even when hot-index cap is full.
	reqPortrait := memsrc.RecallRequest{
		Trigger: memsrc.RecallTriggerTurnOpen, Domain: memsrc.WireDomainWork,
		TaskType: "incident_debug", Query: "production failure rootcause invariant",
	}
	pExtras, pStats := QueryLiveRecallCandidatesFromInputs(in, reqPortrait, opts)
	pResp := memsrc.SelectRecallWithStats(reqPortrait, idx, pExtras, pStats, nil, time.Now())
	var gotPortrait bool
	for _, it := range pResp.Items {
		if it.ID == "pt:pt-rootcause" {
			gotPortrait = true
		}
	}
	if !gotPortrait {
		t.Fatalf("expected confirmed portrait claim pt:pt-rootcause, got %+v", pResp.Items)
	}

	// 3) Unrecorded topic sharing only common high-DF filler returns empty.
	reqMiss := memsrc.RecallRequest{
		Trigger: memsrc.RecallTriggerTurnOpen, Domain: memsrc.WireDomainWork,
		TaskType: "solution_design", Query: "commonphrase unrecorded quantum telescope calibration",
	}
	mExtras, mStats := QueryLiveRecallCandidatesFromInputs(in, reqMiss, opts)
	mResp := memsrc.SelectRecallWithStats(reqMiss, idx, mExtras, mStats, nil, time.Now())
	if len(mResp.Items) != 0 {
		t.Fatalf("unrecorded topic with only high-DF filler must return empty, got %+v", mResp.Items)
	}
}

func BenchmarkQueryLiveRecallCandidates60k(b *testing.B) {
	const totalEntries = 60000
	entries := make(map[string]*entry.Entry, totalEntries)
	domains := []string{"work", "work", "work", "life"}
	facets := []entry.Facet{entry.World, entry.Judgement, entry.Interaction, entry.People, entry.Persona}
	statuses := []entry.Status{entry.Stable, entry.Candidate, entry.Dormant}
	for i := 0; i < totalEntries; i++ {
		id := fmt.Sprintf("e-%05d", i)
		text := fmt.Sprintf("Synthetic operational note %d covering routine workflow planning, general team review, and standard status tracking.", i)
		if i%2 == 0 {
			text += " User requires clear status updates."
		}
		if i%5 == 0 {
			text += " Verify deployment config before rollout."
		}
		if i < 12 {
			text = fmt.Sprintf("Target policy %d: keep tailnet gateway policy managed via declarative broker and verify readback after edits.", i)
		}
		entries[id] = &entry.Entry{
			ID: id, Facet: facets[i%len(facets)], Status: statuses[i%len(statuses)],
			Domain: domains[i%len(domains)], Text: text,
			ActiveDays: []string{"2026-12-10", "2026-12-12"}, Sessions: 2, Count: 2,
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
		}
	}
	in := RecallProjectionInputs{State: &store.State{Entries: entries}}
	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-25"
	req := memsrc.RecallRequest{
		Trigger:             memsrc.RecallTriggerTurnOpen,
		Domain:              memsrc.WireDomainWork,
		IsOwnerPrivateSpace: true,
		TaskType:            "solution_design",
		Query:               "routine workflow planning tailnet gateway declarative broker readback deployment config",
	}

	b.ReportAllocs()
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		items, stats := QueryLiveRecallCandidatesFromInputs(in, req, opts)
		if len(items) == 0 || stats == nil || stats.TotalDocs == 0 {
			b.Fatalf("expected non-empty matches and corpus stats, got items=%d stats=%+v", len(items), stats)
		}
	}
}
