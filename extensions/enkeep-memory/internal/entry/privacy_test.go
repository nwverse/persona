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
		{"health_space_beats_work", PrivacyInput{Domain: Work, OriginSpaces: []string{"apple-health"}}, PrivacyOwnerHealth},
		{"life_domain", PrivacyInput{Domain: Life}, PrivacyOwnerLife},
		{"unknown_domain_fail_closed", PrivacyInput{Domain: "custom_unlisted"}, PrivacyOwnerLife},
		{"life_category_beats_work", PrivacyInput{Domain: Work, Categories: []string{CatLegalID}}, PrivacyOwnerLife},
		{"life_space_non_work_method", PrivacyInput{Domain: Work, OriginSpaces: []string{"personal/home"}}, PrivacyOwnerLife},
		{"work_method_ignores_life_space", PrivacyInput{Domain: Work, OriginSpaces: []string{"personal/home"}, WorkMethod: true}, PrivacyWorkOrGeneral},
		{"work_method_keeps_explicit_life_domain", PrivacyInput{Domain: Life, OriginSpaces: []string{"eng/core"}, WorkMethod: true}, PrivacyOwnerLife},
		{"work_method_keeps_health_space", PrivacyInput{Domain: Work, OriginSpaces: []string{"apple-health"}, WorkMethod: true}, PrivacyOwnerHealth},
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
	if got := ClassifyEntryOwnPrivacy(e); got != PrivacyWorkOrGeneral {
		t.Fatalf("guardrail-exempt tools entry got %v, want work/general", got)
	}
	lifeEntry := &Entry{Facet: Persona, Domain: Life}
	if got := ClassifyEntryOwnPrivacy(lifeEntry); got != PrivacyOwnerLife {
		t.Fatalf("domain=life with empty cats got %v, want PrivacyOwnerLife", got)
	}
	healthEntry := &Entry{Facet: Persona, Domain: Health}
	if got := ClassifyEntryOwnPrivacy(healthEntry); got != PrivacyOwnerHealth {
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
		{"owner_private_space_life", SceneRequest{CallerScene: SceneOwnerPrivateSpace, Domain: Life, IsOwnerPrivateSpace: true, AllowLife: true}, expect{true, true, true}},
		{"owner_private_space_health", SceneRequest{CallerScene: SceneOwnerPrivateSpace, Domain: Health, IsOwnerPrivateSpace: true, AllowLife: true}, expect{true, true, true}},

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
