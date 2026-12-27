package main

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/analogy"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/profile"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// TestExitInventory_AllEndpointsRegistered enforces via AST inspection that:
//  1. Every RPC method in dispatchMemoryRPC is registered in knownMemoryRPC.
//  2. memorySealed calls BOTH dispatchMemoryRPC and sealMemoryRPC, and main.go registers handleSealedRPC(a.memorySealed).
//  3. Every MCP tool in readTools+writeTools is registered in knownMCPTools and dispatched in dispatchToolWithMeta.
//  4. callToolWithMeta calls BOTH dispatchToolWithMeta and sealToolOutput.
//  5. sendLockscreenPush is the SOLE function in package main calling hubAPI.Notify.
func TestExitInventory_AllEndpointsRegistered(t *testing.T) {
	knownMemoryRPC := map[string]string{
		"entries":         "data_exit: sealed by sealPageResult + sealMemoryRPC",
		"recall":          "data_exit: sealed by SealRecallResponse in sealMemoryRPC",
		"tension_brief":   "data_exit: sealed by gateTensionBriefRequest + sealMemoryRPC",
		"ledger_feedback": "write_only: rpcKindAck, emits no memory items",
	}
	fset := token.NewFileSet()
	parseSwitchCases := func(filename, funcName, switchVar string) map[string]bool {
		t.Helper()
		file, err := parser.ParseFile(fset, filename, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", filename, err)
		}
		found := map[string]bool{}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != funcName || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				sw, ok := n.(*ast.SwitchStmt)
				if !ok {
					return true
				}
				ident, ok := sw.Tag.(*ast.Ident)
				if !ok || ident.Name != switchVar {
					return true
				}
				for _, stmt := range sw.Body.List {
					cc, ok := stmt.(*ast.CaseClause)
					if !ok {
						continue
					}
					for _, expr := range cc.List {
						lit, ok := expr.(*ast.BasicLit)
						if !ok || lit.Kind != token.STRING {
							continue
						}
						if name, err := strconv.Unquote(lit.Value); err == nil {
							found[name] = true
						}
					}
				}
				return false
			})
		}
		return found
	}
	funcCalls := func(filename, funcName string) map[string]bool {
		t.Helper()
		file, err := parser.ParseFile(fset, filename, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", filename, err)
		}
		calls := map[string]bool{}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != funcName || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				switch fun := call.Fun.(type) {
				case *ast.Ident:
					calls[fun.Name] = true
				case *ast.SelectorExpr:
					calls[fun.Sel.Name] = true
				}
				return true
			})
		}
		return calls
	}

	foundRPC := parseSwitchCases("memory_source.go", "dispatchMemoryRPC", "method")
	if len(foundRPC) == 0 {
		t.Fatal("failed to discover dispatchMemoryRPC switch cases in memory_source.go")
	}
	for m := range foundRPC {
		if _, ok := knownMemoryRPC[m]; !ok {
			t.Errorf("unregistered memory.%s RPC method: register it in TestExitInventory_AllEndpointsRegistered", m)
		}
	}
	for m := range knownMemoryRPC {
		if !foundRPC[m] {
			t.Errorf("stale memory.%s entry in inventory (removed from dispatchMemoryRPC)", m)
		}
	}
	memSealedCalls := funcCalls("memory_source.go", "memorySealed")
	if !memSealedCalls["dispatchMemoryRPC"] || !memSealedCalls["sealMemoryRPC"] {
		t.Fatalf("memorySealed must call both dispatchMemoryRPC and sealMemoryRPC, got %v", memSealedCalls)
	}
	mainProgCalls := funcCalls("main.go", "program")
	if !mainProgCalls["handleSealedRPC"] {
		t.Fatalf("main.go:program must register memory namespace via handleSealedRPC(a.memorySealed), got %v", mainProgCalls)
	}

	knownMCPTools := map[string]string{
		"enkeep_tension_brief":    "data_exit: sealed by gateTensionBriefRequest + sealToolOutput",
		"enkeep_rerun_status":     "ops_control: rerun progress counters only",
		"enkeep_resettle_preview": "ops_control: settlement state counters only",
		"enkeep_seed_status":      "ops_control: seed import status counters only",
		"enkeep_seed_preview":     "ops_control: echoes caller-supplied seed preview only",
		"enkeep_overview_status":  "ops_control: periodic overview pattern counts/status",
		"enkeep_rule_list":        "hub_rulebook: reads hub-managed rulebooks directly",
		"enkeep_rulebook_render":  "hub_rulebook: renders hub-managed rulebook directly",
		"enkeep_rerun":            "write_only: queues past days for rerun",
		"enkeep_resettle":         "write_only: resettles entry statuses",
		"enkeep_seed_import":      "write_only: imports caller-supplied seeds",
		"enkeep_mark_wrong":       "write_only: marks entries wrong",
		"enkeep_overview_run":     "write_only: triggers periodic overview run",
		"enkeep_people_manage":    "write_only: manages focus roster/aliases",
		"enkeep_rule_upsert":      "write_only: writes hub-managed rulebook",
		"enkeep_rule_retire":      "write_only: retires hub-managed rulebook rule",
		"enkeep_rule_import":      "write_only: imports hub-managed rulebook rules",
	}
	dispatchedTools := parseSwitchCases("tools.go", "dispatchToolWithMeta", "name")
	foundTools := map[string]bool{}
	for _, tl := range append(append([]tool(nil), readTools...), writeTools...) {
		foundTools[tl.Name] = true
		if _, ok := knownMCPTools[tl.Name]; !ok {
			t.Errorf("unregistered MCP tool %q: register it in TestExitInventory_AllEndpointsRegistered", tl.Name)
		}
		if !dispatchedTools[tl.Name] {
			t.Errorf("MCP tool %q not handled in dispatchToolWithMeta", tl.Name)
		}
	}
	for name := range knownMCPTools {
		if !foundTools[name] {
			t.Errorf("stale MCP tool %q in inventory (removed from tools.go)", name)
		}
	}
	toolEntryCalls := funcCalls("tools.go", "callToolWithMeta")
	if !toolEntryCalls["dispatchToolWithMeta"] || !toolEntryCalls["sealToolOutput"] {
		t.Fatalf("callToolWithMeta must call both dispatchToolWithMeta and sealToolOutput, got %v", toolEntryCalls)
	}

	// Verify sendLockscreenPush is the ONLY production function in package main calling hubAPI.Notify.
	goFiles, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("glob *.go: %v", err)
	}
	var notifyCallers []string
	for _, gf := range goFiles {
		if strings.HasSuffix(gf, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, gf, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", gf, err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "Notify" {
					return true
				}
				if inner, ok := sel.X.(*ast.SelectorExpr); ok && inner.Sel.Name == "hubAPI" {
					notifyCallers = append(notifyCallers, fn.Name.Name)
				}
				return true
			})
		}
	}
	if len(notifyCallers) != 1 || notifyCallers[0] != "sendLockscreenPush" {
		t.Fatalf("hubAPI.Notify must ONLY be called by sendLockscreenPush, found %v", notifyCallers)
	}
}

// TestScenePrivacyMatrix_AllReadPaths proves the complete exit x scene x content x relabel matrix:
//   - All 8 canonical caller scenes + missing + unknown
//   - 3 content tiers (work, life, health) + strict domain=life/health separation (B5)
//   - Both relabeled (DomainRelabelVersion=1) and unrelabeled (DomainRelabelVersion=0, catches M6)
//   - Standing (curated entries + Ledger + Portrait non_work_interests + L1 Overview + Seg 4 Catalog, catches B1/M3/M5)
//   - memory.entries (scene reads + unfiltered full sync Hub sensitive categories + conflicting work+health, catches B2/B3/M4)
//   - memory.recall (turn_open, phase_shift, tool_error + restoredLiveToolErrorCandidates, live inverted index + 1->0 invalidation, miss_retry expand, sidecar validateHotRecallItem, catches M1/M2/M6/M7)
//   - Profile summary synthesis (pre-synthesis exclusion of life/health, catches B1)
//   - Weekly report + due commitments + overview lockscreen push (catches B4)
//   - memory.tension_brief / enkeep_tension_brief (untrusted is_owner_private_space ignored, catches B4)
func TestScenePrivacyMatrix_AllReadPaths(t *testing.T) {
	ev := []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-20", Quote: "direct owner statement"}}
	days := []string{"2026-12-18", "2026-12-20"}

	for _, relabelVer := range []int{1, 0} {
		relabelName := "relabeled_v1"
		if relabelVer == 0 {
			relabelName = "unrelabeled_v0"
		}
		t.Run(relabelName, func(t *testing.T) {
			healthEntry := &entry.Entry{
				ID: "e-health-item", Facet: entry.World, Status: entry.Stable, Domain: entry.Health,
				Categories: []entry.Category{{Name: entry.CatHealth, By: entry.ByModel}},
				Text:       "Synthetic wellness tokenzhealth sleep recovery metric.",
				Impact:     entry.Impact{Moment: "every_turn", Action: "track sleep recovery"},
				Count:      3, Sessions: 2, ActiveDays: days, Evidence: ev, Last: "2026-12-20", Updated: "2026-12-20T00:00:00Z",
			}
			if relabelVer == 0 {
				// Pre-relabel state (DomainRelabelVersion=0): unlabeled health text tagged as work with empty Categories!
				// Catches M6 if legacyHealthGuardForState is disabled on ANY exit.
				healthEntry = &entry.Entry{
					ID: "e-health-item", Facet: entry.World, Status: entry.Stable, Domain: entry.Work,
					Text:   "Synthetic resting heart rate tokenzhealth overnight biometric log.",
					Impact: entry.Impact{Moment: "every_turn", Action: "track resting heart rate"},
					Count:  3, Sessions: 2, ActiveDays: days, Evidence: ev, Last: "2026-12-20", Updated: "2026-12-20T00:00:00Z",
				}
			}

			st := &store.State{
				DomainRelabelVersion: relabelVer,
				Switches: map[string]entry.SwitchSetting{
					"K22": {Value: "on", By: "user"}, "K22.health": {Value: "on", By: "user"},
					"K22.relationships": {Value: "on", By: "user"}, "K22.finance": {Value: "on", By: "user"},
				},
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
					"e-health-item": healthEntry,
				},
			}

			// 1. Standing injection (curated + Ledger + Portrait non_work_interests + L1 Overview): 0 life, 0 health.
			if relabelVer == 1 {
				standHealth := &entry.Entry{
					ID: "e-stand-health", Facet: entry.Interaction, Grain: entry.Action, Status: entry.Stable, Domain: entry.Health,
					Text: "Log overnight recovery index before morning runs.", Choice: "Check recovery index first.",
					Impact: entry.Impact{Moment: "every_turn", Action: "check morning recovery index"},
					Count:  4, Sessions: 3, ActiveDays: days, Evidence: ev, Pinned: true, Last: "2026-12-20",
				}
				stStand := &store.State{
					DomainRelabelVersion: relabelVer,
					Switches:             st.Switches,
					Entries: map[string]*entry.Entry{
						"e-stand-work": {
							ID: "e-stand-work", Facet: entry.Interaction, Grain: entry.Action, Status: entry.Stable, Domain: entry.Work,
							Text: "Keep release notes concise and structured.", Choice: "Keep release notes concise.",
							Impact: entry.Impact{Moment: "every_turn", Action: "keep release notes concise"},
							Count:  4, Sessions: 3, ActiveDays: days, Evidence: ev, Pinned: true, Last: "2026-12-20",
						},
						"e-stand-life": {
							ID: "e-stand-life", Facet: entry.Interaction, Grain: entry.Action, Status: entry.Stable, Domain: entry.Life,
							Text: "Keep Sunday family dinner schedule free.", Choice: "Avoid scheduling during Sunday family dinner.",
							Impact: entry.Impact{Moment: "every_turn", Action: "avoid Sunday evening scheduling"},
							Count:  4, Sessions: 3, ActiveDays: days, Evidence: ev, Pinned: true, Last: "2026-12-20",
						},
						"e-stand-health": standHealth,
					},
				}
				standExtras := []memsrc.Extra{
					{
						Portrait: &entry.PortraitExportView{
							Claims: []entry.PortraitExportClaim{
								{ID: "pt-nwi-1", Dimension: entry.PortraitDimNonWorkInterests, Text: "Synthetic weekend ceramic wheel hobby", Status: entry.PortraitStatusConfirmed, UpdatedAt: "2026-12-20"},
								{ID: "pt-life-backed", Dimension: entry.PortraitDimIdentityStage, Text: "Synthetic identity backed by life", Status: entry.PortraitStatusConfirmed, EvidenceIDs: []string{"e-stand-life"}, UpdatedAt: "2026-12-20"},
							},
						},
					},
					{
						LedgerItems: []entry.ResidentLedgerItem{
							{ID: "led-life-backed", Kind: entry.LedgerKindRule, Status: entry.LedgerStatusHard, Text: "Synthetic ledger rule backed by life", CoveredIDs: []string{"e-stand-life"}, LastEvidenceAt: "2026-12-20"},
						},
					},
					{
						Entry:    memsrc.Entry{ID: "ov:l1:life", Text: "Synthetic L1 backed by life", Facet: string(entry.Judgement), Status: "active"},
						Kind:     entry.KindUnderstanding,
						Evidence: []string{"e-stand-life"},
						Last:     "2026-12-20",
					},
				}
				standing, _ := memsrc.CompileResidentWithOptions(stStand, standExtras, 32768, memsrc.CompileOptions{})
				var sawWorkStanding bool
				for _, it := range standing {
					if it.ID == "e-stand-work" {
						sawWorkStanding = true
					}
					switch it.ID {
					case "e-stand-life", "e-stand-health", "pt-nwi-1", "pt-life-backed", "led-life-backed", "ov:l1:life":
						t.Fatalf("standing leaked private item (%s): %+v", relabelName, it)
					}
				}
				if !sawWorkStanding {
					t.Fatalf("expected work standing item to enter standing (got %d items)", len(standing))
				}

				// 2. Profile summary pre-synthesis filtering (N5): 0 life/health in general Overview/Sections.
				profSum := profile.Build(st, time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC), "en")
				for _, sec := range profSum.Sections {
					for _, pt := range sec.Points {
						if pt.ID == "e-life-item" || pt.ID == "e-health-item" {
							t.Fatalf("profile general section %s leaked %s (%s)", sec.Facet, pt.ID, relabelName)
						}
					}
				}
				if strings.Contains(profSum.Overview, "tokenzlife") || strings.Contains(profSum.Overview, "tokenzhealth") {
					t.Fatalf("profile overview leaked private text (%s): %s", relabelName, profSum.Overview)
				}

				// 3. Unfiltered memory.entries full sync: accurate Domain + Standing=false on life/health (no fake categories).
				fullPage, _, err := memsrc.HubPageWith(st, nil, nil, memsrc.Params{Contribution: memorySourceID, Limit: 50})
				if err != nil {
					t.Fatalf("unfiltered HubPageWith: %v", err)
				}
				var sawFullWork, sawFullLife, sawFullHealth bool
				for _, it := range fullPage.Entries {
					switch it.ID {
					case "e-work-item":
						sawFullWork = true
					case "e-life-item":
						sawFullLife = true
						if it.Domain != memsrc.WireDomainLife || it.Standing || len(it.Categories) != 0 {
							t.Fatalf("full sync life item expected domain=life Standing=false empty categories, got: %+v", it)
						}
					case "e-health-item":
						sawFullHealth = true
						if it.Domain != memsrc.WireDomainHealth || it.Standing {
							t.Fatalf("full sync health item expected domain=health Standing=false, got: %+v", it)
						}
					}
				}
				if !sawFullWork || !sawFullLife || !sawFullHealth {
					t.Fatalf("full sync missing expected entries (%s): work=%v life=%v health=%v", relabelName, sawFullWork, sawFullLife, sawFullHealth)
				}

				// 4. Weekly report + due commitments + overview lockscreen push (N6): zero life/health.
				stWeekly := &store.State{
					DomainRelabelVersion: relabelVer,
					Entries: map[string]*entry.Entry{
						"w-eff": {ID: "w-eff", Facet: entry.Workflow, Status: entry.Stable, Domain: entry.Work, Text: "Synthetic work weekly tokenwwork", Effective: "2026-12-20T00:00:00Z", Last: "2026-12-20"},
						"l-eff": {ID: "l-eff", Facet: entry.World, Status: entry.Stable, Domain: entry.Life, Text: "Synthetic life weekly tokenwlife", Effective: "2026-12-20T00:00:00Z", Last: "2026-12-20", Commitment: &entry.Commitment{What: "book family flight tokenwlife", Due: "2026-12-22"}},
						"h-eff": {ID: "h-eff", Facet: entry.World, Status: entry.Stable, Domain: entry.Health, Categories: healthEntry.Categories, Text: "Synthetic sleep clinic follow-up tokenwhealth", Effective: "2026-12-20T00:00:00Z", Last: "2026-12-20", Commitment: &entry.Commitment{What: "sleep clinic follow-up tokenwhealth", Due: "2026-12-22"}},
					},
				}
				wrep := buildWeekly(stWeekly, "2026-W51", []string{"2026-12-18", "2026-12-19", "2026-12-20", "2026-12-21"}, "2026-12-21", "en", time.UTC, nil)
				if !strings.Contains(wrep.Body, "tokenwwork") {
					t.Fatalf("weekly report missing work item: %s", wrep.Body)
				}
				if strings.Contains(wrep.Body, "tokenwlife") || strings.Contains(wrep.Body, "tokenwhealth") {
					t.Fatalf("weekly report leaked life/health (%s): %s", relabelName, wrep.Body)
				}
				ovState := &overview.State{
					Patterns: map[string]*overview.Pattern{
						"ov:work":   {ID: "ov:work", Facet: string(entry.Workflow), Lifecycle: overview.Core, Text: "Synthetic work overview pattern tokenovwork", EvidenceIDs: []string{"w-eff"}},
						"ov:life":   {ID: "ov:life", Facet: string(entry.World), Lifecycle: overview.Core, Text: "Synthetic life overview pattern tokenovlife", EvidenceIDs: []string{"l-eff"}},
						"ov:health": {ID: "ov:health", Facet: string(entry.World), Lifecycle: overview.Core, Text: "Synthetic health overview pattern tokenovhealth", EvidenceIDs: []string{"h-eff"}},
					},
					Weeks: map[string]*overview.Run{
						"2026-W51": {Changed: []string{"ov:work", "ov:life", "ov:health"}},
					},
				}
				ovFiltered := overview.FilterForLockscreen(ovState, stWeekly)
				if len(ovFiltered.Weeks["2026-W51"].Changed) != 1 || ovFiltered.Weeks["2026-W51"].Changed[0] != "ov:work" {
					t.Fatalf("N6: FilterForLockscreen did not prune private IDs from Weeks.Changed: %+v", ovFiltered.Weeks["2026-W51"].Changed)
				}
				if len(ovState.Weeks["2026-W51"].Changed) != 3 {
					t.Fatalf("FilterForLockscreen mutated original snapshot Weeks.Changed: %+v", ovState.Weeks["2026-W51"].Changed)
				}
				ovSum := overview.Summary(ovFiltered, ovFiltered.Weeks["2026-W51"], wrep.Counts, "en")
				if strings.Contains(ovSum, "tokenovlife") || strings.Contains(ovSum, "tokenovhealth") {
					t.Fatalf("overview lockscreen summary leaked life/health (%s): %s", relabelName, ovSum)
				}
			}

			// 5. Recall hot index, live inverted index, explicit expand, and Seg 4 catalog.
			in := RecallProjectionInputs{State: st}
			opts := memsrc.DefaultRecallIndexOptions()
			opts.NowDay = "2026-12-24"
			derived := buildRecallSnapshotDerived(in, recallSnapshotKey{state: st, legacyHealthGuard: legacyHealthGuardForState(st)})
			hotIdx := buildRecallIndexWithDerived(in, derived, opts)
			liveIdx := buildRecallLiveIndexCtx(context.Background(), st, derived.entityNames, derived.excluded, 1, 0, 1)

			if liveIdx.publicCount != 1 || len(liveIdx.docs) != 3 {
				t.Fatalf("inverted index partition mismatch (%s): publicCount=%d total=%d (want 1 and 3)", relabelName, liveIdx.publicCount, len(liveIdx.docs))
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
				{"owner_main_general", entry.SceneOwnerMain, memsrc.WireDomainGeneral, true, nil, wantMask{true, true, true}, wantMask{true, true, true}},
				{"owner_main_life_strict", entry.SceneOwnerMain, memsrc.WireDomainLife, true, nil, wantMask{true, true, false}, wantMask{true, true, false}},
				{"owner_main_health_strict", entry.SceneOwnerMain, memsrc.WireDomainHealth, true, nil, wantMask{true, false, true}, wantMask{true, false, true}},
				{"owner_leader_general", entry.SceneOwnerLeader, memsrc.WireDomainGeneral, false, nil, wantMask{true, true, true}, wantMask{true, true, true}},
				{"owner_private_space_life", entry.SceneOwnerPrivateSpace, memsrc.WireDomainLife, true, nil, wantMask{true, true, false}, wantMask{true, true, false}},
				{"owner_private_space_health", entry.SceneOwnerPrivateSpace, memsrc.WireDomainHealth, true, nil, wantMask{true, false, true}, wantMask{true, false, true}},
				{"owner_private_space_general", entry.SceneOwnerPrivateSpace, memsrc.WireDomainGeneral, true, nil, wantMask{true, true, true}, wantMask{true, true, true}},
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
					// Path A: memory.entries scene query (structured privacy under relabeled_v1).
					if relabelVer == 1 {
						p := memsrc.Params{
							Contribution: memorySourceID, Limit: 50,
							CallerScene: sc.scene, Domain: sc.dom, AuthorizedTiers: sc.auth,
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
							// Note: when p.Domain is explicitly "life" or "health", matchesSceneParams
							// also filters work entries via domain matcher (only general + target domain).
							if tg.id == "e-work-item" && (sc.dom == memsrc.WireDomainLife || sc.dom == memsrc.WireDomainHealth) {
								want = false
							}
							if got := poolHas(tg.id); got != want {
								t.Errorf("memory.entries %s: got=%v want=%v", tg.id, got, want)
							}
						}
					}

					// Path B/C/D: Hot recall (turn_open & phase_shift), live inverted index + oracle parity, miss_retry expand.
					for _, tg := range targets {
						want := tg.get(sc.wantRecall)
						for _, trig := range []string{memsrc.RecallTriggerTurnOpen, memsrc.RecallTriggerPhaseShift} {
							hotReq := memsrc.RecallRequest{
								Trigger: trig, CallerScene: sc.scene, Domain: sc.dom,
								IsOwnerPrivateSpace: sc.priv, AuthorizedTiers: sc.auth, Query: tg.tok,
							}
							hotResp := memsrc.SelectRecall(hotReq, hotIdx, nil, time.Now())
							if got := hasRecallID(hotResp.Items, tg.id); got != want {
								t.Errorf("hot_recall(%s) %s: got=%v want=%v", trig, tg.id, got, want)
							}
							if trig == memsrc.RecallTriggerTurnOpen {
								liveItems, liveStats := queryLiveRecallCandidatesWithIndex(context.Background(), liveIdx, in, derived, hotReq, opts)
								oracleItems, oracleStats := oracleQueryLiveRecallCandidates(in, derived, hotReq, opts)
								assertLiveRecallParity(t, sc.name+"/"+tg.id, liveItems, liveStats, oracleItems, oracleStats)
								if got := hasRecallID(liveItems, tg.id); got != want {
									t.Errorf("live_inverted_index %s: got=%v want=%v", tg.id, got, want)
								}
							}
						}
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

					// Path E: tension_brief gating (agent/untrusted is_owner_private_space ignored without platform caller_scene).
					tbReq := analogy.TensionBriefRequest{Domain: analogy.DomainLife, IsOwnerPrivateSpace: true}
					gateTensionBriefRequest(&tbReq, sc.scene, sc.auth)
					wantTensionLife := entry.AllowInScene(entry.PrivacyOwnerLife, entry.SceneRequest{
						CallerScene: sc.scene, Domain: analogy.DomainLife, IsOwnerPrivateSpace: false,
						AuthorizedTiers: sc.auth, Mode: entry.InjectOnDemand, AllowLife: true,
					})
					if tbReq.IsOwnerPrivateSpace != wantTensionLife {
						t.Errorf("tension_brief IsOwnerPrivateSpace=%v want=%v (scene=%s)", tbReq.IsOwnerPrivateSpace, wantTensionLife, sc.scene)
					}
					if !wantTensionLife && tbReq.Domain != analogy.DomainWork {
						t.Errorf("tension_brief without life auth kept domain=%q, want work", tbReq.Domain)
					}
				})
			}
		})
	}
}

// TestScenePrivacy_M5M6M7_IndexInvalidationSidecarsAndToolError explicitly catches:
//   - M5: buildCatalogData excluding life/health WorkflowBuckets, ToolBuckets, counts
//   - M6: DomainRelabelVersion 1 -> 0 rollback invalidating stale recallLiveInvertedIndex
//   - M7: validateHotRecallItem sidecar privacy wall & restoredLiveToolErrorCandidates privacy wall
func TestScenePrivacy_M5M6M7_IndexInvalidationSidecarsAndToolError(t *testing.T) {
	ev := []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-20", Quote: "direct owner statement"}}
	days := []string{"2026-12-18", "2026-12-20"}

	// M6: Build live inverted index while DomainRelabelVersion=1 (text has health marker, Domain=work),
	// then roll DomainRelabelVersion back to 0 in-place with the SAME *entry.Entry pointer!
	// The stale index MUST be invalidated so work_space never receives the unrelabeled health entry.
	eUnrelabeled := &entry.Entry{
		ID: "e-rollback-health", Facet: entry.World, Status: entry.Stable, Domain: entry.Work,
		Text:  "Synthetic resting heart rate rollbacktok overnight reading.",
		Count: 3, Sessions: 2, ActiveDays: days, Evidence: ev, Last: "2026-12-20",
	}
	stV1 := &store.State{DomainRelabelVersion: 1, Entries: map[string]*entry.Entry{eUnrelabeled.ID: eUnrelabeled}}
	inV1 := RecallProjectionInputs{State: stV1}
	derivedV1 := buildRecallSnapshotDerived(inV1, recallSnapshotKey{state: stV1, legacyHealthGuard: false})
	staleInv := buildRecallLiveIndexCtx(context.Background(), stV1, derivedV1.entityNames, derivedV1.excluded, 1, 0, 1)
	if staleInv.publicCount != 1 {
		t.Fatalf("v1 setup expected publicCount=1, got %d", staleInv.publicCount)
	}

	// Rollback DomainRelabelVersion 1 -> 0 keeping the exact same *entry.Entry pointer!
	stV0 := &store.State{DomainRelabelVersion: 0, Entries: map[string]*entry.Entry{eUnrelabeled.ID: eUnrelabeled}}
	inV0 := RecallProjectionInputs{State: stV0}
	derivedV0 := buildRecallSnapshotDerived(inV0, recallSnapshotKey{state: stV0, legacyHealthGuard: true})
	workReq := memsrc.RecallRequest{
		Trigger: memsrc.RecallTriggerTurnOpen, CallerScene: entry.SceneWorkSpace, Domain: memsrc.WireDomainGeneral, Query: "rollbacktok",
	}
	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-24"
	got, _ := queryLiveRecallCandidatesWithIndex(context.Background(), staleInv, inV0, derivedV0, workReq, opts)
	if len(got) != 0 {
		t.Fatalf("M6 rollback 1->0 leaked unrelabeled health item through stale live index: %+v", got)
	}

	// M7a: validateHotRecallItem MUST block life/health sidecars when allowLife/allowHealth is false.
	sidecarDerived := &recallSnapshotDerived{
		sidecars: []memsrc.RecallSource{
			{ID: "pt:health-1", Kind: memsrc.RecallKindPersonProfile, Domain: memsrc.WireDomainHealth, Text: "Synthetic health portrait sidecar"},
			{ID: "pt:life-1", Kind: memsrc.RecallKindPersonProfile, Domain: memsrc.WireDomainLife, Text: "Synthetic life portrait sidecar"},
			{ID: "pt:work-1", Kind: memsrc.RecallKindPersonProfile, Domain: memsrc.WireDomainWork, Text: "Synthetic work portrait sidecar"},
		},
		sidecarByID: map[string]int{"pt:health-1": 0, "pt:life-1": 1, "pt:work-1": 2},
		sidecarCls:  []memsrc.RecallPrivacyClass{memsrc.RecallPrivacyOwnerHealth, memsrc.RecallPrivacyOwnerPrivate, memsrc.RecallPrivacyPublicOrWork},
	}
	if _, ok := validateHotRecallItem(inV1, sidecarDerived, false, false, memsrc.RecallItem{ID: "pt:health-1", Domain: memsrc.WireDomainHealth, PrivacyTier: entry.PrivacyOwnerHealth}); ok {
		t.Fatal("M7a: validateHotRecallItem leaked health sidecar into work scene")
	}
	if _, ok := validateHotRecallItem(inV1, sidecarDerived, false, false, memsrc.RecallItem{ID: "pt:life-1", Domain: memsrc.WireDomainLife, PrivacyTier: entry.PrivacyOwnerLife}); ok {
		t.Fatal("M7a: validateHotRecallItem leaked life sidecar into work scene")
	}
	if _, ok := validateHotRecallItem(inV1, sidecarDerived, true, false, memsrc.RecallItem{ID: "pt:health-1", Domain: memsrc.WireDomainHealth, PrivacyTier: entry.PrivacyOwnerHealth}); ok {
		t.Fatal("M7a: validateHotRecallItem leaked health sidecar into life-only scene")
	}
	if it, ok := validateHotRecallItem(inV1, sidecarDerived, false, false, memsrc.RecallItem{ID: "pt:work-1", Domain: memsrc.WireDomainWork, PrivacyTier: entry.PrivacyWorkOrGeneral}); !ok || it.PrivacyTier != entry.PrivacyWorkOrGeneral {
		t.Fatalf("M7a: validateHotRecallItem dropped work sidecar: ok=%v it=%+v", ok, it)
	}

	// M7b: restoredLiveToolErrorCandidates MUST block restored life/health tool pitfalls when not authorized.
	stTool := &store.State{
		DomainRelabelVersion: 1,
		Entries: map[string]*entry.Entry{
			"tool-work": {
				ID: "tool-work", Facet: entry.Tools, Status: entry.Stable, Domain: entry.Work,
				Object: "git", Pitfall: "non_fast_forward push rejected on diverged branch",
				Text: "Git push fails on diverged branch", Fix: "Run git pull --rebase first",
				Sessions: 2, Count: 2, ActiveDays: days, Evidence: ev, Last: "2026-12-20",
			},
			"tool-health": {
				ID: "tool-health", Facet: entry.Tools, Status: entry.Stable, Domain: entry.Health,
				Categories: []entry.Category{{Name: entry.CatHealth, By: entry.ByModel}},
				Object:     "git", Pitfall: "health_export_format mismatch on wearable archive",
				Text: "Wearable health export archive format mismatch", Fix: "Pass --format=json to export health archive",
				Sessions: 2, Count: 2, ActiveDays: days, Evidence: ev, Last: "2026-12-20",
			},
		},
	}
	a := &app{
		c:                     &curate.Curator{St: &store.Store{S: stTool}},
		recallRestoredToolIDs: []string{"tool-work", "tool-health"},
	}
	inTool := RecallProjectionInputs{State: stTool}
	derTool := buildRecallSnapshotDerived(inTool, recallSnapshotKey{state: stTool})
	restoredWorkOnly := a.restoredLiveToolErrorCandidates(stTool, inTool, derTool, false, false, opts)
	for _, it := range restoredWorkOnly {
		if it.ID == "tool-health" {
			t.Fatalf("M7b: restoredLiveToolErrorCandidates leaked health tool pitfall into work scene: %+v", it)
		}
	}
	if len(restoredWorkOnly) != 1 || restoredWorkOnly[0].ID != "tool-work" {
		t.Fatalf("M7b: expected only tool-work in work-only restored tool errors, got %+v", restoredWorkOnly)
	}
	restoredWithHealth := a.restoredLiveToolErrorCandidates(stTool, inTool, derTool, true, true, opts)
	if len(restoredWithHealth) != 2 {
		t.Fatalf("M7b: expected both tool-work and tool-health when health authorized, got %+v", restoredWithHealth)
	}

	// M5: Standing catalog MUST exclude life and health ToolBuckets & WorkflowBuckets & counts.
	catIdx := BuildRecallIndexFromInputs(RecallProjectionInputs{State: stTool}, opts)
	for _, tb := range catIdx.Catalog().ToolBuckets {
		if tb.Name == "wearable" || tb.Count > 1 {
			t.Fatalf("M5: standing catalog ToolBuckets leaked health tool: %+v", catIdx.Catalog().ToolBuckets)
		}
	}
}

// TestScenePrivacy_Round3_SealingN6_EngineeringNonRegressionAndPositiveRecall proves:
//   - N6: all-private week produces push.changed == false and 0 hubAPI.Notify calls; unsealed push rejected.
//   - N5: profile.Build keeps main's Tools / API-quota exemption while dropping life/health entries.
//   - Compile-time dispatch sealing rejects unsealed RPC/tool payloads & drops PrivacyUnset(0) items.
//   - CatsRemoved honors removal of a mis-tagged health category in memory.recall.
//   - Engineering terms (healthcheck, diagnosis, parent/child, personal/legal, biometric/apple health
//     with explicit Domain=work) stay work across all exits; OriginSpace never overrides explicit Domain=work.
//   - Positive owner_main relevance recall retrieves a life entry on demand (never in standing).
func TestScenePrivacy_Round3_SealingN6_EngineeringNonRegressionAndPositiveRecall(t *testing.T) {
	ev := []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-20", Quote: "direct"}}
	days := []string{"2026-12-18", "2026-12-20"}

	// 1. N6: All-private week (only life/health entry + only life/health overview pattern in Weeks[week].Changed)
	// MUST produce push.changed == false and send ZERO hubAPI.Notify calls.
	stPrivateWeek := &store.State{
		DomainRelabelVersion: 1,
		Entries: map[string]*entry.Entry{
			"l-only": {ID: "l-only", Facet: entry.World, Status: entry.Stable, Domain: entry.Life, Text: "Synthetic family trip only", Effective: "2026-12-20T00:00:00Z", Last: "2026-12-20"},
		},
	}
	ovPrivateWeek := &overview.State{
		Patterns: map[string]*overview.Pattern{
			"ov:l-only": {ID: "ov:l-only", Facet: string(entry.World), Lifecycle: overview.Core, Text: "Synthetic private pattern", EvidenceIDs: []string{"l-only"}},
		},
		Weeks: map[string]*overview.Run{
			"2026-W51": {Changed: []string{"ov:l-only"}},
		},
	}
	repPrivate := buildWeekly(stPrivateWeek, "2026-W51", []string{"2026-12-18", "2026-12-19", "2026-12-20", "2026-12-21"}, "2026-12-21", "en", time.UTC, nil)
	push, _ := overview.BuildSealedLockscreenPush(stPrivateWeek, ovPrivateWeek, "2026-W51", repPrivate.Title, repPrivate.Body, repPrivate.Counts, repPrivate.Changed, "en")
	if push.Changed() {
		t.Fatalf("N6: all-private week still marked push.Changed()=true (body=%q)", push.Body())
	}
	aPush := &app{}
	body, sent, err := aPush.sendLockscreenPush(context.Background(), push, false)
	if err != nil || sent || body != "" {
		t.Fatalf("N6: all-private week triggered push: body=%q sent=%v err=%v", body, sent, err)
	}
	if _, _, err := aPush.sendLockscreenPush(context.Background(), overview.SealedLockscreenPush{}, true); err == nil {
		t.Fatal("unsealed SealedLockscreenPush was not rejected fail-closed")
	}

	// 2. Unsealed RPC / tool seals reject zero values and strip PrivacyUnset(0) items.
	if _, err := (sealedMemoryRPC{}).MarshalJSON(); err == nil {
		t.Fatal("unsealed sealedMemoryRPC marshaled without error")
	}
	if _, err := sealMemoryRPC(rawMemoryRPC{}); err == nil {
		t.Fatal("sealMemoryRPC accepted rpcKindUnset")
	}
	if _, err := sealToolOutput(rawToolOutput{}); err == nil {
		t.Fatal("sealToolOutput accepted toolKindUnset")
	}
	sealedRec, err := sealMemoryRPC(rawMemoryRPC{
		kind:      rpcKindRecall,
		recallReq: memsrc.RecallRequest{Trigger: memsrc.RecallTriggerTurnOpen, CallerScene: entry.SceneOwnerMain, Domain: memsrc.WireDomainGeneral},
		recall: &memsrc.RecallResponse{
			Items: []memsrc.RecallItem{
				{ID: "unset-1", Text: "unclassified recall item", PrivacyTier: entry.PrivacyUnset},
				{ID: "work-1", Text: "work recall item", Domain: memsrc.WireDomainWork, PrivacyTier: entry.PrivacyWorkOrGeneral},
			},
		},
	})
	if err != nil {
		t.Fatalf("sealMemoryRPC(recall): %v", err)
	}
	recOut := sealedRec.payload.(*memsrc.RecallResponse)
	if len(recOut.Items) != 1 || recOut.Items[0].ID != "work-1" {
		t.Fatalf("sealMemoryRPC failed to drop PrivacyUnset(0) recall item: %+v", recOut.Items)
	}
	// Tool seal strips non-work analogies from enkeep_tension_brief defense-in-depth.
	sealedTool, err := sealToolOutput(rawToolOutput{
		kind: toolKindTensionBrief,
		text: `{"analogies":[{"origin_domain":"life"}]}`,
		tensionRes: &analogy.TensionBriefRunResult{
			Response: analogy.TensionBriefResponse{
				Analogies: []analogy.GatedAnalogy{
					{OriginDomain: analogy.DomainWork, FrameID: "r-work"},
					{OriginDomain: analogy.DomainLife, FrameID: "r-life"},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("sealToolOutput(tension): %v", err)
	}
	var tbParsed analogy.TensionBriefResponse
	if err := json.Unmarshal([]byte(sealedTool), &tbParsed); err != nil {
		t.Fatalf("unmarshal sealed tension tool: %v", err)
	}
	if len(tbParsed.Analogies) != 1 || tbParsed.Analogies[0].FrameID != "r-work" {
		t.Fatalf("sealToolOutput leaked life analogy: %+v", tbParsed.Analogies)
	}

	// 3. Engineering-term non-regression + CatsRemoved + OriginSpace not overriding explicit Domain=work +
	//    N5 profile.Build Tools/API-quota exemption + positive owner_main relevance recall for life.
	stEng := &store.State{
		DomainRelabelVersion: 1,
		Entries: map[string]*entry.Entry{
			"eng-healthcheck": {
				ID: "eng-healthcheck", Facet: entry.Tools, Status: entry.Stable, Domain: entry.Work,
				Categories:  []entry.Category{{Name: entry.CatHealth, By: entry.ByModel}},
				CatsRemoved: []string{entry.CatHealth}, // user removed mis-tag -> must stay work!
				Text:        "Run service healthcheck and diagnosis on parent/child worker pods and biometric apple health SDK mock tokengwork.",
				Count:       3, Sessions: 2, ActiveDays: days, Evidence: ev, Last: "2026-12-20",
			},
			"eng-space-override": {
				ID: "eng-space-override", Facet: entry.World, Status: entry.Stable, Domain: entry.Work,
				OriginSpace: "personal/home", // explicit Domain=work MUST NOT be overridden by OriginSpace!
				Text:        "Architecture RFC notes captured from home space tokengspace.",
				Count:       3, Sessions: 2, ActiveDays: days, Evidence: ev, Last: "2026-12-20",
			},
			"eng-api-quota": {
				ID: "eng-api-quota", Facet: entry.Tools, Status: entry.Stable, Domain: entry.Work,
				Categories: []entry.Category{{Name: entry.CatFinance, By: entry.ByModel}},
				Text:       "Check API token quota billing balance before running CI batch tokquota.",
				Count:      3, Sessions: 2, ActiveDays: days, Evidence: ev, Last: "2026-12-20",
			},
			"life-positive": {
				ID: "life-positive", Facet: entry.World, Status: entry.Stable, Domain: entry.Life,
				Text:  "Synthetic weekend sourdough baking schedule toklifepos.",
				Count: 3, Sessions: 2, ActiveDays: days, Evidence: ev, Last: "2026-12-20",
			},
		},
	}
	// N5: profile.Build keeps eng-healthcheck & eng-api-quota (Tools/quota exemption) and drops life-positive.
	profEng := profile.Build(stEng, time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC), "en")
	var sawQuota, sawEngHC bool
	for _, sec := range profEng.Sections {
		for _, pt := range sec.Points {
			if pt.ID == "life-positive" {
				t.Fatalf("N5: profile.Build leaked life-positive")
			}
			if pt.ID == "eng-api-quota" {
				sawQuota = true
			}
			if pt.ID == "eng-healthcheck" {
				sawEngHC = true
			}
		}
	}
	if !sawQuota || !sawEngHC {
		t.Fatalf("N5: profile.Build dropped engineering work entries (sawQuota=%v sawEngHC=%v)", sawQuota, sawEngHC)
	}
	// memory.recall: work_space retrieves eng-healthcheck (CatsRemoved + explicit Domain=work honored),
	// blocks life-positive; owner_main retrieves life-positive on demand by relevance!
	inEng := RecallProjectionInputs{State: stEng}
	opts := memsrc.DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-24"
	derEng := buildRecallSnapshotDerived(inEng, recallSnapshotKey{state: stEng})
	idxEng := buildRecallIndexWithDerived(inEng, derEng, opts)
	respWork := memsrc.SelectRecall(memsrc.RecallRequest{
		Trigger: memsrc.RecallTriggerTurnOpen, CallerScene: entry.SceneWorkSpace, Domain: memsrc.WireDomainGeneral, Query: "tokengwork",
	}, idxEng, nil, time.Now())
	if len(respWork.Items) != 1 || respWork.Items[0].ID != "eng-healthcheck" {
		t.Fatalf("engineering work entry misclassified or dropped in work_space: %+v", respWork.Items)
	}
	respWorkSpace := memsrc.SelectRecall(memsrc.RecallRequest{
		Trigger: memsrc.RecallTriggerTurnOpen, CallerScene: entry.SceneWorkSpace, Domain: memsrc.WireDomainGeneral, Query: "tokengspace",
	}, idxEng, nil, time.Now())
	if len(respWorkSpace.Items) != 1 || respWorkSpace.Items[0].ID != "eng-space-override" {
		t.Fatalf("OriginSpace overrode explicit Domain=work in work_space: %+v", respWorkSpace.Items)
	}
	respWorkLife := memsrc.SelectRecall(memsrc.RecallRequest{
		Trigger: memsrc.RecallTriggerTurnOpen, CallerScene: entry.SceneWorkSpace, Domain: memsrc.WireDomainGeneral, Query: "toklifepos",
	}, idxEng, nil, time.Now())
	if len(respWorkLife.Items) != 0 {
		t.Fatalf("work_space leaked life-positive: %+v", respWorkLife.Items)
	}
	respOwnerLife := memsrc.SelectRecall(memsrc.RecallRequest{
		Trigger: memsrc.RecallTriggerTurnOpen, CallerScene: entry.SceneOwnerMain, Domain: memsrc.WireDomainGeneral, Query: "toklifepos",
	}, idxEng, nil, time.Now())
	if len(respOwnerLife.Items) != 1 || respOwnerLife.Items[0].ID != "life-positive" {
		t.Fatalf("owner_main failed positive relevance recall for life-positive: %+v", respOwnerLife.Items)
	}
}

// TestRound4_RegressionsMutationsAndSyntheticMatrix verifies all Round 4 requirements:
//   - R1: person:fact:* backed by Domain:health/life without Categories blocked in work_space/outward.
//   - R2: overview.Pattern backed by Domain:health/life blocked across all 3 exits (entries, recall, OverviewBackedProvider).
//   - R3: enkeep_overview_status strips v.Text/tr.Text; ContractViolations excludes Domain:health/life fast_hot & contracts.
//   - R4a: old v4 profile-summary.json rejected by profile.Load; unbacked Summary fails closed in work_space.
//   - R5: Domain:work + OriginSpace:health/personal in v0 blocked in both memory.entries and memory.recall.
//   - R3-M1: sealMemoryRPC strips life/health tension analogies in work_space.
//   - R3-M5: selfCardSlotInputs excludes Domain:health/life ProjectToSelfCard entries before settlement.
//   - Provenance-less synthetic items x all exits x all 8 scenes (default-deny: owner on-demand only, never standing).
//   - Refinement 5: mixed-source hard ledger rule visible in work_space; all-life-source hard ledger rule blocked in work_space.
func TestRound4_RegressionsMutationsAndSyntheticMatrix(t *testing.T) {
	ev := []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-20", Quote: "direct", Ref: "chats/c1"}}
	days := []string{"2026-12-18", "2026-12-20"}

	// --- R1: person:fact:* backed by Facet:People + Domain:health + Categories:nil ---
	stR1 := &store.State{
		DomainRelabelVersion: 1,
		Switches:             map[string]entry.SwitchSetting{entry.K14People: {Value: "on"}},
		Contacts:             map[string]*entry.Contact{"person:alice": {Person: "person:alice", Name: "Alice", Score: 5, Last: "2026-12-20"}},
		Entries: map[string]*entry.Entry{
			"pf-health": {
				ID: "pf-health", Facet: entry.People, Grain: entry.Class, Part: entry.PartFact, Person: "person:alice",
				Status: entry.Stable, Domain: entry.Health, Text: "Alice clinic recovery schedule tokr1health",
				Count: 3, Sessions: 2, ActiveDays: days, Evidence: ev, Last: "2026-12-20",
			},
			"pf-work": {
				ID: "pf-work", Facet: entry.People, Grain: entry.Class, Part: entry.PartFact, Person: "person:bob",
				Status: entry.Stable, Domain: entry.Work, Text: "Bob owns payment gateway release tokr1work",
				Count: 3, Sessions: 2, ActiveDays: days, Evidence: ev, Last: "2026-12-20",
			},
		},
	}
	stR1.Contacts["person:bob"] = &entry.Contact{Person: "person:bob", Name: "Bob", Score: 5, Last: "2026-12-20"}
	portraits := exportPersonPortraitsFromStateWithClaims(stR1, "2026-12-20", 10, "en", true, sharedClaimsInput{}, nil)
	extrasR1 := []memsrc.Extra{{PersonPortraits: portraits}}
	for _, sc := range []string{entry.SceneWorkSpace, entry.SceneOutward, entry.SceneDevAgentHandoff} {
		res, _, err := memsrc.HubPageWith(stR1, nil, extrasR1, memsrc.Params{Contribution: "memory", Limit: 50, CallerScene: sc, Domain: memsrc.WireDomainGeneral})
		if err != nil {
			t.Fatalf("R1 HubPageWith(%s): %v", sc, err)
		}
		for _, x := range res.Entries {
			if strings.Contains(x.Text, "tokr1health") {
				t.Fatalf("R1: person:fact health leaked into %s: %+v", sc, x)
			}
		}
	}
	resR1Owner, _, err := memsrc.HubPageWith(stR1, nil, extrasR1, memsrc.Params{Contribution: "memory", Limit: 50, CallerScene: entry.SceneOwnerMain, Domain: memsrc.WireDomainGeneral})
	if err != nil {
		t.Fatalf("R1 HubPageWith(owner_main): %v", err)
	}
	var sawR1Owner bool
	for _, x := range resR1Owner.Entries {
		if strings.HasPrefix(x.ID, "person:fact:") && strings.Contains(x.Text, "tokr1health") {
			sawR1Owner = true
		}
	}
	if !sawR1Owner {
		t.Fatalf("R1: owner_main failed to retrieve person:fact health on demand: %+v", resR1Owner.Entries)
	}

	// --- R2: overview.Pattern backed by Domain:health/life across ALL 3 exits (entries, recall, OverviewBackedProvider) ---
	stR2 := &store.State{
		DomainRelabelVersion: 1,
		Entries: map[string]*entry.Entry{
			"e-r2-health": {ID: "e-r2-health", Facet: entry.World, Status: entry.Stable, Domain: entry.Health, Text: "Synthetic health source tokr2health", Count: 3, Sessions: 2, ActiveDays: days, Evidence: ev, Last: "2026-12-20"},
			"e-r2-work":   {ID: "e-r2-work", Facet: entry.World, Status: entry.Stable, Domain: entry.Work, Text: "Synthetic work source tokr2work", Count: 3, Sessions: 2, ActiveDays: days, Evidence: ev, Last: "2026-12-20"},
		},
	}
	ovR2 := &overview.State{
		Patterns: map[string]*overview.Pattern{
			"ov:r2health": {ID: "ov:r2health", Facet: string(entry.World), Lifecycle: overview.Core, Text: "Synthesized health pattern tokr2pathealth", EvidenceIDs: []string{"e-r2-health"}, SourcesCount: 2, ScenesCount: 2, LastEvidence: "2026-12-20"},
			"ov:r2cov":    {ID: "ov:r2cov", Facet: string(entry.World), Lifecycle: overview.Core, Text: "Covered health pattern tokr2covhealth", EvidenceIDs: []string{"e-r2-work"}, CoveredIDs: []string{"e-r2-health"}, SourcesCount: 2, ScenesCount: 2, LastEvidence: "2026-12-20"},
			"ov:r2work":   {ID: "ov:r2work", Facet: string(entry.World), Lifecycle: overview.Core, Text: "Synthesized work pattern tokr2patwork", EvidenceIDs: []string{"e-r2-work"}, SourcesCount: 2, ScenesCount: 2, LastEvidence: "2026-12-20"},
		},
	}
	// R2a: memory.entries
	resR2Ent, _, err := memsrc.HubPageWith(stR2, nil, overview.ExitsWithState(stR2, ovR2), memsrc.Params{Contribution: "memory", Limit: 50, CallerScene: entry.SceneWorkSpace, Domain: memsrc.WireDomainGeneral})
	if err != nil {
		t.Fatalf("R2a HubPageWith: %v", err)
	}
	for _, x := range resR2Ent.Entries {
		if strings.Contains(x.Text, "tokr2pathealth") || strings.Contains(x.Text, "tokr2covhealth") {
			t.Fatalf("R2a: overview pattern leaked into work_space memory.entries: %+v", x)
		}
	}
	// R2b: memory.recall
	inR2 := RecallProjectionInputs{State: stR2, Overview: ovR2}
	optsR2 := memsrc.DefaultRecallIndexOptions()
	optsR2.NowDay = "2026-12-24"
	optsR2.IncludesSidecars = true
	idxR2 := BuildRecallIndexFromInputs(inR2, optsR2)
	for _, q := range []string{"tokr2pathealth", "tokr2covhealth"} {
		resp := memsrc.SelectRecall(memsrc.RecallRequest{Trigger: memsrc.RecallTriggerTurnOpen, CallerScene: entry.SceneWorkSpace, Domain: memsrc.WireDomainGeneral, Query: q}, idxR2, nil, time.Now())
		if len(resp.Items) != 0 {
			t.Fatalf("R2b: overview pattern leaked into work_space memory.recall (%s): %+v", q, resp.Items)
		}
	}
	// R2c: OverviewBackedProvider -> profile.BuildWith
	profR2 := profile.BuildWith(stR2, overview.OverviewBackedProvider{Snapshot: func() *overview.State { return ovR2 }}, time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC), "en")
	if strings.Contains(profR2.Overview, "tokr2pathealth") || strings.Contains(profR2.Overview, "tokr2covhealth") {
		t.Fatalf("R2c: OverviewBackedProvider leaked health pattern into profile.Overview: %q", profR2.Overview)
	}
	for _, sec := range profR2.Sections {
		for _, pt := range sec.Points {
			if strings.Contains(pt.Text, "tokr2pathealth") || strings.Contains(pt.Text, "tokr2covhealth") {
				t.Fatalf("R2c: OverviewBackedProvider leaked health pattern into section point: %+v", pt)
			}
		}
	}

	// --- R3: overview.ContractViolations excludes Domain:health fast_hot & contracts; status prints ZERO text ---
	stR3 := &store.State{
		DomainRelabelVersion: 1,
		Entries: map[string]*entry.Entry{
			"fh-health": {ID: "fh-health", Facet: entry.Interaction, Status: entry.Stable, Domain: entry.Health, Text: "SECRET_FAST_HOT_HEALTH_TEXT", Flags: []string{"fast_hot:2026-12-20"}, Count: 2, Last: "2026-12-20"},
			"fh-work":   {ID: "fh-work", Facet: entry.Interaction, Status: entry.Stable, Domain: entry.Work, Text: "VISIBLE_FAST_HOT_WORK_TEXT", Flags: []string{"fast_hot:2026-12-20"}, Count: 2, Last: "2026-12-20"},
			"c-health":  {ID: "c-health", Facet: entry.Interaction, Status: entry.Stable, Domain: entry.Health, Text: "SECRET_CONTRACT_SRC", Count: 2, Last: "2026-12-20"},
		},
	}
	ovR3 := &overview.State{
		Patterns: map[string]*overview.Pattern{
			"ov:c-h": {ID: "ov:c-h", Facet: string(entry.Interaction), Kind: overview.KindContract, Lifecycle: overview.Core, Text: "SECRET_CONTRACT_HEALTH_TEXT", EvidenceIDs: []string{"c-health"}, ViolationCount: 3},
		},
	}
	vstats := overview.ContractViolations(stR3, ovR3, "2026-12-18", "2026-12-24", 10)
	for _, v := range vstats {
		if v.ID == "fh-health" || v.ID == "ov:c-h" {
			t.Fatalf("R3: ContractViolations leaked health item: %+v", v)
		}
	}
	dirR3 := t.TempDir()
	stStoreR3, err := store.Open(dirR3)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	stStoreR3.S = stR3
	ovHolderR3, err := overview.Open(dirR3)
	if err != nil {
		t.Fatalf("overview.Open: %v", err)
	}
	if err := ovHolderR3.Update(func(s *overview.State) (bool, error) { s.Patterns = ovR3.Patterns; return true, nil }); err != nil {
		t.Fatalf("overview.Update: %v", err)
	}
	aR3 := newApp()
	aR3.c = &curate.Curator{St: stStoreR3}
	aR3.ov = ovHolderR3
	statusText := aR3.overviewStatusRange("2026-12-18", "2026-12-24", "")
	for _, leaked := range []string{"SECRET_FAST_HOT_HEALTH_TEXT", "VISIBLE_FAST_HOT_WORK_TEXT", "SECRET_CONTRACT_HEALTH_TEXT"} {
		if strings.Contains(statusText, leaked) {
			t.Fatalf("R3: enkeep_overview_status printed memory body text %q:\n%s", leaked, statusText)
		}
	}

	// --- R4a: old v4 profile-summary.json rejected by profile.Load; unbacked Summary fails closed in work_space ---
	dirR4a := t.TempDir()
	v4JSON := `{"version":4,"day":"2026-12-20","source_count":1,"overview":"Legacy health summary","sections":[{"facet":"world","summary":"Legacy health","points":[{"id":"missing-id","text":"Legacy health point"}]}]}`
	if err := os.WriteFile(filepath.Join(dirR4a, profile.FileName), []byte(v4JSON), 0o600); err != nil {
		t.Fatalf("write v4 profile: %v", err)
	}
	if loaded, err := profile.Load(dirR4a); err != nil || loaded != nil {
		t.Fatalf("R4a: expected v4 profile.Load to return (nil, nil), got loaded=%+v err=%v", loaded, err)
	}
	unbackedSum := &profile.Summary{Version: 4, Day: "2026-12-20", SourceCount: 1, Overview: "Legacy unbacked overview", Sections: []profile.Section{{Facet: entry.World, Points: []profile.Point{{ID: "unknown-old", Text: "Legacy unbacked point"}}}}}
	resR4a, _, err := memsrc.HubPageWith(stR2, unbackedSum, nil, memsrc.Params{Contribution: "memory", Limit: 50, CallerScene: entry.SceneWorkSpace, Domain: memsrc.WireDomainGeneral})
	if err != nil {
		t.Fatalf("R4a HubPageWith: %v", err)
	}
	for _, x := range resR4a.Entries {
		if strings.HasPrefix(x.ID, "profile:") {
			t.Fatalf("R4a: unbacked legacy profile entry leaked into work_space: %+v", x)
		}
	}

	// --- R5: Domain:work + OriginSpace:health / personal in v0 (DomainRelabelVersion==0) blocked in entries & recall ---
	stR5 := &store.State{
		DomainRelabelVersion: 0,
		Entries: map[string]*entry.Entry{
			"r5-health":   {ID: "r5-health", Facet: entry.World, Status: entry.Stable, Domain: entry.Work, OriginSpace: "health/clinic", Text: "Legacy work-labeled health space tokr5h", Count: 3, Sessions: 2, ActiveDays: days, Evidence: ev, Last: "2026-12-20"},
			"r5-personal": {ID: "r5-personal", Facet: entry.World, Status: entry.Stable, Domain: entry.Work, OriginSpace: "personal/visa", Text: "Legacy work-labeled personal space tokr5p", Count: 3, Sessions: 2, ActiveDays: days, Evidence: ev, Last: "2026-12-20"},
		},
	}
	resR5Ent, _, err := memsrc.HubPageWith(stR5, nil, nil, memsrc.Params{Contribution: "memory", Limit: 50, CallerScene: entry.SceneWorkSpace, Domain: memsrc.WireDomainGeneral})
	if err != nil {
		t.Fatalf("R5 HubPageWith: %v", err)
	}
	for _, x := range resR5Ent.Entries {
		if x.ID == "r5-health" || x.ID == "r5-personal" {
			t.Fatalf("R5: v0 OriginSpace leaked into work_space memory.entries: %+v", x)
		}
	}
	idxR5 := BuildRecallIndexFromInputs(RecallProjectionInputs{State: stR5}, optsR2)
	for _, q := range []string{"tokr5h", "tokr5p"} {
		resp := memsrc.SelectRecall(memsrc.RecallRequest{Trigger: memsrc.RecallTriggerTurnOpen, CallerScene: entry.SceneWorkSpace, Domain: memsrc.WireDomainGeneral, Query: q}, idxR5, nil, time.Now())
		if len(resp.Items) != 0 {
			t.Fatalf("R5: v0 OriginSpace leaked into work_space memory.recall (%s): %+v", q, resp.Items)
		}
	}

	// --- R3-M1: sealMemoryRPC strips life/health tension analogies in work_space ---
	sealedTB, err := sealMemoryRPC(rawMemoryRPC{
		kind:       rpcKindTensionBrief,
		tensionReq: entry.SceneRequest{CallerScene: entry.SceneWorkSpace, Domain: memsrc.WireDomainGeneral, Mode: entry.InjectOnDemand, AllowLife: true},
		tension: &analogy.TensionBriefResponse{
			Analogies: []analogy.GatedAnalogy{
				{FrameID: "f-work", OriginDomain: analogy.DomainWork},
				{FrameID: "f-life", OriginDomain: analogy.DomainLife},
				{FrameID: "f-health", OriginDomain: entry.Health},
			},
		},
	})
	if err != nil {
		t.Fatalf("R3-M1 sealMemoryRPC(tension_brief): %v", err)
	}
	tbOut := sealedTB.payload.(*analogy.TensionBriefResponse)
	if len(tbOut.Analogies) != 1 || tbOut.Analogies[0].FrameID != "f-work" {
		t.Fatalf("R3-M1: sealMemoryRPC leaked non-work tension analogies: %+v", tbOut.Analogies)
	}

	// --- R3-M5: selfCardSlotInputs excludes Domain:health/life ProjectToSelfCard entries before settlement ---
	stM5 := &store.State{
		DomainRelabelVersion: 1,
		Entries: map[string]*entry.Entry{
			"sc-work-role": {
				ID: "sc-work-role", Facet: entry.Persona, Type: "role", Kind: entry.KindState, Status: entry.Stable, Origin: entry.SelfReport,
				Domain: entry.Work, Predicate: "self|career.level", Choice: "Staff Engineer",
				Text: "Role: Staff Engineer", Count: 2, First: "2026-12-18", Last: "2026-12-20", Evidence: ev,
			},
			"sc-life-home": {
				ID: "sc-life-home", Facet: entry.Persona, Type: "hometown", Kind: entry.KindState, Status: entry.Stable, Origin: entry.SelfReport,
				Domain: entry.Life, Predicate: "self|bio.hometown", Choice: "SECRET_HOMETOWN_VAL",
				Text: "Hometown: SECRET_HOMETOWN_VAL", Count: 2, First: "2026-12-18", Last: "2026-12-20", Evidence: ev,
			},
		},
	}
	slotIns := selfCardSlotInputsFromStateWithSharedClaims(stM5, t.TempDir(), "2026-12-24", sharedClaimsInput{}, nil)
	var sawWorkSlot bool
	for _, si := range slotIns {
		if si.Spec.Slot == "career.level" && len(si.Decision.Current) == 1 {
			sawWorkSlot = true
		}
		if si.Spec.Slot == "bio.hometown" && len(si.Decision.Current) > 0 {
			t.Fatalf("R3-M5: selfCardSlotInputs leaked life bio.hometown into Decision.Current: %+v", si.Decision.Current)
		}
	}
	if !sawWorkSlot {
		t.Fatalf("R3-M5: expected work career.level slot to remain populated")
	}
	cardM5 := memsrc.BuildSelfCard(slotIns, "en")
	for _, ln := range cardM5.Lines {
		if strings.Contains(ln.Text, "SECRET_HOMETOWN_VAL") {
			t.Fatalf("R3-M5: selfCardSlotInputs leaked life core slot into SelfCard: %+v", ln)
		}
	}

	// --- Master Matrix: Provenance-less synthetic item x all exits x 8 scenes + Refinement 5 (2 hard ledger rule groups) ---
	stMat := &store.State{
		DomainRelabelVersion: 1,
		Entries: map[string]*entry.Entry{
			"m-work": {ID: "m-work", Facet: entry.Interaction, Status: entry.Stable, Domain: entry.Work, Text: "Verify staging migrations before deploy", Count: 3, Sessions: 2, ActiveDays: days, Evidence: ev, Last: "2026-12-20"},
			"m-life": {ID: "m-life", Facet: entry.World, Status: entry.Stable, Domain: entry.Life, Text: "Family weekend calendar coordination", Count: 3, Sessions: 2, ActiveDays: days, Evidence: ev, Last: "2026-12-20"},
		},
	}
	extrasMat := []memsrc.Extra{
		// Provenance-less synthetic pattern (no Evidence, no CoveredIDs) -> default-deny to owner-only!
		{
			Entry: memsrc.Entry{ID: "ov:pattern:unbacked01", Text: "Unbacked synthetic item tokunbacked", Facet: string(entry.World), Status: "active", Rank: 900},
			Last:  "2026-12-20", Kind: entry.KindUnderstanding, Score: 100,
		},
		// Refinement 5 ledger rules: mixed-source hard rule (visible in work_space) vs all-life-source hard rule (blocked in work_space).
		{
			LedgerItems: []entry.ResidentLedgerItem{
				{
					ID: "lr-mixed-hard", Status: entry.LedgerStatusHard, Kind: entry.LedgerKindRule,
					Text:          "Always run staging dry-run before applying changes tokmixedrule",
					CoveredIDs:    []string{"m-work@chats/c1@2026-12-20", "m-life@chats/c2@2026-12-20"},
					EvidenceCount: 2, LastEvidenceAt: "2026-12-20",
				},
				{
					ID: "lr-alllife-hard", Status: entry.LedgerStatusHard, Kind: entry.LedgerKindRule,
					Text:          "Keep weekend household errands grouped on Saturday tokallliferule",
					CoveredIDs:    []string{"m-life@chats/c2@2026-12-20"},
					EvidenceCount: 2, LastEvidenceAt: "2026-12-20",
				},
			},
		},
	}
	allScenes := []struct {
		scene       string
		tiers       []string
		wantUnback  bool
		wantMixed   bool
		wantAllLife bool
	}{
		{entry.SceneOwnerMain, nil, true, true, true},
		{entry.SceneOwnerLeader, nil, true, true, true},
		{entry.SceneOwnerPrivateSpace, nil, true, true, true},
		{entry.SceneWorkSpace, nil, false, true, false},
		{entry.SceneDevAgentHandoff, nil, false, true, false},
		{entry.SceneOutward, nil, false, true, false},
		{entry.SceneLockscreenPush, nil, false, true, false},
		{entry.SceneThirdPartyExt, nil, false, true, false},
		{entry.SceneThirdPartyExt, []string{entry.Life}, true, true, true},
		{"", nil, false, true, false},
		{"unknown_scene", nil, false, true, false},
	}
	for _, sc := range allScenes {
		res, _, err := memsrc.HubPageWith(stMat, nil, extrasMat, memsrc.Params{
			Contribution: "memory", Limit: 50, CallerScene: sc.scene, AuthorizedTiers: sc.tiers, Domain: memsrc.WireDomainGeneral,
		})
		if err != nil {
			t.Fatalf("matrix HubPageWith(%q): %v", sc.scene, err)
		}
		var sawUnback, sawMixed, sawAllLife bool
		for _, x := range res.Entries {
			switch x.ID {
			case "ov:pattern:unbacked01":
				sawUnback = true
				if x.Standing {
					t.Fatalf("matrix scene=%q: unbacked synthetic item must NEVER be Standing", sc.scene)
				}
			case "lr-mixed-hard":
				sawMixed = true
			case "lr-alllife-hard":
				sawAllLife = true
				if x.Standing {
					t.Fatalf("matrix scene=%q: all-life ledger rule must NEVER be Standing", sc.scene)
				}
			}
		}
		if sawUnback != sc.wantUnback || sawMixed != sc.wantMixed || sawAllLife != sc.wantAllLife {
			t.Fatalf("matrix scene=%q tiers=%v got(unback=%v,mixed=%v,allLife=%v) want(%v,%v,%v)",
				sc.scene, sc.tiers, sawUnback, sawMixed, sawAllLife, sc.wantUnback, sc.wantMixed, sc.wantAllLife)
		}
	}
	// StandingEntriesWith must NEVER admit provenance-less synthetic or all-life ledger rule.
	standMat, err := memsrc.StandingEntriesWith(stMat, nil, extrasMat, memsrc.Params{Contribution: "memory", ResidentBytes: 16384})
	if err != nil {
		t.Fatalf("StandingEntriesWith(matrix): %v", err)
	}
	for _, x := range standMat {
		if x.ID == "ov:pattern:unbacked01" || x.ID == "lr-alllife-hard" {
			t.Fatalf("StandingEntriesWith admitted unbacked/all-life synthetic item: %+v", x)
		}
	}
	// Also verify memory.recall ledger sidecar matches Refinement 5 (mixed hard rule visible in work_space; all-life blocked).
	ledMat := &ledger.State{
		Rules: map[string]*ledger.LedgerRule{
			"lr-mixed-hard": {
				ID: "lr-mixed-hard", Status: ledger.StatusHard, Kind: ledger.KindRule,
				Text: "Always run staging dry-run tokmixedrecall", EvidenceIDs: []string{"m-work@c1", "m-life@c2"}, LastEvidenceAt: "2026-12-20",
			},
			"lr-alllife-hard": {
				ID: "lr-alllife-hard", Status: ledger.StatusHard, Kind: ledger.KindRule,
				Text: "Keep weekend household errands tokallliferecall", EvidenceIDs: []string{"m-life@c2"}, LastEvidenceAt: "2026-12-20",
			},
		},
	}
	idxMat := BuildRecallIndexFromInputs(RecallProjectionInputs{State: stMat, Ledger: ledMat}, optsR2)
	recMixed := memsrc.SelectRecall(memsrc.RecallRequest{Trigger: memsrc.RecallTriggerTurnOpen, CallerScene: entry.SceneWorkSpace, Domain: memsrc.WireDomainGeneral, Query: "tokmixedrecall"}, idxMat, nil, time.Now())
	if len(recMixed.Items) != 1 || recMixed.Items[0].ID != "led:lr-mixed-hard" {
		t.Fatalf("Refinement 5 recall: mixed-source hard rule missing in work_space: %+v", recMixed.Items)
	}
	recAllLife := memsrc.SelectRecall(memsrc.RecallRequest{Trigger: memsrc.RecallTriggerTurnOpen, CallerScene: entry.SceneWorkSpace, Domain: memsrc.WireDomainGeneral, Query: "tokallliferecall"}, idxMat, nil, time.Now())
	if len(recAllLife.Items) != 0 {
		t.Fatalf("Refinement 5 recall: all-life-source hard rule leaked into work_space: %+v", recAllLife.Items)
	}
	recAllLifeOwner := memsrc.SelectRecall(memsrc.RecallRequest{Trigger: memsrc.RecallTriggerTurnOpen, CallerScene: entry.SceneOwnerMain, Domain: memsrc.WireDomainGeneral, Query: "tokallliferecall"}, idxMat, nil, time.Now())
	if len(recAllLifeOwner.Items) != 1 || recAllLifeOwner.Items[0].ID != "led:lr-alllife-hard" {
		t.Fatalf("Refinement 5 recall: all-life-source hard rule missing in owner_main: %+v", recAllLifeOwner.Items)
	}
}

// TestRound4_UnbackedAndDanglingPortraitAndRuleFailClosed verifies the reverse invariant:
// identical portrait claims and hard ledger rules with empty backing IDs OR dangling
// non-existent backing IDs MUST be blocked in work_space and standing, while remaining
// retrievable on demand in owner_main (whereas work-backed controls stay visible in work_space).
func TestRound4_UnbackedAndDanglingPortraitAndRuleFailClosed(t *testing.T) {
	ev := []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-20", Quote: "direct", Ref: "chats/c1"}}
	st := &store.State{
		DomainRelabelVersion: 1,
		Entries: map[string]*entry.Entry{
			"rev-work": {ID: "rev-work", Facet: entry.Interaction, Status: entry.Dormant, Domain: entry.Work, Text: "Synthetic work anchor", Evidence: ev, Last: "2026-12-20"},
		},
	}
	extras := []memsrc.Extra{
		{
			Portrait: &entry.PortraitExportView{
				GeneratedAt: "2026-12-20",
				Claims: []entry.PortraitExportClaim{
					{ID: "pt-rev-backed", Dimension: entry.PortraitDimIdentityStage, Status: entry.PortraitStatusConfirmed, SourceKind: "self_statement", Text: "Backed work identity tokptbacked", EvidenceIDs: []string{"rev-work"}, UpdatedAt: "2026-12-20"},
					{ID: "pt-rev-empty", Dimension: entry.PortraitDimIdentityStage, Status: entry.PortraitStatusConfirmed, SourceKind: "self_statement", Text: "Empty-ID identity tokptempty", EvidenceIDs: nil, UpdatedAt: "2026-12-20"},
					{ID: "pt-rev-dangling", Dimension: entry.PortraitDimIdentityStage, Status: entry.PortraitStatusConfirmed, SourceKind: "self_statement", Text: "Dangling-ID identity tokptdangling", EvidenceIDs: []string{"does-not-exist-1"}, UpdatedAt: "2026-12-20"},
				},
			},
		},
		{
			LedgerItems: []entry.ResidentLedgerItem{
				{ID: "lr-rev-backed", Kind: entry.LedgerKindRule, Scope: "global", Status: entry.LedgerStatusHard, Text: "Backed work rule toklrbacked", CoveredIDs: []string{"rev-work"}, EvidenceCount: 2, LastEvidenceAt: "2026-12-20"},
				{ID: "lr-rev-empty", Kind: entry.LedgerKindRule, Scope: "global", Status: entry.LedgerStatusHard, Text: "Empty-ID rule toklrempty", CoveredIDs: nil, EvidenceCount: 2, LastEvidenceAt: "2026-12-20"},
				{ID: "lr-rev-dangling", Kind: entry.LedgerKindRule, Scope: "global", Status: entry.LedgerStatusHard, Text: "Dangling-ID rule toklrdangling", CoveredIDs: []string{"does-not-exist-2"}, EvidenceCount: 2, LastEvidenceAt: "2026-12-20"},
			},
		},
	}

	// 1. work_space AND non-private general scene: empty & dangling portrait/rule MUST be blocked; work-backed controls MUST appear.
	for _, sc := range []struct {
		name  string
		scene string
		dom   string
	}{
		{"work_space", entry.SceneWorkSpace, memsrc.WireDomainGeneral},
		{"general_non_private", "", memsrc.WireDomainGeneral},
	} {
		wsRes, _, err := memsrc.HubPageWith(st, nil, extras, memsrc.Params{
			Contribution: "memory", Limit: 100, ResidentBytes: 16384, CallerScene: sc.scene, Domain: sc.dom,
		})
		if err != nil {
			t.Fatalf("HubPageWith(%s): %v", sc.name, err)
		}
		var sawPtBacked, sawLrBacked bool
		for _, x := range wsRes.Entries {
			for _, bad := range []string{"tokptempty", "tokptdangling", "toklrempty", "toklrdangling"} {
				if strings.Contains(x.Text, bad) {
					t.Fatalf("%s leaked unbacked/dangling item (%s): %+v", sc.name, bad, x)
				}
			}
			if strings.Contains(x.Text, "tokptbacked") {
				sawPtBacked = true
			}
			if strings.Contains(x.Text, "toklrbacked") {
				sawLrBacked = true
			}
		}
		if !sawPtBacked || !sawLrBacked {
			t.Fatalf("%s missing work-backed controls: pt=%v lr=%v entries=%+v", sc.name, sawPtBacked, sawLrBacked, wsRes.Entries)
		}
	}

	// 2. StandingEntriesWith: empty & dangling portrait/rule MUST NOT enter standing.
	stand, err := memsrc.StandingEntriesWith(st, nil, extras, memsrc.Params{Contribution: "memory", ResidentBytes: 16384})
	if err != nil {
		t.Fatalf("StandingEntriesWith: %v", err)
	}
	for _, x := range stand {
		for _, bad := range []string{"tokptempty", "tokptdangling", "toklrempty", "toklrdangling"} {
			if strings.Contains(x.Text, bad) {
				t.Fatalf("StandingEntriesWith admitted unbacked/dangling item (%s): %+v", bad, x)
			}
		}
	}

	// 3. owner_main: ALL 4 empty/dangling portrait & rule items MUST remain retrievable on demand (Standing=false).
	ownerRes, _, err := memsrc.HubPageWith(st, nil, extras, memsrc.Params{
		Contribution: "memory", Limit: 100, ResidentBytes: 16384, CallerScene: entry.SceneOwnerMain, Domain: memsrc.WireDomainGeneral,
	})
	if err != nil {
		t.Fatalf("HubPageWith(owner_main): %v", err)
	}
	wantOwner := map[string]bool{"tokptempty": false, "tokptdangling": false, "toklrempty": false, "toklrdangling": false}
	for _, x := range ownerRes.Entries {
		for tok := range wantOwner {
			if strings.Contains(x.Text, tok) {
				if x.Standing {
					t.Fatalf("owner_main unbacked/dangling item %s must have Standing=false: %+v", tok, x)
				}
				wantOwner[tok] = true
			}
		}
	}
	for tok, found := range wantOwner {
		if !found {
			t.Fatalf("owner_main failed to retrieve unbacked/dangling item %s on demand; entries=%+v", tok, ownerRes.Entries)
		}
	}
}
