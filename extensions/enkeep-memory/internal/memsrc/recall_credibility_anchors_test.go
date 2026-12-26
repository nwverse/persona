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

	// Health privacy gate must still block even when HasOrdinaryUserEvidence=true.
	healthSrc := admitted
	healthSrc.ID = "rule-mixed-health"
	healthSrc.Domain = WireDomainHealth
	healthSrc.Text = "Track blood pressure readings after exercise."
	if _, reason, ok := ProjectRecallSource(healthSrc, DefaultRecallIndexOptions(), "2026-12-10"); ok || reason != "domain_health" {
		t.Fatalf("expected domain_health rejection, got ok=%v reason=%q", ok, reason)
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

	// Hot index must ignore opaque refs in req.Entities so they cannot match.
	idx := BuildRecallIndex([]RecallSource{{
		ID:       "ent-opaque-guard",
		Kind:     RecallKindEntityFact,
		Text:     "Reference person:lark-1234567890 notes in staging workspace.",
		Domain:   WireDomainWork,
		Count:    2,
		Sessions: 2,
		Entities: []string{"person:lark-1234567890"},
	}}, DefaultRecallIndexOptions())
	resp := SelectRecall(RecallRequest{
		Trigger:  RecallTriggerTurnOpen,
		Domain:   WireDomainWork,
		Entities: []string{"person:lark-1234567890"},
	}, idx, nil, time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC))
	if len(resp.Items) != 0 {
		t.Fatalf("opaque entity ref must be filtered on hot index, got %+v", resp.Items)
	}
	respWithQuery := SelectRecall(RecallRequest{
		Trigger:  RecallTriggerTurnOpen,
		Domain:   WireDomainWork,
		Query:    "unrelated topic",
		Entities: []string{"person:lark-1234567890"},
	}, idx, nil, time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC))
	if len(respWithQuery.Items) != 0 {
		t.Fatalf("opaque entity ref must not score alongside unrelated query, got %+v", respWithQuery.Items)
	}
}

func TestNormalizeRecallToolScopesAndMatches(t *testing.T) {
	got := NormalizeRecallToolScopes([]string{
		" tool:cli:git ", "CLI:GIT", "", "host:builder", "shell:zsh",
	})
	want := []string{"cli:git", "host:builder", "shell:zsh"}
	if !slices.Equal(got, want) {
		t.Fatalf("NormalizeRecallToolScopes=%v, want %v", got, want)
	}
	if !RecallToolScopeMatches("cli:git", "cli:git") {
		t.Fatalf("expected exact scope match")
	}
	if !RecallToolScopeMatches("cli:git", "cli:git-lfs") {
		t.Fatalf("expected prefix scope match")
	}
	if RecallToolScopeMatches("cli:git", "host:builder") {
		t.Fatalf("unexpected unrelated scope match")
	}
}
