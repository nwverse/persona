package memsrc

import (
	"strings"
	"testing"
	"time"
)

func TestBroadDomains_AllEightTaskTypesAdmittedByDefault(t *testing.T) {
	taskTypes := []string{
		"problem_discovery",
		"solution_design",
		"build_and_ship",
		"incident_debug",
		"cross_party_coord",
		"open_deliberation",
		"review_and_retro",
		"personal_affair",
	}
	srcs := make([]RecallSource, 0, len(taskTypes)+2)
	for i, tt := range taskTypes {
		dom := WireDomainWork
		if tt == "personal_affair" {
			dom = WireDomainLife
		}
		srcs = append(srcs, RecallSource{
			ID:         "wf-" + tt,
			Kind:       RecallKindWorkflowCard,
			Facet:      "workflow",
			Domain:     dom,
			TaskType:   tt,
			TaskHint:   "synthetic flow " + tt,
			Steps:      []string{"collect baseline facts for " + tt, "evaluate concrete tradeoff " + itoaBench(i)},
			ActiveDays: []string{"2026-12-10", "2026-12-12"},
			Sessions:   2,
			LastDay:    "2026-12-20",
		})
	}
	// Legacy multi-step workflow without structured Steps: derived from Choice.
	srcs = append(srcs, RecallSource{
		ID:         "wf-legacy-choice",
		Kind:       RecallKindWorkflowCard,
		Facet:      "workflow",
		Domain:     WireDomainGeneral,
		TaskType:   "open_deliberation",
		Choice:     "verify first-hand evidence first -> compare realistic options -> avoid abstract preaching",
		ActiveDays: []string{"2026-12-10", "2026-12-15"},
		Sessions:   2,
		LastDay:    "2026-12-20",
	})
	// Explicit single-step workflow must still be rejected.
	srcs = append(srcs, RecallSource{
		ID:         "wf-single-step",
		Kind:       RecallKindWorkflowCard,
		Facet:      "workflow",
		TaskType:   "open_deliberation",
		Steps:      []string{"only one step"},
		ActiveDays: []string{"2026-12-10", "2026-12-15"},
		Sessions:   2,
		LastDay:    "2026-12-20",
	})

	opts := DefaultRecallIndexOptions()
	opts.NowDay = "2026-12-24"
	if opts.FocusOnly {
		t.Fatal("DefaultRecallIndexOptions must default FocusOnly to false")
	}
	idx := BuildRecallIndex(srcs, opts)
	if idx.Stats().WorkflowAdmitted != len(taskTypes)+1 {
		t.Fatalf("admitted=%d want %d (rejected=%v)", idx.Stats().WorkflowAdmitted, len(taskTypes)+1, idx.Stats().WorkflowRejected)
	}
	if idx.Stats().WorkflowRejected["structure_steps"] != 1 {
		t.Fatalf("explicit single-step rejection=%d want 1", idx.Stats().WorkflowRejected["structure_steps"])
	}
}

func TestBroadDomains_OpenDeliberationAndCoordRecall(t *testing.T) {
	opts := recentOpts()
	idx := BuildRecallIndex([]RecallSource{
		{
			ID:         "st-pragmatic",
			Kind:       RecallKindStanceTension,
			Facet:      "judgement",
			Domain:     WireDomainGeneral,
			TaskType:   "open_deliberation",
			TaskHint:   "framing and recommendation style",
			Text:       "Start from concrete problems and first-hand evidence; avoid grand narratives or lecturing.",
			Confirmed:  true,
			SourceRef:  "overview:principle",
			ActiveDays: []string{"2026-12-10", "2026-12-14"},
			Sessions:   3,
			Entities:   []string{"recommendation", "framing"},
		},
		{
			ID:         "pp-comm",
			Kind:       RecallKindPersonProfile,
			Facet:      "persona",
			Domain:     WireDomainGeneral,
			TaskType:   "open_deliberation",
			TaskHint:   "communication_cognition",
			Text:       "Prefers direct plain-language tradeoff comparisons over abstract taxonomy tables.",
			Confirmed:  true,
			SourceRef:  "portrait:communication_cognition",
			ActiveDays: []string{"2026-12-11", "2026-12-15"},
			Sessions:   2,
		},
		{
			ID:         "ef-unrelated-project",
			Kind:       RecallKindEntityFact,
			Facet:      "world",
			Domain:     WireDomainWork,
			Text:       "Build cluster cobalt-runner listens on internal queue worker pool.",
			Confirmed:  true,
			ActiveDays: []string{"2026-12-11", "2026-12-12"},
			Entities:   []string{"project:cobalt"},
		},
	}, opts)

	resp := SelectRecall(RecallRequest{
		Trigger:   RecallTriggerTurnOpen,
		Domain:    WireDomainGeneral,
		TaskType:  "open_deliberation",
		Query:     "compare product recommendation framing without grand narratives",
		SessionID: "sess-delib",
	}, idx, nil, time.Now())

	if len(resp.Items) == 0 {
		t.Fatal("expected deliberation principle and profile items, got none")
	}
	if resp.TotalBytes > RecallDefaultTotalBytes {
		t.Fatalf("total bytes %d > cap %d", resp.TotalBytes, RecallDefaultTotalBytes)
	}
	var gotStance, gotUnrelated bool
	for _, it := range resp.Items {
		if it.ID == "st-pragmatic" {
			gotStance = true
		}
		if it.ID == "ef-unrelated-project" {
			gotUnrelated = true
		}
	}
	if !gotStance {
		t.Fatalf("expected st-pragmatic in deliberation recall, got %+v", resp.Items)
	}
	if gotUnrelated {
		t.Fatalf("unrelated work entity must not pollute deliberation recall: %+v", resp.Items)
	}
}

func TestBroadDomains_LifePrivateSpaceAndHealthHardWall(t *testing.T) {
	opts := recentOpts()
	idx := BuildRecallIndex([]RecallSource{
		{
			ID:         "life-visa",
			Kind:       RecallKindEntityFact,
			Facet:      "world",
			Domain:     WireDomainLife,
			TaskType:   "personal_affair",
			Text:       "H-1B consular appointment checklist lives in the personal legal folder.",
			Confirmed:  true,
			SourceRef:  "portrait:finance_legal",
			ActiveDays: []string{"2026-12-10", "2026-12-12"},
			Entities:   []string{"h-1b", "visa", "consular"},
		},
		{
			ID:         "life-person",
			Kind:       RecallKindPersonProfile,
			Facet:      "people",
			Domain:     WireDomainLife,
			TaskType:   "personal_affair",
			Text:       "Alex Rivera is Morgan's college mentor working on craft publishing.",
			Confirmed:  true,
			SourceRef:  "contact:graph",
			ActiveDays: []string{"2026-12-10", "2026-12-12"},
			Entities:   []string{"alex rivera", "morgan", "craft publishing"},
		},
		{
			ID:         "health-by-domain",
			Kind:       RecallKindEntityFact,
			Facet:      "world",
			Domain:     WireDomainHealth,
			Text:       "Synthetic clinic visit follow-up note.",
			Confirmed:  true,
			ActiveDays: []string{"2026-12-10", "2026-12-12"},
			Entities:   []string{"clinic"},
		},
		{
			ID:          "health-by-space",
			Kind:        RecallKindPersonProfile,
			Facet:       "persona",
			Domain:      WireDomainLife,
			OriginSpace: "health-journal",
			Text:        "Synthetic sleep tracking note from health space.",
			Confirmed:   true,
			ActiveDays:  []string{"2026-12-10", "2026-12-12"},
			Entities:    []string{"sleep"},
		},
		{
			ID:         "health-by-cat",
			Kind:       RecallKindRuleScoped,
			Facet:      "interaction",
			Domain:     WireDomainGeneral,
			Categories: []string{"medical"},
			Text:       "Synthetic medication schedule rule.",
			Confirmed:  true,
			ActiveDays: []string{"2026-12-10", "2026-12-12"},
			Entities:   []string{"medication"},
		},
	}, opts)

	// Health must never enter the index at all.
	for _, it := range idx.Items() {
		if strings.HasPrefix(it.ID, "health-") || it.Domain == WireDomainHealth {
			t.Fatalf("health item entered index: %+v", it)
		}
	}

	// Work space must NEVER receive life items, even in owner private space.
	workResp := SelectRecall(RecallRequest{
		Trigger:             RecallTriggerTurnOpen,
		Domain:              WireDomainWork,
		IsOwnerPrivateSpace: true,
		Query:               "h-1b visa alex rivera",
	}, idx, nil, time.Now())
	for _, it := range workResp.Items {
		if it.Domain == WireDomainLife || it.Domain == WireDomainHealth {
			t.Fatalf("work recall leaked %s item: %+v", it.Domain, it)
		}
	}

	// Non-private space must NEVER receive life items, even on explicit miss_retry.
	nonPrivResp := SelectRecall(RecallRequest{
		Trigger:             RecallTriggerMissRetry,
		Domain:              WireDomainLife,
		IsOwnerPrivateSpace: false,
		ItemIDs:             []string{"life-visa", "life-person", "health-by-domain"},
	}, idx, nil, time.Now())
	if len(nonPrivResp.Items) != 0 {
		t.Fatalf("non-private space leaked items: %+v", nonPrivResp.Items)
	}

	// Owner private life space recalls matching life items cleanly and zero health.
	privResp := SelectRecall(RecallRequest{
		Trigger:             RecallTriggerTurnOpen,
		Domain:              WireDomainLife,
		IsOwnerPrivateSpace: true,
		TaskType:            "personal_affair",
		Query:               "preparing H-1B visa checklist documents",
	}, idx, nil, time.Now())
	var gotVisa bool
	for _, it := range privResp.Items {
		if it.Domain == WireDomainHealth || strings.HasPrefix(it.ID, "health-") {
			t.Fatalf("health leaked into private space: %+v", it)
		}
		if it.ID == "life-visa" {
			gotVisa = true
		}
	}
	if !gotVisa {
		t.Fatalf("expected life-visa in owner private life recall, got %+v", privResp.Items)
	}

	// Explicit health miss_retry in owner private space must still return empty.
	healthRetry := SelectRecall(RecallRequest{
		Trigger:             RecallTriggerMissRetry,
		Domain:              WireDomainHealth,
		IsOwnerPrivateSpace: true,
		ItemIDs:             []string{"health-by-domain", "health-by-space", "health-by-cat"},
	}, idx, nil, time.Now())
	if len(healthRetry.Items) != 0 {
		t.Fatalf("health miss_retry must return empty, got %+v", healthRetry.Items)
	}
}

func TestBroadDomains_NoSignalMatchPreventsOffTopicPollution(t *testing.T) {
	idx := BuildRecallIndex([]RecallSource{
		{
			ID:         "work-net",
			Kind:       RecallKindRuleScoped,
			Facet:      "interaction",
			Domain:     WireDomainWork,
			Text:       "Keep host firewall routing managed through declarative config without manual drift.",
			Confirmed:  true,
			ActiveDays: []string{"2026-12-10", "2026-12-12"},
			Entities:   []string{"firewall", "routing"},
		},
		{
			ID:         "life-hobby",
			Kind:       RecallKindPersonProfile,
			Facet:      "persona",
			Domain:     WireDomainLife,
			Text:       "Prefers quiet architectural walking tours without crowded schedules.",
			Confirmed:  true,
			ActiveDays: []string{"2026-12-10", "2026-12-12"},
			Entities:   []string{"walking tours"},
		},
	}, recentOpts())

	// Query about an unrecorded topic sharing only common English stopwords
	// ("without", "the", "for") must return zero items instead of unrelated noise.
	resp := SelectRecall(RecallRequest{
		Trigger:             RecallTriggerTurnOpen,
		Domain:              WireDomainLife,
		IsOwnerPrivateSpace: true,
		Query:               "find a good lamb hotpot restaurant near the university campus without long waiting",
	}, idx, nil, time.Now())
	if len(resp.Items) != 0 {
		t.Fatalf("unrecorded query must not return off-topic items, got %+v", resp.Items)
	}
}

func TestBroadDomains_LongQueryTokenizationPreservesTailEntities(t *testing.T) {
	// Long query with >40 characters before the target entity at the tail.
	longQuery := "we were discussing several general onboarding topics earlier today and now I want to double check who owns project aurora-beacon and h-1b paperwork"
	terms := tokenizeRecallQuery(longQuery)
	want := []string{"aurora", "beacon", "h-1b", "h1b", "paperwork"}
	for _, w := range want {
		if !containsString(terms, w) {
			t.Errorf("tokenizeRecallQuery missing tail token %q in %v", w, terms)
		}
	}
}

func TestBroadDomains_WorstCaseHeapBudgetAndConstantLocks(t *testing.T) {
	// Verify dynamic and standing budget locks are unchanged.
	if Nucleus4KContentBudgetBytes != 3800 || RecallDefaultTotalBytes != 1400 ||
		RecallPhaseShiftTotalBytes != 600 || RecallMissRetryTotalBytes != 600 ||
		RecallToolErrorItemMaxBytes != 256 {
		t.Fatal("recall or standing budget constants drifted")
	}

	// Stress all six kinds past every hard cap with max-length 240 B texts.
	pad := strings.Repeat("alpha beta gamma ", 16)
	var srcs []RecallSource
	for i := 0; i < 80; i++ {
		srcs = append(srcs, RecallSource{
			ID: "wf-" + itoaBench(i), Kind: RecallKindWorkflowCard, Facet: "workflow",
			TaskType: "solution_design", TaskHint: "architecture tradeoff",
			Steps:      []string{"step one " + pad[:60], "step two " + pad[:60]},
			ActiveDays: []string{"2026-12-10", "2026-12-12"}, Sessions: 2, LastDay: "2026-12-20",
		})
	}
	for i := 0; i < 60; i++ {
		srcs = append(srcs, RecallSource{
			ID: "tp-" + itoaBench(i), Kind: RecallKindToolPitfall, Facet: "tools",
			ToolScope: "cli:git", ErrorSigs: []string{"sig_" + itoaBench(i)},
			Pitfall: pad[:110], Fix: pad[:110], Sessions: 2, LastDay: "2026-12-20",
		})
	}
	for _, spec := range []struct {
		prefix, kind, facet string
		n                   int
	}{
		{"st-", RecallKindStanceTension, "judgement", 70},
		{"rs-", RecallKindRuleScoped, "interaction", 60},
		{"ef-", RecallKindEntityFact, "world", 90},
		{"pp-", RecallKindPersonProfile, "people", 70},
	} {
		for i := 0; i < spec.n; i++ {
			srcs = append(srcs, RecallSource{
				ID: spec.prefix + itoaBench(i), Kind: spec.kind, Facet: spec.facet,
				Text: "item " + itoaBench(i) + " " + pad, Confirmed: true,
				ActiveDays: []string{"2026-12-10", "2026-12-12"}, Sessions: 2, LastDay: "2026-12-20",
				Entities: []string{"entity-" + itoaBench(i)},
			})
		}
	}

	idx := BuildRecallIndex(srcs, recentOpts())
	if idx.Stats().EstimatedBytes >= RecallIndexHeapBudgetBytes {
		t.Fatalf("worst-case EstimatedBytes %d >= 200 KB (%d)", idx.Stats().EstimatedBytes, RecallIndexHeapBudgetBytes)
	}
}

func TestBroadDomains_ShortASCIIWordBoundaryAndUntaggedHealthGuard(t *testing.T) {
	if ContainsQueryToken("sort queue by uuid ascending", "ux") {
		t.Fatal("short ASCII token 'ux' must not substring-match unrelated words")
	}
	if ContainsQueryToken("sort queue by uuid ascending", "id") {
		t.Fatal("short ASCII token 'id' must not substring-match 'uuid'")
	}
	if !ContainsQueryToken("configure id router node", "id") {
		t.Fatal("short ASCII token 'id' must match whole word 'id'")
	}
	if ContainsQueryToken("architecture decision review", "ci") {
		t.Fatal("short ASCII token 'ci' must not substring-match 'decision'")
	}
	if !ContainsQueryToken("run ci pipeline check", "ci") {
		t.Fatal("short ASCII token 'ci' must match whole word 'ci'")
	}

	// Untagged legacy entries carrying biometric/clinical health markers must
	// still be rejected by the defense-in-depth health guard.
	idx := BuildRecallIndex([]RecallSource{
		{
			ID: "legacy-biometric", Kind: RecallKindEntityFact, Facet: "world", Domain: WireDomainWork,
			Text:      "Wearable syncs resting heart rate and blood oxygen into Apple Health.",
			Confirmed: true, ActiveDays: []string{"2026-12-10", "2026-12-12"},
		},
		{
			ID: "normal-work", Kind: RecallKindEntityFact, Facet: "world", Domain: WireDomainWork,
			Text:      "Service health-check endpoint returns HTTP 200 on /readyz.",
			Confirmed: true, ActiveDays: []string{"2026-12-10", "2026-12-12"},
			Entities: []string{"readyz"},
		},
	}, recentOpts())
	for _, it := range idx.Items() {
		if it.ID == "legacy-biometric" {
			t.Fatalf("untagged biometric health entry entered index: %+v", it)
		}
	}
	var gotNormal bool
	for _, it := range idx.Items() {
		if it.ID == "normal-work" {
			gotNormal = true
		}
	}
	if !gotNormal {
		t.Fatal("normal engineering service health-check entry should not be over-blocked")
	}
}
