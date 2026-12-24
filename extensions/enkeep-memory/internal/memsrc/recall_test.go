package memsrc

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func wfItem(id, taskType, hint string, steps []string, verified bool) RecallItem {
	return RecallItem{
		ID: id, Text: strings.Join(steps, " -> "), Status: "active",
		Kind: RecallKindWorkflowCard, TaskType: taskType, Verified: verified, Rank: 700,
		LineageKey: id,
		Triggers:   &RecallTriggers{TaskTypes: []string{taskType}, TaskHint: hint},
		Steps:      steps,
	}
}

func toolItem(id, scope, sig, fix string, verified bool) RecallItem {
	return RecallItem{
		ID: id, Text: "the command failed with a known signature", DoInstead: fix,
		Status: "active", Kind: RecallKindToolPitfall, Verified: verified, Rank: 760,
		LineageKey: id,
		Triggers:   &RecallTriggers{ToolScopes: []string{scope}, ErrorSigs: []string{sig}},
	}
}

func TestNormalizeRecallKind(t *testing.T) {
	cases := map[string]string{
		"workflow_card":      "workflow_card",
		"interaction_scoped": "rule_scoped",
		"portrait_card":      "person_profile",
		"RULE_SCOPED":        "rule_scoped",
		"unknown_kind":       "unknown_kind",
		"  entity_fact  ":    "entity_fact",
	}
	for in, want := range cases {
		if got := NormalizeRecallKind(in); got != want {
			t.Errorf("NormalizeRecallKind(%q) = %q, want %q", in, got, want)
		}
	}
	if !ValidRecallKind("person_profile") || ValidRecallKind("nope") {
		t.Fatal("ValidRecallKind mismatch")
	}
}

func TestSelectRecall_ToolErrorPreciseAndBlacklist(t *testing.T) {
	idx := BuildRecallIndex([]RecallSource{
		{
			ID: "t1", Facet: "tools", ToolScope: "cli:git", ErrorSigs: []string{"not a git repository"},
			Fix: "run git with -C <repo-dir>", Pitfall: "git ran outside the worktree",
			LastDay: "2026-12-20", Sessions: 2,
		},
		{
			ID: "t2", Facet: "tools", ToolScope: "mcp:persona:persona_tool_call", ErrorSigs: []string{"missing required argument"},
			Fix: "platform fixes the schema", Pitfall: "protocol schema error",
			LastDay: "2026-12-20", Sessions: 3, UserCorrected: true,
		},
	}, DefaultRecallIndexOptions())

	// O(1) precise hit.
	resp := SelectRecall(RecallRequest{Trigger: RecallTriggerToolError, ToolScopes: []string{"cli:git"}, ErrorSig: "not a git repository", SessionID: "s1"}, idx, nil, time.Now())
	if len(resp.Items) != 1 || resp.Items[0].ID != "t1" {
		t.Fatalf("want exactly t1, got %+v warnings=%v", resp.Items, resp.Warnings)
	}
	if resp.TotalBytes > RecallToolErrorItemMaxBytes+8 {
		t.Fatalf("tool error bytes %d exceed %d", resp.TotalBytes, RecallToolErrorItemMaxBytes)
	}

	// Persona MCP scope is blacklisted even on exact signature.
	resp = SelectRecall(RecallRequest{Trigger: RecallTriggerToolError, ToolScopes: []string{"mcp:persona:persona_tool_call"}, ErrorSig: "missing required argument"}, idx, nil, time.Now())
	if len(resp.Items) != 0 {
		t.Fatalf("mcp persona error must be suppressed, got %+v", resp.Items)
	}

	// No match -> empty, never a fuzzy fallback.
	resp = SelectRecall(RecallRequest{Trigger: RecallTriggerToolError, ToolScopes: []string{"cli:git"}, ErrorSig: "totally different signature"}, idx, nil, time.Now())
	if len(resp.Items) != 0 {
		t.Fatalf("unmatched tool error must be empty, got %+v", resp.Items)
	}
}

func TestSelectRecall_WorkflowBudgetAndTensionDowngrade(t *testing.T) {
	sources := make([]RecallSource, 0, 5)
	for i := 0; i < 5; i++ {
		sources = append(sources, RecallSource{
			ID: "w" + string(rune('a'+i)), Facet: "workflow", TaskType: "incident_debug", TaskHint: "root cause",
			Steps:   []string{"read only facts", "locate root cause", "minimal fix"},
			LastDay: "2026-12-21", ActiveDays: []string{"2026-12-19", "2026-12-20"}, Sessions: 2,
		})
	}
	idx := BuildRecallIndex(sources, DefaultRecallIndexOptions())
	if idx.Stats().WorkflowAdmitted != 5 {
		t.Fatalf("want 5 admitted fixtures, got %d reasons=%v", idx.Stats().WorkflowAdmitted, idx.Stats().WorkflowRejected)
	}

	base := RecallRequest{Trigger: RecallTriggerTurnOpen, TaskType: "incident_debug", Query: "debug incident", SessionID: "s"}
	resp := SelectRecall(base, idx, nil, time.Now())
	if len(resp.Items) > RecallWorkflowMaxItems {
		t.Fatalf("regular workflow items %d > %d", len(resp.Items), RecallWorkflowMaxItems)
	}
	if resp.TotalBytes > RecallDefaultTotalBytes {
		t.Fatalf("total %d > %d", resp.TotalBytes, RecallDefaultTotalBytes)
	}
	wb := 0
	for _, it := range resp.Items {
		wb += RenderRecallItemBytes(it)
	}
	if wb > RecallWorkflowMaxBytes {
		t.Fatalf("workflow bytes %d > %d", wb, RecallWorkflowMaxBytes)
	}

	// Tension active downgrades workflow to <=1 item / <=200 B.
	respT := SelectRecall(RecallRequest{Trigger: RecallTriggerTurnOpen, TaskType: "incident_debug", TensionActive: true}, idx, nil, time.Now())
	if len(respT.Items) > RecallWorkflowTensionMaxItems {
		t.Fatalf("tension downgrade items %d > 1", len(respT.Items))
	}
}

func TestSelectRecall_AntiRepeatAndDedup(t *testing.T) {
	// Two cards share a lineage key; only one survives.
	idx := BuildRecallIndex([]RecallSource{
		{ID: "a", Facet: "workflow", TaskType: "solution_design", TaskHint: "design", Steps: []string{"align goals", "map constraints", "draft options"}, ActiveDays: []string{"d1", "d2"}, Sessions: 2, LineageKey: "lin-1"},
		{ID: "b", Facet: "interaction", TaskType: "solution_design", Text: "align goals map constraints draft options", Choice: "align goals map constraints draft options", ActiveDays: []string{"d1", "d2"}, Sessions: 2, LineageKey: "lin-1"},
	}, DefaultRecallIndexOptions())

	resp := SelectRecall(RecallRequest{Trigger: RecallTriggerTurnOpen, TaskType: "solution_design"}, idx, nil, time.Now())
	ids := map[string]bool{}
	for _, it := range resp.Items {
		ids[it.ID] = true
	}
	if ids["a"] && ids["b"] {
		t.Fatalf("lineage duplicates both survived: %+v", resp.Items)
	}

	// Session anti-repeat drops an injected id.
	injected := map[string]struct{}{"a": {}}
	resp2 := SelectRecall(RecallRequest{Trigger: RecallTriggerTurnOpen, TaskType: "solution_design", ExcludeIDs: []string{"b"}}, idx, injected, time.Now())
	for _, it := range resp2.Items {
		if it.ID == "a" || it.ID == "b" {
			t.Fatalf("injected/excluded item %s leaked", it.ID)
		}
	}
}

func TestSelectRecall_DomainWall(t *testing.T) {
	idx := BuildRecallIndex([]RecallSource{
		{ID: "h", Facet: "judgement", Domain: "health", Text: "health observation card", Confirmed: true, ActiveDays: []string{"d1", "d2"}},
		{ID: "l", Facet: "persona", Domain: "life", Text: "private life preference card", Confirmed: true, ActiveDays: []string{"d1", "d2"}},
		{ID: "w", Facet: "workflow", Domain: "work", TaskType: "incident_debug", Steps: []string{"s1", "s2"}, ActiveDays: []string{"d1", "d2"}},
	}, DefaultRecallIndexOptions())

	resp := SelectRecall(RecallRequest{Trigger: RecallTriggerTurnOpen, Domain: "work"}, idx, nil, time.Now())
	for _, it := range resp.Items {
		if it.Domain == "health" {
			t.Fatal("health item leaked into automatic recall")
		}
		if it.Domain == "life" {
			t.Fatal("life item leaked into work request without private space")
		}
	}

	// Private owner space may see life; health is always excluded.
	respPriv := SelectRecall(RecallRequest{Trigger: RecallTriggerTurnOpen, Domain: "life", IsOwnerPrivateSpace: true}, idx, nil, time.Now())
	for _, it := range respPriv.Items {
		if it.Domain == "health" {
			t.Fatal("health item leaked even in private space")
		}
	}
}

func TestSixGates_WorkflowRejectsWeakAndNoise(t *testing.T) {
	opts := DefaultRecallIndexOptions()
	bad := []RecallSource{
		{ID: "no-steps", Facet: "workflow", TaskType: "incident_debug", Steps: []string{"only one"}, ActiveDays: []string{"d1", "d2"}},
		{ID: "bad-type", Facet: "workflow", TaskType: "unknown_bucket", Steps: []string{"a", "b"}, ActiveDays: []string{"d1", "d2"}},
		{ID: "single", Facet: "workflow", TaskType: "incident_debug", Steps: []string{"a", "b"}, Count: 1},
		{ID: "cron", Facet: "workflow", TaskType: "incident_debug", Steps: []string{"a", "b"}, ActiveDays: []string{"d1", "d2"}, Flags: []string{"reason:v04_cron_prompt"}},
		{ID: "meta", Facet: "workflow", TaskType: "incident_debug", Steps: []string{"a", "b"}, ActiveDays: []string{"d1", "d2"}, SessionClasses: []string{"meta_dev"}},
		{ID: "ai-only", Facet: "workflow", TaskType: "incident_debug", Steps: []string{"a", "b"}, ActiveDays: []string{"d1", "d2"}, AssistantOnly: true},
		{ID: "health", Facet: "workflow", TaskType: "incident_debug", Steps: []string{"a", "b"}, ActiveDays: []string{"d1", "d2"}, Categories: []string{"health"}},
		// Workflow cards use the durable Clock B policy clock: age alone is not
		// a rejection gate (only conflict ratio and hard-redline overlap are).
	}
	idx := BuildRecallIndex(bad, opts)
	if idx.Stats().WorkflowAdmitted != 0 {
		t.Fatalf("all bad sources must be rejected, admitted=%d", idx.Stats().WorkflowAdmitted)
	}
	if len(idx.Stats().WorkflowRejected) == 0 {
		t.Fatal("expected rejection reasons recorded")
	}

	good := RecallSource{ID: "good", Facet: "workflow", TaskType: "solution_design", TaskHint: "design review",
		Steps: []string{"clarify goal", "enumerate constraints", "compare options"}, ActiveDays: []string{"2026-12-10", "2026-12-12"}, LastDay: "2026-12-20"}
	idx2 := BuildRecallIndex([]RecallSource{good}, opts)
	if idx2.Stats().WorkflowAdmitted != 1 {
		t.Fatalf("good card rejected: %v", idx2.Stats().WorkflowRejected)
	}
}

func TestSixGates_ToolScopeAndTTL(t *testing.T) {
	opts := DefaultRecallIndexOptions()
	bad := []RecallSource{
		{ID: "no-scope", Facet: "tools", Fix: "do x", Sessions: 2},
		{ID: "mcp", Facet: "tools", ToolScope: "mcp:persona:x", Fix: "do x", UserCorrected: true, LastDay: "2026-12-20"},
		{ID: "transient", Facet: "tools", ToolScope: "cli:git", Fix: "retry", Pitfall: "429 rate limit", LastDay: "2026-12-20", Sessions: 2},
		{ID: "weak", Facet: "tools", ToolScope: "shell:zsh", Fix: "use quotes", LastDay: "2026-12-20"},
		{ID: "stale", Facet: "tools", ToolScope: "host:remote", Fix: "use login shell", Sessions: 2, LastDay: "2026-09-01"},
		{ID: "secret", Facet: "tools", ToolScope: "cli:curl", Fix: "token=abc123secret value here", UserCorrected: true, LastDay: "2026-12-20"},
	}
	idx := BuildRecallIndex(bad, opts)
	if idx.Stats().ToolAdmitted != 0 {
		t.Fatalf("bad tool pitfalls admitted=%d reasons=%v", idx.Stats().ToolAdmitted, idx.Stats().ToolRejected)
	}
}

func TestIndexCapacityHardCaps(t *testing.T) {
	opts := DefaultRecallIndexOptions()
	var wf []RecallSource
	for i := 0; i < 80; i++ {
		wf = append(wf, RecallSource{
			ID: "w", TaskType: "incident_debug", Steps: []string{"a", "b"},
			ActiveDays: []string{"d1", "d2"}, Sessions: 2, LastDay: "2026-12-20",
		})
	}
	var tl []RecallSource
	for i := 0; i < 60; i++ {
		tl = append(tl, RecallSource{
			ID: "t", ToolScope: "cli:git", Fix: "fix it", Sessions: 2, LastDay: "2026-12-20",
		})
	}
	idx := BuildRecallIndex(append(wf, tl...), opts)
	if idx.Stats().WorkflowAdmitted > opts.FocusWorkflowCap {
		t.Fatalf("focus workflow cap %d exceeded: %d", opts.FocusWorkflowCap, idx.Stats().WorkflowAdmitted)
	}
	if idx.Stats().ToolAdmitted > opts.FocusToolCap {
		t.Fatalf("focus tool cap %d exceeded: %d", opts.FocusToolCap, idx.Stats().ToolAdmitted)
	}

	// Non-focus mode enforces the absolute hard caps.
	hard := DefaultRecallIndexOptions()
	hard.FocusOnly = false
	idxHard := BuildRecallIndex(append(wf, tl...), hard)
	if idxHard.Stats().WorkflowAdmitted > hard.WorkflowHardCap {
		t.Fatalf("hard workflow cap exceeded")
	}
	if idxHard.Stats().ToolAdmitted > hard.ToolHardCap {
		t.Fatalf("hard tool cap exceeded")
	}
}

func TestCatalogRenderBoundsAndNoLeak(t *testing.T) {
	data := RecallCatalogData{
		WorkflowBuckets: []CatalogBucket{{Name: "incident-debug", Count: 4}, {Name: "solution-design", Count: 5}},
		ToolBuckets:     []CatalogBucket{{Name: "cli", Count: 3}, {Name: "host", Count: 4}},
		TopProjects:     []string{"alpha", "beta"}, ProjectCount: 12,
		KeyPeopleCount: 3, VerifiedStance: 2, PortraitDims: 10,
	}
	full := RenderRecallCatalog(data, Nucleus4KSeg4CatalogBytes)
	if len(full) > Nucleus4KSeg4CatalogBytes {
		t.Fatalf("catalog %d > 450", len(full))
	}
	if problems := catalogLeakScan(full); len(problems) != 0 {
		t.Fatalf("catalog leak: %v\n%s", problems, full)
	}
	// Tight budgets shrink; zero budget omits.
	if got := RenderRecallCatalog(data, 0); got != "" {
		t.Fatal("zero budget must omit catalog")
	}
	for _, budget := range []int{450, 300, 180, 120, 60} {
		out := RenderRecallCatalog(data, budget)
		if len(out) > budget {
			t.Fatalf("budget %d: output %d exceeds", budget, len(out))
		}
		if budget >= Nucleus4KSeg4CatalogMinBytes && len(out) < 40 {
			t.Fatalf("budget %d unexpectedly tiny: %q", budget, out)
		}
	}

	// appendRecallCatalogSegment never exceeds the content lock.
	items := []item{{x: &Entry{ID: "seg0", Text: strings.Repeat("x", 3700)}, standing: true, rank: 990, text: strings.Repeat("x", 3700)}}
	out := appendRecallCatalogSegment(items, &data)
	used := 0
	for _, it := range out {
		txt := it.text
		if txt == "" && it.x != nil {
			txt = it.x.Text
		}
		used += len(txt) + residentOverhead
	}
	if used > Nucleus4KContentBudgetBytes {
		t.Fatalf("content lock violated: %d > 3800", used)
	}
	if len(out) != len(items) {
		t.Fatal("catalog must be omitted when fewer than min bytes remain")
	}
}

func TestSeg4CatalogDeliveredAsStandingEntry(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{}}
	data := RecallCatalogData{
		WorkflowBuckets: []CatalogBucket{{Name: "incident-debug", Count: 3}},
		ToolBuckets:     []CatalogBucket{{Name: "cli", Count: 2}},
		ProjectCount:    4, KeyPeopleCount: 1,
	}
	entries, err := StandingEntriesWith(st, nil, nil, Params{
		StandingProfile: StandingProfileNucleus4K,
		ResidentBytes:   Nucleus4KContentBudgetBytes,
		RecallCatalog:   &data,
	})
	if err != nil {
		t.Fatal(err)
	}
	var cat *Entry
	for i := range entries {
		if entries[i].ID == RecallCatalogID {
			cat = &entries[i]
		}
	}
	if cat == nil {
		t.Fatalf("Seg4 catalog entry missing from standing output: %+v", entries)
	}
	if !cat.Standing || cat.Rank != Nucleus4KSeg4RankLow {
		t.Fatalf("catalog must be standing rank %d, got standing=%v rank=%d", Nucleus4KSeg4RankLow, cat.Standing, cat.Rank)
	}
	if len(cat.Text) > Nucleus4KSeg4CatalogBytes {
		t.Fatalf("catalog text %d > 450", len(cat.Text))
	}
	if !strings.HasPrefix(cat.Text, "[Catalog]") {
		preview := cat.Text
		if len(preview) > 20 {
			preview = preview[:20]
		}
		t.Fatalf("catalog must use value-free frame, got %q", preview)
	}
	if problems := catalogLeakScan(cat.Text); len(problems) != 0 {
		t.Fatalf("catalog leaks: %v", problems)
	}
}

func TestSceneParamHashIncludesNewFields(t *testing.T) {
	base := Params{Space: "work", Domain: "work", Query: "q"}
	h1 := sceneParamHash(base)
	h2 := sceneParamHash(Params{Space: "work", Domain: "work", Query: "q", TaskType: "incident_debug"})
	if h1 == h2 {
		t.Fatal("task_type must participate in scene hash")
	}
	// Legacy-only params keep the exact historical hash shape (non-empty).
	if h1 == "" || len(h1) != 12 {
		t.Fatalf("legacy hash = %q", h1)
	}
	// Adding kinds/tool scopes/error sig changes hash.
	h3 := sceneParamHash(Params{Space: "work", TaskType: "incident_debug", Kinds: []string{"workflow_card"}})
	h4 := sceneParamHash(Params{Space: "work", TaskType: "incident_debug", Kinds: []string{"tool_pitfall"}})
	if h3 == h4 {
		t.Fatal("kinds must participate in scene hash")
	}
}
