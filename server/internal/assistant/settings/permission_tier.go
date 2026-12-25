package settings

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// PermissionTierKey is the persona_settings key for Persona's unified three-tier global permission setting.
	PermissionTierKey = dispatchcap.PermissionTierKey
	// CodeFullAccessConfirmRequired is the stable HTTP 400 error code when escalating permission_tier to
	// bypassPermissions without explicit owner confirmation.
	CodeFullAccessConfirmRequired = dispatchcap.CodeFullAccessConfirmRequired
)

// ValidatePermissionTierHTTP parses permission_tier on PUT/PATCH /api/v1/assistant and enforces
// explicit owner confirmation (confirm_autonomous=true) whenever escalating to full access (bypassPermissions).
// Downgrades to default or auto succeed immediately without confirmation; legacy modes (acceptEdits, plan,
// guided, model_led) normalize safely to default.
func ValidatePermissionTierHTTP(raw json.RawMessage, confirmFullAccess *bool, out *string) (string, error) {
	if raw == nil {
		return "", nil
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil || !dispatchcap.ValidPermissionTierInput(value) {
		return "", i18n.Err("assistant-profile.bad_permission_tier")
	}
	tier := dispatchcap.NormalizePermissionTier(value)
	if dispatchcap.RequiresOwnerConfirmation(tier) && (confirmFullAccess == nil || !*confirmFullAccess) {
		return CodeFullAccessConfirmRequired, i18n.Err("assistant-profile.full_access_confirmation_required")
	}
	*out = tier
	return "", nil
}

// ValidatePermissionTierToolWrite parses permission_tier writes coming from AI/MCP tools
// (persona_settings single set and batch). Escalating to bypassPermissions always requires an explicit
// owner confirmation card (Tier3HardRedLine + DecisionInPerson + autonomy/gate.go anti-self-escalation).
func ValidatePermissionTierToolWrite(raw json.RawMessage) (string, bool, error) {
	var value string
	if err := json.Unmarshal(raw, &value); err != nil || !dispatchcap.ValidPermissionTierInput(value) {
		return "", false, i18n.Err("assistant-profile.bad_permission_tier")
	}
	return dispatchcap.NormalizePermissionTier(value), dispatchcap.LegacyPermissionModeNormalized(value), nil
}

// PermissionTierCardText formats the owner confirmation card text for a persona_settings tier switch.
func PermissionTierCardText(l i18n.Lang, before, after string) string {
	return i18n.T(l, "assistant-settings_tool.change_permission_tier", i18n.Args{"before": before, "after": after})
}

// PermissionTierAppliedSummary describes the applied unified permission tier returned to persona_settings callers.
func PermissionTierAppliedSummary(tier string, normalized bool) string {
	msg := PermissionTierKey + " is " + dispatchcap.NormalizePermissionTier(tier) + " across Agents and Assistant"
	if normalized {
		msg += " (legacy value normalized to three-tier policy)"
	}
	return msg
}

// PermissionTierDecisionClass returns DecisionInPerson when escalating to full access so no assistant,
// supervisor, or extension can approve it on the owner's behalf.
func PermissionTierDecisionClass(target string) proto.DecisionClass {
	if dispatchcap.RequiresOwnerConfirmation(target) {
		return proto.DecisionInPerson
	}
	return ""
}

// PermissionTierChange validates an assistant.permission_tier tool write and returns the canonical tier,
// summary, unchanged flag, decision class, and localized owner card builder.
func PermissionTierChange(raw json.RawMessage, before string, hasStore bool) (
	tier string, summary string, unchanged bool, class proto.DecisionClass, cardFn func(i18n.Lang) string, err error,
) {
	tier, normalized, err := ValidatePermissionTierToolWrite(raw)
	if err != nil {
		return "", "", false, "", nil, err
	}
	beforeNorm := dispatchcap.NormalizePermissionTier(before)
	if tier == beforeNorm {
		msg := PermissionTierKey + " is unchanged"
		if normalized {
			msg += " (legacy value normalized to " + tier + ")"
		}
		return tier, msg, true, "", nil, nil
	}
	if !hasStore {
		return "", "", false, "", nil, errNoManagerStore
	}
	return tier, PermissionTierAppliedSummary(tier, normalized), false, PermissionTierDecisionClass(tier), func(l i18n.Lang) string {
		text := PermissionTierCardText(l, beforeNorm, tier)
		if normalized {
			text += " (" + strings.TrimSpace(tier) + ")"
		}
		return text
	}, nil
}

var errNoManagerStore = errors.New("no database on this manager")

// ApplyPermissionTierPatch applies the unified permission_tier, legacy orchestration_policy, and legacy
// default_permission_mode fields to a settings record in one place so assistant root wiring stays compact.
func ApplyPermissionTierPatch(
	hasTier, hasOrch bool,
	inTier, inOrch, inDefaultMode string,
	dstTier, dstDefaultMode, dstOrch *string,
	dstReversible, dstParkWatch **bool,
) {
	if hasOrch {
		*dstOrch = inOrch
		if *dstTier != "" && !hasTier {
			if inOrch == OrchestrationAutonomous {
				*dstTier = dispatchcap.TierFullAccess
			} else if *dstTier == dispatchcap.TierFullAccess {
				*dstTier = dispatchcap.TierDefault
			}
		}
	}
	if hasTier {
		eff := dispatchcap.DeriveGlobalEffects(inTier)
		*dstTier = eff.Tier()
		*dstDefaultMode = eff.DefaultPermissionMode()
		*dstOrch = eff.OrchestrationPolicy()
		rev, watch := eff.AutoApproveReversibleSettings(), eff.ParkWatchAutoApprove()
		*dstReversible, *dstParkWatch = &rev, &watch
	}
	if inDefaultMode != "" && !hasTier {
		*dstDefaultMode = inDefaultMode
		if *dstTier != "" {
			*dstTier = dispatchcap.NormalizePermissionTier(inDefaultMode)
		}
	}
}

// ApplyTierEffects writes the derived fields of tier onto a Settings record's permission fields.
func ApplyTierEffects(
	tier string,
	dstTier, dstDefaultMode, dstOrch *string,
	dstReversible, dstParkWatch **bool,
) {
	eff := dispatchcap.DeriveGlobalEffects(tier)
	*dstTier, *dstDefaultMode, *dstOrch = eff.Tier(), eff.DefaultPermissionMode(), eff.OrchestrationPolicy()
	rev, watch := eff.AutoApproveReversibleSettings(), eff.ParkWatchAutoApprove()
	*dstReversible, *dstParkWatch = &rev, &watch
}
