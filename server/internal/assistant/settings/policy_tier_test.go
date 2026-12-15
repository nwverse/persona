package settings

import "testing"

func TestGuidedTier1SettingRisk(t *testing.T) {
	for _, key := range []string{"assistant.main_background_folded", "assistant.machine_fallbacks", "model_profiles.tiers"} {
		if SettingRiskTier(key, "set", false, true) != Tier1InternalReversible || SettingRiskTier(key, "set", true, true) != Tier3HardRedLine || SettingRiskTier(key, "set", false, false) != Tier3HardRedLine {
			t.Fatal(key)
		}
	}
	for _, key := range []string{DeliveryGateKey, OrchestrationPolicyKey, "mail.accounts", "assistant.password"} {
		if SettingRiskTier(key, "set", false, true) != Tier3HardRedLine {
			t.Fatal(key)
		}
	}
	if SettingRiskTier("extension.example.enabled", "set", false, true) != Tier2OwnerSixClassSoft {
		t.Fatal("enabled switch")
	}
}
