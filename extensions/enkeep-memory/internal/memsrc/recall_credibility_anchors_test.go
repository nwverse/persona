package memsrc

import (
	"slices"
	"testing"
	"time"
)

func TestWorkflowNoiseSessionClassRequiresOrdinaryUserEvidence(t *testing.T) {
	base := RecallSource{
		ID:             "rule-mixed-1",
		Kind:           RecallKindRuleScoped,
		Text:           "Prefer reproducible staging smoke tests before shipping migrations.",
		Domain:         WireDomainWork,
		Count:          3,
		Sessions:       2,
		ActiveDays:     []string{"2026-12-01", "2026-12-02"},
		SessionClasses: []string{"meta_dev", "direct_human"},
	}

	// Without ordinary-session direct owner evidence, noise_session_class blocks.
	if _, reason, ok := ProjectRecallSource(base, DefaultRecallIndexOptions(), "2026-12-10"); ok || reason != "noise_session_class" {
		t.Fatalf("expected noise_session_class rejection when HasOrdinaryUserEvidence=false, got ok=%v reason=%q", ok, reason)
	}

	// With ordinary-session direct owner evidence, the mixed entry is admitted.
	admitted := base
	admitted.HasOrdinaryUserEvidence = true
	it, reason, ok := ProjectRecallSource(admitted, DefaultRecallIndexOptions(), "2026-12-10")
	if !ok {
		t.Fatalf("expected admission when HasOrdinaryUserEvidence=true, got reason=%q", reason)
	}
	if it.Domain != WireDomainWork {
		t.Fatalf("expected domain=%q, got %q", WireDomainWork, it.Domain)
	}

	// Health items are indexed with Domain=health and gated at query time by caller_scene.
	healthSrc := admitted
	healthSrc.ID = "rule-mixed-health"
	healthSrc.Domain = WireDomainHealth
	healthSrc.Text = "Track blood pressure readings after exercise."
	healthItem, reason, ok := ProjectRecallSource(healthSrc, DefaultRecallIndexOptions(), "2026-12-10")
	if !ok || healthItem.Domain != WireDomainHealth {
		t.Fatalf("expected health item indexed with domain=%q, got ok=%v domain=%q reason=%q", WireDomainHealth, ok, healthItem.Domain, reason)
	}
	healthIdx := BuildRecallIndex([]RecallSource{healthSrc}, DefaultRecallIndexOptions())
	if r := SelectRecall(RecallRequest{Trigger: RecallTriggerTurnOpen, CallerScene: "work_space", Query: "blood pressure exercise"}, healthIdx, nil, time.Now()); len(r.Items) != 0 {
		t.Fatalf("health leaked into work_space: %+v", r.Items)
	}
	if r := SelectRecall(RecallRequest{Trigger: RecallTriggerTurnOpen, CallerScene: "owner_main", Query: "blood pressure exercise"}, healthIdx, nil, time.Now()); len(r.Items) == 0 {
		t.Fatalf("expected owner_main to recall health item on demand")
	}

	// Life privacy classification must still require owner-private space at recall time.
	lifeSrc := admitted
	lifeSrc.ID = "rule-mixed-life"
	lifeSrc.Domain = WireDomainLife
	lifeSrc.Text = "Book family ferry tickets two weeks ahead of holidays."
	lifeItem, reason, ok := ProjectRecallSource(lifeSrc, DefaultRecallIndexOptions(), "2026-12-10")
	if !ok {
		t.Fatalf("expected life item projection, got reason=%q", reason)
	}
	if lifeItem.Domain != WireDomainLife {
		t.Fatalf("expected domain=%q, got %q", WireDomainLife, lifeItem.Domain)
	}
	idx := BuildRecallIndex([]RecallSource{lifeSrc}, DefaultRecallIndexOptions())
	workResp := SelectRecall(RecallRequest{
		Trigger:             RecallTriggerTurnOpen,
		Domain:              WireDomainWork,
		IsOwnerPrivateSpace: false,
		Query:               "family ferry tickets holidays",
	}, idx, nil, time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC))
	if len(workResp.Items) != 0 {
		t.Fatalf("life item leaked into non-private work space: %+v", workResp.Items)
	}
}

func TestNormalizeRecallRequestAnchorsDedupAndFilterOpaque(t *testing.T) {
	ents, projs := NormalizeRecallRequestAnchors(
		[]string{
			" Alpha ", "alpha", "x",
			"person:lark-1234567890",
			"n-deadbeef01",
			"550e8400-e29b-41d4-a716-446655440000",
			"Beta",
		},
		[]string{
			"alpha", // excluded because already in entities
			" Gamma ", "gamma", "y",
			"proj:opaque-9999999999",
		},
	)
	wantEnts := []string{"alpha", "beta"}
	wantProjs := []string{"gamma"}
	if !slices.Equal(ents, wantEnts) {
		t.Fatalf("entities=%v, want %v", ents, wantEnts)
	}
	if !slices.Equal(projs, wantProjs) {
		t.Fatalf("projects=%v, want %v", projs, wantProjs)
	}
}

func TestHotIndexEmptyAnchorGuardAndTaskTypeBypass(t *testing.T) {
	now := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	idx := BuildRecallIndex([]RecallSource{{
		ID:         "wf-debug-guard",
		Kind:       RecallKindWorkflowCard,
		TaskType:   "incident_debug",
		Steps:      []string{"collect logs", "isolate regression"},
		Text:       "Reference person:lark-1234567890 notes in staging workspace.",
		Domain:     WireDomainWork,
		Count:      2,
		Sessions:   2,
		ActiveDays: []string{"2026-12-01", "2026-12-02"},
		Entities:   []string{"person:lark-1234567890"},
	}}, DefaultRecallIndexOptions())

	// Pure invalid entity anchor without task_type must return empty.
	if resp := SelectRecall(RecallRequest{
		Trigger:  RecallTriggerTurnOpen,
		Domain:   WireDomainWork,
		Entities: []string{"person:lark-1234567890"},
	}, idx, nil, now); len(resp.Items) != 0 {
		t.Fatalf("pure invalid entity anchor must return empty, got %+v", resp.Items)
	}

	// Pure invalid project anchor without task_type must return empty.
	if resp := SelectRecall(RecallRequest{
		Trigger:  RecallTriggerTurnOpen,
		Domain:   WireDomainWork,
		Projects: []string{"proj:opaque-9999999999", "x"},
	}, idx, nil, now); len(resp.Items) != 0 {
		t.Fatalf("pure invalid project anchor must return empty, got %+v", resp.Items)
	}

	// Pure invalid tool scope (normalizes to empty) without task_type must return empty.
	if resp := SelectRecall(RecallRequest{
		Trigger:    RecallTriggerTurnOpen,
		Domain:     WireDomainWork,
		ToolScopes: []string{"tool:"},
	}, idx, nil, now); len(resp.Items) != 0 {
		t.Fatalf("pure invalid tool scope must return empty, got %+v", resp.Items)
	}

	// With an explicit task_type, invalid anchors must NOT trigger the empty-anchor guard.
	for _, tc := range []struct {
		name string
		req  RecallRequest
	}{
		{
			name: "invalid_entity_with_task_type",
			req: RecallRequest{
				Trigger:  RecallTriggerTurnOpen,
				Domain:   WireDomainWork,
				TaskType: "incident_debug",
				Entities: []string{"person:lark-1234567890"},
			},
		},
		{
			name: "invalid_project_with_task_type",
			req: RecallRequest{
				Trigger:  RecallTriggerTurnOpen,
				Domain:   WireDomainWork,
				TaskType: "incident_debug",
				Projects: []string{"proj:opaque-9999999999"},
			},
		},
		{
			name: "invalid_tool_scope_with_task_type",
			req: RecallRequest{
				Trigger:    RecallTriggerTurnOpen,
				Domain:     WireDomainWork,
				TaskType:   "incident_debug",
				ToolScopes: []string{"tool:"},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := SelectRecall(tc.req, idx, nil, now)
			if len(resp.Items) != 1 || resp.Items[0].ID != "wf-debug-guard" {
				t.Fatalf("expected task_type recall to bypass empty-anchor guard, got %+v", resp.Items)
			}
		})
	}

	// Opaque entity ref alongside an unrelated query must also not score.
	if resp := SelectRecall(RecallRequest{
		Trigger:  RecallTriggerTurnOpen,
		Domain:   WireDomainWork,
		Query:    "unrelated topic",
		Entities: []string{"person:lark-1234567890"},
	}, idx, nil, now); len(resp.Items) != 0 {
		t.Fatalf("opaque entity ref must not score alongside unrelated query, got %+v", resp.Items)
	}
}
