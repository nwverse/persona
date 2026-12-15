package settings

import "strings"

// RiskTier is shared by settings and the authorization engine.
type RiskTier uint8

const (
	TierUnknown RiskTier = iota
	Tier0ReadOnly
	Tier1InternalReversible
	Tier2OwnerSixClassSoft
	Tier3HardRedLine
)

func SettingRiskTier(key, action string, hasFields, payloadGuardOK bool) RiskTier {
	key = strings.TrimSpace(key)
	if key == "" || hasFields || SensitiveKey(key) || !payloadGuardOK {
		return Tier3HardRedLine
	}
	switch BatchConflictGroup(strings.ToLower(key)) {
	case DeliveryGateKey, ParkWatchAutoApproveKey, OrchestrationPolicyKey:
		return Tier3HardRedLine
	}
	switch action {
	case "get", "list":
		return Tier0ReadOnly
	case "set", "add", "remove":
		if fleetSetting(key) || action == "set" && displaySetting(key) {
			return Tier1InternalReversible
		}
	}
	return Tier2OwnerSixClassSoft
}
func InternalFleetAutoApproved(key string) bool {
	return SettingRiskTier(key, "set", false, true) == Tier1InternalReversible && fleetSetting(key)
}
func ReversibleSettingAutoApproved(key string) bool {
	return displaySetting(key) && SettingRiskTier(key, "set", false, true) == Tier1InternalReversible
}
