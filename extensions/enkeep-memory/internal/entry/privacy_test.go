package entry

import "testing"

func TestClassifyPrivacy_StructuredPrecedence(t *testing.T) {
	cases := []struct {
		name string
		in   PrivacyInput
		want PrivacyTier
	}{
		{"work_clean", PrivacyInput{Domain: Work}, PrivacyWorkOrGeneral},
		{"general_clean", PrivacyInput{Domain: General}, PrivacyWorkOrGeneral},
		{"empty_clean", PrivacyInput{}, PrivacyWorkOrGeneral},
		{"health_domain", PrivacyInput{Domain: Health}, PrivacyOwnerHealth},
		{"health_category_beats_work", PrivacyInput{Domain: Work, Categories: []string{CatHealth}}, PrivacyOwnerHealth},
		{"health_category_beats_life", PrivacyInput{Domain: Life, Categories: []string{CatFinance, CatHealth}}, PrivacyOwnerHealth},
		{"health_space_when_domain_absent", PrivacyInput{OriginSpaces: []string{"apple-health"}}, PrivacyOwnerHealth},
		{"health_space_pre_relabel_fallback", PrivacyInput{Domain: Work, OriginSpaces: []string{"apple-health"}, LegacyHealthFallback: true}, PrivacyOwnerHealth},
		{"explicit_work_domain_not_overridden_by_origin_space", PrivacyInput{Domain: Work, OriginSpaces: []string{"personal/home"}}, PrivacyWorkOrGeneral},
		{"explicit_work_domain_not_overridden_by_health_space", PrivacyInput{Domain: Work, OriginSpaces: []string{"apple-health"}}, PrivacyWorkOrGeneral},
		{"life_domain", PrivacyInput{Domain: Life}, PrivacyOwnerLife},
		{"unknown_domain_fail_closed", PrivacyInput{Domain: "custom_unlisted"}, PrivacyOwnerLife},
		{"life_category_beats_work", PrivacyInput{Domain: Work, Categories: []string{CatLegalID}}, PrivacyOwnerLife},
		{"life_space_non_work_method_absent_domain", PrivacyInput{OriginSpaces: []string{"personal/home"}}, PrivacyOwnerLife},
		{"work_method_ignores_life_space", PrivacyInput{OriginSpaces: []string{"personal/home"}, WorkMethod: true}, PrivacyWorkOrGeneral},
		{"work_method_keeps_explicit_life_domain", PrivacyInput{Domain: Life, OriginSpaces: []string{"eng/core"}, WorkMethod: true}, PrivacyOwnerLife},
		{"work_method_keeps_health_space_absent_domain", PrivacyInput{OriginSpaces: []string{"apple-health"}, WorkMethod: true}, PrivacyOwnerHealth},
		// Exact matching: engineering compound terms must NOT trigger substring false positives.
		{"eng_healthcheck_category_stays_work", PrivacyInput{Domain: Work, Categories: []string{"healthcheck"}}, PrivacyWorkOrGeneral},
		{"eng_diagnosis_category_stays_work", PrivacyInput{Domain: Work, Categories: []string{"diagnosis", "parent_child", "personal_access_token", "legal_review"}}, PrivacyWorkOrGeneral},
		{"eng_healthcheck_space_stays_work", PrivacyInput{OriginSpaces: []string{"service/healthcheck"}}, PrivacyWorkOrGeneral},
		{"eng_health_text_without_fallback_stays_work", PrivacyInput{Domain: Work, Texts: []string{"service diagnosis and biometric apple health SDK"}, LegacyHealthFallback: false}, PrivacyWorkOrGeneral},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassifyPrivacy(tc.in); got != tc.want {
				t.Fatalf("ClassifyPrivacy(%+v) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

func TestClassifyEntryOwnPrivacy_GuardrailExempt(t *testing.T) {
	e := &Entry{
		Facet:           Tools,
		Domain:          Work,
		OriginSpace:     "personal/home",
		GuardrailExempt: true,
	}
	if got := ClassifyEntryInMap(nil, e, 0); got != PrivacyWorkOrGeneral {
		t.Fatalf("guardrail-exempt tools entry got %v, want work/general", got)
	}
	lifeEntry := &Entry{Facet: Persona, Domain: Life}
	if got := ClassifyEntryInMap(nil, lifeEntry, 0); got != PrivacyOwnerLife {
		t.Fatalf("domain=life with empty cats got %v, want PrivacyOwnerLife", got)
	}
	healthEntry := &Entry{Facet: Persona, Domain: Health}
	if got := ClassifyEntryInMap(nil, healthEntry, 0); got != PrivacyOwnerHealth {
		t.Fatalf("domain=health got %v, want PrivacyOwnerHealth", got)
	}
}

func TestAllowInScene_FullMatrix(t *testing.T) {
	type expect struct {
		work   bool
		life   bool
		health bool
	}
	cases := []struct {
		name string
		req  SceneRequest
		want expect
	}{
		// Standing injection NEVER admits life or health, regardless of caller scene.
		{"standing_owner_main", SceneRequest{CallerScene: SceneOwnerMain, Mode: InjectStanding, AllowLife: true}, expect{true, false, false}},
		{"standing_owner_private", SceneRequest{CallerScene: SceneOwnerPrivateSpace, Mode: InjectStanding, IsOwnerPrivateSpace: true, AllowLife: true}, expect{true, false, false}},

		// Owner scenes: on-demand life + health allowed unless domain=work.
		{"owner_main_general", SceneRequest{CallerScene: SceneOwnerMain, Domain: General, AllowLife: true}, expect{true, true, true}},
		{"owner_main_empty_domain", SceneRequest{CallerScene: SceneOwnerMain, AllowLife: true}, expect{true, true, true}},
		{"owner_main_work_domain", SceneRequest{CallerScene: SceneOwnerMain, Domain: Work, AllowLife: true}, expect{true, false, false}},
		{"owner_leader_general", SceneRequest{CallerScene: SceneOwnerLeader, Domain: General, AllowLife: true}, expect{true, true, true}},
		{"owner_private_space_life", SceneRequest{CallerScene: SceneOwnerPrivateSpace, Domain: Life, IsOwnerPrivateSpace: true, AllowLife: true}, expect{true, true, false}},
		{"owner_private_space_health", SceneRequest{CallerScene: SceneOwnerPrivateSpace, Domain: Health, IsOwnerPrivateSpace: true, AllowLife: true}, expect{true, false, true}},
		{"owner_private_space_general", SceneRequest{CallerScene: SceneOwnerPrivateSpace, Domain: General, IsOwnerPrivateSpace: true, AllowLife: true}, expect{true, true, true}},
		{"owner_main_life_strict", SceneRequest{CallerScene: SceneOwnerMain, Domain: Life, AllowLife: true}, expect{true, true, false}},
		{"owner_main_health_strict", SceneRequest{CallerScene: SceneOwnerMain, Domain: Health, AllowLife: true}, expect{true, false, true}},

		// Non-owner / outward / push / handoff scenes: zero life or health leaks, even if IsOwnerPrivateSpace=true!
		{"work_space", SceneRequest{CallerScene: SceneWorkSpace, Domain: General, IsOwnerPrivateSpace: true, AllowLife: true}, expect{true, false, false}},
		{"dev_agent_handoff", SceneRequest{CallerScene: SceneDevAgentHandoff, Domain: General, IsOwnerPrivateSpace: true, AllowLife: true}, expect{true, false, false}},
		{"outward", SceneRequest{CallerScene: SceneOutward, Domain: General, IsOwnerPrivateSpace: true, AllowLife: true}, expect{true, false, false}},
		{"lockscreen_push", SceneRequest{CallerScene: SceneLockscreenPush, Domain: General, IsOwnerPrivateSpace: true, AllowLife: true}, expect{true, false, false}},

		// Third-party extensions: unauthorized = 0 leaks; explicit grants honor exact tier.
		{"third_party_unauthorized", SceneRequest{CallerScene: SceneThirdPartyExt, Domain: General, IsOwnerPrivateSpace: true, AllowLife: true}, expect{true, false, false}},
		{"third_party_life_only", SceneRequest{CallerScene: SceneThirdPartyExt, Domain: General, AuthorizedTiers: []string{Life}, AllowLife: true}, expect{true, true, false}},
		{"third_party_health_only", SceneRequest{CallerScene: SceneThirdPartyExt, Domain: General, AuthorizedTiers: []string{Health}, AllowLife: true}, expect{true, false, true}},
		{"third_party_both", SceneRequest{CallerScene: SceneThirdPartyExt, Domain: General, AuthorizedTiers: []string{Life, Health}, AllowLife: true}, expect{true, true, true}},

		// Missing or unknown caller_scene: fail closed.
		{"missing_scene_non_private", SceneRequest{Domain: General, IsOwnerPrivateSpace: false, AllowLife: true}, expect{true, false, false}},
		{"missing_scene_non_private_life_domain", SceneRequest{Domain: Life, IsOwnerPrivateSpace: false, AllowLife: true}, expect{true, false, false}},
		{"unknown_scene_even_if_private", SceneRequest{CallerScene: "unrecognized_scene", Domain: General, IsOwnerPrivateSpace: true, AllowLife: true}, expect{true, false, false}},

		// Legacy Hub compatibility bridge: absent caller_scene + IsOwnerPrivateSpace=true allows life only, never health.
		{"legacy_hub_private_general", SceneRequest{Domain: General, IsOwnerPrivateSpace: true, AllowLife: true}, expect{true, true, false}},
		{"legacy_hub_private_life", SceneRequest{Domain: Life, IsOwnerPrivateSpace: true, AllowLife: true}, expect{true, true, false}},
		{"legacy_hub_private_work", SceneRequest{Domain: Work, IsOwnerPrivateSpace: true, AllowLife: true}, expect{true, false, false}},
		{"legacy_hub_private_health_blocked", SceneRequest{Domain: Health, IsOwnerPrivateSpace: true, AllowLife: true}, expect{true, false, false}},

		// Kill switch off blocks all non-work tiers even in owner_main.
		{"kill_switch_off", SceneRequest{CallerScene: SceneOwnerMain, Domain: General, AllowLife: false}, expect{true, false, false}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := AllowInScene(PrivacyUnset, tc.req); got {
				t.Errorf("unset tier must ALWAYS fail closed, got true for %+v", tc.req)
			}
			if got := AllowInScene(PrivacyWorkOrGeneral, tc.req); got != tc.want.work {
				t.Errorf("work: got=%v want=%v", got, tc.want.work)
			}
			if got := AllowInScene(PrivacyOwnerLife, tc.req); got != tc.want.life {
				t.Errorf("life: got=%v want=%v", got, tc.want.life)
			}
			if got := AllowInScene(PrivacyOwnerHealth, tc.req); got != tc.want.health {
				t.Errorf("health: got=%v want=%v", got, tc.want.health)
			}
		})
	}
}

func TestReconcileDomain(t *testing.T) {
	if got := ReconcileDomain(Life, Work, false); got != Life {
		t.Fatalf("life+work=%q want life", got)
	}
	if got := ReconcileDomain(Work, Life, false); got != Life {
		t.Fatalf("work+life=%q want life", got)
	}
	if got := ReconcileDomain(Life, Health, false); got != Health {
		t.Fatalf("life+health=%q want health", got)
	}
	if got := ReconcileDomain(Work, Health, true); got != Health {
		t.Fatalf("work+health(workMethod)=%q want health", got)
	}
	if got := ReconcileDomain(Work, Life, true); got != Work {
		t.Fatalf("work+life(workMethod)=%q want work", got)
	}
}

func TestClassifyBackingIDs_NormalizationLifecycleAndModes(t *testing.T) {
	entries := map[string]*Entry{
		"e-work":     {ID: "e-work", Facet: World, Status: Stable, Domain: Work, Text: "work"},
		"e-dormant":  {ID: "e-dormant", Facet: World, Status: Dormant, Domain: Work, Text: "dormant work"},
		"e-retired":  {ID: "e-retired", Facet: World, Status: Retired, Domain: Work, Text: "retired work"},
		"e-archived": {ID: "e-archived", Facet: World, Status: Stable, MergedInto: "e-work", Domain: Work, Text: "archived work"},
		"e-life":     {ID: "e-life", Facet: World, Status: Stable, Domain: Life, Text: "life"},
		"e-health":   {ID: "e-health", Facet: World, Status: Dormant, Domain: Health, Text: "dormant health"},
		"e-deleted":  {ID: "e-deleted", Facet: World, Status: Stable, Domain: Work, Deleted: true, Text: "deleted"},
		"e-wrong":    {ID: "e-wrong", Facet: World, Status: Stable, Domain: Work, Verdicts: []Verdict{{Mark: "wrong"}}, Text: "wrong"},
	}
	// Empty / nil -> fail closed to owner life.
	if got := ClassifyBackingIDs(entries, nil, 1, false); got != PrivacyOwnerLife {
		t.Fatalf("empty strict=%v want life", got)
	}
	if got := ClassifyBackingIDs(entries, nil, 1, true); got != PrivacyOwnerLife {
		t.Fatalf("empty rule=%v want life", got)
	}
	// @source suffix normalization + dormant/retired/archived count as found and classify by own tier.
	if got := ClassifyBackingIDs(entries, []string{"e-work@chats/c1@2026-12-20", "e-dormant@ref", "e-retired@ref", "e-archived@ref"}, 1, false); got != PrivacyWorkOrGeneral {
		t.Fatalf("normalized work/dormant/retired/archived strict=%v want work", got)
	}
	if got := ClassifyBackingIDs(entries, []string{"e-work@ref", "e-health@chats/c2@2026-12-20"}, 1, false); got != PrivacyOwnerHealth {
		t.Fatalf("strict with dormant health@ref=%v want health", got)
	}
	// Missing / deleted / marked-wrong count as unknown -> strict denies.
	for _, bad := range []string{"e-missing@ref", "e-deleted@ref", "e-wrong@ref"} {
		if got := ClassifyBackingIDs(entries, []string{"e-work", bad}, 1, false); got != PrivacyOwnerLife {
			t.Fatalf("strict with unknown %q=%v want life", bad, got)
		}
	}
	// Rule mode (anyWorkAllowed=true): >=1 valid work source allows WorkOrGeneral; all-life/unknown denies.
	if got := ClassifyBackingIDs(entries, []string{"e-life@src1", "e-work@src2", "e-missing@src3"}, 1, true); got != PrivacyWorkOrGeneral {
		t.Fatalf("rule mode mixed life+work@src=%v want work", got)
	}
	if got := ClassifyBackingIDs(entries, []string{"e-life@src1", "e-deleted@src2"}, 1, true); got != PrivacyOwnerLife {
		t.Fatalf("rule mode all-life/deleted=%v want life", got)
	}
	if got := ClassifyBackingIDs(entries, []string{"e-health@src1"}, 1, true); got != PrivacyOwnerHealth {
		t.Fatalf("rule mode health-only=%v want health", got)
	}
}
