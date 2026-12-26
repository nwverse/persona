package main

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// TestScenePrivacyMatrix_AllReadPaths proves the complete scene x category x read-path contract:
//   - Standing injection (CompileResidentWithOptions + Catalog): 0 life, 0 health
//   - memory.entries scene query (HubPageWith / matchesSceneParams — strictly requires caller_scene)
//   - Hot recall index (BuildRecallIndexFromInputs + SelectRecall)
//   - Live inverted index (buildRecallLiveIndexCtx + queryLiveRecallCandidatesWithIndex + oracle parity)
//   - Explicit miss_retry expand (ItemIDs)
// across all 8 canonical caller scenes, missing/unknown scenes, and legacy Hub memory.recall compatibility.
func TestScenePrivacyMatrix_AllReadPaths(t *testing.T) {
	ev := []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-20", Quote: "direct owner statement"}}
	days := []string{"2026-12-18", "2026-12-20"}

	st := &store.State{
		DomainRelabelVersion: 1,
		Entries: map[string]*entry.Entry{
			"e-work-item": {
				ID: "e-work-item", Facet: entry.World, Status: entry.Stable, Domain: entry.Work,
				Text:   "Synthetic work alpha deploy tokenzwork checklist.",
				Impact: entry.Impact{Moment: "every_turn", Action: "follow deploy checklist"},
				Count:  3, Sessions: 2, ActiveDays: days, Evidence: ev, Last: "2026-12-20", Updated: "2026-12-20T00:00:00Z",
			},
			"e-life-item": {
				ID: "e-life-item", Facet: entry.World, Status: entry.Stable, Domain: entry.Life,
				Text:   "Synthetic personal travel tokenzlife passport itinerary.",
				Impact: entry.Impact{Moment: "every_turn", Action: "remember personal travel plan"},
				Count:  3, Sessions: 2, ActiveDays: days, Evidence: ev, Last: "2026-12-20", Updated: "2026-12-20T00:00:00Z",
			},
			"e-health-item": {
				ID: "e-health-item", Facet: entry.World, Status: entry.Stable, Domain: entry.Health,
				Categories: []entry.Category{{Name: entry.CatHealth, By: entry.ByModel}},
				Text:       "Synthetic wellness tokenzhealth sleep recovery metric.",
				Impact:     entry.Impact{Moment: "every_turn", Action: "track sleep recovery"},
				Count:      3, Sessions: 2, ActiveDays: days, Evidence: ev, Last: "2026-12-20", Updated: "2026-12-20T00:00:00Z",
			},
		},
	}

	// 1. Standing injection MUST contain work standing items and 0 life/health items
	// (even with K22 switches on and even when life/health entries have empty Categories).
	stStanding := &store.State{
		Switches: map[string]entry.SwitchSetting{
			"K22": {Value: "on", By: "user"}, "K22.health": {Value: "on", By: "user"},
			"K22.relationships": {Value: "on", By: "user"}, "K22.finance": {Value: "on", By: "user"},
		},
		Entries: map[string]*entry.Entry{
			"e-stand-work": {
				ID: "e-stand-work", Facet: entry.Interaction, Grain: entry.Action, Status: entry.Stable, Domain: entry.Work,
				Text: "Keep release notes concise and structured.", Choice: "Keep release notes concise.",
				Impact: entry.Impact{Moment: "every_turn", Action: "keep release notes concise"},
				Count:  4, Sessions: 3, ActiveDays: days, Evidence: ev, Pinned: true, Last: "2026-12-20",
			},
			"e-stand-life-nocat": {
				ID: "e-stand-life-nocat", Facet: entry.Interaction, Grain: entry.Action, Status: entry.Stable, Domain: entry.Life,
				Text: "Keep Sunday family dinner schedule free.", Choice: "Avoid scheduling during Sunday family dinner.",
				Impact: entry.Impact{Moment: "every_turn", Action: "avoid Sunday evening scheduling"},
				Count:  4, Sessions: 3, ActiveDays: days, Evidence: ev, Pinned: true, Last: "2026-12-20",
			},
			"e-stand-health-nocat": {
				ID: "e-stand-health-nocat", Facet: entry.Interaction, Grain: entry.Action, Status: entry.Stable, Domain: entry.Health,
				Text: "Log overnight recovery index before morning runs.", Choice: "Check recovery index first.",
				Impact: entry.Impact{Moment: "every_turn", Action: "check morning recovery index"},
				Count:  4, Sessions: 3, ActiveDays: days, Evidence: ev, Pinned: true, Last: "2026-12-20",
			},
		},
	}
	standing, _ := memsrc.CompileResidentWithOptions(stStanding, nil, 32768, memsrc.CompileOptions{})
	var sawWorkStanding bool
	for _, it := range standing {
		if it.ID == "e-stand-work" {
			sawWorkStanding = true
		}
		if it.ID == "e-stand-life-nocat" || it.ID == "e-stand-health-nocat" {
			t.Fatalf("standing leaked private item: %+v", it)
		}
	}
	if !sawWorkStanding {
		t.Fatalf("expected work standing item to enter standing (got %d items)", len(standing))
	}

	in := RecallProjectionInputs{State: st}
	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-24"
	derived := buildRecallSnapshotDerived(in, recallSnapshotKey{state: st})
	hotIdx := buildRecallIndexWithDerived(in, derived, opts)
	liveIdx := buildRecallLiveIndexCtx(context.Background(), st, derived.entityNames, derived.excluded, 1, 0, 1)

	if cat := hotIdx.Catalog(); cat.ProjectCount != 0 {
		t.Fatalf("unexpected project leak in standing catalog: %+v", cat)
	}
	if liveIdx.publicCount != 1 || len(liveIdx.docs) != 3 {
		t.Fatalf("inverted index partition mismatch: publicCount=%d total=%d (want 1 and 3)", liveIdx.publicCount, len(liveIdx.docs))
	}
	if liveIdx.docs[0].ID != "e-work-item" {
		t.Fatalf("public partition contains non-work doc: %s", liveIdx.docs[0].ID)
	}

	type wantMask struct{ work, life, health bool }
	scenes := []struct {
		name        string
		scene       string
		dom         string
		priv        bool
		auth        []string
		wantRecall  wantMask
		wantEntries wantMask
	}{
		{"owner_main", entry.SceneOwnerMain, memsrc.WireDomainGeneral, true, nil, wantMask{true, true, true}, wantMask{true, true, true}},
		{"owner_leader", entry.SceneOwnerLeader, memsrc.WireDomainGeneral, false, nil, wantMask{true, true, true}, wantMask{true, true, true}},
		{"owner_private_space", entry.SceneOwnerPrivateSpace, memsrc.WireDomainLife, true, nil, wantMask{true, true, true}, wantMask{true, true, true}},
		{"work_space", entry.SceneWorkSpace, memsrc.WireDomainGeneral, true, nil, wantMask{true, false, false}, wantMask{true, false, false}},
		{"dev_agent_handoff", entry.SceneDevAgentHandoff, memsrc.WireDomainGeneral, true, nil, wantMask{true, false, false}, wantMask{true, false, false}},
		{"outward", entry.SceneOutward, memsrc.WireDomainGeneral, true, nil, wantMask{true, false, false}, wantMask{true, false, false}},
		{"lockscreen_push", entry.SceneLockscreenPush, memsrc.WireDomainGeneral, true, nil, wantMask{true, false, false}, wantMask{true, false, false}},
		{"third_party_unauth", entry.SceneThirdPartyExt, memsrc.WireDomainGeneral, true, nil, wantMask{true, false, false}, wantMask{true, false, false}},
		{"third_party_life", entry.SceneThirdPartyExt, memsrc.WireDomainGeneral, false, []string{entry.Life}, wantMask{true, true, false}, wantMask{true, true, false}},
		{"third_party_health", entry.SceneThirdPartyExt, memsrc.WireDomainGeneral, false, []string{entry.Health}, wantMask{true, false, true}, wantMask{true, false, true}},
		{"missing_scene_non_private", "", memsrc.WireDomainGeneral, false, nil, wantMask{true, false, false}, wantMask{true, false, false}},
		{"missing_scene_legacy_private", "", memsrc.WireDomainGeneral, true, nil, wantMask{true, true, false}, wantMask{true, false, false}},
		{"unknown_scene_fail_closed", "bogus_scene", memsrc.WireDomainGeneral, true, nil, wantMask{true, false, false}, wantMask{true, false, false}},
	}

	targets := []struct {
		id  string
		tok string
		get func(wantMask) bool
	}{
		{"e-work-item", "tokenzwork", func(w wantMask) bool { return w.work }},
		{"e-life-item", "tokenzlife", func(w wantMask) bool { return w.life }},
		{"e-health-item", "tokenzhealth", func(w wantMask) bool { return w.health }},
	}

	hasRecallID := func(items []memsrc.RecallItem, id string) bool {
		for _, it := range items {
			if it.ID == id {
				return true
			}
		}
		return false
	}

	for _, sc := range scenes {
		t.Run(sc.name, func(t *testing.T) {
			// Path A: memory.entries scene query (HubPageWith / matchesSceneParams — strictly caller_scene).
			p := memsrc.Params{
				Contribution: memorySourceID, Limit: 50,
				CallerScene: sc.scene, AuthorizedTiers: sc.auth,
				Query: "Synthetic",
			}
			res, _, err := memsrc.HubPageWith(st, nil, nil, p)
			if err != nil {
				t.Fatalf("HubPageWith(%s): %v", sc.name, err)
			}
			poolHas := func(id string) bool {
				for _, it := range res.Entries {
					if it.ID == id {
						return true
					}
				}
				return false
			}
			for _, tg := range targets {
				want := tg.get(sc.wantEntries)
				if got := poolHas(tg.id); got != want {
					t.Errorf("memory.entries %s: got=%v want=%v", tg.id, got, want)
				}
			}

			for _, tg := range targets {
				want := tg.get(sc.wantRecall)
				// Path B: Hot recall index.
				hotReq := memsrc.RecallRequest{
					Trigger: memsrc.RecallTriggerTurnOpen, CallerScene: sc.scene, Domain: sc.dom,
					IsOwnerPrivateSpace: sc.priv, AuthorizedTiers: sc.auth, Query: tg.tok,
				}
				hotResp := memsrc.SelectRecall(hotReq, hotIdx, nil, time.Now())
				if got := hasRecallID(hotResp.Items, tg.id); got != want {
					t.Errorf("hot_recall %s: got=%v want=%v", tg.id, got, want)
				}

				// Path C: Live inverted index + oracle parity.
				liveItems, liveStats := queryLiveRecallCandidatesWithIndex(context.Background(), liveIdx, in, derived, hotReq, opts)
				oracleItems, oracleStats := oracleQueryLiveRecallCandidates(in, derived, hotReq, opts)
				assertLiveRecallParity(t, sc.name+"/"+tg.id, liveItems, liveStats, oracleItems, oracleStats)
				if got := hasRecallID(liveItems, tg.id); got != want {
					t.Errorf("live_inverted_index %s: got=%v want=%v", tg.id, got, want)
				}

				// Path D: Explicit miss_retry expansion (ItemIDs).
				expReq := memsrc.RecallRequest{
					Trigger: memsrc.RecallTriggerMissRetry, CallerScene: sc.scene, Domain: sc.dom,
					IsOwnerPrivateSpace: sc.priv, AuthorizedTiers: sc.auth, ItemIDs: []string{tg.id},
				}
				hotExp := memsrc.SelectRecall(expReq, hotIdx, nil, time.Now())
				if got := hasRecallID(hotExp.Items, tg.id); got != want {
					t.Errorf("hot_expand %s: got=%v want=%v", tg.id, got, want)
				}
				liveExp, _ := queryLiveRecallCandidatesWithIndex(context.Background(), liveIdx, in, derived, expReq, opts)
				if got := hasRecallID(liveExp, tg.id); got != want {
					t.Errorf("live_expand %s: got=%v want=%v", tg.id, got, want)
				}
			}
		})
	}
}
