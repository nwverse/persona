package models

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/launcherkey"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

func (c *Component) inheritanceReset(ctx context.Context, p ModelPurpose, evaluated modelEvaluation, providers []ModelProvider) *assistantwire.ModelInheritanceReset {
	// The evaluator has already followed the parent and applied this purpose's model policy.
	// Clearing the row keeps its independently saved permission and configuration directory.
	p.Override = assistantwire.ModelBinding{PermissionMode: p.Override.PermissionMode, ConfigDir: p.Override.ConfigDir}
	p.Effective = EffectiveModel(p, evaluated.base, p.Override)
	reset := &assistantwire.ModelInheritanceReset{
		TargetKind: assistantwire.ModelResetTargetKindPurpose,
		TargetID:   assistantwire.ModelPurposeID(p.modelParent),
	}
	if p.Kind == "plugin" {
		reset.TargetKind, reset.TargetID = assistantwire.ModelResetTargetKindPluginDefault, assistantwire.ModelPurposeID(p.ID)
	}
	stored := c.StoredLaunchers(ctx)
	var provider ModelProvider
	if i := slices.IndexFunc(providers, func(v ModelProvider) bool { return v.ID == p.Effective.Provider }); i >= 0 {
		provider = providers[i]
	}
	var reason assistantwire.ModelResetReason
	switch p.Kind {
	case "plugin":
		if provider.Model != "" {
			reset.Compatible = assistantwire.ModelResetCompatibilityTrue
		} else {
			reason = assistantwire.ModelResetReasonPluginDefaultUnknown
		}
	case "api":
		api, err := c.apiConfig(ctx, p.Effective, false)
		switch {
		case err != nil:
			reset.Compatible, reason = assistantwire.ModelResetCompatibilityFalse, assistantwire.ModelResetReasonConnectionIncompatible
		case api.RunLauncher != "":
			reset.Compatible, reason = c.resetLauncherCompatibility(ctx, &p, stored)
		default:
			p.Effective.Model = api.Model
			hasKey, err := c.hasSavedAPIKey(ctx, provider, api.ViaMachine)
			switch {
			case err != nil:
				reason = assistantwire.ModelResetReasonCapabilityUnknown
			case api.BaseURL != "" && api.Model != "" && hasKey:
				reset.Compatible = assistantwire.ModelResetCompatibilityTrue
			default:
				reset.Compatible, reason = assistantwire.ModelResetCompatibilityFalse, assistantwire.ModelResetReasonConnectionUnconfigured
			}
		}
	default:
		reset.Compatible, reason = c.resetLauncherCompatibility(ctx, &p, stored)
	}

	if evaluated.from == modelDesktopFallback {
		switch reset.Compatible {
		case assistantwire.ModelResetCompatibilityDefault:
			reason = assistantwire.ModelResetReasonDesktopFallbackUnknown
		case assistantwire.ModelResetCompatibilityTrue:
			reason = assistantwire.ModelResetReasonDesktopFallback
		}
	}
	if role := evaluated.record.Role; p.ID == PurposeSupervise && reason == "" && role != nil && (role.Speed != "" || len(role.Fallbacks) != 0) {
		reason = assistantwire.ModelResetReasonSupervisionDefaults
	}
	lang := c.RequestCtxLang(ctx)
	if reason != "" {
		reset.ReasonCode, reset.Reason = reason, Mc(lang, "reset_"+string(reason))
	}
	p.InheritedFrom = inheritedLabel(lang, p, evaluated, providers)
	supportsEffort := p.Kind == "launcher" || (p.Kind == "api" && provider.ID != "" && providerOffersAPIEffort(provider))
	if r := c.resolveBindingFacts(ctx, lang, p.ID, p.Name, p.Kind, p.modelParent, p.MachineID,
		p.Override, p.Effective, p.InheritedFrom, supportsEffort, providers, stored); r != nil {
		reset.EffectiveResolved = assistantwire.ModelResetResolved{
			Provider: r.Provider, ProviderName: r.ProviderName, Model: r.Model, ModelName: r.ModelName, Effort: r.Effort,
		}
		if o := r.Orchestrator; o != nil {
			reset.EffectiveResolved.Orchestrator = &assistantwire.ModelResetOrchestrator{Planner: o.Planner, Executor: o.Executor}
		}
	}
	return reset
}

func (c *Component) hasSavedAPIKey(ctx context.Context, p ModelProvider, via string) (bool, error) {
	name, managed := strings.CutPrefix(p.ID, "launcher.")
	if p.HasKey || !managed || via == "" {
		return p.HasKey, nil
	}
	keys, err := c.launcherMachineKeys(ctx)
	if err != nil {
		return false, err
	}
	return launcherkey.Sealed("", name, via, keys[name], c.host.SameMachine) != "", nil
}

func (c *Component) resetLauncherCompatibility(ctx context.Context, p *ModelPurpose, stored []StoredLauncher) (assistantwire.ModelResetCompatibility, assistantwire.ModelResetReason) {
	name, launcher := strings.CutPrefix(p.Effective.Provider, "launcher.")
	if p.Effective.Provider == "" || p.MachineID == "" {
		return assistantwire.ModelResetCompatibilityDefault, assistantwire.ModelResetReasonCapabilityUnknown
	}
	if !launcher {
		return assistantwire.ModelResetCompatibilityFalse, unsupportedResetLauncher(*p)
	}
	if managed, ok := c.ManagedNamed(ctx, name); ok {
		if !c.usableOnAsking(ctx, managed, p.MachineID, false) {
			return assistantwire.ModelResetCompatibilityFalse, assistantwire.ModelResetReasonLauncherOutOfScope
		}
		if managed.Kind != "api" && managed.AgentType() == "agy" {
			snapshot, _ := inheritanceSnapshotFrom(ctx)
			if !slices.ContainsFunc(snapshot.on(p.MachineID), func(l proto.Launcher) bool {
				return l.Name == name || l.Agent == "agy"
			}) {
				return assistantwire.ModelResetCompatibilityDefault, assistantwire.ModelResetReasonCapabilityUnknown
			}
		}
	}
	// Use the target computer's merged snapshot, including its configured wrappers and managed provider precedence.
	l, found := c.TargetMachineLauncher(ctx, p.MachineID, name)
	if !found {
		return assistantwire.ModelResetCompatibilityDefault, assistantwire.ModelResetReasonCapabilityUnknown
	}
	p.Effective.Model = cmp.Or(p.Effective.Model, l.Model)
	agent := cmp.Or(l.AgentType, l.Agent)
	if !c.ModelLauncherCompatible(*p, l, stored) || (p.ID == PurposeLarkAgent && !larkAgentLauncherAllowed(l, true, agent)) {
		return assistantwire.ModelResetCompatibilityFalse, unsupportedResetLauncher(*p)
	}
	if !PermissionModeSupportedForPurpose(p.ID, agent, l.PermissionModes, p.Override.PermissionMode) {
		return assistantwire.ModelResetCompatibilityFalse, assistantwire.ModelResetReasonPermissionModeUnsupported
	}
	return assistantwire.ModelResetCompatibilityTrue, ""
}

func unsupportedResetLauncher(p ModelPurpose) assistantwire.ModelResetReason {
	switch p.ID {
	case kb.PurposeMeetingRoom:
		return assistantwire.ModelResetReasonMeetingGuestIsolationRequired
	case PurposeAgent:
		return assistantwire.ModelResetReasonInboxLauncherUnsupported
	case PurposeLarkAgent:
		return assistantwire.ModelResetReasonLarkLauncherUnsupported
	}
	if p.Kind == "api" {
		return assistantwire.ModelResetReasonConnectionIncompatible
	}
	return assistantwire.ModelResetReasonHeadlessLauncherUnsupported
}
